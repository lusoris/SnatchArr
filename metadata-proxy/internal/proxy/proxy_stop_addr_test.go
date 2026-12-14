// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/metrics"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/proxy"
)

func TestStopCancelsInFlightUpstreamDial(t *testing.T) {
	t.Parallel()

	echoPort, cleanup := startEchoListener(t)
	t.Cleanup(cleanup)

	cases := []struct {
		name string
		mode string
	}{
		{name: "negative: Stop cancels stalled upstream dial before dial_timeout", mode: "stop"},
		{name: "boundary: client disconnect cancels in-flight upstream dial", mode: "disconnect"},
		{name: "positive: normal dial succeeds and Stop closes hijacked tunnel", mode: "normal"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			switch tc.mode {
			case "stop":
				runStopDuringStalledDial(t, echoPort)
			case "disconnect":
				runClientDisconnectDuringStalledDial(t, echoPort)
			default:
				runNormalDialThenStop(t, echoPort)
			}
		})
	}
}

type connectStatusOutcome struct {
	status int
	err    error
}

// awaitConnectStatus waits up to 5s for the worker goroutine's CONNECT result and fails t on error or timeout.
func awaitConnectStatus(t *testing.T, resCh <-chan connectStatusOutcome) int {
	t.Helper()
	select {
	case res := <-resCh:
		if res.err != nil {
			t.Fatalf("CONNECT during stalled dial failed: %v", res.err)
		}
		return res.status
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for CONNECT response after Stop")
		return 0
	}
}

// runStopDuringStalledDial verifies that Stop cancels an in-flight upstream dial and returns 502 Bad Gateway.
func runStopDuringStalledDial(t *testing.T, port int) {
	t.Helper()
	dialEntered := make(chan struct{})
	var enterOnce sync.Once
	var svcRef atomic.Pointer[proxy.Service]

	stalledDial := func(ctx context.Context, targetAddr string) (net.Conn, int, string, error) {
		enterOnce.Do(func() { close(dialEntered) })
		<-ctx.Done()
		return proxy.DialUpstreamForTest(svcRef.Load(), ctx, targetAddr)
	}

	opts := config.DefaultOptions()
	opts.Mode = config.ModeLog
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"localhost"}
	opts.Ports = []int{port}
	opts.DialTimeout = 30 * time.Second
	h := startHarness(t, opts, proxy.WithDialControl(proxy.AllowAllDialControl), proxy.WithDialForTest(stalledDial))
	svcRef.Store(h.svc)

	target := fmt.Sprintf("localhost:%d", port)
	reqCtx := t.Context()
	resCh := make(chan connectStatusOutcome, 1)
	go func() {
		status, err := sendConnectStatusErr(reqCtx, h.addr, target)
		resCh <- connectStatusOutcome{status: status, err: err}
	}()

	select {
	case <-dialEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for upstream dial to start")
	}

	stopCtx, stopCancel := context.WithTimeout(t.Context(), time.Second)
	defer stopCancel()
	if err := h.svc.Stop(stopCtx); err != nil {
		t.Fatalf("svc.Stop during stalled dial failed: %v", err)
	}
	if status := awaitConnectStatus(t, resCh); status != http.StatusBadGateway {
		t.Fatalf("canceled dial status = %d, want %d", status, http.StatusBadGateway)
	}
}

func runClientDisconnectDuringStalledDial(t *testing.T, port int) {
	t.Helper()
	dialEntered := make(chan struct{})
	dialCanceled := make(chan error, 1)
	var enterOnce sync.Once

	stalledDial := func(ctx context.Context, _ string) (net.Conn, int, string, error) {
		enterOnce.Do(func() { close(dialEntered) })
		<-ctx.Done()
		dialCanceled <- ctx.Err()
		return nil, http.StatusBadGateway, metrics.ResultDialError, ctx.Err()
	}

	opts := config.DefaultOptions()
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"localhost"}
	opts.Ports = []int{port}
	opts.DialTimeout = 30 * time.Second
	h := startHarness(t, opts, proxy.WithDialForTest(stalledDial))

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", h.addr)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	target := fmt.Sprintf("localhost:%d", port)
	_, _ = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)

	select {
	case <-dialEntered:
	case <-time.After(2 * time.Second):
		_ = conn.Close()
		t.Fatal("timed out waiting for upstream dial to start")
	}
	_ = conn.Close()

	select {
	case err := <-dialCanceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("dial ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("client disconnect did not cancel dial context")
	}
}

func runNormalDialThenStop(t *testing.T, echoPort int) {
	t.Helper()
	opts := config.DefaultOptions()
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"localhost"}
	opts.Ports = []int{echoPort}
	h := startHarness(t, opts, proxy.WithDialControl(proxy.AllowAllDialControl))

	target := fmt.Sprintf("localhost:%d", echoPort)
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, conn, _ := dialRawProxy(t, h.addr, rawReq)
	t.Cleanup(func() {
		_ = resp.Body.Close()
		_ = conn.Close()
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	stopCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := h.svc.Stop(stopCtx); err != nil {
		t.Fatalf("svc.Stop: %v", err)
	}
}

func TestAddrLifecycleValidity(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		mode string
	}{
		{name: "negative: Addr stays false while second listener bind is pending and after failed Start", mode: "partial_fail"},
		{name: "positive: Addr publishes ephemeral bound addresses after Start and clears them on Stop", mode: "start_stop"},
		{name: "boundary: unknown app always returns empty false", mode: "unknown_app"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			switch tc.mode {
			case "partial_fail":
				runAddrPartialBindFailure(t)
			case "start_stop":
				runAddrStartAndStopLifecycle(t)
			default:
				runAddrUnknownApp(t)
			}
		})
	}
}

func newAddrTestService(t *testing.T, extraOpts ...proxy.Option) *proxy.Service {
	t.Helper()
	opts := config.DefaultOptions()
	opts.Listeners = []config.Listener{
		{App: "sonarr", Port: 18081},
		{App: "radarr", Port: 18082},
	}
	compiled, err := config.Compile(opts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	rec, err := metrics.New(compiled, prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("metrics.New: %v", err)
	}
	baseOpts := append([]proxy.Option{proxy.WithBindHost("127.0.0.1"), proxy.WithEphemeralPorts()}, extraOpts...)
	svc, err := proxy.New(compiled, rec, clockwork.NewRealClock(), nil, baseOpts...)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = svc.Stop(stopCtx)
	})
	return svc
}

// assertUnboundAddr fails t if svc.Addr("sonarr") reports a bound address at stage.
func assertUnboundAddr(t *testing.T, svc *proxy.Service, stage string) {
	t.Helper()
	if addr, ok := svc.Addr("sonarr"); ok || addr != "" {
		t.Fatalf("%s Addr(sonarr) = (%q, %v), want (\"\", false)", stage, addr, ok)
	}
}

// runAddrPartialBindFailure verifies that Addr stays empty while a second listener bind is pending and after failure.
func runAddrPartialBindFailure(t *testing.T) {
	t.Helper()
	secondPending := make(chan struct{})
	releaseSecond := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(releaseSecond) })

	errSecond := errors.New("second listener bind failed")
	var calls atomic.Int32
	listenHook := func(ctx context.Context, network, addr string) (net.Listener, error) {
		if calls.Add(1) == 1 {
			return (&net.ListenConfig{}).Listen(ctx, network, addr)
		}
		close(secondPending)
		<-releaseSecond
		return nil, errSecond
	}

	svc := newAddrTestService(t, proxy.WithListenForTest(listenHook))
	assertUnboundAddr(t, svc, "before Start")

	startCtx := t.Context()
	startErrCh := make(chan error, 1)
	go func() { startErrCh <- svc.Start(startCtx) }()

	select {
	case <-secondPending:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second bind")
	}
	assertUnboundAddr(t, svc, "while second bind pending")

	releaseOnce.Do(func() { close(releaseSecond) })
	select {
	case err := <-startErrCh:
		if !errors.Is(err, errSecond) {
			t.Fatalf("Start err = %v, want %v", err, errSecond)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Start to return")
	}
	assertUnboundAddr(t, svc, "after failed Start")
}

func runAddrStartAndStopLifecycle(t *testing.T) {
	t.Helper()
	svc := newAddrTestService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if err := svc.Start(ctx); err != nil {
		t.Fatalf("svc.Start: %v", err)
	}
	for _, app := range []string{"sonarr", "radarr"} {
		addr, ok := svc.Addr(app)
		if !ok || !strings.HasPrefix(addr, "127.0.0.1:") || strings.HasSuffix(addr, ":0") {
			t.Fatalf("after Start Addr(%s) = (%q, %v), want bound ephemeral 127.0.0.1:port", app, addr, ok)
		}
	}
	if err := svc.Stop(ctx); err != nil {
		t.Fatalf("svc.Stop: %v", err)
	}
	for _, app := range []string{"sonarr", "radarr"} {
		if addr, ok := svc.Addr(app); ok || addr != "" {
			t.Fatalf("after Stop Addr(%s) = (%q, %v), want (\"\", false)", app, addr, ok)
		}
	}
}

func runAddrUnknownApp(t *testing.T) {
	t.Helper()
	svc := newAddrTestService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("svc.Start: %v", err)
	}
	if addr, ok := svc.Addr("lidarr"); ok || addr != "" {
		t.Fatalf("Addr(lidarr) = (%q, %v), want (\"\", false)", addr, ok)
	}
}
