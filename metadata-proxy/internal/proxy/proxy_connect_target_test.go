// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/metrics"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/proxy"
)

func TestConnectDialsHostnamesAsRootedNames(t *testing.T) {
	t.Parallel()

	echoPort, cleanup := startEchoListener(t)
	t.Cleanup(cleanup)
	portStr := strconv.Itoa(echoPort)

	cases := []struct {
		name           string
		target         string
		mode           config.Mode
		wantStatus     int
		wantDialTarget string
		wantHostLog    string
	}{
		{
			name:           "positive: rooted FQDN keeps trailing dot in dial address and normalizes policy/metric host",
			target:         "SKYHOOK.SONARR.TV.:" + portStr,
			wantStatus:     http.StatusOK,
			wantDialTarget: "skyhook.sonarr.tv.:" + portStr,
			wantHostLog:    "skyhook.sonarr.tv",
		},
		{
			name:           "positive: unrooted FQDN dials with trailing dot",
			target:         "skyhook.sonarr.tv:" + portStr,
			wantStatus:     http.StatusOK,
			wantDialTarget: "skyhook.sonarr.tv.:" + portStr,
			wantHostLog:    "skyhook.sonarr.tv",
		},
		{
			name:           "positive: log mode unrooted FQDN dials with trailing dot",
			target:         "skyhook.sonarr.tv:" + portStr,
			mode:           config.ModeLog,
			wantStatus:     http.StatusOK,
			wantDialTarget: "skyhook.sonarr.tv.:" + portStr,
			wantHostLog:    "skyhook.sonarr.tv",
		},
		{
			name:           "boundary: IPv4 literal dials unchanged",
			target:         "127.0.0.1:" + portStr,
			mode:           config.ModeLog,
			wantStatus:     http.StatusOK,
			wantDialTarget: "127.0.0.1:" + portStr,
			wantHostLog:    "other",
		},
		{
			name:           "boundary: IPv6 literal dials unchanged",
			target:         "[2001:db8::1]:" + portStr,
			mode:           config.ModeLog,
			wantStatus:     http.StatusOK,
			wantDialTarget: "[2001:db8::1]:" + portStr,
			wantHostLog:    "other",
		},
		{
			name:       "negative: rooted refused host rejected before dial",
			target:     "indexer.secret.example.:" + portStr,
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mode := tc.mode
			if mode == "" {
				mode = config.ModeEnforce
			}
			runRootDotDialCase(t, echoPort, tc.target, mode, tc.wantStatus, tc.wantDialTarget, tc.wantHostLog)
		})
	}
}

func runRootDotDialCase(t *testing.T, echoPort int, target string, mode config.Mode, wantStatus int, wantDial, wantHost string) {
	t.Helper()
	var dialed atomic.Value
	var dialCount atomic.Int32
	echoAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(echoPort))

	dialHook := func(ctx context.Context, targetAddr string) (net.Conn, int, string, error) {
		dialCount.Add(1)
		dialed.Store(targetAddr)
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", echoAddr)
		if err != nil {
			return nil, http.StatusBadGateway, metrics.ResultDialError, err
		}
		return conn, http.StatusOK, metrics.ResultOK, nil
	}

	opts := config.DefaultOptions()
	opts.Mode = mode
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"skyhook.sonarr.tv"}
	opts.RefuseHosts = []string{"indexer.secret.example"}
	opts.Ports = []int{echoPort}
	h := startHarness(t, opts, proxy.WithDialForTest(dialHook))

	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, conn, br := dialRawProxy(t, h.addr, rawReq)
	t.Cleanup(func() {
		_ = resp.Body.Close()
		_ = conn.Close()
	})
	if resp.StatusCode != wantStatus {
		t.Fatalf("CONNECT %s status = %d, want %d", target, resp.StatusCode, wantStatus)
	}
	if wantDial == "" {
		if got := dialCount.Load(); got != 0 {
			t.Fatalf("dial count = %d, want 0", got)
		}
		return
	}
	assertRootDotTunnelOutcome(t, h, conn, br, &dialed, wantDial, wantHost, mode)
}

func assertRootDotTunnelOutcome(
	t *testing.T,
	h *proxyHarness,
	conn net.Conn,
	br *bufio.Reader,
	dialed *atomic.Value,
	wantDial, wantHost string,
	mode config.Mode,
) {
	t.Helper()
	if _, err := io.WriteString(conn, "ping\n"); err != nil {
		t.Fatalf("write tunnel: %v", err)
	}
	line, err := br.ReadString('\n')
	if err != nil || line != "ping\n" {
		t.Fatalf("echo = %q (err=%v), want %q", line, err, "ping\n")
	}
	_ = conn.Close()

	if gotDial, _ := dialed.Load().(string); gotDial != wantDial {
		t.Fatalf("dialed targetAddr = %q, want %q", gotDial, wantDial)
	}
	waitForTunnelCount(t, h.reg, 1)
	wantSeries := fmt.Sprintf(`# HELP metadata_proxy_tunnels_total Total CONNECT requests handled by the metadata proxy, partitioned by outcome.
# TYPE metadata_proxy_tunnels_total counter
metadata_proxy_tunnels_total{app="sonarr",host=%q,mode=%q,result="ok"} 1
`, wantHost, mode)
	if err := testutil.GatherAndCompare(h.reg, strings.NewReader(wantSeries), metrics.MetricTunnelsTotal); err != nil {
		t.Fatalf("GatherAndCompare: %v", err)
	}
}

func TestConnectRequiresAuthorityForm(t *testing.T) {
	t.Parallel()

	echoPort, cleanup := startEchoListener(t)
	t.Cleanup(cleanup)
	portStr := strconv.Itoa(echoPort)

	cases := []struct {
		name       string
		target     string
		hostHdr    string
		wantStatus int
		wantResult string
	}{
		{
			name:       "positive: authority-form CONNECT tunnels",
			target:     "localhost:" + portStr,
			hostHdr:    "localhost:" + portStr,
			wantStatus: http.StatusOK,
			wantResult: metrics.ResultOK,
		},
		{
			name:       "boundary: authority-form uses request-target over mismatched Host header",
			target:     "localhost:" + portStr,
			hostHdr:    "refused.example:" + portStr,
			wantStatus: http.StatusOK,
			wantResult: metrics.ResultOK,
		},
		{
			name:       "negative: net/rpc path-form CONNECT with allowed Host header rejected as 400",
			target:     "/_goRPC_",
			hostHdr:    "localhost:" + portStr,
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
		{
			name:       "negative: path-form CONNECT with refused Host header rejected as 400 before policy",
			target:     "/_goRPC_",
			hostHdr:    "refused.example:" + portStr,
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
		{
			name:       "negative: network-path //host:port CONNECT rejected as 400",
			target:     "//localhost:" + portStr,
			hostHdr:    "localhost:" + portStr,
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
		{
			name:       "negative: authority with path and query rejected as 400 without leaking query",
			target:     "localhost:" + portStr + "/rpc?apikey=SECRET_CONNECT_QUERY_88",
			hostHdr:    "localhost:" + portStr,
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runAuthorityFormCase(t, echoPort, tc.target, tc.hostHdr, tc.wantStatus, tc.wantResult)
		})
	}
}

func runAuthorityFormCase(t *testing.T, echoPort int, target, hostHdr string, wantStatus int, wantResult string) {
	t.Helper()
	var dialCalls atomic.Int32
	ctrl := func(string, string, syscall.RawConn) error {
		dialCalls.Add(1)
		return nil
	}

	opts := config.DefaultOptions()
	opts.Mode = config.ModeEnforce
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"localhost"}
	opts.RefuseHosts = []string{"refused.example"}
	opts.Ports = []int{echoPort}
	h := startHarness(t, opts, proxy.WithDialControl(ctrl))

	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, hostHdr)
	resp, conn, _ := dialRawProxy(t, h.addr, rawReq)
	_ = resp.Body.Close()
	_ = conn.Close()

	if resp.StatusCode != wantStatus {
		t.Fatalf("CONNECT %q (Host: %q) status = %d, want %d", target, hostHdr, resp.StatusCode, wantStatus)
	}
	if wantStatus != http.StatusOK && dialCalls.Load() != 0 {
		t.Fatalf("expected 0 dials on rejected CONNECT %q, got %d", target, dialCalls.Load())
	}
	waitForTunnelCount(t, h.reg, 1)
	logOut := waitForLogSubstring(t, h.logs, `"result":"`+wantResult+`"`)
	if strings.Contains(logOut, "SECRET_CONNECT_QUERY_88") {
		t.Fatalf("logs leaked query secret:\n%s", logOut)
	}
}

func TestConnectTrailingDotNormalization(t *testing.T) {
	t.Parallel()

	echoPort, cleanup := startEchoListener(t)
	t.Cleanup(cleanup)
	portStr := strconv.Itoa(echoPort)

	cases := []struct {
		name       string
		target     string
		wantStatus int
		wantResult string
	}{
		{
			name:       "positive: single trailing dot on allowed host accepted",
			target:     "localhost.:" + portStr,
			wantStatus: http.StatusOK,
			wantResult: metrics.ResultOK,
		},
		{
			name:       "negative: double trailing dot on allowed host rejected with 400 refused_target",
			target:     "localhost..:" + portStr,
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
		{
			name:       "negative: double trailing dot on refused host rejected with 400 refused_target instead of 403",
			target:     "refused.example..:" + portStr,
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
		{
			name:       "boundary: bare single dot host rejected with 400 refused_target",
			target:     ".:" + portStr,
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
		{
			name:       "boundary: bare double dot host rejected with 400 refused_target",
			target:     "..:" + portStr,
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runTrailingDotCase(t, echoPort, tc.target, tc.wantStatus, tc.wantResult)
		})
	}
}

func runTrailingDotCase(t *testing.T, echoPort int, target string, wantStatus int, wantResult string) {
	t.Helper()
	var dialCalls atomic.Int32
	echoAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(echoPort))
	dialHook := func(ctx context.Context, _ string) (net.Conn, int, string, error) {
		dialCalls.Add(1)
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", echoAddr)
		if err != nil {
			return nil, http.StatusBadGateway, metrics.ResultDialError, err
		}
		return conn, http.StatusOK, metrics.ResultOK, nil
	}

	opts := config.DefaultOptions()
	opts.Mode = config.ModeEnforce
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"localhost"}
	opts.RefuseHosts = []string{"refused.example"}
	opts.Ports = []int{echoPort}
	h := startHarness(t, opts, proxy.WithDialForTest(dialHook))

	got := sendConnectStatus(t, h.addr, target)
	if got != wantStatus {
		t.Fatalf("CONNECT %q status = %d, want %d", target, got, wantStatus)
	}
	if wantStatus != http.StatusOK && dialCalls.Load() != 0 {
		t.Fatalf("CONNECT %q dialed %d times, want 0", target, dialCalls.Load())
	}
	waitForTunnelCount(t, h.reg, 1)
	_ = waitForLogSubstring(t, h.logs, `"result":"`+wantResult+`"`)
}
