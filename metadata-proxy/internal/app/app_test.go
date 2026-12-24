// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"go.uber.org/fx"

	"github.com/golusoris/golusoris/httpx/server"
	"github.com/golusoris/golusoris/k8s/health"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/app"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
	"github.com/lusoris/SnatchArr/metadata-proxy/internal/proxy"
)

const (
	maxFunctionLines      = 60
	maxAdminStartAttempts = 3
	validTestAdminYAML    = "metadata_proxy:\n  mode: log\n  listeners:\n    - app: sonarr\n      port: 18081\n  allow_hosts:\n    - skyhook.sonarr.tv\n"
)

func reservePort(t *testing.T) int {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reservePort: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestModuleGraphValidates(t *testing.T) {
	t.Parallel()
	if err := fx.ValidateApp(fx.Supply(app.BuildInfo{Version: "test"}), app.Module); err != nil {
		t.Fatalf("fx.ValidateApp: %v", err)
	}
}

// writeTestAdminConfig writes yamlBody to a temporary config file for an admin server test.
func writeTestAdminConfig(t *testing.T, yamlBody string) string {
	t.Helper()
	cfgFile := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgFile, []byte(yamlBody), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return cfgFile
}

// newTestAdminFXApp builds an fx.App configured to bind the admin HTTP server at adminAddr.
func newTestAdminFXApp(cfgFile, adminAddr string) *fx.App {
	return fx.New(
		fx.NopLogger,
		fx.Supply(app.BuildInfo{Version: "test", Commit: "abc1234", Date: "2026-11-15"}),
		fx.Supply([]proxy.Option{proxy.WithBindHost("127.0.0.1"), proxy.WithEphemeralPorts()}),
		app.Module,
		fx.Supply(&config.CoreOptionsOverride{
			Files:        []string{cfgFile},
			DisableEnv:   true,
			DisableWatch: true,
		}),
		fx.Decorate(func(o server.Options) server.Options {
			o.Addr = adminAddr
			return o
		}),
		fx.Decorate(func(o health.Options) health.Options {
			o.Drain.Delay = 0
			return o
		}),
	)
}

// isAddrInUse recognizes Unix and Winsock address conflicts through wrapped errors.
func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, syscall.Errno(10048))
}

// TestIsAddrInUse covers wrapped platform errors, unrelated errors and nil.
func TestIsAddrInUse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"wrapped EADDRINUSE", fmt.Errorf("listen: %w", syscall.EADDRINUSE), true},
		{"wrapped Winsock", fmt.Errorf("listen: %w", syscall.Errno(10048)), true},
		{"other errno", fmt.Errorf("listen: %w", syscall.EACCES), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isAddrInUse(tc.err); got != tc.want {
				t.Fatalf("isAddrInUse(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

// startAdminAppRetry reserves an admin port and starts fxApp up to maxAdminStartAttempts times on EADDRINUSE.
func startAdminAppRetry(
	ctx context.Context,
	cfgFile string,
	reserve func() int,
) (*fx.App, string, []error, error) {
	var errs []error
	for range maxAdminStartAttempts {
		adminAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(reserve()))
		fxApp := newTestAdminFXApp(cfgFile, adminAddr)
		startCtx, startCancel := context.WithTimeout(ctx, 10*time.Second)
		err := fxApp.Start(startCtx)
		startCancel()
		if err == nil {
			return fxApp, adminAddr, errs, nil
		}
		errs = append(errs, err)
		if !isAddrInUse(err) {
			return nil, "", errs, err
		}
	}
	return nil, "", errs, errs[len(errs)-1]
}

// registerAdminStopCleanup registers a cleanup that stops the admin app and reports any Stop error via tb.Errorf.
func registerAdminStopCleanup(tb testing.TB, stop func(context.Context) error) {
	tb.Helper()
	tb.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := stop(stopCtx); err != nil {
			tb.Errorf("fxApp.Stop: %v", err)
		}
	})
}

// startTestAdminAppWithReserver starts the admin app using reserve and registers stop cleanup.
func startTestAdminAppWithReserver(t *testing.T, cfgFile string, reserve func() int) (string, []error) {
	t.Helper()
	fxApp, adminAddr, errs, err := startAdminAppRetry(t.Context(), cfgFile, reserve)
	if err != nil {
		t.Fatalf("fxApp.Start: %v", err)
	}
	registerAdminStopCleanup(t, fxApp.Stop)
	return adminAddr, errs
}

// startTestAdminApp starts a test admin app on a freshly reserved loopback port with EADDRINUSE retry.
func startTestAdminApp(t *testing.T) string {
	t.Helper()
	cfgFile := writeTestAdminConfig(t, validTestAdminYAML)
	adminAddr, _ := startTestAdminAppWithReserver(t, cfgFile, func() int { return reservePort(t) })
	return adminAddr
}

func TestAppLifecycleAndAdminProbes(t *testing.T) {
	t.Parallel()

	adminAddr := startTestAdminApp(t)
	client := &http.Client{Timeout: 5 * time.Second}
	for _, path := range []string{"/livez", "/readyz", "/startupz", "/metrics"} {
		wantBody := ""
		if path == "/metrics" {
			wantBody = "app_check_status"
		}
		assertAdminProbeOK(t, client, adminAddr, path, wantBody)
	}
}

// doAdminProbe issues GET path against adminAddr, closes the body even on read failure, and checks status and body.
func doAdminProbe(ctx context.Context, client *http.Client, adminAddr, path, wantBody string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+adminAddr+path, nil)
	if err != nil {
		return fmt.Errorf("new request %s: %w", path, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		return fmt.Errorf("GET %s body: %w", path, errors.Join(readErr, closeErr))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s status = %d, body = %s", path, resp.StatusCode, string(body))
	}
	if wantBody != "" && !strings.Contains(string(body), wantBody) {
		return fmt.Errorf("GET %s missing %q:\n%s", path, wantBody, string(body))
	}
	return nil
}

// assertAdminProbeOK fails t when doAdminProbe returns an error for path on adminAddr.
func assertAdminProbeOK(t *testing.T, client *http.Client, adminAddr, path, wantBody string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := doAdminProbe(ctx, client, adminAddr, path, wantBody); err != nil {
		t.Fatal(err)
	}
}

// holdTCPPort binds a loopback TCP listener kept open until test cleanup and returns its port.
func holdTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("holdTCPPort: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// TestStartTestAdminAppRetriesOnAddrInUse verifies EADDRINUSE detection through fx and bounded retry behavior.
func TestStartTestAdminAppRetriesOnAddrInUse(t *testing.T) {
	t.Parallel()

	t.Run("positive: occupied first port fails with EADDRINUSE through fx then succeeds on fresh port", func(t *testing.T) {
		t.Parallel()
		heldPort := holdTCPPort(t)
		cfgFile := writeTestAdminConfig(t, validTestAdminYAML)
		var calls int
		adminAddr, errs := startTestAdminAppWithReserver(t, cfgFile, func() int {
			calls++
			if calls == 1 {
				return heldPort
			}
			return reservePort(t)
		})
		if len(errs) != 1 || !isAddrInUse(errs[0]) {
			t.Fatalf("attempt errs = %v, want 1 EADDRINUSE error", errs)
		}
		assertAdminProbeOK(t, &http.Client{Timeout: 5 * time.Second}, adminAddr, "/livez", "")
	})

	t.Run("boundary: stops after 3 EADDRINUSE attempts", func(t *testing.T) {
		t.Parallel()
		heldPort := holdTCPPort(t)
		cfgFile := writeTestAdminConfig(t, validTestAdminYAML)
		var calls int
		_, _, errs, err := startAdminAppRetry(t.Context(), cfgFile, func() int {
			calls++
			return heldPort
		})
		if calls != maxAdminStartAttempts || len(errs) != maxAdminStartAttempts || !isAddrInUse(err) {
			t.Fatalf("calls=%d len(errs)=%d err=%v, want %d EADDRINUSE attempts", calls, len(errs), err, maxAdminStartAttempts)
		}
	})

	t.Run("negative: non-EADDRINUSE error fails at once without retry", assertAdminStartFailsAtOnce)
}

// assertAdminStartFailsAtOnce verifies that invalid configuration never triggers a bind retry.
func assertAdminStartFailsAtOnce(t *testing.T) {
	t.Helper()
	t.Parallel()
	badCfg := writeTestAdminConfig(t, "metadata_proxy:\n  mode: enforce\n  listeners:\n    - app: sonarr\n      port: 18081\n")
	var calls int
	_, _, errs, err := startAdminAppRetry(t.Context(), badCfg, func() int {
		calls++
		return reservePort(t)
	})
	if calls != 1 || len(errs) != 1 || err == nil || isAddrInUse(err) {
		t.Fatalf("calls=%d len(errs)=%d err=%v, want 1 non-EADDRINUSE failure", calls, len(errs), err)
	}
}

type errorRecordingTB struct {
	testing.TB
	cleanups []func()
	errors   []string
}

func (r *errorRecordingTB) Helper() {}

func (r *errorRecordingTB) Cleanup(fn func()) {
	r.cleanups = append(r.cleanups, fn)
}

func (r *errorRecordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// TestAdminStopCleanupReportsError verifies that cleanup surfaces fxApp.Stop errors via Errorf.
func TestAdminStopCleanupReportsError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		stopErr error
		wantMsg string
	}{
		{name: "positive: clean Stop reports no error"},
		{name: "negative: failing Stop reports error via Errorf", stopErr: errors.New("stop timeout"), wantMsg: "stop timeout"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &errorRecordingTB{TB: t}
			registerAdminStopCleanup(rec, func(context.Context) error { return tc.stopErr })
			for _, fn := range rec.cleanups {
				fn()
			}
			if tc.wantMsg == "" && len(rec.errors) != 0 {
				t.Fatalf("Errorf calls = %v, want none", rec.errors)
			}
			if tc.wantMsg != "" && (len(rec.errors) != 1 || !strings.Contains(rec.errors[0], tc.wantMsg)) {
				t.Fatalf("Errorf calls = %v, want 1 containing %q", rec.errors, tc.wantMsg)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type stubProbeBody struct {
	data     string
	offset   int
	readErr  error
	closeErr error
	closed   bool
}

func (b *stubProbeBody) Read(p []byte) (int, error) {
	if b.readErr != nil {
		return 0, b.readErr
	}
	if b.offset >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.offset:])
	b.offset += n
	return n, nil
}

func (b *stubProbeBody) Close() error {
	b.closed = true
	return b.closeErr
}

// TestAdminProbeBodyReadAndCloseErrors verifies body closure and error reporting on probe read or close failures.
func TestAdminProbeBodyReadAndCloseErrors(t *testing.T) {
	t.Parallel()

	errRead := errors.New("body read broken")
	errClose := errors.New("body close broken")

	cases := []struct {
		name     string
		readErr  error
		closeErr error
		wantErrs []error
	}{
		{name: "positive: clean read and close succeeds"},
		{name: "negative: read error still closes body and fails", readErr: errRead, wantErrs: []error{errRead}},
		{name: "negative: close error fails after successful read", closeErr: errClose, wantErrs: []error{errClose}},
		{name: "boundary: read and close errors both surface after close", readErr: errRead, closeErr: errClose, wantErrs: []error{errRead, errClose}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := &stubProbeBody{data: "ok-body", readErr: tc.readErr, closeErr: tc.closeErr}
			client := &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
				}),
			}
			err := doAdminProbe(t.Context(), client, "127.0.0.1:8080", "/livez", "ok-body")
			if !body.closed {
				t.Fatal("expected response body to be closed")
			}
			assertProbeErrors(t, err, tc.wantErrs)
		})
	}
}

// assertProbeErrors checks that got is nil when wantErrs is empty or matches every target via errors.Is.
func assertProbeErrors(t *testing.T, got error, wantErrs []error) {
	t.Helper()
	if len(wantErrs) == 0 {
		if got != nil {
			t.Fatalf("doAdminProbe unexpected error: %v", got)
		}
		return
	}
	for _, want := range wantErrs {
		if !errors.Is(got, want) {
			t.Fatalf("doAdminProbe error = %v, want errors.Is(_, %v)", got, want)
		}
	}
}

func TestAppRefusesInvalidConfigOnStart(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(cfgFile, []byte("metadata_proxy:\n  mode: enforce\n  listeners:\n    - app: sonarr\n      port: 18081\n"), 0o600); err != nil {
		t.Fatalf("write bad config: %v", err)
	}

	fxApp := fx.New(
		fx.NopLogger,
		app.Module,
		fx.Supply(&config.CoreOptionsOverride{
			Files:        []string{cfgFile},
			DisableEnv:   true,
			DisableWatch: true,
		}),
	)
	if err := fxApp.Err(); err == nil || !strings.Contains(err.Error(), config.ErrEmptyAllowHosts.Error()) {
		t.Fatalf("fxApp.Err() = %v, want %v", err, config.ErrEmptyAllowHosts)
	}
}

type appExplicitFileCase struct {
	name        string
	unsetEnv    bool
	mutateAfter func(t *testing.T, path string)
	wantMode    config.Mode
	wantErr     error
	wantStats   int
}

func TestAppExplicitConfigFileOnStart(t *testing.T) {
	cases := []appExplicitFileCase{
		{name: "positive: explicit file present and unchanged across load", wantMode: config.ModeEnforce, wantStats: 1},
		{
			name: "negative: explicit file removed between the stat and the read",
			mutateAfter: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Remove(path); err != nil {
					t.Errorf("remove %s: %v", path, err)
				}
			},
			wantErr:   os.ErrNotExist,
			wantStats: 1,
		},
		{
			name: "positive: a file renamed over it before the read: the bytes read load",
			mutateAfter: func(t *testing.T, path string) {
				t.Helper()
				rep := filepath.Join(filepath.Dir(path), "rep.yaml")
				if err := os.WriteFile(rep, []byte("metadata_proxy:\n  mode: log\n"), 0o600); err != nil {
					t.Errorf("write %s: %v", rep, err)
					return
				}
				if err := os.Rename(rep, path); err != nil {
					t.Errorf("rename %s -> %s: %v", rep, path, err)
				}
			},
			wantMode:  config.ModeLog,
			wantStats: 1,
		},
		{name: "boundary: ConfigFileEnv unset skips stat and keeps default optional", unsetEnv: true, wantMode: config.ModeLog, wantStats: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files, explicitFile, envVal := prepareAppExplicitFiles(t, tc)
			t.Setenv(config.ConfigFileEnv, envVal)
			if tc.unsetEnv {
				t.Setenv("APP_METADATA_PROXY_LISTENERS", "sonarr:18081")
				t.Setenv("APP_METADATA_PROXY_ALLOW_HOSTS", "skyhook.sonarr.tv")
			}
			runAppExplicitFileCase(t, tc, files, explicitFile)
		})
	}
}

func prepareAppExplicitFiles(t *testing.T, tc appExplicitFileCase) ([]string, string, string) {
	t.Helper()
	dir := t.TempDir()
	if tc.unsetEnv {
		return []string{filepath.Join(dir, "missing-default.yaml")}, "", ""
	}
	defaultFile := filepath.Join(dir, "default.yaml")
	defaultYAML := "metadata_proxy:\n  mode: log\n  listeners:\n    - app: sonarr\n      port: 18081\n  allow_hosts:\n    - skyhook.sonarr.tv\n"
	if err := os.WriteFile(defaultFile, []byte(defaultYAML), 0o600); err != nil {
		t.Fatalf("write default config: %v", err)
	}
	explicitFile := filepath.Join(dir, "explicit.yaml")
	if err := os.WriteFile(explicitFile, []byte("metadata_proxy:\n  mode: enforce\n"), 0o600); err != nil {
		t.Fatalf("write explicit config: %v", err)
	}
	return []string{defaultFile}, explicitFile, explicitFile
}

// runAppExplicitFileCase loads the fixture through fx while counting explicit-file stat calls.
func runAppExplicitFileCase(t *testing.T, tc appExplicitFileCase, files []string, explicitFile string) {
	t.Helper()
	var statCalls atomic.Int32
	var compiled *config.Compiled
	fxApp := fx.New(
		fx.NopLogger,
		app.Module,
		fx.Supply(&config.CoreOptionsOverride{
			Files:        files,
			DisableWatch: true,
			StatFunc: func(path string) (os.FileInfo, error) {
				if path != explicitFile {
					return os.Stat(path) // the loader stats the default file through the same seam; count the explicit file only
				}
				call := statCalls.Add(1)
				info, err := os.Stat(path)
				if err == nil && call == 1 && tc.mutateAfter != nil {
					tc.mutateAfter(t, path)
				}
				return info, err
			},
		}),
		fx.Populate(&compiled),
	)
	assertAppExplicitOutcome(t, tc, explicitFile, compiled, fxApp.Err(), int(statCalls.Load()))
}

// assertAppExplicitOutcome checks the load error or mode and the exact number of explicit-file stats.
func assertAppExplicitOutcome(t *testing.T, tc appExplicitFileCase, path string, compiled *config.Compiled, err error, stats int) {
	t.Helper()
	if tc.wantErr != nil {
		if !errors.Is(err, tc.wantErr) || !strings.Contains(err.Error(), path) {
			t.Fatalf("fxApp.Err() = %v, want %v mentioning %q", err, tc.wantErr, path)
		}
	} else {
		if err != nil {
			t.Fatalf("fxApp.Err() unexpected error: %v", err)
		}
		if compiled.Options.Mode != tc.wantMode {
			t.Fatalf("Mode = %q, want %q", compiled.Options.Mode, tc.wantMode)
		}
	}
	if stats != tc.wantStats {
		t.Fatalf("stat calls = %d, want %d", stats, tc.wantStats)
	}
}

func checkAppTestSource(filename string, src any) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return fmt.Errorf("parse %s: %w", filename, err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Name.Name == "itoa" {
			return errors.New("custom itoa helper declared; use strconv.Itoa")
		}
		lines := fset.Position(fn.End()).Line - fset.Position(fn.Pos()).Line + 1
		if lines > maxFunctionLines {
			return fmt.Errorf("function %s spans %d lines, max %d", fn.Name.Name, lines, maxFunctionLines)
		}
	}
	return nil
}

func TestAppTestFileConventions(t *testing.T) {
	t.Parallel()

	sixtyLineBody := "package p\nfunc f() {\n" + strings.Repeat("\t_ = 1\n", maxFunctionLines-2) + "}\n"
	sixtyOneLineBody := "package p\nfunc f() {\n" + strings.Repeat("\t_ = 1\n", maxFunctionLines-1) + "}\n"

	cases := []struct {
		name    string
		file    string
		src     any
		wantErr bool
	}{
		{name: "positive: app_test.go obeys function length and stdlib port formatting", file: "app_test.go"},
		{name: "negative: function exceeding 60 lines rejected", file: "long.go", src: sixtyOneLineBody, wantErr: true},
		{name: "negative: custom itoa helper rejected", file: "itoa.go", src: "package p\nfunc itoa(n int) string { return \"\" }\n", wantErr: true},
		{name: "boundary: function of exactly 60 lines accepted", file: "edge.go", src: sixtyLineBody},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkAppTestSource(tc.file, tc.src)
			if tc.wantErr && err == nil {
				t.Fatalf("checkAppTestSource(%s) = nil, want error", tc.file)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("checkAppTestSource(%s) = %v, want nil", tc.file, err)
			}
		})
	}
}
