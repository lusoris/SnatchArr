// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package useragent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golusoris/golusoris/core/clock"

	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/domain"
)

type reader struct {
	mu    sync.Mutex
	value string
	calls int
	err   error
}

func (r *reader) Get(ctx context.Context) (domain.Settings, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if err := ctx.Err(); err != nil {
		return domain.Settings{}, err
	}
	return domain.Settings{UserAgent: r.value}, r.err
}

func (r *reader) set(value string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.value = value
	r.err = err
}

func (r *reader) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

type blockingReader struct {
	calls       atomic.Int32
	ctxCanceled atomic.Bool
	entered     chan struct{}
	release     chan struct{}
	first       string
	later       string
}

func (r *blockingReader) Get(ctx context.Context) (domain.Settings, error) {
	n := r.calls.Add(1)
	if n == 1 {
		r.entered <- struct{}{}
		select {
		case <-r.release:
		case <-ctx.Done():
			r.ctxCanceled.Store(true)
			return domain.Settings{}, ctx.Err()
		}
		return domain.Settings{UserAgent: r.first}, nil
	}
	return domain.Settings{UserAgent: r.later}, nil
}

// pauseCtx parks the first Err call. golusoris v0.22.3 DoCancelable calls ctx.Err before it
// registers the flight, so a parked caller has passed the cache check and joined no flight yet.
type pauseCtx struct {
	context.Context
	once    sync.Once
	arrived chan struct{}
	resume  chan struct{}
}

func (c *pauseCtx) Err() error {
	c.once.Do(func() {
		close(c.arrived)
		select {
		case <-c.resume:
		case <-c.Done():
		}
	})
	return c.Context.Err()
}

// await fails the test when ch is not ready before done closes.
func await(t *testing.T, done, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-done:
		t.Fatalf("timed out waiting for %s", what)
	}
}

// readyValue returns the string already sent on ch, or fails the test when the sender still waits.
// Call it after synctest.Wait, so every goroutine of the bubble has run until it blocks.
func readyValue(t *testing.T, ch <-chan string, what string) string {
	t.Helper()
	select {
	case got := <-ch:
		return got
	default:
		t.Fatalf("%s has not returned while the shared read is held", what)
		return ""
	}
}

// newHeldSource builds a Source whose first read blocks on r.release, unblocking it on cleanup.
// Call it inside a synctest bubble: its channels then belong to the bubble, so synctest.Wait
// sees a caller that waits on the held read as durably blocked.
func newHeldSource(t *testing.T) (*Source, *blockingReader, func()) {
	t.Helper()
	r := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "shared/override",
		later:   "unexpected-second-read",
	}
	var release sync.Once
	unblock := func() { release.Do(func() { close(r.release) }) }
	t.Cleanup(unblock)
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))
	return s, r, unblock
}

// assertSingleUncanceledRead checks that r ran once and its context was never canceled.
func assertSingleUncanceledRead(t *testing.T, r *blockingReader) {
	t.Helper()
	if r.ctxCanceled.Load() {
		t.Error("shared reader context was canceled")
	}
	if calls := r.calls.Load(); calls != 1 {
		t.Errorf("reader calls = %d, want 1", calls)
	}
}

var errBaseDown = errors.New("base down")

// sequenceProvider returns its values in order, one per call, wrapping around.
type sequenceProvider struct {
	values []string
	next   atomic.Int32
}

func (p *sequenceProvider) Current(context.Context) string {
	i := int(p.next.Add(1)) - 1
	return p.values[i%len(p.values)]
}

// recordingTripper records the headers each dispatched request carries.
type recordingTripper struct {
	mu     sync.Mutex
	agents []string
	traces []string
	err    error
}

func (r *recordingTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agents = append(r.agents, req.Header.Get("User-Agent"))
	r.traces = append(r.traces, req.Header.Get("X-Trace"))
	if r.err != nil {
		return nil, r.err
	}
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: req}, nil
}

func TestDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ version, want string }{
		{"2.3.4", "SnatchArr/2.3.4 (+https://github.com/lusoris/SnatchArr)"},
		{"", "SnatchArr/dev (+https://github.com/lusoris/SnatchArr)"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			t.Parallel()
			if got := Default(buildinfo.Info{Version: tc.version}); got != tc.want {
				t.Errorf("Default = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEffective checks stored overrides before they become outbound identities.
func TestEffective(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Version: "2.3.4"}
	for _, tc := range []struct{ name, value, want string }{
		{"trim", " custom/1 ", "custom/1"},
		{"empty", "", Default(info)},
		{"whitespace", "  ", Default(info)},
		{"boundary", strings.Repeat("a", 200), strings.Repeat("a", 200)},
		{"negative NUL", "bad\x00value", Default(info)},
		{"negative CR", "bad\rvalue", Default(info)},
		{"negative LF", "bad\nvalue", Default(info)},
		{"negative trailing LF", "bad\n", Default(info)},
		{"negative DEL", "bad\x7fvalue", Default(info)},
		{"positive HTAB", "good\tvalue", "good\tvalue"},
		{"positive obs-text", "good\x80\xff", "good\x80\xff"},
		{"negative stored value over limit", strings.Repeat("a", 201), Default(info)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Effective(tc.value, info); got != tc.want {
				t.Errorf("Effective = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSourceCache(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake()
	r := &reader{value: "first"}
	s := New(r, buildinfo.Info{Version: "2"}, clk, slog.New(slog.DiscardHandler))
	for _, tc := range []struct {
		name, value string
		advance     time.Duration
		invalidate  bool
		want        string
		calls       int
	}{
		{"first", "first", 0, false, "first", 1},
		{"cached", "second", 29 * time.Second, false, "first", 1},
		{"expired", "second", time.Second, false, "second", 2},
		{"invalidated", "third", 0, true, "third", 3},
	} {
		t.Log(tc.name)
		r.set(tc.value, nil)
		clk.Advance(tc.advance)
		if tc.invalidate {
			s.Invalidate()
		}
		if got := s.Current(t.Context()); got != tc.want || r.count() != tc.calls {
			t.Errorf("Current = %q, reads=%d; want %q, %d", got, r.count(), tc.want, tc.calls)
		}
	}
}

// TestSourceReplicaCacheExpiresAfterSettingsChange records the bounded peer delay.
func TestSourceReplicaCacheExpiresAfterSettingsChange(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake()
	r := &reader{value: "before"}
	info := buildinfo.Info{Version: "2"}
	writer := New(r, info, clk, slog.New(slog.DiscardHandler))
	peer := New(r, info, clk, slog.New(slog.DiscardHandler))
	if got := peer.Current(t.Context()); got != "before" {
		t.Fatalf("peer initial = %q, want before", got)
	}
	r.set("after", nil)
	writer.Invalidate()
	if got := writer.Current(t.Context()); got != "after" {
		t.Fatalf("writer after invalidation = %q, want after", got)
	}
	clk.Advance(cacheTTL - time.Nanosecond)
	if got := peer.Current(t.Context()); got != "before" {
		t.Errorf("peer before expiry = %q, want before", got)
	}
	clk.Advance(time.Nanosecond)
	if got := peer.Current(t.Context()); got != "after" {
		t.Errorf("peer at expiry = %q, want after", got)
	}
}

func TestSourceCancelledCallerDoesNotPoisonCache(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Version: "2"}
	for _, tc := range []struct {
		name   string
		badCtx func(t *testing.T, now time.Time) (context.Context, context.CancelFunc)
	}{
		{
			name: "cancelled caller ctx",
			badCtx: func(t *testing.T, _ time.Time) (context.Context, context.CancelFunc) {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				return ctx, cancel
			},
		},
		{
			name: "expired caller deadline",
			badCtx: func(t *testing.T, now time.Time) (context.Context, context.CancelFunc) {
				t.Helper()
				return context.WithDeadline(t.Context(), now.Add(-5*time.Second))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := clock.NewFake()
			r := &reader{value: "custom/override"}
			s := New(r, info, clk, slog.New(slog.DiscardHandler))

			deadCtx, cancel := tc.badCtx(t, clk.Now())
			defer cancel()
			if got := s.Current(deadCtx); got != Default(info) {
				t.Fatalf("Current(deadCtx) = %q, want fallback %q", got, Default(info))
			}
			if got := s.Current(t.Context()); got != "custom/override" {
				t.Fatalf("Current(liveCtx) = %q, want %q", got, "custom/override")
			}
			if r.count() != 1 {
				t.Errorf("reader calls = %d, want 1", r.count())
			}
		})
	}
}

func TestSourceReaderError(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Version: "2"}
	readErr := errors.New("read unavailable")
	var logs bytes.Buffer
	clk := clock.NewFake()
	r := &reader{}
	s := New(r, info, clk, slog.New(slog.NewTextHandler(&logs, nil)))
	for _, tc := range []struct {
		name, value string
		err         error
		advance     time.Duration
		invalidate  bool
		want        string
		reads       int
	}{
		{"first error", "custom/override", readErr, 0, false, Default(info), 1},
		{"cached fallback", "custom/override", readErr, 29 * time.Second, false, Default(info), 1},
		{"expired retries", "custom/override", readErr, time.Second, false, Default(info), 2},
		{"invalidate recovers", "custom/override", nil, 0, true, "custom/override", 3},
		{"recovered cached", "other/override", nil, 29 * time.Second, false, "custom/override", 3},
		{"expiry recovers", "other/override", nil, time.Second, false, "other/override", 4},
	} {
		r.set(tc.value, tc.err)
		clk.Advance(tc.advance)
		if tc.invalidate {
			s.Invalidate()
		}
		if got := s.Current(t.Context()); got != tc.want || r.count() != tc.reads {
			t.Errorf("%s: Current = %q, reads=%d; want %q, %d", tc.name, got, r.count(), tc.want, tc.reads)
		}
	}
	if !strings.Contains(logs.String(), "useragent: read settings: read unavailable") {
		t.Errorf("missing wrapped error: %s", logs.String())
	}
}

func TestSourceConcurrentSingleflight(t *testing.T) {
	t.Parallel()
	const callers = 16
	r := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "coalesced/override",
		later:   "unexpected-second-read",
	}
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))

	var ready, done sync.WaitGroup
	ready.Add(callers)
	done.Add(callers)
	start := make(chan struct{})
	results := make([]string, callers)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for i := range callers {
		go func(idx int) {
			defer done.Done()
			ready.Done()
			<-start
			results[idx] = s.Current(ctx)
		}(i)
	}

	ready.Wait()
	close(start)
	select {
	case <-r.entered:
	case <-ctx.Done():
		close(r.release)
		done.Wait()
		t.Fatalf("timed out waiting for reader entry: %v", ctx.Err())
	}
	close(r.release)
	done.Wait()

	if calls := r.calls.Load(); calls != 1 {
		t.Errorf("reader calls = %d, want 1", calls)
	}
	for i, got := range results {
		if got != "coalesced/override" {
			t.Errorf("caller %d got %q, want %q", i, got, "coalesced/override")
		}
	}
}

func TestSourceConcurrentColdCallersShareRead(t *testing.T) {
	t.Parallel()
	r := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "shared/override",
	}
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	results := make(chan string, 2)
	go func() { results <- s.Current(ctx) }()
	select {
	case <-r.entered:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for reader entry: %v", ctx.Err())
	}
	go func() { results <- s.Current(ctx) }()
	close(r.release)
	for range 2 {
		select {
		case got := <-results:
			if got != "shared/override" {
				t.Errorf("Current = %q, want %q", got, "shared/override")
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for callers: %v", ctx.Err())
		}
	}
	if calls := r.calls.Load(); calls != 1 {
		t.Errorf("reader calls = %d, want 1", calls)
	}
}

func TestSourceJoinerDeadlineDoesNotWaitForSharedRead(t *testing.T) {
	t.Parallel()
	r := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "shared/override",
	}
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firstDone := make(chan string, 1)
	go func() { firstDone <- s.Current(ctx) }()
	select {
	case <-r.entered:
	case <-ctx.Done():
		close(r.release)
		t.Fatalf("timed out waiting for reader entry: %v", ctx.Err())
	}
	joinerCtx, cancelJoiner := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelJoiner()
	start := time.Now()
	joinerDone := make(chan string, 1)
	go func() { joinerDone <- s.Current(joinerCtx) }()
	select {
	case got := <-joinerDone:
		if got != s.fallback {
			t.Errorf("joiner Current = %q, want fallback %q", got, s.fallback)
		}
		if elapsed := time.Since(start); elapsed >= 2*time.Second {
			t.Errorf("joiner returned after %s, want under 2s", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("joiner did not return within 2s")
	}
	if calls := r.calls.Load(); calls != 1 {
		t.Fatalf("reader calls while held = %d, want 1", calls)
	}
	close(r.release)
	select {
	case got := <-firstDone:
		if got != "shared/override" {
			t.Errorf("first Current = %q, want %q", got, "shared/override")
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for first caller: %v", ctx.Err())
	}
}

// TestSourceCanceledStarterGetsFallbackAfterSharedRead checks that canceling the starter leaves
// the shared read intact for joiners and returns the fallback to the starter once the read ends.
// It runs in a synctest bubble: synctest.Wait returns once the joiner waits on the held read,
// so the starter is canceled only after the joiner joined, with no wall-clock bound.
func TestSourceCanceledStarterGetsFallbackAfterSharedRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, r, unblock := newHeldSource(t)
		starterCtx, cancelStarter := context.WithCancel(t.Context())
		defer cancelStarter()
		starterDone := make(chan string, 1)
		go func() { starterDone <- s.Current(starterCtx) }()
		<-r.entered

		joinerDone := make(chan string, 1)
		go func() { joinerDone <- s.Current(t.Context()) }()
		synctest.Wait()

		cancelStarter()
		synctest.Wait()
		unblock()

		if got := <-starterDone; got != s.fallback {
			t.Errorf("canceled starter = %q, want fallback %q", got, s.fallback)
		}
		if got := <-joinerDone; got != "shared/override" {
			t.Errorf("live joiner = %q, want %q", got, "shared/override")
		}
		assertSingleUncanceledRead(t, r)
	})
}

// TestSourceJoinerCancelDoesNotWaitForSharedRead checks that a joiner with a canceled context
// returns the fallback at once without canceling the held read or starting a second read.
func TestSourceJoinerCancelDoesNotWaitForSharedRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		preCancel bool
	}{
		{name: "canceled while waiting", preCancel: false},
		{name: "already canceled before call", preCancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				checkCanceledJoinerWhileHeld(t, tc.preCancel)
			})
		})
	}
}

// checkCanceledJoinerWhileHeld runs one held-read flight and cancels a joiner before or after start.
// It must run in a synctest bubble: after synctest.Wait the canceled joiner must already have
// returned while the read is still held, so a joiner that waits for the read fails at once.
func checkCanceledJoinerWhileHeld(t *testing.T, preCancel bool) {
	t.Helper()
	s, r, unblock := newHeldSource(t)
	starterDone := make(chan string, 1)
	go func() { starterDone <- s.Current(t.Context()) }()
	<-r.entered

	joinerCtx, cancelJoiner := context.WithCancel(t.Context())
	defer cancelJoiner()
	if preCancel {
		cancelJoiner()
	}
	joinerDone := make(chan string, 1)
	go func() { joinerDone <- s.Current(joinerCtx) }()
	synctest.Wait()
	if !preCancel {
		cancelJoiner()
		synctest.Wait()
	}

	if got := readyValue(t, joinerDone, "canceled joiner"); got != s.fallback {
		t.Errorf("joiner Current = %q, want fallback %q", got, s.fallback)
	}
	assertSingleUncanceledRead(t, r)

	unblock()
	if got := <-starterDone; got != "shared/override" {
		t.Errorf("starter Current = %q, want %q", got, "shared/override")
	}
	assertSingleUncanceledRead(t, r)
}

//nolint:paralleltest // counts process goroutines; a parallel test would change the count
func TestSourceCanceledWaitersLeaveNoGoroutine(t *testing.T) {
	r := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "shared/override",
	}
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firstDone := make(chan string, 1)
	go func() { firstDone <- s.Current(ctx) }()
	select {
	case <-r.entered:
	case <-ctx.Done():
		close(r.release)
		t.Fatalf("timed out waiting for reader entry: %v", ctx.Err())
	}
	const waiters = 32
	base := runtime.NumGoroutine()
	for i := range waiters {
		waitCtx, cancelWait := context.WithTimeout(ctx, time.Millisecond)
		if got := s.Current(waitCtx); got != s.fallback {
			t.Errorf("waiter %d Current = %q, want fallback %q", i, got, s.fallback)
		}
		cancelWait()
	}
	extra := runtime.NumGoroutine() - base
	close(r.release)
	if extra > waiters/4 {
		t.Errorf("goroutines left by %d canceled waiters = %d, want at most %d", waiters, extra, waiters/4)
	}
	select {
	case got := <-firstDone:
		if got != "shared/override" {
			t.Errorf("first Current = %q, want %q", got, "shared/override")
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for first caller: %v", ctx.Err())
	}
	if calls := r.calls.Load(); calls != 1 {
		t.Errorf("reader calls = %d, want 1", calls)
	}
}

func TestSourceDoneContextCacheBoundary(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Version: "2"}
	r := &reader{value: "cached/override"}
	s := New(r, info, clock.NewFake(), slog.New(slog.DiscardHandler))
	if got := s.Current(t.Context()); got != "cached/override" {
		t.Fatalf("initial Current = %q, want cached value", got)
	}
	doneCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := s.Current(doneCtx); got != "cached/override" {
		t.Errorf("warm Current(doneCtx) = %q, want cached value", got)
	}
	if calls := r.count(); calls != 1 {
		t.Fatalf("warm reader calls = %d, want 1", calls)
	}
	coldReader := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "unused/override",
	}
	defer close(coldReader.release)
	cold := New(coldReader, info, clock.NewFake(), slog.New(slog.DiscardHandler))
	if got := cold.Current(doneCtx); got != Default(info) {
		t.Errorf("cold Current(doneCtx) = %q, want fallback %q", got, Default(info))
	}
	select {
	case <-coldReader.entered:
		t.Error("cold Current(doneCtx) started a read")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestSourceInvalidateDuringInFlightRead(t *testing.T) {
	t.Parallel()
	r := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "stale/override",
		later:   "fresh/override",
	}
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	var inFlightGot string
	go func() {
		defer wg.Done()
		inFlightGot = s.Current(ctx)
	}()

	select {
	case <-r.entered:
	case <-ctx.Done():
		close(r.release)
		wg.Wait()
		t.Fatalf("timed out waiting for in-flight read: %v", ctx.Err())
	}

	s.Invalidate()
	close(r.release)
	wg.Wait()

	if inFlightGot != "stale/override" {
		t.Errorf("in-flight Current = %q, want %q", inFlightGot, "stale/override")
	}
	if got := s.Current(ctx); got != "fresh/override" {
		t.Errorf("post-invalidate Current = %q, want %q", got, "fresh/override")
	}
	if calls := r.calls.Load(); calls != 2 {
		t.Errorf("reader calls = %d, want 2", calls)
	}
}

// A caller that arrives after Invalidate starts its own read instead of joining the older read in flight.
func TestSourceCallerAfterInvalidateSkipsOlderFlight(t *testing.T) {
	t.Parallel()
	r := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "stale/override",
		later:   "fresh/override",
	}
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var release sync.Once
	defer release.Do(func() { close(r.release) })

	var wg sync.WaitGroup
	var staleGot string
	wg.Go(func() { staleGot = s.Current(ctx) })
	await(t, ctx.Done(), r.entered, "the first read")

	s.Invalidate()
	// The older read is still blocked, so a caller that joined it would not return here.
	if got := s.Current(ctx); got != "fresh/override" {
		t.Errorf("post-invalidate Current = %q, want %q", got, "fresh/override")
	}
	release.Do(func() { close(r.release) })
	wg.Wait()

	if staleGot != "stale/override" {
		t.Errorf("in-flight Current = %q, want %q", staleGot, "stale/override")
	}
	if got := s.Current(ctx); got != "fresh/override" {
		t.Errorf("Current after both reads = %q, want the newer read %q", got, "fresh/override")
	}
	if calls := r.calls.Load(); calls != 2 {
		t.Errorf("reader calls = %d, want 2", calls)
	}
}

// The interleaving from the review: a caller passes the cache check, pauses, and registers its
// flight only after Invalidate. Its read answers it but never fills the cache; the read started
// after Invalidate does.
func TestSourcePausedCallerAcrossInvalidateIsNotCached(t *testing.T) {
	t.Parallel()
	r := &blockingReader{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		first:   "fresh/override",
		later:   "straggler/override",
	}
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var release sync.Once
	defer release.Do(func() { close(r.release) })
	paused := &pauseCtx{Context: ctx, arrived: make(chan struct{}), resume: make(chan struct{})}

	var wg sync.WaitGroup
	pausedGot := make(chan string, 1)
	var freshGot string
	wg.Go(func() { pausedGot <- s.Current(paused) })
	await(t, ctx.Done(), paused.arrived, "the paused caller to pass the cache check")
	s.Invalidate()
	wg.Go(func() { freshGot = s.Current(ctx) })
	await(t, ctx.Done(), r.entered, "the post-invalidate read")

	close(paused.resume)
	select {
	case got := <-pausedGot:
		if got != "straggler/override" {
			t.Errorf("paused Current = %q, want its own read %q", got, "straggler/override")
		}
	case <-ctx.Done():
		t.Fatalf("paused caller did not return while the post-invalidate read was blocked: %v", ctx.Err())
	}
	if _, _, ok := s.cached(); ok {
		t.Error("the paused caller's read filled the cache; only the post-invalidate read may")
	}
	release.Do(func() { close(r.release) })
	wg.Wait()

	if freshGot != "fresh/override" {
		t.Errorf("post-invalidate Current = %q, want %q", freshGot, "fresh/override")
	}
	if got := s.Current(ctx); got != "fresh/override" {
		t.Errorf("Current after both reads = %q, want %q", got, "fresh/override")
	}
	if calls := r.calls.Load(); calls != 2 {
		t.Errorf("reader calls = %d, want 2", calls)
	}
}

// Generation bumps race with reloads; concurrent readers and writers must still finish with the configured identity.
func TestSourceInvalidateConcurrentWithCurrent(t *testing.T) {
	t.Parallel()
	r := &reader{value: "concurrent/override"}
	s := New(r, buildinfo.Info{Version: "2"}, clock.NewFake(), slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	const workers, rounds = 8, 200
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range rounds {
				if got := s.Current(ctx); got != "concurrent/override" {
					t.Errorf("Current = %q, want %q", got, "concurrent/override")
					return
				}
			}
		})
	}
	wg.Go(func() {
		for range rounds {
			s.Invalidate()
		}
	})
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("Current and Invalidate did not finish: %v", ctx.Err())
	}
}

func TestTransportRoundTrip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		values   []string
		baseErr  error
		requests int
		wantSent []string
	}{
		{name: "each request resolves its own identity", values: []string{"first/1", "second/2"}, requests: 2, wantSent: []string{"first/1", "second/2"}},
		{name: "base error is wrapped", values: []string{"first/1"}, baseErr: errBaseDown, requests: 1, wantSent: []string{"first/1"}},
		{name: "empty identity is sent as given", values: []string{""}, requests: 1, wantSent: []string{""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := &recordingTripper{err: tc.baseErr}
			tr := Transport{Base: base, Source: &sequenceProvider{values: tc.values}}
			for i := range tc.requests {
				roundTripOnce(t, tr, i, tc.baseErr)
			}
			if strings.Join(base.agents, ",") != strings.Join(tc.wantSent, ",") || len(base.agents) != len(tc.wantSent) {
				t.Errorf("sent User-Agent values = %q, want %q", base.agents, tc.wantSent)
			}
			for i, trace := range base.traces {
				if trace != "trace-1" {
					t.Errorf("request %d: sent X-Trace = %q, want the caller's %q", i, trace, "trace-1")
				}
			}
		})
	}
}

// roundTripOnce sends one request whose caller headers must survive unchanged.
func roundTripOnce(t *testing.T, tr Transport, i int, wantErr error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.invalid/", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	req.Header.Set("User-Agent", "caller/0")
	req.Header.Set("X-Trace", "trace-1")
	resp, err := tr.RoundTrip(req)
	if resp != nil {
		if cerr := resp.Body.Close(); cerr != nil {
			t.Errorf("request %d: close body: %v", i, cerr)
		}
	}
	switch {
	case wantErr == nil && err != nil:
		t.Errorf("request %d: RoundTrip: %v", i, err)
	case wantErr != nil && (!errors.Is(err, wantErr) || !strings.HasPrefix(err.Error(), "useragent: transport: ")):
		t.Errorf("request %d: RoundTrip error = %v, want %v wrapped with the useragent: transport: prefix", i, err, wantErr)
	case wantErr != nil && resp != nil:
		t.Errorf("request %d: RoundTrip response = %v, want nil on error", i, resp)
	}
	if got := req.Header.Get("User-Agent"); got != "caller/0" {
		t.Errorf("request %d: caller User-Agent = %q, want unchanged %q", i, got, "caller/0")
	}
}

func TestHTTPClient(t *testing.T) {
	t.Parallel()
	src := &sequenceProvider{values: []string{"client/1"}}
	tests := []struct {
		name          string
		timeout       time.Duration
		source        Provider
		wantTransport bool
	}{
		{name: "source wraps the default transport", timeout: 7 * time.Second, source: src, wantTransport: true},
		{name: "nil source keeps the standard transport", timeout: 7 * time.Second},
		{name: "zero timeout stays zero", source: src, wantTransport: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := HTTPClient(tc.timeout, tc.source)
			if client.Timeout != tc.timeout {
				t.Errorf("Timeout = %v, want %v", client.Timeout, tc.timeout)
			}
			tr, ok := client.Transport.(Transport)
			if ok != tc.wantTransport {
				t.Fatalf("Transport is useragent.Transport = %t, want %t (got %T)", ok, tc.wantTransport, client.Transport)
			}
			if !tc.wantTransport {
				if client.Transport != nil {
					t.Errorf("Transport = %T, want nil", client.Transport)
				}
				return
			}
			if tr.Base != http.DefaultTransport {
				t.Errorf("Base = %T, want http.DefaultTransport", tr.Base)
			}
			if tr.Source != tc.source {
				t.Errorf("Source = %v, want the given provider", tr.Source)
			}
		})
	}
}
