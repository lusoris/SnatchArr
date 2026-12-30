// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package snatch

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/golusoris/golusoris/core/clock"
	"github.com/golusoris/golusoris/core/id"
	"github.com/golusoris/golusoris/testutil/testctx"

	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/events"
	"github.com/lusoris/SnatchArr/api/internal/metrics"
	"github.com/lusoris/SnatchArr/api/internal/metrics/metricstest"
	"github.com/lusoris/SnatchArr/api/internal/store"
	"github.com/lusoris/SnatchArr/api/internal/store/sqlcgen"
	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
	"github.com/lusoris/SnatchArr/api/internal/testkit/await"
)

const (
	// listErrPrefix is the context Tick adds to a failed instance listing.
	listErrPrefix = "snatch: planner list instances: "
	// askedBuffer is more gate calls than the ticker test produces, so the gate never blocks.
	askedBuffer = 16
	// stopBound bounds the ticker's stop (HISS-02).
	stopBound = 5 * time.Second
)

// refuse is a gate that vetoes every snatch.
type refuse struct{}

func (refuse) Allow(context.Context, domain.Instance, domain.SnatchKind) (bool, GateRefusal, error) {
	return false, GateRefusal{Code: GateGenericRefusal, Message: "refused by the test"}, nil
}

// signalGate reports each time the planner asks it and vetoes the snatch, so that every tick
// asks again.
type signalGate struct{ asked chan struct{} }

func (g signalGate) Allow(context.Context, domain.Instance, domain.SnatchKind) (bool, GateRefusal, error) {
	select {
	case g.asked <- struct{}{}:
	default:
	}
	return false, GateRefusal{Code: GateGenericRefusal, Message: "refused by the test"}, nil
}

type plannerFixture struct {
	st      *store.Store
	clk     *clockwork.FakeClock
	planner *Planner
	bus     *events.Bus
	// logged is what the planner logged. Read it only while no tick runs.
	logged *bytes.Buffer
	// m and reg are the fixture's own metrics and the registry that holds them.
	m   *metrics.Metrics
	reg *prometheus.Registry
}

func newPlannerFixture(t *testing.T, gate Gate) plannerFixture {
	t.Helper()
	st := storetest.New(t)
	clk := clock.NewFake()
	logged := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	bus := events.New(logger)
	rec := NewRecorder(st, clk, bus)
	m, reg := metricstest.New(t)
	return plannerFixture{
		st: st, clk: clk, planner: NewPlanner(st, clk, NewRuns(st, clk, id.New()), rec, logger, m, gate),
		bus: bus, logged: logged, m: m, reg: reg,
	}
}

// pauseAlways inserts a global pause window that covers every minute of every day.
func pauseAlways(t *testing.T, f plannerFixture) {
	t.Helper()
	_, err := f.st.Q().CreateSchedule(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.CreateScheduleParams{
		ID: uuid.New(), Name: "always paused", DaysMask: 0b1111111, Tz: "UTC", Action: string(ActionPause), Enabled: true,
		StartTime: pgtype.Time{Valid: true},
		EndTime:   pgtype.Time{Microseconds: (24 * time.Hour).Microseconds(), Valid: true},
		CreatedAt: f.clk.Now(),
	})
	if err != nil {
		t.Fatalf("create schedule: %v", err)
	}
}

// count returns the single number a query yields.
func count(t *testing.T, st *store.Store, query string) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// assertQueued checks what one tick left in the store: one queued run and one run_queued
// event per queued snatch.
func assertQueued(t *testing.T, st *store.Store, want int) {
	t.Helper()
	if got := count(t, st, `SELECT count(*) FROM snatch_runs WHERE status = 'queued'`); got != want {
		t.Errorf("queued runs in the store = %d, want %d", got, want)
	}
	if got := count(t, st, `SELECT count(*) FROM snatch_events WHERE type = 'run_queued'`); got != want {
		t.Errorf("run_queued events in the store = %d, want %d", got, want)
	}
}

type tickCase struct {
	name      string
	instances int
	gate      Gate
	paused    bool
	cancelled bool
	want      int
	wantErr   error
}

func (tc tickCase) run(t *testing.T) {
	t.Helper()
	f := newPlannerFixture(t, tc.gate)
	for range tc.instances {
		storetest.Instance(t, f.st, f.clk.Now())
	}
	if tc.paused {
		pauseAlways(t, f)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if tc.cancelled {
		cancel()
	}
	queued, err := f.planner.Tick(ctx)
	if !errors.Is(err, tc.wantErr) {
		t.Fatalf("Tick() error = %v, want %v", err, tc.wantErr)
	}
	if queued != tc.want {
		t.Errorf("Tick() = %d, want %d", queued, tc.want)
	}
	assertQueued(t, f.st, tc.want)
	if tc.wantErr != nil {
		if !strings.HasPrefix(err.Error(), listErrPrefix) {
			t.Errorf("Tick() error = %q, want the prefix %q", err, listErrPrefix)
		}
		return
	}
	// A queued run is still active, so the next tick queues nothing for its instance.
	again, err := f.planner.Tick(ctx)
	if err != nil || again != 0 {
		t.Errorf("second Tick() = %d, %v, want 0, <nil>", again, err)
	}
	assertQueued(t, f.st, tc.want)
	// A tick that plans every instance skips none, and a skipped instance is a warning.
	if warned := strings.Count(f.logged.String(), "level=WARN"); warned != 0 {
		t.Errorf("%d warnings logged, want none:\n%s", warned, firstLines(f.logged.String()))
	}
}

// firstLines keeps a failure message readable when every instance logged a line.
func firstLines(logged string) string {
	const keep = 3
	lines := strings.SplitAfterN(logged, "\n", keep+1)
	if len(lines) > keep {
		lines = lines[:keep]
	}
	return strings.Join(lines, "")
}

func TestPlanner_Tick(t *testing.T) {
	t.Parallel()
	cases := []tickCase{
		// Positive: an instance that never ran is due; with ADR-0020 defaults, both missing and upgrade are queued.
		{name: "due instances queue runs each", instances: 2, gate: AllowAll{}, want: 4},
		// Negative.
		{name: "a gate refuses", instances: 2, gate: refuse{}, want: 0},
		{name: "a pause window covers now", instances: 2, gate: AllowAll{}, paused: true, want: 0},
		{name: "the store fails", instances: 2, gate: AllowAll{}, cancelled: true, want: 0, wantErr: context.Canceled},
		// Boundary.
		{name: "no instance", gate: AllowAll{}, want: 0},
		{name: "exactly the bound", instances: MaxInstancesPerTick, gate: AllowAll{}, want: 2 * MaxInstancesPerTick},
		// More than the bound: TestPlanner_TickPastTheBoundPlansTheRestNext.
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// Positive: the ticker hands Planner.Tick to the leader loop, which runs it at once and
// again after one TickInterval.
func TestNewTicker_RunsThePlannerPerInterval(t *testing.T) {
	t.Parallel()
	gate := signalGate{asked: make(chan struct{}, askedBuffer)}
	f := newPlannerFixture(t, gate)
	storetest.Instance(t, f.st, f.clk.Now())
	startTicker(t, f)

	await.Await(t, gate.asked, "the first planner tick")
	f.clk.Advance(TickInterval)
	await.Await(t, gate.asked, "the planner tick after one interval")
}

// runsQueued counts the runs the planner queued (gap audit A1-02).
const runsQueued = "snatcharr_runs_queued_total"

// startTicker starts the planner's leader loop and stops it when the test ends.
func startTicker(t *testing.T, f plannerFixture) {
	t.Helper()
	ticker := NewTicker(f.planner, f.clk, slog.New(slog.DiscardHandler), f.m)
	if err := ticker.Start(t.Context()); err != nil {
		t.Fatalf("Start() = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), stopBound)
		defer cancel()
		if err := ticker.Stop(ctx); err != nil {
			t.Errorf("Stop() = %v", err)
		}
	})
}

// Positive: a planner tick that succeeds reaches the loop metrics as the last success at the
// clock's time, with no failure (gap audit A1-04).
func TestNewTicker_RecordsTheLastSuccess(t *testing.T) {
	t.Parallel()
	f := newPlannerFixture(t, AllowAll{})
	storetest.Instance(t, f.st, f.clk.Now())
	startTicker(t, f)
	metricstest.Await(t, f.reg, "snatcharr_loop_last_success_timestamp_seconds", "loop", "snatch_planner",
		float64(f.clk.Now().UnixNano())/float64(time.Second))
	metricstest.Await(t, f.reg, "snatcharr_loop_failures_total", "loop", "snatch_planner", 0)
	metricstest.Await(t, f.reg, runsQueued, "", "", 2)
}

// Negative: a planner tick that cannot list the instances counts as a failed tick.
func TestNewTicker_CountsAFailedTick(t *testing.T) {
	t.Parallel()
	f := newPlannerFixture(t, AllowAll{})
	if _, err := f.st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `DROP TABLE instances CASCADE`); err != nil {
		t.Fatalf("drop instances: %v", err)
	}
	startTicker(t, f)
	metricstest.Await(t, f.reg, "snatcharr_loop_failures_total", "loop", "snatch_planner", 1)
	if got, ok := metricstest.Value(t, f.reg, "snatcharr_loop_last_success_timestamp_seconds", "loop", "snatch_planner"); ok {
		t.Errorf("last success = %v after a failed tick only, want no series", got)
	}
	if got, ok := metricstest.Value(t, f.reg, runsQueued, "", ""); !ok || got != 0 {
		t.Errorf("%s = %v (present %t) after a failed tick only, want 0", runsQueued, got, ok)
	}
}

type fakeEvaluateGate struct {
	code    string
	message string
}

func (g fakeEvaluateGate) Allow(context.Context, domain.Instance, domain.SnatchKind) (bool, GateRefusal, error) {
	return false, GateRefusal{Code: g.code, Message: g.message}, nil
}

// Positive: a client named "capsule paused" that is unreachable records client_unreachable.
func TestPlanner_ClientNamedCapsulePausedUnreachableRecordsClientUnreachable(t *testing.T) {
	t.Parallel()
	f := newPlannerFixture(t, fakeEvaluateGate{
		code:    GateClientUnreachable,
		message: "download client capsule paused is unreachable: dial tcp: connection paused",
	})
	storetest.Instance(t, f.st, f.clk.Now())

	if _, err := f.planner.Tick(t.Context()); err != nil {
		t.Fatalf("Tick() = %v", err)
	}

	if got, ok := metricstest.Value(t, f.reg, "snatcharr_planner_deferrals_total", "reason", GateClientUnreachable); !ok || got != 2 {
		t.Errorf("deferrals{client_unreachable} = %v (present %t), want 2", got, ok)
	}
}

// Positive: an instance whose policy has dry_run = true gets a queued run with dry_run = true and seed = 0.
func TestPlanner_DryRunPolicyCreatesDryRunRun(t *testing.T) {
	t.Parallel()
	f := newPlannerFixture(t, AllowAll{})
	ctx := t.Context()
	instanceID := storetest.Instance(t, f.st, f.clk.Now())

	_, err := f.st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), `
		INSERT INTO snatch_policies (instance_id, dry_run, updated_at)
		VALUES ($1, true, now())
		ON CONFLICT (instance_id) DO UPDATE SET dry_run = true`, instanceID)
	if err != nil {
		t.Fatalf("set dry_run policy: %v", err)
	}

	queued, err := f.planner.Tick(ctx)
	if err != nil || queued != 2 {
		t.Fatalf("Tick() = %d, %v; want 2 queued", queued, err)
	}

	rows, err := f.st.Pool().Query(testctx.Deadline(t, storetest.DBTimeout), `SELECT dry_run, seed FROM snatch_runs WHERE instance_id = $1`, instanceID)
	if err != nil {
		t.Fatalf("query snatch_runs: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		var dryRun bool
		var seed int64
		if err := rows.Scan(&dryRun, &seed); err != nil {
			t.Fatalf("scan snatch_runs: %v", err)
		}
		if !dryRun {
			t.Errorf("queued run dry_run = %v, want true", dryRun)
		}
		if seed != 0 {
			t.Errorf("queued run seed = %d, want 0", seed)
		}
	}
	if count != 2 {
		t.Fatalf("found %d runs, want 2", count)
	}
}

// TestPlannerQueuedRunSingleEventAndRow verifies that each planner-queued run
// produces exactly one run_queued published frame and one stored row in
// snatch_events, and that the frame carries the stored row id. One instance
// queues one run per due kind (missing and upgrade), so one tick yields two.
func TestPlannerQueuedRunSingleEventAndRow(t *testing.T) {
	t.Parallel()
	f := newPlannerFixture(t, AllowAll{})
	instID := storetest.Instance(t, f.st, f.clk.Now())

	srv := httptest.NewServer(f.bus.Hub().Handler())
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	for range 50 {
		if f.bus.Hub().ClientCount() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	queued, err := f.planner.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if queued != 2 {
		t.Fatalf("queued = %d, want 2 (missing and upgrade)", queued)
	}

	// 1. One stored run_queued row per queued run.
	assertQueued(t, f.st, queued)

	// 2. Exactly one run_queued event frame published on the SSE stream
	reader := bufio.NewReader(resp.Body)
	var frameIDs []string
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		lastID := ""
		for range 1000 { // a 300 ms window carries far fewer lines
			line, readErr := reader.ReadString('\n')
			if readErr != nil {
				return
			}
			line = strings.TrimSpace(line)
			if id, ok := strings.CutPrefix(line, "id: "); ok {
				lastID = id
			}
			if line == "event: run_queued" {
				frameIDs = append(frameIDs, lastID)
			}
		}
	}()

	select {
	case <-time.After(300 * time.Millisecond):
		_ = resp.Body.Close()
		<-readDone
	case <-readDone:
	}

	rowIDs := storedEventIDs(t, f.st, "run_queued", instID)
	slices.Sort(frameIDs)
	if !slices.Equal(frameIDs, rowIDs) {
		t.Fatalf("published run_queued frame ids %v, want the stored row ids %v", frameIDs, rowIDs)
	}
}

// storedEventIDs returns the ids of the stored events of one type for one
// instance, as decimal strings in ascending string order.
func storedEventIDs(t *testing.T, st *store.Store, eventType string, instanceID uuid.UUID) []string {
	t.Helper()
	rows, err := st.Pool().Query(testctx.Deadline(t, storetest.DBTimeout), `SELECT id FROM snatch_events WHERE type = $1 AND instance_id = $2`, eventType, instanceID)
	if err != nil {
		t.Fatalf("query snatch_events ids: %v", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan snatch_events id: %v", err)
		}
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate snatch_events ids: %v", err)
	}
	slices.Sort(ids)
	return ids
}

func TestPlannerSkipsStashInstances(t *testing.T) {
	t.Parallel()
	f := newPlannerFixture(t, AllowAll{})
	ctx := t.Context()
	now := f.clk.Now()
	sonarrID := storetest.Instance(t, f.st, now)
	stashID := uuid.New()
	_, err := f.st.Q().CreateInstance(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.CreateInstanceParams{
		ID:        stashID,
		Kind:      string(domain.KindStash),
		Name:      "stash-companion",
		BaseUrl:   "http://stash.invalid:9999",
		ApiKeyEnc: []byte("ciphertext"),
		Enabled:   true,
		Source:    string(domain.SourceManual),
		CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("CreateInstance(stash): %v", err)
	}
	if _, err = f.st.Q().EnsureDefaultPolicy(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.EnsureDefaultPolicyParams{InstanceID: stashID, UpdatedAt: now}); err != nil {
		t.Fatalf("EnsureDefaultPolicy(stash): %v", err)
	}

	queued, err := f.planner.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if queued != 2 {
		t.Fatalf("queued = %d, want 2 (only sonarr %s, never stash %s)", queued, sonarrID, stashID)
	}
	assertQueued(t, f.st, queued)
	var stashRuns int
	if err := f.st.Pool().QueryRow(testctx.Deadline(t, storetest.DBTimeout), `SELECT count(*) FROM snatch_runs WHERE instance_id = $1`, stashID).Scan(&stashRuns); err != nil {
		t.Fatalf("count stash runs: %v", err)
	}
	if stashRuns != 0 {
		t.Fatalf("stash runs = %d, want 0", stashRuns)
	}
}
