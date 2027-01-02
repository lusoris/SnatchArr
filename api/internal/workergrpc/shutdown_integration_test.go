// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package workergrpc

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/golusoris/golusoris/core/clock"
	"github.com/golusoris/golusoris/core/id"

	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/events"
	snatcharrv1 "github.com/lusoris/SnatchArr/api/internal/gen/snatcharr/v1"
	"github.com/lusoris/SnatchArr/api/internal/policies"
	"github.com/lusoris/SnatchArr/api/internal/snatch"
	"github.com/lusoris/SnatchArr/api/internal/store"
	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

// leaseWait bounds how long a test waits for a handler to block or to answer (HISS-02).
const leaseWait = 30 * time.Second

// leaseServer is a Server over a fresh database with what LeaseRun reaches as long as it
// hands out no run.
func leaseServer(t *testing.T) (*Server, *clockwork.FakeClock, *store.Store) {
	t.Helper()
	st := storetest.New(t)
	clk := clock.NewFake()
	logger := slog.New(slog.DiscardHandler)
	srv := &Server{
		runs: snatch.NewRuns(st, clk, id.New()), workers: snatch.NewWorkers(st, clk), rec: snatch.NewRecorder(st, clk, events.New(logger)),
		policies: policies.New(st, clk), clk: clk, logger: logger, stopping: make(chan struct{}),
	}
	withMetrics(t, srv)
	return srv, clk, st
}

// leaseTestContext gives each database operation its own deadline.
func leaseTestContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(t.Context(), leaseWait)
}

// A LeaseRun that waits for a run ends with the stop of the control plane, with the caller's
// context, or with the wait it asked for (#146).
func TestWaitingLeaseRunEnds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		end  func(srv *Server, clk *clockwork.FakeClock, cancel context.CancelFunc)
		want codes.Code
	}{
		{"the control plane stops", func(srv *Server, _ *clockwork.FakeClock, _ context.CancelFunc) { srv.Shutdown() }, codes.Unavailable},
		{"the caller gives up", func(_ *Server, _ *clockwork.FakeClock, cancel context.CancelFunc) { cancel() }, codes.Canceled},
		{"the wait is over", func(_ *Server, clk *clockwork.FakeClock, _ context.CancelFunc) { clk.Advance(maxLeaseWait) }, codes.OK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, clk, _ := leaseServer(t)
			bounded, stop := context.WithTimeout(t.Context(), leaseWait)
			defer stop()
			ctx, cancel := context.WithCancel(bounded)
			defer cancel()
			answer := make(chan error, 1)
			go func() {
				_, err := srv.LeaseRun(ctx, &snatcharrv1.LeaseRunRequest{WorkerId: "worker", WaitSeconds: 30})
				answer <- err
			}()
			// The handler found no run and sleeps on the clock.
			if err := clk.BlockUntilContext(bounded, 1); err != nil {
				t.Fatalf("LeaseRun never waited: %v", err)
			}
			tc.end(srv, clk, cancel)
			select {
			case err := <-answer:
				if got := status.Code(err); got != tc.want {
					t.Fatalf("LeaseRun() = %v (%v), want %v", got, err, tc.want)
				}
			case <-bounded.Done():
				t.Fatalf("LeaseRun still waits: %v", bounded.Err())
			}
		})
	}
}

// Before the stop an empty queue is the plain "no run" answer. After it LeaseRun answers
// Unavailable and hands out nothing: the queued run is still there for the next control plane.
func TestLeaseRunAroundShutdown(t *testing.T) {
	t.Parallel()
	srv, clk, st := leaseServer(t)
	req := &snatcharrv1.LeaseRunRequest{WorkerId: "worker"}

	ctx, cancel := leaseTestContext(t)
	resp, err := srv.LeaseRun(ctx, req)
	cancel()
	if err != nil || resp.GetRun() != nil {
		t.Fatalf("serving, empty queue: LeaseRun() = %v, %v; want an empty answer", resp, err)
	}

	ctx, cancel = leaseTestContext(t)
	queued, _, err := srv.runs.Enqueue(ctx, storetest.Instance(t, st, clk.Now()), domain.SnatchMissing)
	cancel()
	if err != nil {
		t.Fatalf("Enqueue() = %v", err)
	}
	srv.Shutdown()
	srv.Shutdown() // a second stop is a no-op
	ctx, cancel = leaseTestContext(t)
	_, err = srv.LeaseRun(ctx, req)
	cancel()
	if st := status.Convert(err); st.Code() != codes.Unavailable || st.Message() != stoppingMessage {
		t.Fatalf("stopping: LeaseRun() = %v, want Unavailable %q", err, stoppingMessage)
	}
	ctx, cancel = leaseTestContext(t)
	run, err := srv.runs.Lease(ctx, "worker")
	cancel()
	if err != nil || run.ID != queued.ID {
		t.Fatalf("the queued run was handed out while stopping: Lease() = %v, %v; want run %s", run.ID, err, queued.ID)
	}
}

// heldLookup is a User-Agent provider whose settings read hangs. begin runs inside the lookup; the
// lookup then holds until release closes, whatever its context does, as the caller that started the
// real settings read is held. ended carries whether the lookup's context had ended by then.
type heldLookup struct {
	begin   func()
	release chan struct{}
	ended   chan bool
}

func (p *heldLookup) Current(ctx context.Context) string {
	p.begin()
	<-p.release
	p.ended <- ctx.Err() != nil
	return "custom/lookup"
}

// While the User-Agent lookup hangs, LeaseRun still answers when the control plane stops, when the
// caller gives up and when the wait is over, and it claims no run.
func TestLeaseRunLeavesHangingUserAgentLookup(t *testing.T) {
	t.Parallel()
	const wait = time.Second
	cases := []struct {
		name  string
		begin func(f completeFixture, cancel context.CancelFunc)
		want  codes.Code
	}{
		{"the control plane stops", func(f completeFixture, _ context.CancelFunc) { f.srv.Shutdown() }, codes.Unavailable},
		{"the caller gives up", func(_ completeFixture, cancel context.CancelFunc) { cancel() }, codes.Canceled},
		{"the wait is over", func(f completeFixture, _ context.CancelFunc) { f.clk.Advance(wait) }, codes.OK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPriorityFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), leaseWait)
			defer cancel()
			provider := &heldLookup{begin: func() { tc.begin(f, cancel) }, release: make(chan struct{}), ended: make(chan bool, 1)}
			f.srv.userAgentProvider = provider
			queued := enqueuePriorityRun(t, f, seedInstanceOfKind(t, f, domain.KindSonarr, "sonarr-held-ua", nil))

			answer := make(chan error, 1)
			go func() {
				resp, err := f.srv.LeaseRun(ctx, &snatcharrv1.LeaseRunRequest{WorkerId: "worker", WaitSeconds: uint32(wait / time.Second)})
				if resp.GetRun() != nil {
					t.Errorf("LeaseRun() handed out run %s", resp.GetRun().GetRunId())
				}
				answer <- err
			}()
			select {
			case err := <-answer:
				if got := status.Code(err); got != tc.want {
					t.Errorf("LeaseRun() = %v (%v), want %v", got, err, tc.want)
				}
			case <-time.After(leaseWait):
				t.Error("LeaseRun waits for the hanging lookup")
			}
			close(provider.release)
			select {
			case ended := <-provider.ended:
				if !ended {
					t.Error("the lookup's context outlived the call")
				}
			case <-time.After(leaseWait):
				t.Fatal("the hanging lookup did not end before the timeout")
			}
			leaseCtx, stopLease := leaseTestContext(t)
			run, err := f.srv.runs.Lease(leaseCtx, "worker")
			stopLease()
			if err != nil || run.ID != queued.ID {
				t.Fatalf("Lease() afterwards = %v, %v; want the unclaimed run %s", run.ID, err, queued.ID)
			}
		})
	}
}

// The deadline can pass during a lookup that still answers. A call that waits then claims no run; a
// call that does not wait keeps its one attempt, however long the lookup took.
func TestLeaseRunAfterSlowUserAgentLookup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		wait   uint32
		took   time.Duration
		leased bool
	}{
		{name: "positive answer inside the wait leases", wait: 2, took: time.Second, leased: true},
		{name: "boundary answer at the deadline claims nothing", wait: 1, took: time.Second},
		{name: "negative answer after the deadline claims nothing", wait: 1, took: 4 * time.Second},
		{name: "boundary zero wait keeps its attempt", took: 4 * time.Second, leased: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPriorityFixture(t)
			release := make(chan struct{})
			close(release) // the lookup answers as soon as the clock has moved
			f.srv.userAgentProvider = &heldLookup{begin: func() { f.clk.Advance(tc.took) }, release: release, ended: make(chan bool, 1)}
			queued := enqueuePriorityRun(t, f, seedInstanceOfKind(t, f, domain.KindSonarr, "sonarr-slow-ua", nil))
			ctx, cancel := leaseTestContext(t)
			resp, err := f.srv.LeaseRun(ctx, &snatcharrv1.LeaseRunRequest{WorkerId: "worker", WaitSeconds: tc.wait})
			cancel()
			if err != nil {
				t.Fatalf("LeaseRun() = %v", err)
			}
			want := ""
			if tc.leased {
				want = queued.ID.String()
			}
			if got := resp.GetRun().GetRunId(); got != want {
				t.Errorf("LeaseRun() handed out run %q, want %q", got, want)
			}
		})
	}
}
