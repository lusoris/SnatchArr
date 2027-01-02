// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package store_test

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/golusoris/golusoris/core/clock"
	dbmigrate "github.com/golusoris/golusoris/db/migrate"
	"github.com/golusoris/golusoris/testutil/testctx"

	"github.com/lusoris/SnatchArr/api/internal/queue"
	"github.com/lusoris/SnatchArr/api/internal/settings"
	"github.com/lusoris/SnatchArr/api/internal/store"
	"github.com/lusoris/SnatchArr/api/internal/store/sqlcgen"
	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

// TestMain shares one Postgres container across the package's integration tests.
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// leftovers counts what the schema still holds besides golang-migrate's bookkeeping:
// relations (tables, views, sequences, indexes), standalone types and functions.
const leftovers = `SELECT
	(SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
	 WHERE n.nspname = 'public' AND c.relname NOT LIKE 'schema_migrations%') +
	(SELECT count(*) FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
	 WHERE n.nspname = 'public' AND t.typrelid = 0 AND t.typelem = 0) +
	(SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public')`

// hasSQLState reports whether err is a PostgreSQL error with the requested SQLSTATE.
func hasSQLState(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

func version(t *testing.T, m *dbmigrate.Migrator) uint {
	t.Helper()
	v, dirty, err := m.Version()
	if err != nil || dirty {
		t.Fatalf("Version() = %d, dirty %v, %v", v, dirty, err)
	}
	return v
}

func leftoverCount(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var n int64
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), leftovers).Scan(&n); err != nil {
		t.Fatalf("count schema objects: %v", err)
	}
	return n
}

// Every migration reverts completely and applies again: down to nothing leaves no schema
// object behind, and a second up over that clean slate reaches the same version (a down that
// forgot something makes it fail on "already exists").
func TestMigrationsRoundTrip(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	latest := version(t, m)
	if latest == 0 || leftoverCount(t, st) == 0 {
		t.Fatal("the cloned database has no migrations applied")
	}
	for round := 1; round <= 2; round++ {
		if err := m.Down(); err != nil {
			t.Fatalf("round %d: Down() = %v", round, err)
		}
		if v := version(t, m); v != 0 {
			t.Fatalf("round %d: version after Down() = %d, want 0", round, v)
		}
		if n := leftoverCount(t, st); n != 0 {
			t.Fatalf("round %d: %d schema objects survive a full Down()", round, n)
		}
		if err := m.Up(); err != nil {
			t.Fatalf("round %d: Up() = %v", round, err)
		}
		if v := version(t, m); v != latest {
			t.Fatalf("round %d: version after Up() = %d, want %d", round, v, latest)
		}
	}
}

// Boundary: each migration on its own goes down and up again from the version before it,
// walking from the latest down to the first.
func TestEachMigrationStepsDownAndUp(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	for v := version(t, m); v > 0; v = version(t, m) {
		for _, step := range []int{-1, 1, -1} {
			if err := m.Steps(step); err != nil {
				t.Fatalf("Steps(%d) at version %d = %v", step, v, err)
			}
		}
		if got := version(t, m); got >= v {
			t.Fatalf("version after stepping down from %d = %d", v, got)
		}
	}
	if n := leftoverCount(t, st); n != 0 {
		t.Fatalf("%d schema objects survive stepping every migration down", n)
	}
}

// previousRelease is the schema version shipped by the last tagged release (v0.1.8).
// When cutting a release that ships new migrations, bump this to the new release's latest
// schema version, add any new tables to testdata/upgrade/v<version>.sql, and update the
// queries in TestMigrationsUpgradePopulated.
const (
	previousRelease = 9
	fixturePath     = "testdata/upgrade/v0.1.8.sql"
)

var (
	fixtureSonarrID    = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	fixtureRunID       = uuid.MustParse("a1111111-1111-1111-1111-111111111111")
	fixtureScheduleID  = uuid.MustParse("b1111111-1111-1111-1111-111111111111")
	fixtureUserID      = uuid.MustParse("c1111111-1111-1111-1111-111111111111")
	fixtureClientID    = uuid.MustParse("d1111111-1111-1111-1111-111111111111")
	fixtureSeerrLinkID = uuid.MustParse("e1111111-1111-1111-1111-111111111111")
	reInsertTable      = regexp.MustCompile(`(?i)\bINSERT\s+INTO\s+([a-zA-Z0-9_]+)`)
)

func stepDownToVersion(t *testing.T, m *dbmigrate.Migrator, target uint) {
	t.Helper()
	for v := version(t, m); v > target; v = version(t, m) {
		if err := m.Steps(-1); err != nil {
			t.Fatalf("step down from %d: %v", v, err)
		}
	}
	if got := version(t, m); got != target {
		t.Fatalf("version after step down = %d, want %d", got, target)
	}
}

func applyFixture(t *testing.T, st *store.Store, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), string(content)); err != nil {
		t.Fatalf("exec fixture %s: %v", path, err)
	}
}

func parseFixtureTables(t *testing.T, path string) map[string]bool {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	matches := reInsertTable.FindAllStringSubmatch(string(content), -1)
	tables := make(map[string]bool, len(matches))
	for _, m := range matches {
		tables[strings.ToLower(m[1])] = true
	}
	return tables
}

// TestMigrationsUpgradeFixtureCoversAllTables guards against unmigrated new tables by verifying
// that the upgrade fixture inserts into every table present in the previous release database schema.
func TestMigrationsUpgradeFixtureCoversAllTables(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	stepDownToVersion(t, m, previousRelease)
	fixtureTables := parseFixtureTables(t, fixturePath)

	const query = `SELECT table_name FROM information_schema.tables ` +
		`WHERE table_schema = 'public' AND table_type = 'BASE TABLE' ` +
		`AND table_name <> 'schema_migrations' ORDER BY table_name`

	rows, err := st.Pool().Query(testctx.Deadline(t, storetest.DBTimeout), query)
	if err != nil {
		t.Fatalf("query tables: %v", err)
	}
	defer rows.Close()

	for rows.Next() {
		var tbl string
		if err := rows.Scan(&tbl); err != nil {
			t.Fatalf("scan table: %v", err)
		}
		if !fixtureTables[tbl] {
			t.Errorf("fixture missing table: %s", tbl)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows err: %v", err)
	}
}

// TestMigrationsUpgradePopulated steps down to the previous release, inserts a full v9 dataset,
// migrates up to latest, and confirms all rows are intact and queryable via sqlc queries.
func TestMigrationsUpgradePopulated(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	latest := version(t, m)
	if latest < previousRelease {
		t.Fatalf("current version %d is below previousRelease %d", latest, previousRelease)
	}

	stepDownToVersion(t, m, previousRelease)
	// Migration 000025 seeds the settings singleton and its down step keeps the row; a real
	// previous-release database holds only the fixture's own row.
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "DELETE FROM settings"); err != nil {
		t.Fatalf("clear seeded settings row: %v", err)
	}
	applyFixture(t, st, fixturePath)

	if err := m.Up(); err != nil {
		t.Fatalf("Up() after fixture: %v", err)
	}
	if v := version(t, m); v != latest {
		t.Fatalf("version after Up() = %d, want %d", v, latest)
	}

	ctx := t.Context()
	q := sqlcgen.New(st.Pool())

	assertInstancesAndPolicies(t, q, ctx)
	assertRuns(t, q, ctx, fixtureRunID)
	assertEventsAndProcessed(t, q, ctx, fixtureSonarrID)
	assertBuckets(t, q, ctx, fixtureSonarrID)
	assertSchedulesAndSettings(t, q, ctx, fixtureScheduleID)
	assertUsersAndSessions(t, q, ctx, fixtureUserID)
	assertKeysAndWorkers(t, q, ctx, fixtureUserID)
	assertClients(t, q, ctx, fixtureClientID)
	assertSeerr(t, q, ctx, fixtureSeerrLinkID)
}

func checkInstances(t *testing.T, insts []sqlcgen.Instance) {
	t.Helper()
	byKind := make(map[string]sqlcgen.Instance, len(insts))
	for _, inst := range insts {
		byKind[inst.Kind] = inst
	}
	checkInstanceFields(t, byKind["sonarr"], byKind["radarr"], byKind["readarr"])
}

func checkInstanceFields(t *testing.T, sonarr, radarr, readarr sqlcgen.Instance) {
	t.Helper()
	if sonarr.Name != "sonarr-main" || sonarr.ConfigarrOrphanedAt != nil {
		t.Errorf("unexpected sonarr: %+v", sonarr)
	}
	if radarr.Source != "configarr" || radarr.ConfigarrOrphanedAt != nil {
		t.Errorf("unexpected radarr: %+v", radarr)
	}
	if radarr.ConfigarrKey == nil || *radarr.ConfigarrKey != "radarr_4k" {
		t.Errorf("unexpected radarr configarr_key: %+v", radarr.ConfigarrKey)
	}
	if readarr.LastSeenProduct == nil || *readarr.LastSeenProduct != "readarr" {
		t.Errorf("unexpected readarr last_seen_product: %+v", readarr.LastSeenProduct)
	}
}

func checkPolicy(t *testing.T, q *sqlcgen.Queries, ctx context.Context, id uuid.UUID) {
	t.Helper()
	pol, err := q.GetPolicy(ctx, id)
	if err != nil {
		t.Fatalf("GetPolicy: %v", err)
	}
	if pol.MissingPerCycle != 5 || pol.HourlyCap != 25 {
		t.Errorf("unexpected policy rates: %+v", pol)
	}
	if pol.Selection != "recent" || pol.RecentGrabWindowH != 24 || pol.AfterglowMaxH != 720 {
		t.Errorf("unexpected policy refinements: %+v", pol)
	}
	// A policy from before the filters keeps every item: empty lists and no release delay.
	if len(pol.IncludeTags)+len(pol.ExcludeTags)+len(pol.IncludeQualityProfiles)+len(pol.ExcludeQualityProfiles) != 0 ||
		pol.IncludeTags == nil || pol.ReleaseDelayH != 0 {
		t.Errorf("unexpected policy filters after the upgrade: %+v", pol)
	}
}

func assertInstancesAndPolicies(t *testing.T, q *sqlcgen.Queries, ctx context.Context) {
	t.Helper()
	insts, err := q.ListInstances(ctx)
	if err != nil {
		t.Fatalf("ListInstances: %v", err)
	}
	if len(insts) != 6 {
		t.Fatalf("ListInstances count = %d, want 6", len(insts))
	}
	checkInstances(t, insts)
	checkPolicy(t, q, ctx, fixtureSonarrID)
}

func assertRuns(t *testing.T, q *sqlcgen.Queries, ctx context.Context, runID uuid.UUID) {
	t.Helper()
	run, err := q.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run.Kind != "missing" || run.Status != "queued" || run.LeaseCount != 0 {
		t.Errorf("unexpected run state: %+v", run)
	}
	if run.FocusEntityID == nil || *run.FocusEntityID != 42 {
		t.Errorf("unexpected run focus_entity_id: %+v", run.FocusEntityID)
	}
}

func assertEventsAndProcessed(t *testing.T, q *sqlcgen.Queries, ctx context.Context, instID uuid.UUID) {
	t.Helper()
	events, err := q.ListEvents(ctx, sqlcgen.ListEventsParams{InstanceID: &instID, PageSize: 10})
	if err != nil || len(events) != 1 || events[0].Title != "Test Series S01E01" {
		t.Errorf("unexpected events: %+v, err %v", events, err)
	}

	attempts, err := q.ProcessedAttempts(ctx, sqlcgen.ProcessedAttemptsParams{
		InstanceID: instID, Kind: "missing", EntityType: "episode", EntityID: 1001,
	})
	if err != nil || attempts != 1 {
		t.Errorf("ProcessedAttempts = %d, err %v", attempts, err)
	}
}

func assertBuckets(t *testing.T, q *sqlcgen.Queries, ctx context.Context, instID uuid.UUID) {
	t.Helper()
	since := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	usage, err := q.BucketUsage(ctx, sqlcgen.BucketUsageParams{InstanceID: instID, Since: since})
	if err != nil || usage.Used != 5 {
		t.Errorf("BucketUsage used = %d, err %v", usage.Used, err)
	}

	globalUsage, err := q.GlobalBucketUsage(ctx, since)
	if err != nil || globalUsage.Used != 12 {
		t.Errorf("GlobalBucketUsage used = %d, err %v", globalUsage.Used, err)
	}
}

func assertSchedulesAndSettings(t *testing.T, q *sqlcgen.Queries, ctx context.Context, schedID uuid.UUID) {
	t.Helper()
	sched, err := q.GetSchedule(ctx, schedID)
	if err != nil || sched.Name != "Nightly Pause" || sched.Action != "pause" {
		t.Errorf("GetSchedule = %+v, err %v", sched, err)
	}

	settingsRow, err := q.GetSettings(ctx)
	if err != nil || settingsRow.HistoryRetentionDays != 90 || settingsRow.GlobalHourlyCap != 100 {
		t.Errorf("GetSettings = %+v, err %v", settingsRow, err)
	}
}

func assertUsersAndSessions(t *testing.T, q *sqlcgen.Queries, ctx context.Context, userID uuid.UUID) {
	t.Helper()
	user, err := q.GetUser(ctx, userID)
	if err != nil || user.Username != "admin" || user.Role != "admin" {
		t.Errorf("GetUser = %+v, err %v", user, err)
	}

	now := time.Date(2026, 10, 14, 10, 0, 0, 0, time.UTC)
	data, err := q.LoadSession(ctx, sqlcgen.LoadSessionParams{ID: "sess-token-12345", ExpiresAt: now})
	if err != nil || !strings.Contains(string(data), userID.String()) {
		t.Errorf("LoadSession data = %s, err %v", string(data), err)
	}
}

func assertKeysAndWorkers(t *testing.T, q *sqlcgen.Queries, ctx context.Context, userID uuid.UUID) {
	t.Helper()
	key, err := q.GetAPIKey(ctx, "snatcharr_key_abc123")
	if err != nil || key.OwnerID != userID || len(key.Scopes) != 2 {
		t.Errorf("GetAPIKey = %+v, err %v", key, err)
	}

	workerContact, err := q.LastWorkerContact(ctx)
	if err != nil || workerContact.IsZero() {
		t.Errorf("LastWorkerContact = %v, err %v", workerContact, err)
	}
}

func assertClients(t *testing.T, q *sqlcgen.Queries, ctx context.Context, clientID uuid.UUID) {
	t.Helper()
	client, err := q.GetDownloadClient(ctx, clientID)
	if err != nil || client.Name != "qbit-local" || client.Kind != "qbittorrent" || client.MaxQueued != 0 {
		t.Errorf("GetDownloadClient = %+v, err %v", client, err)
	}
}

func assertSeerr(t *testing.T, q *sqlcgen.Queries, ctx context.Context, seerrID uuid.UUID) {
	t.Helper()
	seerr, err := q.GetSeerrLink(ctx, seerrID)
	if err != nil || seerr.Name != "overseerr-main" || !seerr.Enabled {
		t.Errorf("GetSeerrLink = %+v, err %v", seerr, err)
	}

	req, err := q.GetSeerrRequest(ctx, sqlcgen.GetSeerrRequestParams{LinkID: seerrID, RequestID: 101})
	if err != nil || req.Title != "Game of Thrones" || req.MediaType != "tv" {
		t.Errorf("GetSeerrRequest = %+v, err %v", req, err)
	}
}

// TestMigration000028Modules verifies that migration 000028 copies llm_enabled to the modules table,
// and that stepping down restores the value to settings.llm_enabled and drops the modules table.
func TestMigration000028Modules(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 27)

	_, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE settings SET llm_enabled = TRUE WHERE singleton")
	if err != nil {
		t.Fatalf("set settings.llm_enabled = true: %v", err)
	}

	if err = m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 28: %v", err)
	}

	var enabled bool
	err = st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT enabled FROM modules WHERE id = 'llm'").Scan(&enabled)
	if err != nil {
		t.Fatalf("query modules llm: %v", err)
	}
	if !enabled {
		t.Fatalf("modules llm enabled = false, want true")
	}

	if err = m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 27: %v", err)
	}

	var restoredLLM bool
	err = st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT llm_enabled FROM settings WHERE singleton").Scan(&restoredLLM)
	if err != nil {
		t.Fatalf("query settings.llm_enabled after down: %v", err)
	}
	if !restoredLLM {
		t.Fatalf("settings.llm_enabled = false after down migration, want true")
	}

	var tableExists bool
	err = st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema='public' AND table_name='modules')").Scan(&tableExists)
	if err != nil {
		t.Fatalf("check modules table exists: %v", err)
	}
	if tableExists {
		t.Fatalf("modules table still exists after down migration")
	}
}

// TestMigration000030DownloadClientsMaxQueued verifies migration 000030 adds max_queued
// with default 0 and check constraint 0..1000, and stepping down drops the column.
func TestMigration000030DownloadClientsMaxQueued(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 29)

	clientID := uuid.New()
	const insert29 = `INSERT INTO download_clients (
		id, kind, name, base_url, secret_enc, max_active, created_at, updated_at
	) VALUES (
		$1, 'qbittorrent', 'qbit-m30', 'http://127.0.0.1:8080', '\x0102', 5, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
	)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insert29, clientID); err != nil {
		t.Fatalf("insert download client at v29: %v", err)
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 30: %v", err)
	}

	var maxQueued int
	err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT max_queued FROM download_clients WHERE id = $1", clientID).Scan(&maxQueued)
	if err != nil {
		t.Fatalf("query max_queued after up: %v", err)
	}
	if maxQueued != 0 {
		t.Fatalf("max_queued = %d, want 0", maxQueued)
	}

	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE download_clients SET max_queued = 1001 WHERE id = $1", clientID); !hasSQLState(err, "23514") {
		t.Fatalf("updating max_queued = 1001: error = %v, want SQLSTATE 23514", err)
	}
	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE download_clients SET max_queued = -1 WHERE id = $1", clientID); !hasSQLState(err, "23514") {
		t.Fatalf("updating max_queued = -1: error = %v, want SQLSTATE 23514", err)
	}

	if err = m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 29: %v", err)
	}

	var colExists bool
	err = st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='download_clients' AND column_name='max_queued')").Scan(&colExists)
	if err != nil {
		t.Fatalf("check column exists after down: %v", err)
	}
	if colExists {
		t.Fatalf("max_queued column still exists after down migration")
	}
}

// TestMigration000033UserRoleRequester verifies migration 000033 widens the users.role
// CHECK constraint to include 'requester', and stepping down updates 'requester' rows to
// 'viewer' and restores the old check constraint.
func TestMigration000033UserRoleRequester(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 32)

	reqID := uuid.New()
	const insertUser = `INSERT INTO users (
		id, username, password_hash, role, created_at, updated_at
	) VALUES (
		$1, $2, 'dummy-hash', $3, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
	)`

	// At v32, inserting role 'requester' must be rejected by check constraint.
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insertUser, reqID, "req-user-m33", "requester"); !hasSQLState(err, "23514") {
		t.Fatalf("inserting role 'requester' at v32: error = %v, want SQLSTATE 23514", err)
	}

	// Step up to 33.
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 33: %v", err)
	}

	// At v33, inserting role 'requester' succeeds.
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insertUser, reqID, "req-user-m33", "requester"); err != nil {
		t.Fatalf("insert user with role 'requester' at v33: %v", err)
	}

	// Step down to 32: must convert requester to viewer and restore check constraint.
	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 32: %v", err)
	}

	var role string
	err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT role FROM users WHERE id = $1", reqID).Scan(&role)
	if err != nil {
		t.Fatalf("query user role after down migration: %v", err)
	}
	if role != "viewer" {
		t.Fatalf("user role after down migration = %q, want 'viewer'", role)
	}

	// At v32 again, inserting role 'requester' must fail.
	otherID := uuid.New()
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insertUser, otherID, "req-user-2", "requester"); !hasSQLState(err, "23514") {
		t.Fatalf("inserting role 'requester' after step down to v32: error = %v, want SQLSTATE 23514", err)
	}

	// Restore to v33.
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 33: %v", err)
	}
}

// TestMigration000034WatchAwareTvdb verifies migration 000034 adds provider_tvdb_id
// with an empty-string default to watchaware_item_watches, and stepping down drops the column.
func TestMigration000034WatchAwareTvdb(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 33)

	srcID := uuid.New()
	const insertSrc = `INSERT INTO watchaware_sources (
		id, kind, name, url, api_key_enc, enabled, created_at, updated_at
	) VALUES (
		$1, 'jellyfin', 'jf-m34', 'http://127.0.0.1:8096', '\x0102', true, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
	)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insertSrc, srcID); err != nil {
		t.Fatalf("insert watchaware source at v33: %v", err)
	}

	const insert33 = `INSERT INTO watchaware_item_watches (
		source_id, user_id, item_id, user_name, item_type, series_id,
		season_number, episode_number, played, synced_at
	) VALUES (
		$1, 'u1', 'it1', 'Alice', 'Episode', 's1', 1, 1, true, CURRENT_TIMESTAMP
	)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insert33, srcID); err != nil {
		t.Fatalf("insert watch item at v33: %v", err)
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 34: %v", err)
	}

	var tvdbID string
	err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT provider_tvdb_id FROM watchaware_item_watches WHERE source_id = $1 AND user_id = 'u1' AND item_id = 'it1'", srcID).Scan(&tvdbID)
	if err != nil {
		t.Fatalf("query provider_tvdb_id after up: %v", err)
	}
	if tvdbID != "" {
		t.Fatalf("provider_tvdb_id = %q, want empty string default", tvdbID)
	}

	if err = m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 33: %v", err)
	}

	var colExists bool
	err = st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='watchaware_item_watches' AND column_name='provider_tvdb_id')").Scan(&colExists)
	if err != nil {
		t.Fatalf("check column exists after down: %v", err)
	}
	if colExists {
		t.Fatalf("provider_tvdb_id column still exists after down migration")
	}
}

type adultModuleIDs struct {
	instanceID  uuid.UUID
	performerID uuid.UUID
	setID       uuid.UUID
	itemID      uuid.UUID
}

var adultModuleTables = []string{
	"adult_stashbox_instances",
	"adult_favorite_performers",
	"adult_performer_links",
	"adult_favorite_studios",
	"adult_studio_links",
	"adult_image_sets",
	"adult_image_items",
}

func assertTableExists(t *testing.T, st *store.Store, table string, want bool) {
	t.Helper()
	var exists bool
	const q = `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema='public' AND table_name=$1)`
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), q, table).Scan(&exists); err != nil {
		t.Fatalf("check table %s exists: %v", table, err)
	}
	if exists != want {
		t.Fatalf("table %s exists = %v, want %v", table, exists, want)
	}
}

func assertAdultTables(t *testing.T, st *store.Store, want bool) {
	t.Helper()
	for _, table := range adultModuleTables {
		assertTableExists(t, st, table, want)
	}
}

func testAdultMigrationPositive(t *testing.T, st *store.Store, ids adultModuleIDs) {
	t.Helper()
	const insInst = `INSERT INTO adult_stashbox_instances (
		id, name, endpoint, api_key_enc, priority, created_at, updated_at
	) VALUES ($1, 'stashbox-m36', 'https://stashdb.org/graphql', '\x0102', 10, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insInst, ids.instanceID); err != nil {
		t.Fatalf("insert adult_stashbox_instances: %v", err)
	}

	const insPerf = `INSERT INTO adult_favorite_performers (
		id, canonical_name, disambiguation, created_at, updated_at
	) VALUES ($1, 'Jane Doe', 'Star', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPerf, ids.performerID); err != nil {
		t.Fatalf("insert adult_favorite_performers: %v", err)
	}

	const insLink = `INSERT INTO adult_performer_links (
		favorite_id, instance_id, foreign_id, is_favorite, last_synced_at
	) VALUES ($1, $2, 'foreign-p1', true, CURRENT_TIMESTAMP)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insLink, ids.performerID, ids.instanceID); err != nil {
		t.Fatalf("insert adult_performer_links: %v", err)
	}

	const insSet = `INSERT INTO adult_image_sets (
		id, title, directory_path, whisparr_scene_foreign_id, performer_id,
		item_count, total_size_bytes, cover_image_path, created_at, updated_at
	) VALUES ($1, 'Gallery 1', '/media/imagesets/set1', 'scene-1', $2, 1, 1024, '/media/imagesets/set1/cover.jpg', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insSet, ids.setID, ids.performerID); err != nil {
		t.Fatalf("insert adult_image_sets: %v", err)
	}

	const insItem = `INSERT INTO adult_image_items (
		id, image_set_id, file_path, file_name, file_size_bytes, mime_type,
		width, height, sha256_checksum, sort_order, created_at
	) VALUES ($1, $2, '/media/imagesets/set1/img1.jpg', 'img1.jpg', 1024, 'image/jpeg', 1920, 1080, '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', 0, CURRENT_TIMESTAMP)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insItem, ids.itemID, ids.setID); err != nil {
		t.Fatalf("insert adult_image_items: %v", err)
	}

	var instName, foreignID, title, fileName string
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT name FROM adult_stashbox_instances WHERE id = $1", ids.instanceID).Scan(&instName); err != nil || instName != "stashbox-m36" {
		t.Fatalf("query instance: %v (got %q)", err, instName)
	}
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT foreign_id FROM adult_performer_links WHERE favorite_id = $1 AND instance_id = $2", ids.performerID, ids.instanceID).Scan(&foreignID); err != nil || foreignID != "foreign-p1" {
		t.Fatalf("query performer link: %v (got %q)", err, foreignID)
	}
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT title FROM adult_image_sets WHERE id = $1", ids.setID).Scan(&title); err != nil || title != "Gallery 1" {
		t.Fatalf("query image set: %v (got %q)", err, title)
	}
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT file_name FROM adult_image_items WHERE id = $1", ids.itemID).Scan(&fileName); err != nil || fileName != "img1.jpg" {
		t.Fatalf("query image item: %v (got %q)", err, fileName)
	}
}

func testAdultMigrationNegative(t *testing.T, st *store.Store, ids adultModuleIDs) {
	t.Helper()

	unknownInstID := uuid.New()
	const badLink = `INSERT INTO adult_performer_links (
		favorite_id, instance_id, foreign_id, is_favorite, last_synced_at
	) VALUES ($1, $2, 'foreign-unknown', true, CURRENT_TIMESTAMP)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), badLink, ids.performerID, unknownInstID); !hasSQLState(err, "23503") {
		t.Fatalf("inserting link with unknown instance_id: error = %v, want SQLSTATE 23503", err)
	}

	badItem := uuid.New()
	const badCheck = `INSERT INTO adult_image_items (
		id, image_set_id, file_path, file_name, file_size_bytes, mime_type,
		width, height, sha256_checksum, sort_order, created_at
	) VALUES ($1, $2, '/media/imagesets/set1/bad.jpg', 'bad.jpg', 1024, 'image/jpeg', 1920, 1080, 'xyz', 0, CURRENT_TIMESTAMP)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), badCheck, badItem, ids.setID); !hasSQLState(err, "23514") {
		t.Fatalf("inserting item with checksum 'xyz': error = %v, want SQLSTATE 23514", err)
	}

	badSet := uuid.New()
	const badCount = `INSERT INTO adult_image_sets (
		id, title, directory_path, item_count, total_size_bytes, created_at, updated_at
	) VALUES ($1, 'Bad Set', '/media/imagesets/bad', -1, 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), badCount, badSet); !hasSQLState(err, "23514") {
		t.Fatalf("inserting image set with item_count -1: error = %v, want SQLSTATE 23514", err)
	}
}

func testAdultMigrationBoundary(t *testing.T, st *store.Store, ids adultModuleIDs) {
	t.Helper()

	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "DELETE FROM adult_stashbox_instances WHERE id = $1", ids.instanceID); err != nil {
		t.Fatalf("delete instance: %v", err)
	}
	var linkCount int
	err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT count(*) FROM adult_performer_links WHERE instance_id = $1", ids.instanceID).Scan(&linkCount)
	if err != nil {
		t.Fatalf("count performer links: %v", err)
	}
	if linkCount != 0 {
		t.Fatalf("linkCount = %d after deleting instance, want 0", linkCount)
	}

	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "DELETE FROM adult_favorite_performers WHERE id = $1", ids.performerID); err != nil {
		t.Fatalf("delete performer: %v", err)
	}
	var perfID *uuid.UUID
	err = st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT performer_id FROM adult_image_sets WHERE id = $1", ids.setID).Scan(&perfID)
	if err != nil {
		t.Fatalf("query image_set performer_id: %v", err)
	}
	if perfID != nil {
		t.Fatalf("image_set performer_id = %v after deleting performer, want NULL", perfID)
	}
}

// TestMigration000036AdultModule verifies migration 000036 creates the 7 adult module tables,
// enforces constraints, handles cascading deletes, and cleanly steps down and up.
func TestMigration000036AdultModule(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 35)
	assertTableExists(t, st, "adult_stashbox_instances", false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 36: %v", err)
	}

	ids := adultModuleIDs{
		instanceID:  uuid.New(),
		performerID: uuid.New(),
		setID:       uuid.New(),
		itemID:      uuid.New(),
	}

	testAdultMigrationPositive(t, st, ids)
	testAdultMigrationNegative(t, st, ids)
	testAdultMigrationBoundary(t, st, ids)

	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 35: %v", err)
	}
	assertAdultTables(t, st, false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 36: %v", err)
	}
	assertAdultTables(t, st, true)
}

// TestMigration000037UserIdentities verifies migration 000037 creates user_identities,
// enforces provider and subject check constraints, foreign keys and cascades, and steps down/up.
func TestMigration000037UserIdentities(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 36)
	assertTableExists(t, st, "user_identities", false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 37: %v", err)
	}
	assertTableExists(t, st, "user_identities", true)

	userID := uuid.New()
	testUserIdentitiesPositive(t, st, userID)
	testUserIdentitiesNegative(t, st, userID)
	testUserIdentitiesBoundary(t, st, userID)

	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 36: %v", err)
	}
	assertTableExists(t, st, "user_identities", false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 37: %v", err)
	}
	assertTableExists(t, st, "user_identities", true)
}

func testUserIdentitiesPositive(t *testing.T, st *store.Store, userID uuid.UUID) {
	t.Helper()
	now := time.Date(2026, 10, 26, 6, 0, 0, 0, time.UTC)
	const insUser = `INSERT INTO users (id, username, password_hash, role, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $5)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insUser, userID, "ident-user", "unused", "requester", now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	const insIdent = `INSERT INTO user_identities (provider, subject, user_id, created_at) VALUES ($1, $2, $3, $4)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insIdent, "jellyfin", "jf-sub-1", userID, now); err != nil {
		t.Fatalf("insert jellyfin identity: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insIdent, "proxy", "proxy-sub-1", userID, now); err != nil {
		t.Fatalf("insert proxy identity: %v", err)
	}
}

func testUserIdentitiesNegative(t *testing.T, st *store.Store, userID uuid.UUID) {
	t.Helper()
	now := time.Date(2026, 10, 26, 6, 0, 0, 0, time.UTC)
	const insIdent = `INSERT INTO user_identities (provider, subject, user_id, created_at) VALUES ($1, $2, $3, $4)`

	// Invalid provider
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insIdent, "oidc", "sub-invalid", userID, now); !hasSQLState(err, "23514") {
		t.Fatalf("insert oidc provider: error = %v, want SQLSTATE 23514", err)
	}

	// Empty subject
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insIdent, "jellyfin", "", userID, now); !hasSQLState(err, "23514") {
		t.Fatalf("insert empty subject: error = %v, want SQLSTATE 23514", err)
	}

	// Duplicate (provider, subject)
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insIdent, "jellyfin", "jf-sub-1", userID, now); !hasSQLState(err, "23505") {
		t.Fatalf("duplicate (provider, subject): error = %v, want SQLSTATE 23505", err)
	}

	// Duplicate (user_id, provider) with different subject -> unique index violation
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insIdent, "jellyfin", "jf-sub-2", userID, now); !hasSQLState(err, "23505") {
		t.Fatalf("second jellyfin identity for same user: error = %v, want SQLSTATE 23505", err)
	}

	// Foreign key violation
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insIdent, "proxy", "sub-fk", uuid.New(), now); !hasSQLState(err, "23503") {
		t.Fatalf("insert invalid user_id fk: error = %v, want SQLSTATE 23503", err)
	}
}

func testUserIdentitiesBoundary(t *testing.T, st *store.Store, userID uuid.UUID) {
	t.Helper()
	// Deleting user should cascade delete user_identities
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var count int
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), `SELECT count(*) FROM user_identities WHERE user_id = $1`, userID).Scan(&count); err != nil {
		t.Fatalf("count user identities: %v", err)
	}
	if count != 0 {
		t.Fatalf("user_identities count after user cascade delete = %d, want 0", count)
	}
}

func TestMigration000041ItemSearchCooldown(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 40)
	assertTableExists(t, st, "item_search_cooldowns", false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 41: %v", err)
	}
	assertTableExists(t, st, "item_search_cooldowns", true)

	userID := uuid.New()
	testItemSearchCooldownPositive(t, st, userID)
	testItemSearchCooldownNegative(t, st, userID)
	testItemSearchCooldownBoundary(t, st, userID)

	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 40: %v", err)
	}
	assertTableExists(t, st, "item_search_cooldowns", false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 41: %v", err)
	}
	assertTableExists(t, st, "item_search_cooldowns", true)
}

func testItemSearchCooldownPositive(t *testing.T, st *store.Store, userID uuid.UUID) {
	t.Helper()
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	const insUser = `INSERT INTO users (id, username, password_hash, role, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $5)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insUser, userID, "cd-user", "unused", "requester", now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	const insCooldown = `INSERT INTO item_search_cooldowns (user_id, last_searched_at) VALUES ($1, $2)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insCooldown, userID, now); err != nil {
		t.Fatalf("insert item_search_cooldown: %v", err)
	}
}

func testItemSearchCooldownNegative(t *testing.T, st *store.Store, userID uuid.UUID) {
	t.Helper()
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	const insCooldown = `INSERT INTO item_search_cooldowns (user_id, last_searched_at) VALUES ($1, $2)`

	// Foreign key violation
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insCooldown, uuid.New(), now); !hasSQLState(err, "23503") {
		t.Fatalf("insert item_search_cooldown with unknown user_id: error = %v, want SQLSTATE 23503", err)
	}

	// Duplicate primary key
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insCooldown, userID, now); !hasSQLState(err, "23505") {
		t.Fatalf("duplicate item_search_cooldown for user: error = %v, want SQLSTATE 23505", err)
	}
}

func testItemSearchCooldownBoundary(t *testing.T, st *store.Store, userID uuid.UUID) {
	t.Helper()
	// Deleting user must cascade delete item_search_cooldowns
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var count int
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), `SELECT count(*) FROM item_search_cooldowns WHERE user_id = $1`, userID).Scan(&count); err != nil {
		t.Fatalf("count item_search_cooldowns: %v", err)
	}
	if count != 0 {
		t.Fatalf("item_search_cooldowns count after user cascade delete = %d, want 0", count)
	}
}

func TestMigration000043ProwlarrLinkCap(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 42)
	assertTableExists(t, st, "prowlarr_rate_buckets", false)

	linkID := uuid.New()
	const insertV42 = `INSERT INTO prowlarr_links (
		id, name, base_url, api_key_enc, enabled, created_at, updated_at
	) VALUES (
		$1, 'prowlarr-m43', 'http://127.0.0.1:9696', '\x0102', true, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
	)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insertV42, linkID); err != nil {
		t.Fatalf("insert prowlarr link at v42: %v", err)
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 43: %v", err)
	}
	assertTableExists(t, st, "prowlarr_rate_buckets", true)

	// Check default 15 on existing row
	var capVal int
	err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT hourly_cap FROM prowlarr_links WHERE id = $1", linkID).Scan(&capVal)
	if err != nil {
		t.Fatalf("query hourly_cap after up: %v", err)
	}
	if capVal != 15 {
		t.Fatalf("hourly_cap default = %d, want 15", capVal)
	}

	// CHECK constraint rejects 0 and 501
	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE prowlarr_links SET hourly_cap = 0 WHERE id = $1", linkID); !hasSQLState(err, "23514") {
		t.Fatalf("updating hourly_cap = 0: error = %v, want SQLSTATE 23514", err)
	}
	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE prowlarr_links SET hourly_cap = 501 WHERE id = $1", linkID); !hasSQLState(err, "23514") {
		t.Fatalf("updating hourly_cap = 501: error = %v, want SQLSTATE 23514", err)
	}

	// Boundary values 1 and 500 accepted
	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE prowlarr_links SET hourly_cap = 1 WHERE id = $1", linkID); err != nil {
		t.Fatalf("update hourly_cap = 1: %v", err)
	}
	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE prowlarr_links SET hourly_cap = 500 WHERE id = $1", linkID); err != nil {
		t.Fatalf("update hourly_cap = 500: %v", err)
	}

	// prowlarr_rate_buckets: FK constraint and cascade delete
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	const insBucket = `INSERT INTO prowlarr_rate_buckets (link_id, window_start, used) VALUES ($1, $2, $3)`
	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insBucket, uuid.New(), now, 1); !hasSQLState(err, "23503") {
		t.Fatalf("insert bucket with unknown link_id: error = %v, want SQLSTATE 23503", err)
	}
	if _, err = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insBucket, linkID, now, 1); err != nil {
		t.Fatalf("insert bucket: %v", err)
	}

	// Down migration
	if err = m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 42: %v", err)
	}
	assertTableExists(t, st, "prowlarr_rate_buckets", false)

	var colExists bool
	err = st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='prowlarr_links' AND column_name='hourly_cap')").Scan(&colExists)
	if err != nil {
		t.Fatalf("check column exists after down: %v", err)
	}
	if colExists {
		t.Fatalf("hourly_cap column still exists after down migration")
	}

	// Back up to 43
	if err = m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 43: %v", err)
	}
	assertTableExists(t, st, "prowlarr_rate_buckets", true)
}

func TestMigration000044BrandMark(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 43)
	assertTableExists(t, st, "users_prefs", false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 44: %v", err)
	}
	assertTableExists(t, st, "users_prefs", true)

	testBrandMarkSettingsConstraints(t, st)
	userID := uuid.New()
	testUsersPrefsConstraints(t, st, userID)

	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 43: %v", err)
	}
	assertTableExists(t, st, "users_prefs", false)

	var colExists bool
	err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='settings' AND column_name='brand_mark')").Scan(&colExists)
	if err != nil {
		t.Fatalf("check column exists after down: %v", err)
	}
	if colExists {
		t.Fatalf("brand_mark column still exists after down migration")
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 44: %v", err)
	}
	assertTableExists(t, st, "users_prefs", true)
}

func testBrandMarkSettingsConstraints(t *testing.T, st *store.Store) {
	t.Helper()
	var bm, sm string
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT brand_mark, sfw_mode FROM settings WHERE singleton").Scan(&bm, &sm); err != nil {
		t.Fatalf("query settings brand_mark/sfw_mode: %v", err)
	}
	if bm != "vulva" || sm != "auto" {
		t.Fatalf("settings defaults = (%q, %q), want (vulva, auto)", bm, sm)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE settings SET brand_mark = 'invalid' WHERE singleton"); !hasSQLState(err, "23514") {
		t.Fatalf("updating settings.brand_mark = 'invalid': error = %v, want SQLSTATE 23514", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE settings SET sfw_mode = 'invalid' WHERE singleton"); !hasSQLState(err, "23514") {
		t.Fatalf("updating settings.sfw_mode = 'invalid': error = %v, want SQLSTATE 23514", err)
	}
	for _, validMark := range []string{"vulva", "penis", "hand"} {
		if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE settings SET brand_mark = $1 WHERE singleton", validMark); err != nil {
			t.Fatalf("update settings.brand_mark = %q: %v", validMark, err)
		}
	}
	for _, validMode := range []string{"auto", "on", "off"} {
		if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "UPDATE settings SET sfw_mode = $1 WHERE singleton", validMode); err != nil {
			t.Fatalf("update settings.sfw_mode = %q: %v", validMode, err)
		}
	}
}

func testUsersPrefsConstraints(t *testing.T, st *store.Store, userID uuid.UUID) {
	t.Helper()
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	const insUser = `INSERT INTO users (id, username, password_hash, role, created_at, updated_at) VALUES ($1, 'pref-m44', 'unused', 'requester', $2, $2)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insUser, userID, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	const insPref = `INSERT INTO users_prefs (user_id, brand_mark, sfw_mode, updated_at) VALUES ($1, $2, $3, $4)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPref, uuid.New(), nil, nil, now); !hasSQLState(err, "23503") {
		t.Fatalf("insert users_prefs with unknown user_id: error = %v, want SQLSTATE 23503", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPref, userID, "invalid", nil, now); !hasSQLState(err, "23514") {
		t.Fatalf("insert users_prefs with invalid brand_mark: error = %v, want SQLSTATE 23514", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPref, userID, nil, "invalid", now); !hasSQLState(err, "23514") {
		t.Fatalf("insert users_prefs with invalid sfw_mode: error = %v, want SQLSTATE 23514", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPref, userID, "hand", "on", now); err != nil {
		t.Fatalf("insert valid users_prefs: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "DELETE FROM users WHERE id = $1", userID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var count int
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT count(*) FROM users_prefs WHERE user_id = $1", userID).Scan(&count); err != nil {
		t.Fatalf("count users_prefs: %v", err)
	}
	if count != 0 {
		t.Fatalf("users_prefs count after user cascade delete = %d, want 0", count)
	}
}

func TestMigration000045InstanceKindStash(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	now := time.Date(2026, 10, 27, 1, 0, 0, 0, time.UTC)

	stepDownToVersion(t, m, 44)
	const insInst = `INSERT INTO instances (id, kind, name, base_url, api_key_enc, enabled, source, created_at, updated_at) VALUES ($1, $2, $3, $4, '\x0102', true, 'manual', $5, $5)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insInst, uuid.New(), "stash", "stash-v44", "http://stash:9999", now); !hasSQLState(err, "23514") {
		t.Fatalf("insert kind=stash at v44: error = %v, want SQLSTATE 23514", err)
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 45: %v", err)
	}

	stashID := uuid.New()
	sonarrID := uuid.New()
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insInst, stashID, "stash", "stash-v45", "http://stash:9999", now); err != nil {
		t.Fatalf("insert kind=stash at v45: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insInst, sonarrID, "sonarr", "sonarr-v45", "http://sonarr:8989", now); err != nil {
		t.Fatalf("insert kind=sonarr at v45: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insInst, uuid.New(), "plex", "plex-v45", "http://plex:32400", now); !hasSQLState(err, "23514") {
		t.Fatalf("insert kind=plex at v45: error = %v, want SQLSTATE 23514", err)
	}

	assertStashSkippedByArrQueries(t, st, sonarrID, stashID)

	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "DELETE FROM instances WHERE id = $1", stashID); err != nil {
		t.Fatalf("delete stash instance before down migration: %v", err)
	}
	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 44: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insInst, uuid.New(), "stash", "stash-after-down", "http://stash:9999", now); !hasSQLState(err, "23514") {
		t.Fatalf("insert kind=stash after down migration: error = %v, want SQLSTATE 23514", err)
	}
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 45: %v", err)
	}
}

func assertStashSkippedByArrQueries(t *testing.T, st *store.Store, sonarrID, stashID uuid.UUID) {
	t.Helper()
	enabled, err := st.Q().ListEnabledInstances(testctx.Deadline(t, storetest.DBTimeout))
	if err != nil {
		t.Fatalf("ListEnabledInstances: %v", err)
	}
	if len(enabled) != 1 || enabled[0].ID != sonarrID {
		t.Fatalf("ListEnabledInstances returned %d rows (first=%v), want only sonarr %v (stash %v skipped)", len(enabled), enabled, sonarrID, stashID)
	}
	toPlan, err := st.Q().ListInstancesToPlan(testctx.Deadline(t, storetest.DBTimeout))
	if err != nil {
		t.Fatalf("ListInstancesToPlan: %v", err)
	}
	if len(toPlan) != 1 || toPlan[0].ID != sonarrID {
		t.Fatalf("ListInstancesToPlan returned %d rows (first=%v), want only sonarr %v (stash %v skipped)", len(toPlan), toPlan, sonarrID, stashID)
	}
}

type adultNormalizedSeed struct {
	instID      uuid.UUID
	perfFavID   uuid.UUID
	perfUnfavID uuid.UUID
	studioFavID uuid.UUID
	setID       uuid.UUID
	syncedAt    time.Time
}

func seedPre000046AdultData(t *testing.T, st *store.Store) adultNormalizedSeed {
	t.Helper()
	seed := adultNormalizedSeed{
		instID:      uuid.New(),
		perfFavID:   uuid.New(),
		perfUnfavID: uuid.New(),
		studioFavID: uuid.New(),
		setID:       uuid.New(),
		syncedAt:    time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC),
	}
	const insInst = `INSERT INTO adult_stashbox_instances (
		id, name, endpoint, api_key_enc, priority, created_at, updated_at
	) VALUES ($1, 'stashbox-m46', 'https://stashbox.example.org/graphql', '\x0102', 10, $2, $2)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insInst, seed.instID, seed.syncedAt); err != nil {
		t.Fatalf("insert instance: %v", err)
	}
	const insPerf = `INSERT INTO adult_favorite_performers (
		id, canonical_name, disambiguation, urls, created_at, updated_at
	) VALUES ($1, $2, $3, $4, $5, $5)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPerf, seed.perfFavID, "Performer A", "Alpha", []string{"https://example.org/performer-a"}, seed.syncedAt); err != nil {
		t.Fatalf("insert performer A: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPerf, seed.perfUnfavID, "Performer B", nil, []string{}, seed.syncedAt); err != nil {
		t.Fatalf("insert performer B: %v", err)
	}
	const insPerfLink = `INSERT INTO adult_performer_links (
		favorite_id, instance_id, foreign_id, is_favorite, last_synced_at
	) VALUES ($1, $2, $3, $4, $5)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPerfLink, seed.perfFavID, seed.instID, "sb-perf-a", true, seed.syncedAt); err != nil {
		t.Fatalf("insert performer A link: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insPerfLink, seed.perfUnfavID, seed.instID, "sb-perf-b", false, seed.syncedAt); err != nil {
		t.Fatalf("insert performer B link: %v", err)
	}
	const insStudio = `INSERT INTO adult_favorite_studios (
		id, canonical_name, urls, created_at, updated_at
	) VALUES ($1, 'Studio B', $2, $3, $3)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insStudio, seed.studioFavID, []string{"https://example.org/studio-b"}, seed.syncedAt); err != nil {
		t.Fatalf("insert studio B: %v", err)
	}
	const insStudioLink = `INSERT INTO adult_studio_links (
		favorite_id, instance_id, foreign_id, is_favorite, last_synced_at
	) VALUES ($1, $2, 'sb-studio-b', true, $3)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insStudioLink, seed.studioFavID, seed.instID, seed.syncedAt); err != nil {
		t.Fatalf("insert studio B link: %v", err)
	}
	const insSet = `INSERT INTO adult_image_sets (
		id, title, directory_path, performer_id, item_count, total_size_bytes, created_at, updated_at
	) VALUES ($1, 'Gallery M46', '/media/imagesets/m46', $2, 0, 0, $3, $3)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insSet, seed.setID, seed.perfFavID, seed.syncedAt); err != nil {
		t.Fatalf("insert image set: %v", err)
	}
	return seed
}

func assertPost000046Up(t *testing.T, st *store.Store, seed adultNormalizedSeed) {
	t.Helper()
	for _, oldTbl := range []string{"adult_favorite_performers", "adult_performer_links", "adult_favorite_studios", "adult_studio_links"} {
		assertTableExists(t, st, oldTbl, false)
	}
	for _, newTbl := range []string{"adult_performers", "adult_studios", "adult_external_refs"} {
		assertTableExists(t, st, newTbl, true)
	}

	var favA, favB, favStudio bool
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT is_favorite FROM adult_performers WHERE id = $1", seed.perfFavID).Scan(&favA); err != nil || !favA {
		t.Fatalf("performer A is_favorite = %v, want true (err: %v)", favA, err)
	}
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT is_favorite FROM adult_performers WHERE id = $1", seed.perfUnfavID).Scan(&favB); err != nil || favB {
		t.Fatalf("performer B is_favorite = %v, want false (err: %v)", favB, err)
	}
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT is_favorite FROM adult_studios WHERE id = $1", seed.studioFavID).Scan(&favStudio); err != nil || !favStudio {
		t.Fatalf("studio B is_favorite = %v, want true (err: %v)", favStudio, err)
	}

	var refFav bool
	var matchMethod string
	var fetchedAt, lastSeenAt time.Time
	const qRef = `SELECT is_favorite, match_method, fetched_at, last_seen_at FROM adult_external_refs
		WHERE entity_type = $1 AND entity_id = $2 AND source_kind = 'stashbox' AND source_instance_id = $3 AND foreign_id = $4`
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), qRef, "performer", seed.perfFavID, seed.instID, "sb-perf-a").Scan(&refFav, &matchMethod, &fetchedAt, &lastSeenAt); err != nil {
		t.Fatalf("query migrated performer A ref: %v", err)
	}
	if !refFav || matchMethod != "migrated" || !fetchedAt.Equal(seed.syncedAt) || !lastSeenAt.Equal(seed.syncedAt) {
		t.Fatalf("migrated performer A ref = (fav=%v, method=%q, fetched=%v, seen=%v)", refFav, matchMethod, fetchedAt, lastSeenAt)
	}
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), qRef, "studio", seed.studioFavID, seed.instID, "sb-studio-b").Scan(&refFav, &matchMethod, &fetchedAt, &lastSeenAt); err != nil || !refFav || matchMethod != "migrated" {
		t.Fatalf("query migrated studio B ref: %v (fav=%v, method=%q)", err, refFav, matchMethod)
	}

	var setPerfID uuid.UUID
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), "SELECT performer_id FROM adult_image_sets WHERE id = $1", seed.setID).Scan(&setPerfID); err != nil || setPerfID != seed.perfFavID {
		t.Fatalf("image set performer_id = %v, want %v (err: %v)", setPerfID, seed.perfFavID, err)
	}
}

func testMigration000046NegativeRefs(t *testing.T, st *store.Store, seed adultNormalizedSeed) {
	t.Helper()

	const insNullRef = `INSERT INTO adult_external_refs (
		id, entity_type, entity_id, source_kind, source_instance_id, foreign_id, is_favorite, fetched_at, last_seen_at
	) VALUES ($1, 'performer', $2, 'tpdb_rest', NULL, 'tpdb-p-1', false, $3, $3)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insNullRef, uuid.New(), seed.perfFavID, seed.syncedAt); err != nil {
		t.Fatalf("insert valid tpdb_rest ref: %v", err)
	}

	negCases := []struct {
		name  string
		query string
		args  []any
		code  string
	}{
		{
			name:  "rejects bad entity_type",
			query: `INSERT INTO adult_external_refs (id, entity_type, entity_id, source_kind, foreign_id, is_favorite, fetched_at, last_seen_at) VALUES ($1, 'invalid_type', $2, 'tpdb_rest', 'f-1', false, $3, $3)`,
			args:  []any{uuid.New(), seed.perfFavID, seed.syncedAt},
			code:  "23514",
		},
		{
			name:  "rejects bad source_kind",
			query: `INSERT INTO adult_external_refs (id, entity_type, entity_id, source_kind, foreign_id, is_favorite, fetched_at, last_seen_at) VALUES ($1, 'performer', $2, 'invalid_source', 'f-2', false, $3, $3)`,
			args:  []any{uuid.New(), seed.perfFavID, seed.syncedAt},
			code:  "23514",
		},
		{
			name:  "rejects confidence_score below 0",
			query: `INSERT INTO adult_external_refs (id, entity_type, entity_id, source_kind, foreign_id, confidence_score, is_favorite, fetched_at, last_seen_at) VALUES ($1, 'performer', $2, 'tpdb_rest', 'f-3', -1, false, $3, $3)`,
			args:  []any{uuid.New(), seed.perfFavID, seed.syncedAt},
			code:  "23514",
		},
		{
			name:  "rejects confidence_score above 100",
			query: `INSERT INTO adult_external_refs (id, entity_type, entity_id, source_kind, foreign_id, confidence_score, is_favorite, fetched_at, last_seen_at) VALUES ($1, 'performer', $2, 'tpdb_rest', 'f-4', 101, false, $3, $3)`,
			args:  []any{uuid.New(), seed.perfFavID, seed.syncedAt},
			code:  "23514",
		},
		{
			name:  "rejects duplicate stashbox ref",
			query: `INSERT INTO adult_external_refs (id, entity_type, entity_id, source_kind, source_instance_id, foreign_id, is_favorite, fetched_at, last_seen_at) VALUES ($1, 'performer', $2, 'stashbox', $3, 'sb-perf-a', true, $4, $4)`,
			args:  []any{uuid.New(), seed.perfFavID, seed.instID, seed.syncedAt},
			code:  "23505",
		},
		{
			name:  "rejects duplicate NULL source_instance_id ref via NULLS NOT DISTINCT",
			query: insNullRef,
			args:  []any{uuid.New(), seed.perfFavID, seed.syncedAt},
			code:  "23505",
		},
	}
	for _, tc := range negCases {
		if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), tc.query, tc.args...); !hasSQLState(err, tc.code) {
			t.Fatalf("%s: write error = %v, want SQLSTATE %s", tc.name, err, tc.code)
		}
	}
}

func testMigration000046NegativeSelfFKs(t *testing.T, st *store.Store, seed adultNormalizedSeed) {
	t.Helper()
	selfCases := []struct {
		name  string
		query string
		id    uuid.UUID
	}{
		{"performers self merged_into_id", `UPDATE adult_performers SET merged_into_id = id WHERE id = $1`, seed.perfFavID},
		{"studios self merged_into_id", `UPDATE adult_studios SET merged_into_id = id WHERE id = $1`, seed.studioFavID},
		{"studios self parent_studio_id", `UPDATE adult_studios SET parent_studio_id = id WHERE id = $1`, seed.studioFavID},
		{"studios self network_studio_id", `UPDATE adult_studios SET network_studio_id = id WHERE id = $1`, seed.studioFavID},
	}
	for _, tc := range selfCases {
		if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), tc.query, tc.id); !hasSQLState(err, "23514") {
			t.Fatalf("%s: error = %v, want SQLSTATE 23514", tc.name, err)
		}
	}
}

func testMigration000046BoundaryTriggers(t *testing.T, st *store.Store, seed adultNormalizedSeed) {
	t.Helper()

	// Boundary: confidence_score 0 and 100 accepted
	for i, score := range []int16{0, 100} {
		const insScore = `INSERT INTO adult_external_refs (
			id, entity_type, entity_id, source_kind, foreign_id, confidence_score, is_favorite, fetched_at, last_seen_at
		) VALUES ($1, 'performer', $2, 'tpdb_rest', $3, $4, false, $5, $5)`
		if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), insScore, uuid.New(), seed.perfFavID, "tpdb-bound-"+string(rune('0'+i)), score, seed.syncedAt); err != nil {
			t.Fatalf("insert boundary confidence_score=%d: %v", score, err)
		}
	}

	// Boundary: deleting a performer deletes its polymorphic adult_external_refs via trigger
	tempPerfID := uuid.New()
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `INSERT INTO adult_performers (id, canonical_name, created_at, updated_at) VALUES ($1, 'Performer Temp', $2, $2)`, tempPerfID, seed.syncedAt); err != nil {
		t.Fatalf("insert temp performer: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `INSERT INTO adult_external_refs (id, entity_type, entity_id, source_kind, source_instance_id, foreign_id, is_favorite, fetched_at, last_seen_at) VALUES ($1, 'performer', $2, 'stashbox', $3, 'sb-temp-p', true, $4, $4)`, uuid.New(), tempPerfID, seed.instID, seed.syncedAt); err != nil {
		t.Fatalf("insert temp performer ref: %v", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `DELETE FROM adult_performers WHERE id = $1`, tempPerfID); err != nil {
		t.Fatalf("delete temp performer: %v", err)
	}
	var count int
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), `SELECT count(*) FROM adult_external_refs WHERE entity_type = 'performer' AND entity_id = $1`, tempPerfID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("refs after deleting performer = %d, want 0 (err: %v)", count, err)
	}
}

func TestMigration000046AdultNormalizedModel(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 45)
	assertTableExists(t, st, "adult_external_refs", false)
	assertTableExists(t, st, "adult_favorite_performers", true)

	seed := seedPre000046AdultData(t, st)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 46: %v", err)
	}
	assertPost000046Up(t, st, seed)
	testMigration000046NegativeRefs(t, st, seed)
	testMigration000046NegativeSelfFKs(t, st, seed)
	testMigration000046BoundaryTriggers(t, st, seed)

	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down from 46: %v", err)
	}
	assertTableExists(t, st, "adult_external_refs", false)
	assertTableExists(t, st, "adult_performer_links", true)
	assertTableExists(t, st, "adult_studio_links", true)

	var restoredPerfLinks, restoredStudioLinks int
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), `SELECT count(*) FROM adult_performer_links WHERE favorite_id = $1 AND foreign_id = 'sb-perf-a' AND is_favorite = TRUE`, seed.perfFavID).Scan(&restoredPerfLinks); err != nil || restoredPerfLinks != 1 {
		t.Fatalf("restored performer links = %d, want 1 (err: %v)", restoredPerfLinks, err)
	}
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), `SELECT count(*) FROM adult_studio_links WHERE favorite_id = $1 AND foreign_id = 'sb-studio-b' AND is_favorite = TRUE`, seed.studioFavID).Scan(&restoredStudioLinks); err != nil || restoredStudioLinks != 1 {
		t.Fatalf("restored studio links = %d, want 1 (err: %v)", restoredStudioLinks, err)
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 46: %v", err)
	}
	assertPost000046Up(t, st, seed)
}

func TestMigration000048RequestsSettings(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)

	stepDownToVersion(t, m, 47)
	assertTableExists(t, st, "requests_settings", false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 48: %v", err)
	}
	assertTableExists(t, st, "requests_settings", true)

	now := time.Date(2026, 10, 27, 20, 0, 0, 0, time.UTC)
	const ins = `INSERT INTO requests_settings (singleton, voting_mode, allow_viewer_votes, visibility, voting_ttl_days, updated_at) VALUES (TRUE, 'upvotes_only', TRUE, 'public_attributed', 0, $1)`
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), ins, now); err != nil {
		t.Fatalf("insert requests_settings: %v", err)
	}

	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `UPDATE requests_settings SET voting_mode = 'invalid' WHERE singleton`); !hasSQLState(err, "23514") {
		t.Fatalf("updating invalid voting_mode: error = %v, want SQLSTATE 23514", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `UPDATE requests_settings SET visibility = 'invalid' WHERE singleton`); !hasSQLState(err, "23514") {
		t.Fatalf("updating invalid visibility: error = %v, want SQLSTATE 23514", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `UPDATE requests_settings SET voting_ttl_days = -1 WHERE singleton`); !hasSQLState(err, "23514") {
		t.Fatalf("updating negative voting_ttl_days: error = %v, want SQLSTATE 23514", err)
	}
	if _, err := st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `INSERT INTO requests_settings (singleton, voting_mode, allow_viewer_votes, visibility, voting_ttl_days, updated_at) VALUES (FALSE, 'upvotes_only', TRUE, 'public_attributed', 0, $1)`, now); !hasSQLState(err, "23514") {
		t.Fatalf("inserting singleton=FALSE: error = %v, want SQLSTATE 23514", err)
	}

	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 47: %v", err)
	}
	assertTableExists(t, st, "requests_settings", false)

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 48: %v", err)
	}
	assertTableExists(t, st, "requests_settings", true)
}

func seedMigrationQueuePolicy(
	ctx context.Context, t *testing.T, st *store.Store, id uuid.UUID, name, rules string, now time.Time,
) {
	t.Helper()
	const insInst = `INSERT INTO instances (
		id, kind, name, base_url, api_key_enc, enabled, source, created_at, updated_at
	) VALUES ($1, $2, $3, $4, '\x0102', true, 'manual', $5, $5)`
	if _, err := st.Pool().Exec(ctx, insInst, id, "lidarr", name, "http://127.0.0.1:8686", now); err != nil {
		t.Fatalf("insert instance %s: %v", name, err)
	}
	const insPolicy = `INSERT INTO queue_policies (
		instance_id, enabled, rules, grace_s, min_bytes_per_second, max_removals_per_sweep, updated_at
	) VALUES ($1, true, $2::jsonb, 900, 0, 10, $3)`
	if _, err := st.Pool().Exec(ctx, insPolicy, id, rules, now); err != nil {
		t.Fatalf("insert policy %s: %v", name, err)
	}
}

func assertMigration000055Sweep(
	ctx context.Context, t *testing.T, st *store.Store, instID uuid.UUID, now time.Time,
) {
	t.Helper()
	qStore := queue.NewStore(st, clock.NewFake())
	settingsA, err := qStore.Settings(ctx, instID)
	if err != nil {
		t.Fatalf("qStore.Settings(instA) error = %v", err)
	}
	if rs := settingsA.Rules[queue.RuleImportFixable]; rs.Blocklist == nil || !*rs.Blocklist {
		t.Fatalf("instA RuleImportFixable blocklist unset or false (set=%t), want true", rs.Blocklist != nil)
	}

	item := queue.Item{
		ID:                    101,
		DownloadID:            "dl-fixable-migrated-25h",
		Title:                 "Artist - Album",
		Added:                 now.Add(-25 * time.Hour),
		TrackedDownloadState:  "importBlocked",
		TrackedDownloadStatus: "warning",
		StatusLines: []string{
			"Album match is not close enough: 77.0% vs 80%",
		},
	}
	refusedPrev := map[string]queue.Strike{
		item.DownloadID: {
			Rule:          queue.RuleImportFixable,
			Count:         1,
			ImportedAt:    now.Add(-10 * time.Minute),
			ImportRefused: true,
			LastSeen:      now.Add(-15 * time.Minute),
		},
	}
	decisions := queue.Sweep(settingsA, []queue.Item{item}, refusedPrev, now)
	if len(decisions) != 1 {
		t.Fatalf("Sweep decisions len = %d, want 1", len(decisions))
	}
	d := decisions[0]
	if d.Rule != queue.RuleImportFixable {
		t.Errorf("decision Rule = %q, want %q", d.Rule, queue.RuleImportFixable)
	}
	if !d.Remove {
		t.Errorf("decision Remove = false, want true")
	}
	if !d.Blocklist {
		t.Errorf("decision Blocklist = false, want true")
	}
	if !d.Research {
		t.Errorf("decision Research = false, want true")
	}
}

// assertBlocklistRoundTrip sets an operator's explicit blocklist false for rule after the upgrade,
// steps one migration down and up again, and requires the false to survive without the marker.
func assertBlocklistRoundTrip(
	ctx context.Context, t *testing.T, st *store.Store, m *dbmigrate.Migrator, instID uuid.UUID, rule queue.Rule,
) {
	t.Helper()
	const setFalse = `UPDATE queue_policies
		SET rules = jsonb_set(rules, ARRAY[$2::text, 'blocklist'], 'false'::jsonb)
		WHERE instance_id = $1`
	if _, err := st.Pool().Exec(ctx, setFalse, instID, string(rule)); err != nil {
		t.Fatalf("set explicit blocklist false: %v", err)
	}
	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down: %v", err)
	}
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up: %v", err)
	}
	const read = `SELECT (rules->$2::text->'blocklist')::bool,
		rules->$2::text ? 'blocklist_kept'
		FROM queue_policies WHERE instance_id = $1`
	var blocklist, marker bool
	if err := st.Pool().QueryRow(ctx, read, instID, string(rule)).Scan(&blocklist, &marker); err != nil {
		t.Fatalf("read blocklist after re-upgrade: %v", err)
	}
	if blocklist {
		t.Errorf("explicit %s blocklist false became true after down and up", rule)
	}
	if marker {
		t.Errorf("%s blocklist_kept marker survived the re-upgrade", rule)
	}
}

func migration000055Cases() []struct {
	name  string
	rules string
	check string
	want  bool
} {
	return []struct {
		name  string
		rules string
		check string
		want  bool
	}{
		{
			name:  "import_fixable blocklist false to true",
			rules: `{"import_fixable": {"mode": "act", "threshold": 1, "blocklist": false}}`,
			check: "SELECT (rules->'import_fixable'->'blocklist')::bool FROM queue_policies WHERE instance_id = $1",
			want:  true,
		},
		{
			name:  "import_fixable mode and threshold preserved",
			rules: `{"import_fixable": {"mode": "act", "threshold": 1, "blocklist": false}}`,
			check: "SELECT rules->'import_fixable'->>'mode' = 'act' AND (rules->'import_fixable'->>'threshold')::int = 1 FROM queue_policies WHERE instance_id = $1",
			want:  true,
		},
		{
			name:  "import_fixable blocklist true stays true",
			rules: `{"import_fixable": {"mode": "observe", "threshold": 2, "blocklist": true}}`,
			check: "SELECT (rules->'import_fixable'->'blocklist')::bool FROM queue_policies WHERE instance_id = $1",
			want:  true,
		},
		{
			name:  "no import_fixable key stays absent",
			rules: `{"stalled": {"mode": "observe", "threshold": 1}}`,
			check: "SELECT rules ? 'import_fixable' FROM queue_policies WHERE instance_id = $1",
			want:  false,
		},
		{
			name:  "failed blocklist false stays false",
			rules: `{"failed": {"mode": "act", "threshold": 3, "blocklist": false}}`,
			check: "SELECT (rules->'failed'->'blocklist')::bool FROM queue_policies WHERE instance_id = $1",
			want:  false,
		},
	}
}

// TestMigration000055QueueFixableBlocklist verifies migration 000055 sets import_fixable blocklist
// false to true, leaves blocklist true and missing keys unchanged, preserves other rules,
// enables 25 h give-up removals with Blocklist=true through the real store path, and keeps
// an operator's explicit false set after the upgrade across a down 54 and up 55 sequence.
//
//nolint:tparallel // sequential subtests share migrator state
func TestMigration000055QueueFixableBlocklist(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	stepDownToVersion(t, m, 54)

	cases := migration000055Cases()
	ids := make([]uuid.UUID, len(cases))
	for i, tc := range cases {
		ids[i] = uuid.New()
		seedMigrationQueuePolicy(ctx, t, st, ids[i], tc.name, tc.rules, now)
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 55: %v", err)
	}

	//nolint:paralleltest // sequential subtests share migrator state
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got bool
			if err := st.Pool().QueryRow(ctx, tc.check, ids[i]).Scan(&got); err != nil {
				t.Fatalf("query %s: %v", tc.name, err)
			}
			if got != tc.want {
				t.Errorf("%s got %t, want %t", tc.name, got, tc.want)
			}
		})
	}

	assertMigration000055Sweep(ctx, t, st, ids[0], now)
	assertBlocklistRoundTrip(ctx, t, st, m, ids[0], queue.RuleImportFixable)
}

// TestMigration000057SonarrDynamicMode verifies migration 000057 widens both Sonarr mode CHECK
// constraints to accept 'dynamic' while keeping 'episodes' as default, and that stepping down
// rewrites 'dynamic' rows back to 'episodes' and restores the narrower CHECK constraints.
func TestMigration000057SonarrDynamicMode(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	now := time.Date(2026, 11, 7, 4, 0, 0, 0, time.UTC)

	stepDownToVersion(t, m, 56)

	instID := uuid.New()
	const insInst = `INSERT INTO instances (
		id, kind, name, base_url, api_key_enc, enabled, source, created_at, updated_at
	) VALUES ($1, 'sonarr', 'sonarr-57', 'http://127.0.0.1:8989', '\x0102', true, 'manual', $2, $2)`
	if _, err := st.Pool().Exec(ctx, insInst, instID, now); err != nil {
		t.Fatalf("insert instance at v56: %v", err)
	}
	const insPolicy = `INSERT INTO snatch_policies (instance_id, updated_at) VALUES ($1, $2)`
	if _, err := st.Pool().Exec(ctx, insPolicy, instID, now); err != nil {
		t.Fatalf("insert default snatch_policies at v56: %v", err)
	}
	const setModes = `UPDATE snatch_policies SET sonarr_missing_mode = $2, sonarr_upgrade_mode = $2 WHERE instance_id = $1`
	if _, err := st.Pool().Exec(ctx, setModes, instID, "dynamic"); err == nil {
		t.Fatal("expected v56 CHECK constraint to reject 'dynamic'")
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 57: %v", err)
	}
	var missMode, upgMode string
	const readModes = `SELECT sonarr_missing_mode, sonarr_upgrade_mode FROM snatch_policies WHERE instance_id = $1`
	if err := st.Pool().QueryRow(ctx, readModes, instID).Scan(&missMode, &upgMode); err != nil {
		t.Fatalf("read modes at v57: %v", err)
	}
	if missMode != "episodes" || upgMode != "episodes" {
		t.Fatalf("defaults at v57 = (%q, %q), want ('episodes', 'episodes')", missMode, upgMode)
	}
	if _, err := st.Pool().Exec(ctx, setModes, instID, "dynamic"); err != nil {
		t.Fatalf("expected v57 CHECK constraint to accept 'dynamic': %v", err)
	}

	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 56: %v", err)
	}
	if err := st.Pool().QueryRow(ctx, readModes, instID).Scan(&missMode, &upgMode); err != nil {
		t.Fatalf("read modes after down to v56: %v", err)
	}
	if missMode != "episodes" || upgMode != "episodes" {
		t.Fatalf("modes after down to v56 = (%q, %q), want ('episodes', 'episodes')", missMode, upgMode)
	}
	if _, err := st.Pool().Exec(ctx, setModes, instID, "dynamic"); err == nil {
		t.Fatal("expected v56 CHECK constraint after down to reject 'dynamic'")
	}
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 57: %v", err)
	}
}

// TestMigration000058SonarrMissingDefaultDynamic verifies migration 000058
// changes the column default for sonarr_missing_mode from 'episodes' to
// 'dynamic', leaves sonarr_upgrade_mode at 'episodes', and that stepping down
// restores the original defaults. Existing rows are never mutated.
func TestMigration000058SonarrMissingDefaultDynamic(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	now := time.Date(2026, 11, 7, 5, 0, 0, 0, time.UTC)

	stepDownToVersion(t, m, 57)

	instOld := uuid.New()
	const insInst = `INSERT INTO instances (
		id, kind, name, base_url, api_key_enc, enabled, source, created_at, updated_at
	) VALUES ($1, 'sonarr', 'sonarr-58-pre', 'http://127.0.0.1:8989', '\x0102', true, 'manual', $2, $2)`
	if _, err := st.Pool().Exec(ctx, insInst, instOld, now); err != nil {
		t.Fatalf("insert instance at v57: %v", err)
	}
	const insPolicy = `INSERT INTO snatch_policies (instance_id, updated_at) VALUES ($1, $2)`
	if _, err := st.Pool().Exec(ctx, insPolicy, instOld, now); err != nil {
		t.Fatalf("insert default policy at v57: %v", err)
	}
	const readModes = `SELECT sonarr_missing_mode, sonarr_upgrade_mode FROM snatch_policies WHERE instance_id = $1`
	var missMode, upgMode string
	if err := st.Pool().QueryRow(ctx, readModes, instOld).Scan(&missMode, &upgMode); err != nil {
		t.Fatalf("read modes at v57: %v", err)
	}
	if missMode != "episodes" {
		t.Fatalf("sonarr_missing_mode default at v57 = %q, want 'episodes'", missMode)
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 58: %v", err)
	}

	if err := st.Pool().QueryRow(ctx, readModes, instOld).Scan(&missMode, &upgMode); err != nil {
		t.Fatalf("read old row at v58: %v", err)
	}
	if missMode != "episodes" || upgMode != "episodes" {
		t.Fatalf("existing row mutated at v58: got (%q, %q), want ('episodes', 'episodes')", missMode, upgMode)
	}

	instNew := uuid.New()
	const insInst2 = `INSERT INTO instances (
		id, kind, name, base_url, api_key_enc, enabled, source, created_at, updated_at
	) VALUES ($1, 'sonarr', 'sonarr-58-post', 'http://127.0.0.1:8990', '\x0102', true, 'manual', $2, $2)`
	if _, err := st.Pool().Exec(ctx, insInst2, instNew, now); err != nil {
		t.Fatalf("insert new instance at v58: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, insPolicy, instNew, now); err != nil {
		t.Fatalf("insert default policy at v58: %v", err)
	}
	if err := st.Pool().QueryRow(ctx, readModes, instNew).Scan(&missMode, &upgMode); err != nil {
		t.Fatalf("read new row at v58: %v", err)
	}
	if missMode != "dynamic" {
		t.Fatalf("sonarr_missing_mode default at v58 = %q, want 'dynamic'", missMode)
	}
	if upgMode != "episodes" {
		t.Fatalf("sonarr_upgrade_mode default at v58 = %q, want 'episodes'", upgMode)
	}

	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 57: %v", err)
	}
	instDown := uuid.New()
	const insInst3 = `INSERT INTO instances (
		id, kind, name, base_url, api_key_enc, enabled, source, created_at, updated_at
	) VALUES ($1, 'sonarr', 'sonarr-58-down', 'http://127.0.0.1:8991', '\x0102', true, 'manual', $2, $2)`
	if _, err := st.Pool().Exec(ctx, insInst3, instDown, now); err != nil {
		t.Fatalf("insert instance after down to v57: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, insPolicy, instDown, now); err != nil {
		t.Fatalf("insert default policy after down to v57: %v", err)
	}
	if err := st.Pool().QueryRow(ctx, readModes, instDown).Scan(&missMode, &upgMode); err != nil {
		t.Fatalf("read row after down to v57: %v", err)
	}
	if missMode != "episodes" {
		t.Fatalf("sonarr_missing_mode default after down = %q, want 'episodes'", missMode)
	}

	if err := st.Pool().QueryRow(ctx, readModes, instNew).Scan(&missMode, &upgMode); err != nil {
		t.Fatalf("read v58 row after down: %v", err)
	}
	if missMode != "dynamic" {
		t.Fatalf("v58 row mutated by down: sonarr_missing_mode = %q, want 'dynamic' (down must not UPDATE)", missMode)
	}
}

func TestUserAgentDefaultMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, before, after string }{
		{"legacy", "SnatchArr/1.0 (https://github.com/lusoris/SnatchArr)", ""},
		{"custom", "Custom/2", "Custom/2"},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			m := storetest.Migrator(t, st)
			// Step to the version before 000062 by number, so a later migration cannot move the start point.
			stepDownToVersion(t, m, 61)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if _, err := st.Q().EnsureSettings(ctx, clock.NewFake().Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, "UPDATE settings SET user_agent = $1", tc.before); err != nil {
				t.Fatal(err)
			}
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			assertUserAgentValue(t, st, tc.after)
			if err := m.Steps(-1); err != nil {
				t.Fatal(err)
			}
			want := tc.after
			if want == "" {
				want = "SnatchArr/1.0 (https://github.com/lusoris/SnatchArr)"
			}
			assertUserAgentValue(t, st, want)
		})
	}
}

func assertUserAgentValue(t *testing.T, st *store.Store, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	row, err := st.Q().EnsureSettings(ctx, clock.NewFake().Now())
	if err != nil {
		t.Fatal(err)
	}
	if row.UserAgent != want {
		t.Errorf("user_agent = %q, want %q", row.UserAgent, want)
	}
}

func TestMigration000063UserAgentHeaderControls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, before, after string }{
		{"escape", "Custom\x1b[0m/2", ""},
		{"lowest control", "\x01Custom/2", ""},
		{"unit separator", "Custom/2\x1f", ""},
		{"delete", "Custom\x7f/2", ""},
		{"line feed", "Custom/2\nX", ""},
		{"carriage return", "Custom/2\rX", ""},
		{"tab kept", "Custom\t/2", "Custom\t/2"},
		{"space kept", "Custom /2", "Custom /2"},
		{"tilde kept", "Custom~/2", "Custom~/2"},
		{"c1 next line kept", "Custom\u0085/2", "Custom\u0085/2"},
		{"plain kept", "Custom/2", "Custom/2"},
		{"empty kept", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			m := storetest.Migrator(t, st)
			// Step to the version before 000063 by number, so a later migration cannot move the start point.
			stepDownToVersion(t, m, 62)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if _, err := st.Q().EnsureSettings(ctx, clock.NewFake().Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, "UPDATE settings SET user_agent = $1", tc.before); err != nil {
				t.Fatal(err)
			}
			if err := m.Steps(1); err != nil {
				t.Fatal(err)
			}
			assertUserAgentValue(t, st, tc.after)
			// Down keeps the current value: the reset one was never sendable as a header.
			if err := m.Steps(-1); err != nil {
				t.Fatal(err)
			}
			assertUserAgentValue(t, st, tc.after)
		})
	}
}

// TestMigration000063UnblocksCapsSave seeds a user_agent with an escape before 000063 and saves
// the global hourly cap the way the caps form does: it sends the stored settings back with one
// field changed. The settings service validates the whole row, so the save fails while the
// stored value holds the control character.
func TestMigration000063UnblocksCapsSave(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	stepDownToVersion(t, m, 62)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := st.Q().EnsureSettings(ctx, clock.NewFake().Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, "UPDATE settings SET user_agent = $1", "Custom\x1b[0m/2"); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(); err != nil {
		t.Fatal(err)
	}
	svc := settings.New(st, clock.NewFake())
	stored, err := svc.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored.GlobalHourlyCap = 100
	saved, err := svc.Update(ctx, stored)
	if err != nil {
		t.Fatalf("caps save after 000063: %v", err)
	}
	if saved.GlobalHourlyCap != 100 || saved.UserAgent != "" {
		t.Errorf("saved cap %d, user_agent %q; want 100 and empty", saved.GlobalHourlyCap, saved.UserAgent)
	}
}

// TestMigration000063RefusesHeaderControlWrites checks the user_agent check 000063 adds: a write
// that bypasses the settings service, such as a replica still on the old validation during a
// rolling upgrade, fails with a check violation for a header control and still saves a tab. Down
// drops the check, so the same write succeeds again.
//
//nolint:tparallel // sequential subtests share migrator state
func TestMigration000063RefusesHeaderControlWrites(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	stepDownToVersion(t, m, 62)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := st.Q().EnsureSettings(ctx, clock.NewFake().Now()); err != nil {
		t.Fatal(err)
	}
	if err := m.Steps(1); err != nil {
		t.Fatal(err)
	}
	//nolint:paralleltest // sequential subtests share migrator state
	for _, tc := range []struct {
		name, value string
		refused     bool
	}{
		{"escape refused", "Custom\x1b[0m/2", true},
		{"lowest control refused", "\x01Custom/2", true},
		{"unit separator refused", "Custom/2\x1f", true},
		{"delete refused", "Custom\x7f/2", true},
		{"line feed refused", "Custom/2\nX", true},
		{"tab saved", "Custom\t/2", false},
		{"c1 next line saved", "Custom\u0085/2", false},
		{"empty saved", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := st.Pool().Exec(ctx, "UPDATE settings SET user_agent = $1", tc.value)
			assertCheckViolation(t, err, tc.refused)
		})
	}
	if err := m.Steps(-1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, "UPDATE settings SET user_agent = $1", "Custom\x1b[0m/2"); err != nil {
		t.Fatalf("write after 000063 down: %v", err)
	}
}

// assertCheckViolation fails unless err is a check violation (SQLSTATE 23514) when want is set,
// or nil when it is not.
func assertCheckViolation(t *testing.T, err error, want bool) {
	t.Helper()
	if !want {
		if err != nil {
			t.Fatalf("write refused: %v", err)
		}
		return
	}
	if !hasSQLState(err, "23514") {
		t.Fatalf("write error = %v, want a check violation (SQLSTATE 23514)", err)
	}
}

func TestMigration000059QueueOutputCursor(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stepDownToVersion(t, m, 58)
	assertTableExists(t, st, "queue_output_cursors", false)
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 59: %v", err)
	}
	assertTableExists(t, st, "queue_output_cursors", true)

	instanceID := uuid.New()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	const insertInstance = `INSERT INTO instances (
		id, kind, name, base_url, api_key_enc, enabled, source, created_at, updated_at
	) VALUES ($1, 'sonarr', 'sonarr-59', 'http://127.0.0.1:8989', '\x0102', true, 'manual', $2, $2)`
	if _, err := st.Pool().Exec(ctx, insertInstance, instanceID, now); err != nil {
		t.Fatalf("insert instance at v59: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, "INSERT INTO queue_output_cursors (instance_id, last_parent, updated_at) VALUES ($1, $2, $3)", instanceID, "/downloads/last/", now); err != nil {
		t.Fatalf("insert cursor at v59: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, "DELETE FROM instances WHERE id = $1", instanceID); err != nil {
		t.Fatalf("delete instance at v59: %v", err)
	}
	var count int
	if err := st.Pool().QueryRow(ctx, "SELECT count(*) FROM queue_output_cursors WHERE instance_id = $1", instanceID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cursor cascade count = %d, %v; want 0, nil", count, err)
	}
	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 58: %v", err)
	}
	assertTableExists(t, st, "queue_output_cursors", false)
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 59: %v", err)
	}
	assertTableExists(t, st, "queue_output_cursors", true)
}

// TestMigration000064QueueNotAnUpgradeBlocklist verifies migration 000064 sets a stored
// not_an_upgrade blocklist false to true, leaves every other value alone, that a migrated
// policy read through the store blocklists the release, and that a false set after the
// upgrade survives a step down and up.
//
//nolint:tparallel // sequential subtests share migrator state
func TestMigration000064QueueNotAnUpgradeBlocklist(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	stepDownToVersion(t, m, 63)

	cases := []struct{ name, before, after string }{
		{"positive/stored false to true", `{"not_an_upgrade": {"mode": "act", "threshold": 1, "blocklist": false}}`, `{"not_an_upgrade": {"mode": "act", "threshold": 1, "blocklist": true}}`},
		{"negative/other rules keep false", `{"import_not_wanted": {"mode": "act", "threshold": 1, "blocklist": false}, "duplicate": {"mode": "act", "threshold": 1, "blocklist": false}}`, `{"import_not_wanted": {"mode": "act", "threshold": 1, "blocklist": false}, "duplicate": {"mode": "act", "threshold": 1, "blocklist": false}}`},
		{"boundary/true stays true", `{"not_an_upgrade": {"mode": "observe", "threshold": 2, "blocklist": true}}`, `{"not_an_upgrade": {"mode": "observe", "threshold": 2, "blocklist": true}}`},
		{"boundary/no blocklist key stays absent", `{"not_an_upgrade": {"mode": "act", "threshold": 1}}`, `{"not_an_upgrade": {"mode": "act", "threshold": 1}}`},
	}
	ids := make([]uuid.UUID, len(cases))
	for i, tc := range cases {
		ids[i] = uuid.New()
		seedMigrationQueuePolicy(ctx, t, st, ids[i], tc.name, tc.before, now)
	}
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) up to 64: %v", err)
	}

	//nolint:paralleltest // sequential subtests share migrator state
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const check = `SELECT rules = $2::jsonb, rules::text FROM queue_policies WHERE instance_id = $1`
			var same bool
			var got string
			if err := st.Pool().QueryRow(ctx, check, ids[i], tc.after).Scan(&same, &got); err != nil {
				t.Fatalf("query rules: %v", err)
			}
			if !same {
				t.Errorf("rules = %s, want %s", got, tc.after)
			}
		})
	}

	settings, err := queue.NewStore(st, clock.NewFake()).Settings(ctx, ids[0])
	if err != nil {
		t.Fatalf("Settings() error = %v", err)
	}
	fileScore := int32(100)
	item := queue.Item{
		ID: 1, DownloadID: "dl-worse", Added: now.Add(-time.Hour), Status: "completed", TrackedDownloadState: "downloading",
		Monitored: true, CustomFormatScore: 100, ExistingScore: &fileScore,
	}
	decisions := queue.Sweep(settings, []queue.Item{item}, nil, now)
	if len(decisions) != 1 || decisions[0].Rule != queue.RuleNotAnUpgrade || !decisions[0].Remove || !decisions[0].Blocklist {
		t.Errorf("decisions = %+v, want one not_an_upgrade removal with a blocklist entry", decisions)
	}
	assertBlocklistRoundTrip(ctx, t, st, m, ids[0], queue.RuleNotAnUpgrade)
	assertNotAnUpgradeKeptAcrossOldSave(ctx, t, st, m, ids[0])
	assertNotAnUpgradeFalseSavedOverTrue(ctx, t, st, m, ids[2])
}

// assertNotAnUpgradeFalseSavedOverTrue steps down with blocklist true, saves false on version 63
// (an operator choice), saves a second policy without blocklist on version 63 (old default,
// nothing recorded) and checks the re-upgrade keeps the first false and turns nothing else off.
func assertNotAnUpgradeFalseSavedOverTrue(
	ctx context.Context, t *testing.T, st *store.Store, m *dbmigrate.Migrator, instID uuid.UUID,
) {
	t.Helper()
	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 63: %v", err)
	}
	const oldSave = `UPDATE queue_policies
		SET rules = '{"not_an_upgrade": {"mode": "observe", "threshold": 2, "blocklist": false}}'::jsonb, grace_s = 700
		WHERE instance_id = $1`
	if _, err := st.Pool().Exec(ctx, oldSave, instID); err != nil {
		t.Fatalf("save false over true on version 63: %v", err)
	}
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 64: %v", err)
	}
	const read = `SELECT (rules->'not_an_upgrade'->'blocklist')::bool FROM queue_policies WHERE instance_id = $1`
	var blocklist bool
	if err := st.Pool().QueryRow(ctx, read, instID).Scan(&blocklist); err != nil {
		t.Fatalf("read after re-upgrade: %v", err)
	}
	if blocklist {
		t.Error("not_an_upgrade blocklist true saved as false on version 63 became true after the re-upgrade")
	}
	const trig = `SELECT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'queue_policies_keep_blocklist_false')`
	var left bool
	if err := st.Pool().QueryRow(ctx, trig).Scan(&left); err != nil {
		t.Fatalf("read trigger: %v", err)
	}
	if left {
		t.Error("trigger queue_policies_keep_blocklist_false survived the re-upgrade")
	}
}

// assertNotAnUpgradeKeptAcrossOldSave steps down to 63, saves the policy the way version 63 does
// (the whole rules document is replaced), steps up again and checks that the operator's
// not_an_upgrade blocklist false survived and that the record column is gone.
func assertNotAnUpgradeKeptAcrossOldSave(
	ctx context.Context, t *testing.T, st *store.Store, m *dbmigrate.Migrator, instID uuid.UUID,
) {
	t.Helper()
	if err := m.Steps(-1); err != nil {
		t.Fatalf("Steps(-1) down to 63: %v", err)
	}
	const oldSave = `UPDATE queue_policies
		SET rules = '{"not_an_upgrade": {"mode": "act", "threshold": 2, "blocklist": false}}'::jsonb, grace_s = 600
		WHERE instance_id = $1`
	if _, err := st.Pool().Exec(ctx, oldSave, instID); err != nil {
		t.Fatalf("save policy on version 63: %v", err)
	}
	if err := m.Steps(1); err != nil {
		t.Fatalf("Steps(1) back up to 64: %v", err)
	}
	const read = `SELECT (rules->'not_an_upgrade'->'blocklist')::bool,
		EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_name = 'queue_policies' AND column_name = 'not_an_upgrade_blocklist_kept')
		FROM queue_policies WHERE instance_id = $1`
	var blocklist, column bool
	if err := st.Pool().QueryRow(ctx, read, instID).Scan(&blocklist, &column); err != nil {
		t.Fatalf("read after re-upgrade: %v", err)
	}
	if blocklist {
		t.Error("not_an_upgrade blocklist false saved on version 63 became true after the re-upgrade")
	}
	if column {
		t.Error("queue_policies.not_an_upgrade_blocklist_kept survived the re-upgrade")
	}
}
