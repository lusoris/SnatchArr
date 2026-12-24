// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/metrics"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/proxy"
)

const (
	maxTestConns     = 1024
	echoConnDeadline = 5 * time.Second
	metricPollWait   = 5 * time.Second
	metricPollTick   = 5 * time.Millisecond
	metricPollChecks = int(metricPollWait / metricPollTick)
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type proxyHarness struct {
	svc  *proxy.Service
	reg  *prometheus.Registry
	logs *syncBuffer
	addr string
}

func startHarness(t *testing.T, opts config.Options, proxyOpts ...proxy.Option) *proxyHarness {
	t.Helper()
	compiled, err := config.Compile(opts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	promReg := prometheus.NewRegistry()
	rec, err := metrics.New(compiled, promReg)
	if err != nil {
		t.Fatalf("metrics.New: %v", err)
	}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	allOpts := append([]proxy.Option{proxy.WithBindHost("127.0.0.1"), proxy.WithEphemeralPorts()}, proxyOpts...)
	svc, err := proxy.New(compiled, rec, clockwork.NewRealClock(), logger, allOpts...)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("svc.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := svc.Stop(stopCtx); err != nil {
			t.Errorf("svc.Stop cleanup: %v", err)
		}
	})

	addr, ok := svc.Addr(opts.Listeners[0].App)
	if !ok {
		t.Fatalf("missing bound addr for %s", opts.Listeners[0].App)
	}
	return &proxyHarness{svc: svc, reg: promReg, logs: logs, addr: addr}
}

// dialRawProxyErr dials proxyAddr, writes rawReq, and reads the HTTP response without calling testing.T methods.
func dialRawProxyErr(ctx context.Context, proxyAddr, rawReq string) (*http.Response, net.Conn, *bufio.Reader, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", proxyAddr)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("dial proxy %s: %w", proxyAddr, err)
	}
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		_ = conn.Close()
		return nil, nil, nil, fmt.Errorf("set proxy deadline: %w", err)
	}
	if _, writeErr := io.WriteString(conn, rawReq); writeErr != nil {
		_ = conn.Close()
		return nil, nil, nil, fmt.Errorf("write raw request: %w", writeErr)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, nil, nil, fmt.Errorf("read proxy response: %w", err)
	}
	return resp, conn, br, nil
}

// dialRawProxy wraps dialRawProxyErr and fails t on error.
func dialRawProxy(t *testing.T, proxyAddr, rawReq string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	resp, conn, br, err := dialRawProxyErr(t.Context(), proxyAddr, rawReq)
	if err != nil {
		t.Fatal(err)
	}
	return resp, conn, br
}

// sendConnectStatusErr sends a CONNECT request for target via proxyAddr and returns the status code or an error.
func sendConnectStatusErr(ctx context.Context, proxyAddr, target string) (int, error) {
	req := fmt.Sprintf(
		"CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic c2VjcmV0\r\n\r\n",
		target, target,
	)
	resp, conn, _, err := dialRawProxyErr(ctx, proxyAddr, req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	defer conn.Close()
	return resp.StatusCode, nil
}

// sendConnectStatus wraps sendConnectStatusErr and fails t on error.
func sendConnectStatus(t *testing.T, proxyAddr, target string) int {
	t.Helper()
	status, err := sendConnectStatusErr(t.Context(), proxyAddr, target)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestPlainHTTPMethodNotAllowed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		method    string
		targetURI string
		secret    string
	}{
		{
			name:      "negative: GET with absolute URI and indexer apikey query",
			method:    http.MethodGet,
			targetURI: "http://indexer.secret.example/api?t=search&apikey=SECRET_INDEXER_KEY_42",
			secret:    "SECRET_INDEXER_KEY_42",
		},
		{
			name:      "negative: POST with absolute URI and grab token",
			method:    http.MethodPost,
			targetURI: "http://dlclient.secret.example/jsonrpc?token=SECRET_DL_TOKEN_99",
			secret:    "SECRET_DL_TOKEN_99",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := config.DefaultOptions()
			opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
			h := startHarness(t, opts)

			rawReq := fmt.Sprintf(
				"%s %s HTTP/1.1\r\nHost: indexer.secret.example\r\nProxy-Authorization: Basic dXNlcjpwYXNz\r\nContent-Length: 0\r\n\r\n",
				tc.method, tc.targetURI,
			)
			resp, conn, _ := dialRawProxy(t, h.addr, rawReq)
			_ = resp.Body.Close()
			_ = conn.Close()

			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusMethodNotAllowed)
			}
			if gotAllow := resp.Header.Get("Allow"); gotAllow != http.MethodConnect {
				t.Fatalf("Allow header = %q, want %q", gotAllow, http.MethodConnect)
			}

			logOut := h.logs.String()
			for _, forbidden := range []string{tc.secret, tc.targetURI, "indexer.secret.example", "dlclient.secret.example", "apikey", "dXNlcjpwYXNz"} {
				if strings.Contains(logOut, forbidden) {
					t.Fatalf("405 log leaked %q in log output:\n%s", forbidden, logOut)
				}
			}
			if !strings.Contains(logOut, `"method":"`+tc.method+`"`) || !strings.Contains(logOut, `"app":"sonarr"`) {
				t.Fatalf("expected app and method in 405 log, got:\n%s", logOut)
			}
		})
	}
}

func serveEcho(ln net.Listener) func() {
	var (
		mu     sync.Mutex
		closed bool
		conns  = make(map[net.Conn]struct{})
		wg     sync.WaitGroup
		once   sync.Once
	)
	wg.Go(func() {
		for range maxTestConns {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(echoConnDeadline))
			mu.Lock()
			if closed {
				mu.Unlock()
				_ = conn.Close()
				return
			}
			conns[conn] = struct{}{}
			mu.Unlock()
			wg.Go(func() {
				defer func() {
					mu.Lock()
					delete(conns, conn)
					mu.Unlock()
					_ = conn.Close()
				}()
				_, _ = io.Copy(conn, conn)
			})
		}
	})
	return func() {
		once.Do(func() {
			_ = ln.Close()
			mu.Lock()
			closed = true
			active := make([]net.Conn, 0, len(conns))
			for c := range conns {
				active = append(active, c)
			}
			mu.Unlock()
			for _, c := range active {
				_ = c.Close()
			}
			wg.Wait()
		})
	}
}

func startEchoListener(t *testing.T) (int, func()) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		t.Fatalf("unexpected listener addr %T", ln.Addr())
	}
	return tcpAddr.Port, serveEcho(ln)
}

func TestPolicyRefusals(t *testing.T) {
	t.Parallel()

	echoPort, cleanup := startEchoListener(t)
	t.Cleanup(cleanup)
	echoPortStr := strconv.Itoa(echoPort)

	cases := []struct {
		name       string
		mode       config.Mode
		allowHosts []string
		refuse     []string
		ports      []int
		target     string
		wantStatus int
		wantResult string
	}{
		{
			name:       "negative: refuse_hosts exact match refused in log mode before dial",
			mode:       config.ModeLog,
			allowHosts: []string{"localhost"},
			refuse:     []string{"localhost"},
			ports:      []int{echoPort},
			target:     "localhost:" + echoPortStr,
			wantStatus: http.StatusForbidden,
			wantResult: metrics.ResultRefusedHost,
		},
		{
			name:       "negative: refuse_hosts leading-dot suffix match refused before dial",
			mode:       config.ModeLog,
			allowHosts: []string{".tracker.example"},
			refuse:     []string{".tracker.example"},
			ports:      []int{echoPort},
			target:     "api.tracker.example:" + echoPortStr,
			wantStatus: http.StatusForbidden,
			wantResult: metrics.ResultRefusedHost,
		},
		{
			name:       "negative: port outside configured ports refused",
			mode:       config.ModeLog,
			allowHosts: []string{"localhost"},
			ports:      []int{443},
			target:     "localhost:" + echoPortStr,
			wantStatus: http.StatusForbidden,
			wantResult: metrics.ResultRefusedPort,
		},
		{
			name:       "negative: enforce mode refuses host outside allow_hosts",
			mode:       config.ModeEnforce,
			allowHosts: []string{"skyhook.sonarr.tv"},
			ports:      []int{echoPort},
			target:     "localhost:" + echoPortStr,
			wantStatus: http.StatusForbidden,
			wantResult: metrics.ResultRefusedHost,
		},
		{
			name:       "boundary: malformed CONNECT target without port",
			mode:       config.ModeLog,
			allowHosts: []string{"skyhook.sonarr.tv"},
			ports:      []int{443},
			target:     "skyhook.sonarr.tv",
			wantStatus: http.StatusBadRequest,
			wantResult: metrics.ResultRefusedTarget,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var dialCalls atomic.Int32
			countingCtrl := func(string, string, syscall.RawConn) error {
				dialCalls.Add(1)
				return nil
			}

			opts := config.DefaultOptions()
			opts.Mode = tc.mode
			opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
			opts.AllowHosts = tc.allowHosts
			opts.RefuseHosts = tc.refuse
			opts.Ports = tc.ports
			h := startHarness(t, opts, proxy.WithDialControl(countingCtrl))

			gotStatus := sendConnectStatus(t, h.addr, tc.target)
			if gotStatus != tc.wantStatus {
				t.Fatalf("CONNECT %s status = %d, want %d", tc.target, gotStatus, tc.wantStatus)
			}
			if gotDials := dialCalls.Load(); gotDials != 0 {
				t.Fatalf("expected 0 dial attempts on policy refusal, got %d", gotDials)
			}
			if !strings.Contains(h.logs.String(), `"result":"`+tc.wantResult+`"`) {
				t.Fatalf("expected result %q in logs, got:\n%s", tc.wantResult, h.logs.String())
			}
		})
	}
}

func TestDefaultGuardRefusals(t *testing.T) {
	t.Parallel()

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":0")
	if err != nil {
		t.Fatalf("listen dual-stack: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for range maxTestConns {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	portStr := strconv.Itoa(port)

	opts := config.DefaultOptions()
	opts.Mode = config.ModeLog
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.Ports = []int{443, port}
	opts.DeniedPrefixes = []string{"10.96.0.0/12", "100.128.0.0/16", "2c0f:fff0::/32"}
	opts.DialTimeout = 50 * time.Millisecond
	h := startHarness(t, opts)

	targets := []struct {
		name   string
		target string
	}{
		{"negative: IPv4 loopback 127.0.0.1", "127.0.0.1:" + portStr},
		{"negative: IPv6 loopback ::1", "[::1]:" + portStr},
		{"negative: link-local metadata 169.254.169.254", "169.254.169.254:443"},
		{"negative: cluster Service IP 10.96.0.1", "10.96.0.1:443"},
		{"negative: extra IPv4 denied_prefixes 100.128.0.7", "100.128.0.7:443"},
		{"negative: extra IPv6 denied_prefixes 2c0f:fff0::7", "[2c0f:fff0::7]:443"},
		{"negative: hostname resolving to loopback (localhost)", "localhost:" + portStr},
	}

	for _, tc := range targets {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := sendConnectStatus(t, h.addr, tc.target)
			if got != http.StatusForbidden {
				t.Fatalf("default guard CONNECT %s status = %d, want %d", tc.target, got, http.StatusForbidden)
			}
		})
	}
}

func TestLogModeOutsideAllowHostsTunnelsAndWarns(t *testing.T) {
	t.Parallel()

	echoPort, cleanup := startEchoListener(t)
	t.Cleanup(cleanup)

	opts := config.DefaultOptions()
	opts.Mode = config.ModeLog
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"skyhook.sonarr.tv"}
	opts.Ports = []int{echoPort}
	h := startHarness(t, opts, proxy.WithDialControl(proxy.AllowAllDialControl))

	target := fmt.Sprintf("localhost:%d", echoPort)
	rawReq := fmt.Sprintf(
		"CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic c2VjcmV0\r\n\r\n",
		target, target,
	)
	resp, conn, br := dialRawProxy(t, h.addr, rawReq)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	msg := "ping-over-log-mode\n"
	if _, err := io.WriteString(conn, msg); err != nil {
		_ = conn.Close()
		t.Fatalf("write tunnel: %v", err)
	}
	gotLine, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read tunnel echo: %v", err)
	}
	_ = conn.Close()
	if gotLine != msg {
		t.Fatalf("echoed %q, want %q", gotLine, msg)
	}

	waitForTunnelCount(t, h.reg, 1)

	logOut := h.logs.String()
	if !strings.Contains(logOut, `"level":"WARN"`) ||
		!strings.Contains(logOut, `"msg":"metadata-proxy: host outside allow_hosts"`) ||
		!strings.Contains(logOut, `"app":"sonarr"`) ||
		!strings.Contains(logOut, `"host":"localhost"`) {
		t.Fatalf("expected WARN line for unlisted host with app and host, got:\n%s", logOut)
	}
	if strings.Contains(logOut, "c2VjcmV0") {
		t.Fatalf("Proxy-Authorization leaked into logs:\n%s", logOut)
	}
}

func readByteCounters(t *testing.T, reg *prometheus.Registry) (float64, float64) {
	t.Helper()
	fams, err := reg.Gather()
	if err != nil {
		t.Fatalf("reg.Gather: %v", err)
	}
	var up, down float64
	for _, fam := range fams {
		if fam.GetName() != metrics.MetricTunnelBytesTotal {
			continue
		}
		for _, m := range fam.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "direction" && lp.GetValue() == metrics.DirectionUp {
					up = m.GetCounter().GetValue()
				}
				if lp.GetName() == "direction" && lp.GetValue() == metrics.DirectionDown {
					down = m.GetCounter().GetValue()
				}
			}
		}
	}
	return up, down
}

// countDurationSeriesWithSamples counts duration histogram series in reg with sample_count > 0.
func countDurationSeriesWithSamples(t *testing.T, reg *prometheus.Registry) int {
	t.Helper()
	fams, err := reg.Gather()
	if err != nil {
		t.Fatalf("reg.Gather: %v", err)
	}
	count := 0
	for _, fam := range fams {
		if fam.GetName() != metrics.MetricTunnelDurationSeconds {
			continue
		}
		for _, m := range fam.GetMetric() {
			if m.GetHistogram().GetSampleCount() > 0 {
				count++
			}
		}
	}
	return count
}

// readDurationResultCount returns sample_count of metadata_proxy_tunnel_duration_seconds for wantResult.
func readDurationResultCount(t *testing.T, reg *prometheus.Registry, wantResult string) uint64 {
	t.Helper()
	fams, err := reg.Gather()
	if err != nil {
		t.Fatalf("reg.Gather: %v", err)
	}
	for _, fam := range fams {
		if fam.GetName() != metrics.MetricTunnelDurationSeconds {
			continue
		}
		for _, m := range fam.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "result" && lp.GetValue() == wantResult {
					return m.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	return 0
}

// waitForTunnelCount polls reg until both tunnel counter and duration histogram record at least want series.
func waitForTunnelCount(t *testing.T, reg *prometheus.Registry, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), metricPollWait)
	defer cancel()

	ticker := time.NewTicker(metricPollTick)
	defer ticker.Stop()
	for range metricPollChecks {
		if testutil.CollectAndCount(reg, metrics.MetricTunnelsTotal) >= want &&
			countDurationSeriesWithSamples(t, reg) >= want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %d tunnel and duration metric series", want)
		case <-ticker.C:
		}
	}
	t.Fatalf("exhausted %d checks waiting for %d tunnel and duration metric series", metricPollChecks, want)
}

func waitForLogSubstring(t *testing.T, logs *syncBuffer, want string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), metricPollWait)
	defer cancel()

	ticker := time.NewTicker(metricPollTick)
	defer ticker.Stop()
	for range metricPollChecks {
		if out := logs.String(); strings.Contains(out, want) {
			return out
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for log %q in:\n%s", want, logs.String())
		case <-ticker.C:
		}
	}
	t.Fatalf("exhausted %d checks waiting for log %q in:\n%s", metricPollChecks, want, logs.String())
	return ""
}
