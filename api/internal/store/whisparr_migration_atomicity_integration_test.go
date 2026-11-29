// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4/database"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

const lateDDLTimeout = 90 * time.Second

// lateDDLCatalogFingerprint renders a sorted, deterministic snapshot of the
// constraints, live columns and indexes of the two tables touched by
// migration 60.
const lateDDLCatalogFingerprint = `
SELECT coalesce(string_agg(item, E'\n' ORDER BY item), '')
FROM (
    SELECT concat_ws('|', 'con', c.oid::text, c.conrelid::regclass::text,
                     c.conname, pg_get_constraintdef(c.oid)) AS item
    FROM pg_constraint c
    WHERE c.conrelid IN ('instances'::regclass, 'adult_external_refs'::regclass)
    UNION ALL
    SELECT concat_ws('|', 'col', a.attnum::text, a.attname,
                     format_type(a.atttypid, a.atttypmod),
                     a.attnotnull::text, a.attgenerated::text)
    FROM pg_attribute a
    WHERE a.attrelid = 'adult_external_refs'::regclass
      AND a.attnum > 0
      AND NOT a.attisdropped
    UNION ALL
    SELECT concat_ws('|', 'idx', i.tablename, i.indexname, i.indexdef)
    FROM pg_indexes i
    WHERE i.tablename IN ('instances', 'adult_external_refs')
) s`

type lateDDLCase struct {
	name      string
	startAt   uint
	steps     int
	wantDirty int64
	plantName string
	plantSQL  string
	plantQ    string // returns count of planted objects (must be 1)
	wantCode  string
}

func TestWhisparrMigrationLateDDLFailure(t *testing.T) {
	t.Parallel()
	cases := []lateDDLCase{
		{
			name:      "upgrade_duplicate_index_relation",
			startAt:   59,
			steps:     1,
			wantDirty: 60,
			plantName: "idx_adult_external_refs_whisparr_instance",
			plantSQL:  `CREATE TABLE idx_adult_external_refs_whisparr_instance (mark int)`,
			plantQ: `SELECT count(*) FROM pg_class
				WHERE relname = 'idx_adult_external_refs_whisparr_instance'
				  AND relkind = 'r'`,
			wantCode: "42P07",
		},
		{
			name:      "downgrade_duplicate_fk_constraint",
			startAt:   60,
			steps:     -1,
			wantDirty: 59,
			plantName: "adult_external_refs_source_instance_id_fkey",
			plantSQL: `ALTER TABLE adult_external_refs
				ADD CONSTRAINT adult_external_refs_source_instance_id_fkey CHECK (true)`,
			plantQ: `SELECT count(*) FROM pg_constraint
				WHERE conname = 'adult_external_refs_source_instance_id_fkey'
				  AND contype = 'c'
				  AND conrelid = 'adult_external_refs'::regclass`,
			wantCode: "42710",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runLateDDLCase(t, tc)
		})
	}
}

func runLateDDLCase(t *testing.T, tc lateDDLCase) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), lateDDLTimeout)
	defer cancel()

	st := storetest.New(t)
	m := storetest.Migrator(t, st)
	stepDownToVersion(t, m, tc.startAt)
	conn := acquire(ctx, t, st.Pool())
	defer conn.Release()
	lateDDLExec(ctx, t, conn, tc.plantSQL)
	lateDDLRequireState(ctx, t, conn, int64(tc.startAt), false)
	lateDDLRequireCount(ctx, t, conn, tc.plantQ, 1, "sentinel before step")
	before := lateDDLQueryString(ctx, t, conn, lateDDLCatalogFingerprint)

	err := m.Steps(tc.steps)
	lateDDLRequireDuplicate(t, err, tc.plantName, tc.wantCode)

	lateDDLRequireState(ctx, t, conn, tc.wantDirty, true)
	lateDDLRequireCount(ctx, t, conn, tc.plantQ, 1, "sentinel after failed step")
	after := lateDDLQueryString(ctx, t, conn, lateDDLCatalogFingerprint)
	if before != after {
		t.Fatalf("physical schema changed despite failed migration\n--- before ---\n%s\n--- after ---\n%s", before, after)
	}
}

func lateDDLExec(ctx context.Context, t *testing.T, conn *pgxpool.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func lateDDLQueryString(ctx context.Context, t *testing.T, conn *pgxpool.Conn, sql string) string {
	t.Helper()
	var out string
	if err := conn.QueryRow(ctx, sql).Scan(&out); err != nil {
		t.Fatalf("query string: %v", err)
	}
	return out
}

func lateDDLRequireCount(ctx context.Context, t *testing.T, conn *pgxpool.Conn, sql string, want int64, what string) {
	t.Helper()
	var got int64
	if err := conn.QueryRow(ctx, sql).Scan(&got); err != nil {
		t.Fatalf("%s: query: %v", what, err)
	}
	if got != want {
		t.Fatalf("%s: count = %d, want %d", what, got, want)
	}
}

func lateDDLRequireState(ctx context.Context, t *testing.T, conn *pgxpool.Conn, wantVersion int64, wantDirty bool) {
	t.Helper()
	var (
		gotVersion int64
		gotDirty   bool
	)
	err := conn.QueryRow(ctx, `SELECT version, dirty FROM schema_migrations`).Scan(&gotVersion, &gotDirty)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if gotVersion != wantVersion || gotDirty != wantDirty {
		t.Fatalf("schema_migrations = (version %d, dirty %v), want (version %d, dirty %v)",
			gotVersion, gotDirty, wantVersion, wantDirty)
	}
}

func lateDDLRequireDuplicate(t *testing.T, err error, name, code string) {
	t.Helper()
	pgErr := migrationDatabaseError(t, err, code)
	if !strings.Contains(pgErr.Message, name) {
		t.Fatalf("database error does not identify planted object %q: %v", name, pgErr)
	}
}

func migrationDatabaseError(t *testing.T, err error, code string) *pgconn.PgError {
	t.Helper()
	var dbErr database.Error
	if !errors.As(err, &dbErr) {
		t.Fatalf("expected migration database error, got %v", err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(dbErr.OrigErr, &pgErr) || pgErr.Code != code {
		t.Fatalf("expected PostgreSQL code %s, got %v", code, dbErr.OrigErr)
	}
	return pgErr
}

func TestWhisparrMigrationBoundsParentLockWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		configured bool
	}{
		{"default", false}, {"configured", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			conn := acquire(ctx, t, st.Pool())
			defer conn.Release()
			if tc.configured {
				dbName := pgx.Identifier{st.Pool().Config().ConnConfig.Database}.Sanitize()
				lateDDLExec(ctx, t, conn, "ALTER DATABASE "+dbName+" SET lock_timeout = '150ms'")
			}
			m := storetest.Migrator(t, st)
			err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				// Release the blocking session if the migration ever loses its own bound.
				if _, err := tx.Exec(ctx, "SET LOCAL idle_in_transaction_session_timeout = '12s'"); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, "LOCK TABLE adult_stashbox_instances IN SHARE ROW EXCLUSIVE MODE"); err != nil {
					return err
				}
				start := time.Now()
				migrationDatabaseError(t, m.Steps(-1), sqlStateLockNotAvailable)
				if tc.configured && time.Since(start) >= 4*time.Second {
					t.Fatal("migration replaced the configured 150ms timeout")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			lateDDLRequireState(ctx, t, conn, 59, true)
		})
	}
}
