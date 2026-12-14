// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package snatch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jonboulle/clockwork"

	"github.com/golusoris/golusoris/core/clock"
	"github.com/golusoris/golusoris/core/id"

	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/store"
	"github.com/lusoris/SnatchArr/api/internal/store/sqlcgen"
	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

func newRunsFixture(t *testing.T) (*Runs, *clockwork.FakeClock, uuid.UUID) {
	t.Helper()
	runs, clk, instanceID, _ := newRunsStoreFixture(t)
	return runs, clk, instanceID
}

func newRunsStoreFixture(t *testing.T) (*Runs, *clockwork.FakeClock, uuid.UUID, *store.Store) {
	t.Helper()
	st := storetest.New(t)
	clk := clock.NewFake()
	return NewRuns(st, clk, id.New()), clk, storetest.Instance(t, st, clk.Now()), st
}

func enqueueRun(t *testing.T, runs *Runs, instanceID uuid.UUID) domain.Run {
	t.Helper()
	run, ok, err := runs.Enqueue(t.Context(), instanceID, domain.SnatchMissing)
	if err != nil || !ok {
		t.Fatalf("Enqueue() = %v, %v", ok, err)
	}
	return run
}

func mustLease(t *testing.T, runs *Runs, worker string, want uuid.UUID) {
	t.Helper()
	got, err := runs.Lease(t.Context(), worker)
	if err != nil || got.ID != want {
		t.Fatalf("Lease(%s) = %v, %v; want run %s", worker, got.ID, err, want)
	}
}

// completionDeadlineCase configures one TestCompleteWithProgressDeadline table entry.
type completionDeadlineCase struct {
	name      string
	txTimeout time.Duration
	lockRow   bool
	persist   func(context.Context, *sqlcgen.Queries) error
	wantErr   error
	status    domain.RunStatus
}

func TestCompleteWithProgressDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []completionDeadlineCase{
		{name: "persist waits past the deadline", txTimeout: 200 * time.Millisecond, persist: waitForPersistDeadline, wantErr: context.DeadlineExceeded, status: domain.RunLeased},
		{name: "closing update waits on a row lock", txTimeout: 200 * time.Millisecond, lockRow: true, wantErr: context.DeadlineExceeded, status: domain.RunLeased},
		{name: "persist inside the deadline", persist: func(context.Context, *sqlcgen.Queries) error { return nil }, status: domain.RunDone},
		{name: "persist outlasts the timeout on the real clock only", txTimeout: 200 * time.Millisecond, persist: waitPastDeadlineCaseTimeout, status: domain.RunDone},
		{name: "persist fails inside the deadline", persist: failPersist, wantErr: errPersistFailed, status: domain.RunLeased},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runCompletionDeadlineCase(t, tc)
		})
	}
}

// errPersistFailed is the error failPersist returns.
var errPersistFailed = errors.New("planted persist failure")

// failPersist fails the completion transaction while its deadline is still open, so CompleteWithProgress
// must classify the error without waiting on the transaction context.
func failPersist(context.Context, *sqlcgen.Queries) error { return errPersistFailed }

// runCompletionDeadlineCase leases a run and checks CompleteWithProgress under tc's transaction timeout.
func runCompletionDeadlineCase(t *testing.T, tc completionDeadlineCase) {
	t.Helper()
	runs, clk, instanceID, st := newRunsStoreFixture(t)
	queued := enqueueRun(t, runs, instanceID)
	// Start the deadline after the store fixture so slow database setup under load cannot consume it.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	leased, err := runs.Lease(ctx, "worker")
	if err != nil || leased.ID != queued.ID {
		t.Fatalf("Lease() = %v, %v; want run %s", leased.ID, err, queued.ID)
	}
	if tc.txTimeout > 0 {
		runs.txTimeout = tc.txTimeout
	}
	if tc.lockRow {
		defer lockCompletionRow(ctx, t, st, leased.ID)()
		runs.st = storeWithAcquireDeadline(ctx, t, st, runs.txTimeout)
	}
	c := Completion{RunID: leased.ID, WorkerID: leased.LeasedBy, Status: domain.RunDone}
	var persistRan atomic.Bool
	entered := make(chan struct{})
	persist := tc.persist
	if persist != nil {
		persist = func(ctx context.Context, q *sqlcgen.Queries) error {
			if !persistRan.Swap(true) {
				close(entered)
			}
			return tc.persist(ctx, q)
		}
	}
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, completeErr := runs.CompleteWithProgress(ctx, c, persist)
		done <- completeErr
	}()
	if errors.Is(tc.wantErr, context.DeadlineExceeded) {
		expireWhenBlocked(ctx, t, st, clk, runs.txTimeout, tc.lockRow, entered)
	}
	select {
	case err = <-done:
	case <-ctx.Done():
		t.Fatalf("CompleteWithProgress() did not return: %v", ctx.Err())
	}
	if elapsed := time.Since(start); tc.wantErr != nil && elapsed >= 2*time.Second {
		t.Errorf("CompleteWithProgress() took %v; want under 2s", elapsed)
	}
	if !errors.Is(err, tc.wantErr) {
		t.Errorf("CompleteWithProgress() error = %v; want %v", err, tc.wantErr)
	}
	if tc.persist != nil && tc.wantErr == nil && !persistRan.Load() {
		t.Errorf("CompleteWithProgress() returned without running persist")
	}
	assertCompletionState(ctx, t, st, leased, tc.status)
}

// expireWhenBlocked advances clk past timeout once the completion transaction is blocked: in persist
// (entered closes) or, for lockRow, on the row lock another transaction holds.
func expireWhenBlocked(ctx context.Context, t *testing.T, st *store.Store, clk *clockwork.FakeClock, timeout time.Duration, lockRow bool, entered <-chan struct{}) {
	t.Helper()
	if lockRow {
		waitForLockWaiter(ctx, t, st)
	} else {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatalf("persist never ran: %v", ctx.Err())
		}
	}
	clk.Advance(timeout + time.Millisecond)
}

// waitForLockWaiter polls, at most 500 times 10 ms apart, until a backend waits on a lock.
func waitForLockWaiter(ctx context.Context, t *testing.T, st *store.Store) {
	t.Helper()
	const query = "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()"
	for range 500 {
		var waiting int
		if err := st.Pool().QueryRow(ctx, query).Scan(&waiting); err != nil {
			t.Fatalf("read lock waiters: %v", err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("closing update never waited on the row lock")
}

func waitForPersistDeadline(ctx context.Context, _ *sqlcgen.Queries) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Second):
		return errors.New("persist context has no deadline")
	}
}

// waitPastDeadlineCaseTimeout holds persist open for 300 ms of real time: past a 200 ms timeout on the real clock,
// inside it on the fake clock nothing advances.
func waitPastDeadlineCaseTimeout(ctx context.Context, _ *sqlcgen.Queries) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(300 * time.Millisecond):
		return nil
	}
}

func lockCompletionRow(ctx context.Context, t *testing.T, st *store.Store, runID uuid.UUID) func() {
	t.Helper()
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatalf("begin row lock: %v", err)
	}
	unlock := func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("release row lock: %v", err)
		}
	}
	if _, err := tx.Exec(ctx, "SELECT 1 FROM snatch_runs WHERE id = $1 FOR UPDATE", runID); err != nil {
		unlock()
		t.Fatalf("lock run %s: %v", runID, err)
	}
	return unlock
}

// Check acquisition separately because a deadline on the UPDATE alone also interrupts its lock wait.
func storeWithAcquireDeadline(ctx context.Context, t *testing.T, st *store.Store, timeout time.Duration) *store.Store {
	t.Helper()
	cfg := st.Pool().Config()
	cfg.PrepareConn = func(acquireCtx context.Context, _ *pgx.Conn) (bool, error) {
		if deadline, ok := acquireCtx.Deadline(); !ok || time.Until(deadline) > timeout {
			t.Errorf("completion transaction acquired connection with deadline %v; want within %v", deadline, timeout)
		}
		return true, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open completion pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return store.New(pool)
}

func assertCompletionState(ctx context.Context, t *testing.T, st *store.Store, leased domain.Run, want domain.RunStatus) {
	t.Helper()
	row, err := st.Q().GetRun(ctx, leased.ID)
	if err != nil {
		t.Fatalf("read completed run: %v", err)
	}
	got := runFromRow(row)
	if got.Status != want {
		t.Errorf("status = %s; want %s", got.Status, want)
	}
	if want == domain.RunLeased && (got.LeasedBy != leased.LeasedBy || got.LeaseExpiresAt == nil ||
		leased.LeaseExpiresAt == nil || !got.LeaseExpiresAt.Equal(*leased.LeaseExpiresAt)) {
		t.Errorf("lease = %q until %v; want %q until %v", got.LeasedBy, got.LeaseExpiresAt, leased.LeasedBy, leased.LeaseExpiresAt)
	}
}

// A run whose lease expires MaxLeases times ends failed and is never leased again.
func TestLeaseExhaustedRunEndsFailed(t *testing.T) {
	t.Parallel()
	runs, clk, instanceID := newRunsFixture(t)
	ctx := t.Context()
	run := enqueueRun(t, runs, instanceID)
	for lease := 1; lease <= MaxLeases; lease++ {
		mustLease(t, runs, "worker", run.ID)
		clk.Advance(LeaseTTL + time.Second)
		if lease < MaxLeases {
			if failed, err := runs.FailExhausted(ctx); err != nil || len(failed) != 0 {
				t.Fatalf("FailExhausted() after lease %d = %d run(s), %v; want none", lease, len(failed), err)
			}
		}
	}
	if _, err := runs.Lease(ctx, "other"); !errors.Is(err, ErrNoRun) {
		t.Fatalf("Lease() after %d expiries = %v, want ErrNoRun", MaxLeases, err)
	}
	failed, err := runs.FailExhausted(ctx)
	if err != nil || len(failed) != 1 || failed[0].ID != run.ID {
		t.Fatalf("FailExhausted() = %v, %v; want run %s", failed, err, run.ID)
	}
	got, err := runs.Get(ctx, run.ID)
	if err != nil || got.Status != domain.RunFailed || got.Error != ExhaustedReason {
		t.Fatalf("Get() = status %q error %q, %v; want failed %q", got.Status, got.Error, err, ExhaustedReason)
	}
	if again, err := runs.FailExhausted(ctx); err != nil || len(again) != 0 {
		t.Fatalf("second FailExhausted() = %d run(s), %v; want none", len(again), err)
	}
	if _, err := runs.Lease(ctx, "other"); !errors.Is(err, ErrNoRun) {
		t.Fatalf("Lease() of a failed run = %v, want ErrNoRun", err)
	}
}

// Below the limit an expired lease is handed to the next worker.
func TestExpiredLeaseWithinLimitIsLeasedAgain(t *testing.T) {
	t.Parallel()
	runs, clk, instanceID := newRunsFixture(t)
	run := enqueueRun(t, runs, instanceID)
	mustLease(t, runs, "first", run.ID)
	clk.Advance(LeaseTTL + time.Second)
	mustLease(t, runs, "second", run.ID)
}

// A run at the limit whose lease has not expired yet is neither failed nor re-leased.
func TestLiveLeaseAtLimitIsKept(t *testing.T) {
	t.Parallel()
	runs, clk, instanceID := newRunsFixture(t)
	ctx := t.Context()
	run := enqueueRun(t, runs, instanceID)
	for lease := 1; lease <= MaxLeases; lease++ {
		mustLease(t, runs, "worker", run.ID)
		if lease < MaxLeases {
			clk.Advance(LeaseTTL + time.Second)
		}
	}
	clk.Advance(LeaseTTL - time.Second)
	if failed, err := runs.FailExhausted(ctx); err != nil || len(failed) != 0 {
		t.Fatalf("FailExhausted() before expiry = %d run(s), %v; want none", len(failed), err)
	}
	got, err := runs.Get(ctx, run.ID)
	if err != nil || got.Status != domain.RunLeased {
		t.Fatalf("Get() = %q, %v; want leased", got.Status, err)
	}
}

// Concurrent workers never lease the same run (FOR UPDATE SKIP LOCKED): every queued run goes
// to exactly one worker, the surplus workers get ErrNoRun, and a live lease is not handed out
// again.
func TestConcurrentLeasesNeverShareARun(t *testing.T) {
	t.Parallel()
	const instances, workers = 4, 16
	st := storetest.New(t)
	clk := clock.NewFake()
	runs := NewRuns(st, clk, id.New())
	queued := map[uuid.UUID]bool{}
	for range instances {
		instanceID := storetest.Instance(t, st, clk.Now())
		for _, kind := range []domain.SnatchKind{domain.SnatchMissing, domain.SnatchUpgrade} {
			run, ok, err := runs.Enqueue(t.Context(), instanceID, kind)
			if err != nil || !ok {
				t.Fatalf("Enqueue() = %v, %v", ok, err)
			}
			queued[run.ID] = true
		}
	}
	leased, empty := leaseConcurrently(t, runs, workers)
	if len(leased) != len(queued) || empty != workers-len(queued) {
		t.Fatalf("%d runs leased, %d workers empty-handed; want %d and %d", len(leased), empty, len(queued), workers-len(queued))
	}
	for runID, n := range leased {
		if n != 1 || !queued[runID] {
			t.Fatalf("run %s leased %d times (queued: %v)", runID, n, queued[runID])
		}
	}
	if _, err := runs.Lease(t.Context(), "late"); !errors.Is(err, ErrNoRun) {
		t.Fatalf("Lease() while every lease is live = %v, want ErrNoRun", err)
	}
}

// leaseConcurrently starts n Lease calls at once and counts how often each run was leased
// and how many calls got ErrNoRun.
func leaseConcurrently(t *testing.T, runs *Runs, n int) (map[uuid.UUID]int, int) {
	t.Helper()
	var mu sync.Mutex
	leased, empty := map[uuid.UUID]int{}, 0
	var wg sync.WaitGroup
	release := make(chan struct{})
	for w := range n {
		wg.Go(func() {
			<-release
			run, err := runs.Lease(t.Context(), fmt.Sprintf("worker-%d", w))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, ErrNoRun):
				empty++
			case err != nil:
				t.Errorf("Lease() = %v", err)
			default:
				leased[run.ID]++
			}
		})
	}
	close(release)
	wg.Wait()
	return leased, empty
}
