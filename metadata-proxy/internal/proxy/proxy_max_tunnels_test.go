// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/proxy"
)

func TestMaxTunnelsBoundary(t *testing.T) {
	t.Parallel()

	echoPort, cleanup := startEchoListener(t)
	t.Cleanup(cleanup)

	const capTunnels = 2
	opts := config.DefaultOptions()
	opts.Mode = config.ModeLog
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"localhost"}
	opts.Ports = []int{echoPort}
	opts.MaxTunnels = capTunnels
	h := startHarness(t, opts, proxy.WithDialControl(proxy.AllowAllDialControl))

	target := fmt.Sprintf("localhost:%d", echoPort)
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)

	openConns := openBoundaryTunnels(t, h.addr, rawReq, capTunnels)

	if got := sendConnectStatus(t, h.addr, target); got != http.StatusServiceUnavailable {
		t.Fatalf("N+1 tunnel status = %d, want 503", got)
	}

	_ = openConns[0].Close()
	waitForSlotRelease(t, h.addr, target)

	waitForTunnelCount(t, h.reg, 2) // 1 refused_limit + 1 ok series
}

func openBoundaryTunnels(t *testing.T, proxyAddr, rawReq string, count int) []net.Conn {
	t.Helper()
	conns, err := dialBoundaryTunnels(t.Context(), proxyAddr, rawReq, count, t.Cleanup)
	if err != nil {
		t.Fatal(err)
	}
	return conns
}

func dialBoundaryTunnels(
	ctx context.Context,
	proxyAddr, rawReq string,
	count int,
	registerCleanup func(func()),
) ([]net.Conn, error) {
	openConns := make([]net.Conn, 0, count)
	registerCleanup(func() {
		for _, c := range openConns {
			_ = c.Close()
		}
	})
	for i := range count {
		conn, status, err := dialOneBoundaryTunnel(ctx, proxyAddr, rawReq)
		if err != nil {
			return openConns, fmt.Errorf("tunnel %d: %w", i+1, err)
		}
		if status != http.StatusOK {
			_ = conn.Close()
			return openConns, fmt.Errorf("tunnel %d status = %d, want 200", i+1, status)
		}
		openConns = append(openConns, conn)
	}
	return openConns, nil
}

func dialOneBoundaryTunnel(ctx context.Context, proxyAddr, rawReq string) (net.Conn, int, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", proxyAddr)
	if err != nil {
		return nil, 0, fmt.Errorf("dial proxy %s: %w", proxyAddr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err = io.WriteString(conn, rawReq); err != nil {
		_ = conn.Close()
		return nil, 0, fmt.Errorf("write CONNECT: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, 0, fmt.Errorf("read CONNECT response: %w", err)
	}
	_ = resp.Body.Close()
	return conn, resp.StatusCode, nil
}

func waitForSlotRelease(t *testing.T, proxyAddr, target string) {
	t.Helper()
	const (
		maxAdmitAttempts = 100
		admitRetryTick   = 20 * time.Millisecond
	)
	admitTicker := time.NewTicker(admitRetryTick)
	defer admitTicker.Stop()

	lastStatus := 0
	for attempt := range maxAdmitAttempts {
		lastStatus = sendConnectStatus(t, proxyAddr, target)
		if lastStatus == http.StatusOK {
			return
		}
		if lastStatus != http.StatusServiceUnavailable {
			t.Fatalf("attempt %d: tunnel status after slot release = %d, want 200 or 503", attempt+1, lastStatus)
		}
		if attempt+1 < maxAdmitAttempts {
			select {
			case <-t.Context().Done():
				t.Fatalf("context done at attempt %d (last status = %d): %v", attempt+1, lastStatus, t.Context().Err())
			case <-admitTicker.C:
			}
		}
	}
	t.Fatalf("exhausted %d attempts waiting for slot release; last status = %d", maxAdmitAttempts, lastStatus)
}

func TestBoundaryTunnelCleanupOnPartialFailure(t *testing.T) {
	t.Parallel()

	echoPort, cleanup := startEchoListener(t)
	t.Cleanup(cleanup)

	cases := []struct {
		name       string
		maxTunnels int
		requestCnt int
		wantErr    bool
	}{
		{name: "positive: full batch within cap registers cleanup", maxTunnels: 2, requestCnt: 2},
		{name: "negative: second tunnel hitting 503 still cleans up first client socket", maxTunnels: 1, requestCnt: 2, wantErr: true},
		{name: "boundary: zero tunnels requested is a safe no-op", maxTunnels: 1, requestCnt: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runBoundaryCleanupCase(t, echoPort, tc.maxTunnels, tc.requestCnt, tc.wantErr)
		})
	}
}

func runBoundaryCleanupCase(t *testing.T, echoPort, maxTunnels, requestCnt int, wantErr bool) {
	t.Helper()
	opts := config.DefaultOptions()
	opts.Mode = config.ModeLog
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"localhost"}
	opts.Ports = []int{echoPort}
	opts.MaxTunnels = maxTunnels
	h := startHarness(t, opts, proxy.WithDialControl(proxy.AllowAllDialControl))

	target := fmt.Sprintf("localhost:%d", echoPort)
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)

	var cleanups []func()
	recordCleanup := func(fn func()) { cleanups = append(cleanups, fn) }
	t.Cleanup(func() {
		for _, fn := range cleanups {
			fn()
		}
	})

	opened, err := dialBoundaryTunnels(t.Context(), h.addr, rawReq, requestCnt, recordCleanup)
	t.Cleanup(func() {
		for _, c := range opened {
			_ = c.Close()
		}
	})
	if wantErr && err == nil {
		t.Fatal("expected partial-batch error when exceeding MaxTunnels, got nil")
	}
	if !wantErr && err != nil {
		t.Fatalf("unexpected batch error: %v", err)
	}
	for _, fn := range cleanups {
		fn()
	}
	for i, c := range opened {
		if _, writeErr := c.Write([]byte("x")); !errors.Is(writeErr, net.ErrClosed) {
			t.Fatalf("client socket %d remained open after registered cleanups ran: writeErr=%v, want net.ErrClosed", i+1, writeErr)
		}
	}
	waitForSlotRelease(t, h.addr, target)
}
