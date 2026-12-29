// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/golusoris/golusoris/k8s/health"
	"github.com/golusoris/golusoris/observability/statuspage"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/metrics"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/proxy"
)

func startTLSEchoServer(t *testing.T) (int, *x509.CertPool, func()) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}},
	}
	rawLn, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tls echo: %v", err)
	}
	tlsLn := tls.NewListener(rawLn, tlsCfg)
	port := rawLn.Addr().(*net.TCPAddr).Port
	return port, pool, serveEcho(tlsLn)
}

// closeTLSAfterDrain sends the TLS close message, reads the close message of the server to EOF and
// then closes the connection. A close with that message still unread makes the kernel send a reset
// in place of a FIN, and the proxy counts a reset as a transfer error.
func closeTLSAfterDrain(t *testing.T, conn *tls.Conn) {
	t.Helper()
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set TLS close deadline: %v", err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatalf("send TLS close message: %v", err)
	}
	if n, err := io.Copy(io.Discard, conn); err != nil || n != 0 {
		t.Fatalf("drain TLS connection: %d bytes, err %v; want 0 bytes and EOF", n, err)
	}
}

func TestTLSEchoTunnelAndMetrics(t *testing.T) {
	t.Parallel()

	tlsPort, rootPool, cleanup := startTLSEchoServer(t)
	t.Cleanup(cleanup)

	opts := config.DefaultOptions()
	opts.Mode = config.ModeEnforce
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	opts.AllowHosts = []string{"localhost"}
	opts.Ports = []int{tlsPort}
	h := startHarness(t, opts, proxy.WithDialControl(proxy.AllowAllDialControl))

	target := fmt.Sprintf("localhost:%d", tlsPort)
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, rawConn, _ := dialRawProxy(t, h.addr, rawReq)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = rawConn.Close()
		t.Fatalf("CONNECT status = %d, want 200", resp.StatusCode)
	}

	tlsClient := tls.Client(rawConn, &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: "localhost",
		RootCAs:    rootPool,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := tlsClient.HandshakeContext(ctx); err != nil {
		_ = tlsClient.Close()
		t.Fatalf("TLS handshake over CONNECT tunnel: %v", err)
	}

	payload := "snatcharr-metadata-proxy-tls-roundtrip\n"
	if _, err := io.WriteString(tlsClient, payload); err != nil {
		_ = tlsClient.Close()
		t.Fatalf("write TLS payload: %v", err)
	}
	reply := make([]byte, len(payload))
	if _, err := io.ReadFull(tlsClient, reply); err != nil {
		_ = tlsClient.Close()
		t.Fatalf("read TLS echo: %v", err)
	}
	if string(reply) != payload {
		_ = tlsClient.Close()
		t.Fatalf("TLS echo = %q, want %q", string(reply), payload)
	}
	closeTLSAfterDrain(t, tlsClient)

	waitForTunnelCount(t, h.reg, 1)

	expectedTunnels := `# HELP metadata_proxy_tunnels_total Total CONNECT requests handled by the metadata proxy, partitioned by outcome.
# TYPE metadata_proxy_tunnels_total counter
metadata_proxy_tunnels_total{app="sonarr",host="localhost",mode="enforce",result="ok"} 1
`
	if err := testutil.GatherAndCompare(h.reg, strings.NewReader(expectedTunnels), metrics.MetricTunnelsTotal); err != nil {
		t.Fatalf("GatherAndCompare(%s): %v", metrics.MetricTunnelsTotal, err)
	}

	upBytes, downBytes := readByteCounters(t, h.reg)
	if upBytes < float64(len(payload)) || downBytes < float64(len(payload)) {
		t.Fatalf("byte counters up=%v down=%v, want both >= %d", upBytes, downBytes, len(payload))
	}
	expectedBytes := fmt.Sprintf(`# HELP metadata_proxy_tunnel_bytes_total Total bytes copied through established CONNECT tunnels.
# TYPE metadata_proxy_tunnel_bytes_total counter
metadata_proxy_tunnel_bytes_total{app="sonarr",direction="down",host="localhost"} %g
metadata_proxy_tunnel_bytes_total{app="sonarr",direction="up",host="localhost"} %g
`, downBytes, upBytes)
	if err := testutil.GatherAndCompare(h.reg, strings.NewReader(expectedBytes), metrics.MetricTunnelBytesTotal); err != nil {
		t.Fatalf("GatherAndCompare(%s): %v", metrics.MetricTunnelBytesTotal, err)
	}
}

func TestReadinessBeforeAndAfterBind(t *testing.T) {
	t.Parallel()

	opts := config.DefaultOptions()
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}, {App: "radarr", Port: 18082}}
	compiled, err := config.Compile(opts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	clk := clockwork.NewRealClock()
	rec, err := metrics.New(compiled, prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("metrics.New: %v", err)
	}
	svc, err := proxy.New(compiled, rec, clk, nil, proxy.WithBindHost("127.0.0.1"), proxy.WithEphemeralPorts())
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}

	reg := statuspage.NewRegistry(clk)
	reg.Register(svc.ReadinessCheck())
	handler := health.ReadyzHandler(reg)

	assertReadyStatus := func(want int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/readyz", nil)
		recW := httptest.NewRecorder()
		handler.ServeHTTP(recW, req)
		if recW.Code != want {
			t.Fatalf("/readyz status = %d, want %d (body=%q)", recW.Code, want, recW.Body.String())
		}
	}

	assertReadyStatus(http.StatusServiceUnavailable)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("svc.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = svc.Stop(stopCtx)
	})
	assertReadyStatus(http.StatusOK)

	if err := svc.Stop(ctx); err != nil {
		t.Fatalf("svc.Stop: %v", err)
	}
	assertReadyStatus(http.StatusServiceUnavailable)
}

type badCardinalityRegisterer struct {
	prometheus.Registerer
}

func (b badCardinalityRegisterer) Register(c prometheus.Collector) error {
	if _, ok := c.(*prometheus.CounterVec); ok {
		return prometheus.AlreadyRegisteredError{
			ExistingCollector: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "wrong_labels_total", Help: "test"}, nil),
			NewCollector:      c,
		}
	}
	return b.Registerer.Register(c)
}

func TestMetricErrorLoggedAtWarn(t *testing.T) {
	t.Parallel()

	opts := config.DefaultOptions()
	opts.Listeners = []config.Listener{{App: "sonarr", Port: 18081}}
	compiled, err := config.Compile(opts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	rec, err := metrics.New(compiled, badCardinalityRegisterer{Registerer: prometheus.NewRegistry()})
	if err != nil {
		t.Fatalf("metrics.New: %v", err)
	}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc, err := proxy.New(compiled, rec, clockwork.NewRealClock(), logger, proxy.WithBindHost("127.0.0.1"), proxy.WithEphemeralPorts())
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
		if stopErr := svc.Stop(stopCtx); stopErr != nil {
			t.Errorf("svc.Stop: %v", stopErr)
		}
	})

	addr, ok := svc.Addr("sonarr")
	if !ok {
		t.Fatal("missing bound addr for sonarr")
	}
	gotStatus := sendConnectStatus(t, addr, "malformed-without-port")
	if gotStatus != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", gotStatus)
	}

	logOut := logs.String()
	if !strings.Contains(logOut, `"level":"WARN"`) ||
		!strings.Contains(logOut, `"msg":"metadata-proxy: record metrics failed"`) ||
		!strings.Contains(logOut, `"result":"refused_target"`) {
		t.Fatalf("expected WARN log with result label on metric failure, got:\n%s", logOut)
	}
}
