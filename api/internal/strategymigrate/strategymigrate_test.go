// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package strategymigrate

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"
)

const (
	testNS    = "media"
	testName  = "snatcharr-api"
	testToken = "sa-token"
	testPath  = "/apis/apps/v1/namespaces/media/deployments/snatcharr-api"
)

// reply is one canned API server answer.
type reply struct {
	code int
	body string
}

// apiServer is a TLS API server that answers r only to the exact request the migration must send,
// and 418 to anything else.
func apiServer(t *testing.T, r reply) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil || !exactRequest(req, body) {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(r.code)
		if _, werr := io.WriteString(w, r.body); werr != nil {
			return
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// exactRequest reports whether req is the one PATCH the migration documents.
func exactRequest(req *http.Request, body []byte) bool {
	return req.Method == http.MethodPatch && req.URL.Path == testPath &&
		req.URL.RawQuery == "fieldManager="+FieldManager &&
		req.Header.Get("Content-Type") == "application/merge-patch+json" &&
		req.Header.Get("Authorization") == "Bearer "+testToken && string(body) == Patch
}

// caPEM is the server certificate as the ca.crt a pod would mount.
func caPEM(srv *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

// otherCA is a self-signed CA that did not issue the test server's certificate (every httptest
// TLS server shares one built-in certificate, so a second server is no wrong CA).
func otherCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other CA"},
		NotBefore: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2126, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// secretsFor is the service account directory for srv.
func secretsFor(srv *httptest.Server) fstest.MapFS {
	return fstest.MapFS{
		"token":     {Data: []byte(testToken + "\n")},
		"namespace": {Data: []byte(testNS)},
		"ca.crt":    {Data: caPEM(srv)},
	}
}

// envFor answers KUBERNETES_SERVICE_HOST / _PORT with srv's address.
func envFor(t *testing.T, srv *httptest.Server) func(string) string {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse %q: %v", srv.URL, err)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split %q: %v", u.Host, err)
	}
	env := map[string]string{"KUBERNETES_SERVICE_HOST": host, "KUBERNETES_SERVICE_PORT": port}
	return func(k string) string { return env[k] }
}

// run calls Run against srv and returns the exit code, stdout and stderr.
func run(ctx context.Context, args []string, getenv func(string) string, secrets fstest.MapFS) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Run(ctx, args, getenv, secrets, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

const notFound = `{"kind":"Status","apiVersion":"v1","status":"Failure",` +
	`"message":"deployments.apps \"snatcharr-api\" not found","reason":"NotFound",` +
	`"details":{"name":"snatcharr-api","group":"apps","kind":"deployments"},"code":404}`

// patched is a 200 answer for the test Deployment with the given spec.strategy JSON.
func patched(strategy string) string {
	return `{"kind":"Deployment","apiVersion":"apps/v1","metadata":{"name":"snatcharr-api"},` +
		`"spec":{"strategy":` + strategy + `}}`
}

func TestRunAnswers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		reply    reply
		wantCode int
		wantOut  string
	}{
		{
			name: "patched to Recreate", reply: reply{200, patched(`{"type":"Recreate"}`)},
			wantOut: "media/snatcharr-api: strategy Recreate\n",
		},
		{
			name: "patched, rollingUpdate null", reply: reply{200, patched(`{"type":"Recreate","rollingUpdate":null}`)},
			wantOut: "media/snatcharr-api: strategy Recreate\n",
		},
		{name: "fresh install", reply: reply{404, notFound}, wantOut: "media/snatcharr-api: not found, nothing to migrate\n"},
		{name: "404 without Status", reply: reply{404, `404 page not found`}, wantCode: 1},
		{name: "404 for another name", reply: reply{404, strings.Replace(notFound, `"name":"snatcharr-api"`, `"name":"other"`, 1)}, wantCode: 1},
		{name: "404 for another kind", reply: reply{404, strings.Replace(notFound, `"kind":"deployments"`, `"kind":"statefulsets"`, 1)}, wantCode: 1},
		{name: "404 other reason", reply: reply{404, strings.Replace(notFound, `"reason":"NotFound"`, `"reason":"Gone"`, 1)}, wantCode: 1},
		{name: "forbidden", reply: reply{403, `{"kind":"Status","reason":"Forbidden"}`}, wantCode: 1},
		{name: "conflict", reply: reply{409, `{"kind":"Status","reason":"Conflict"}`}, wantCode: 1},
		{name: "server error", reply: reply{500, `{}`}, wantCode: 1},
		{name: "still rollingUpdate", reply: reply{200, patched(`{"type":"Recreate","rollingUpdate":{"maxSurge":"25%"}}`)}, wantCode: 1},
		{name: "type RollingUpdate", reply: reply{200, patched(`{"type":"RollingUpdate"}`)}, wantCode: 1},
		{name: "200 for another name", reply: reply{200, strings.Replace(patched(`{"type":"Recreate"}`),
			`"name":"snatcharr-api"`, `"name":"other"`, 1)}, wantCode: 1},
		{name: "200 for another kind", reply: reply{200, strings.Replace(patched(`{"type":"Recreate"}`),
			`"kind":"Deployment"`, `"kind":"StatefulSet"`, 1)}, wantCode: 1},
		{name: "200 without kind or name", reply: reply{200, `{"spec":{"strategy":{"type":"Recreate"}}}`}, wantCode: 1},
		{name: "invalid JSON", reply: reply{200, `{"spec":`}, wantCode: 1},
		{name: "no strategy", reply: reply{200, strings.Replace(patched(`{}`), `"strategy":{}`, `"x":{}`, 1)}, wantCode: 1},
		{name: "type not a string", reply: reply{200, patched(`{"type":1}`)}, wantCode: 1},
		{name: "answer over 1 MiB", reply: reply{200, `{"spec":{"strategy":{"type":"Recreate"}},"pad":"` +
			strings.Repeat("x", maxBody) + `"}`}, wantCode: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := apiServer(t, tc.reply)
			code, out, errOut := run(t.Context(), []string{testName}, envFor(t, srv), secretsFor(srv))
			if code != tc.wantCode || out != tc.wantOut {
				t.Fatalf("Run = %d, stdout %q, stderr %q; want %d, %q", code, out, errOut, tc.wantCode, tc.wantOut)
			}
			if tc.wantCode != 0 && !strings.Contains(errOut, "strategymigrate:") {
				t.Fatalf("stderr %q names no failure", errOut)
			}
		})
	}
}

func TestRunReportsBoundedBody(t *testing.T) {
	t.Parallel()
	srv := apiServer(t, reply{500, strings.Repeat("e", 4*maxReport)})
	code, _, errOut := run(t.Context(), []string{testName}, envFor(t, srv), secretsFor(srv))
	if code != 1 || !strings.Contains(errOut, "answered 500") {
		t.Fatalf("Run = %d, stderr %q; want 1 naming status 500", code, errOut)
	}
	if strings.Count(errOut, "e") > maxReport+len("strategymigrate: refused: PATCH media/snatcharr-api answered") {
		t.Fatalf("stderr carries more than %d body bytes: %d", maxReport, len(errOut))
	}
}

func TestRunLoadFailures(t *testing.T) {
	t.Parallel()
	srv := apiServer(t, reply{200, `{"spec":{"strategy":{"type":"Recreate"}}}`})
	caSrv := apiServer(t, reply{200, patched(`{"type":"Recreate"}`)})
	env := envFor(t, srv)
	without := func(drop string) func(string) string {
		return func(k string) string {
			if k == drop {
				return ""
			}
			return env(k)
		}
	}
	with := func(name string, data []byte) fstest.MapFS {
		fsys := secretsFor(srv)
		if data == nil {
			delete(fsys, name)
			return fsys
		}
		fsys[name] = &fstest.MapFile{Data: data}
		return fsys
	}
	wrongCA := secretsFor(caSrv)
	wrongCA["ca.crt"] = &fstest.MapFile{Data: otherCA(t)}
	cases := []struct {
		name    string
		getenv  func(string) string
		secrets fstest.MapFS
		wantErr string
	}{
		{name: "no host", getenv: without("KUBERNETES_SERVICE_HOST"), secrets: secretsFor(srv)},
		{name: "no port", getenv: without("KUBERNETES_SERVICE_PORT"), secrets: secretsFor(srv)},
		{name: "no token", getenv: env, secrets: with("token", nil)},
		{name: "empty token", getenv: env, secrets: with("token", []byte(" \n"))},
		{name: "token over 64 KiB", getenv: env, secrets: with("token", bytes.Repeat([]byte("t"), maxSecretFile+1))},
		{name: "no namespace", getenv: env, secrets: with("namespace", nil)},
		{name: "invalid namespace", getenv: env, secrets: with("namespace", []byte("Media"))},
		{name: "no ca.crt", getenv: env, secrets: with("ca.crt", nil)},
		{name: "ca.crt without PEM", getenv: env, secrets: with("ca.crt", []byte("not a certificate"))},
		{name: "wrong CA", getenv: envFor(t, caSrv), secrets: wrongCA, wantErr: "certificate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, out, errOut := run(t.Context(), []string{testName}, tc.getenv, tc.secrets)
			if code != 1 || out != "" || errOut == "" {
				t.Fatalf("Run = %d, stdout %q, stderr %q; want 1 with a message", code, out, errOut)
			}
			if tc.wantErr != "" && !strings.Contains(errOut, tc.wantErr) {
				t.Fatalf("stderr %q does not contain %q", errOut, tc.wantErr)
			}
		})
	}
}

func TestRunTokenAtLimit(t *testing.T) {
	t.Parallel()
	srv := apiServer(t, reply{200, `{"spec":{"strategy":{"type":"Recreate"}}}`})
	fsys := secretsFor(srv)
	fsys["token"] = &fstest.MapFile{Data: bytes.Repeat([]byte("t"), maxSecretFile)}
	code, _, errOut := run(t.Context(), []string{testName}, envFor(t, srv), fsys)
	// The server only accepts testToken, so a 64 KiB token is read and sent, then refused with 418.
	if code != 1 || !strings.Contains(errOut, "answered 418") {
		t.Fatalf("Run = %d, stderr %q; want the request sent and refused", code, errOut)
	}
}

func TestRunCancelled(t *testing.T) {
	t.Parallel()
	srv := apiServer(t, reply{200, `{"spec":{"strategy":{"type":"Recreate"}}}`})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	code, _, errOut := run(ctx, []string{testName}, envFor(t, srv), secretsFor(srv))
	if code != 1 || !strings.Contains(errOut, "context canceled") {
		t.Fatalf("Run = %d, stderr %q; want 1 naming the cancellation", code, errOut)
	}
}

func TestRunUsage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
	}{
		{name: "no argument", args: nil},
		{name: "two arguments", args: []string{testName, "extra"}},
		{name: "uppercase", args: []string{"Snatcharr-api"}},
		{name: "254 characters", args: []string{strings.Repeat("a", maxName+1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, out, errOut := run(t.Context(), tc.args, func(string) string { return "" }, fstest.MapFS{})
			if code != 2 || out != "" || !strings.HasPrefix(errOut, "usage: snatcharr-api "+Command) {
				t.Fatalf("Run(%q) = %d, stdout %q, stderr %q; want 2 with usage", tc.args, code, out, errOut)
			}
		})
	}
}

func TestValidName(t *testing.T) {
	t.Parallel()
	dottedMax := strings.Join([]string{
		strings.Repeat("a", 63),
		strings.Repeat("b", 63),
		strings.Repeat("c", 63),
		strings.Repeat("d", 61),
	}, ".")
	if len(dottedMax) != maxName {
		t.Fatalf("len(dottedMax) = %d, want %d", len(dottedMax), maxName)
	}
	cases := []struct {
		name string
		want bool
	}{
		{name: "snatcharr-api", want: true},
		{name: "a", want: true},
		{name: "0", want: true},
		{name: "a.b", want: true},
		{name: "my.release-api", want: true},
		{name: "0.0", want: true},
		{name: strings.Repeat("a", maxName), want: true},
		{name: dottedMax, want: true},
		{name: strings.Repeat("a", maxName+1)},
		{name: ""},
		{name: "-api"},
		{name: "api-"},
		{name: ".api"},
		{name: "api."},
		{name: "api..example"},
		{name: "api.-example"},
		{name: "api-.example"},
		{name: "-api.example"},
		{name: "api.example-"},
		{name: "Api"},
		{name: "api_x"},
		{name: "api/x"},
		{name: "api x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ValidName(tc.name); got != tc.want {
				t.Fatalf("ValidName(%q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestPatchURLEscapes(t *testing.T) {
	t.Parallel()
	got := PatchURL(Target{BaseURL: "https://[::1]:6443", Namespace: "a b", Name: "c/d"})
	want := "https://[::1]:6443/apis/apps/v1/namespaces/a%20b/deployments/c%2Fd?fieldManager=" + FieldManager
	if got != want {
		t.Fatalf("PatchURL = %q, want %q", got, want)
	}
}

func TestLoadIPv6Host(t *testing.T) {
	t.Parallel()
	srv := apiServer(t, reply{200, `{}`})
	env := map[string]string{"KUBERNETES_SERVICE_HOST": "fd00::1", "KUBERNETES_SERVICE_PORT": "443"}
	ctx, cancel := context.WithTimeout(t.Context(), Timeout)
	defer cancel()
	got, err := Load(ctx, testName, func(k string) string { return env[k] }, secretsFor(srv))
	if err != nil || got.BaseURL != "https://[fd00::1]:443" || got.Namespace != testNS || got.Token != testToken {
		t.Fatalf("Load = %+v, %v; want https://[fd00::1]:443, %s, %s", got, err, testNS, testToken)
	}
}

// gatedFS wraps fstest.MapFS, counting Open calls and blocking until release closes.
type gatedFS struct {
	files   fstest.MapFS
	release <-chan struct{}
	opens   atomic.Int32
}

// Open counts the call, waits for release to close, and delegates to files.
func (g *gatedFS) Open(name string) (fs.File, error) {
	g.opens.Add(1)
	<-g.release
	return g.files.Open(name)
}

// newGatedFS builds a gatedFS populated with valid service account files and ca.
func newGatedFS(ca []byte, release <-chan struct{}) *gatedFS {
	return &gatedFS{
		files: fstest.MapFS{
			"token":     {Data: []byte(testToken + "\n")},
			"namespace": {Data: []byte(testNS)},
			"ca.crt":    {Data: ca},
		},
		release: release,
	}
}

// TestLoadContext exercises Load's deadline precondition, expired context, and immediate read.
func TestLoadContext(t *testing.T) {
	t.Parallel()
	ca := otherCA(t)
	env := map[string]string{"KUBERNETES_SERVICE_HOST": "10.96.0.1", "KUBERNETES_SERVICE_PORT": "443"}
	getenv := func(k string) string { return env[k] }
	cases := []struct {
		name      string
		makeCtx   func(t *testing.T) context.Context
		wantErr   error
		wantOpens int32
	}{
		{
			name: "immediate read with deadline",
			makeCtx: func(t *testing.T) context.Context {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), Timeout)
				t.Cleanup(cancel)
				return ctx
			},
			wantOpens: 3,
		},
		{
			name:      "context without deadline",
			makeCtx:   func(t *testing.T) context.Context { t.Helper(); return t.Context() },
			wantErr:   ErrRefused,
			wantOpens: 0,
		},
		{
			name: "context already expired",
			makeCtx: func(t *testing.T) context.Context {
				t.Helper()
				ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
				t.Cleanup(cancel)
				return ctx
			},
			wantErr:   context.DeadlineExceeded,
			wantOpens: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			close(release)
			fsys := newGatedFS(ca, release)
			got, err := Load(tc.makeCtx(t), testName, getenv, fsys)
			assertLoadResult(t, got, err, tc.wantErr, fsys.opens.Load(), tc.wantOpens)
		})
	}
}

// assertLoadResult verifies the Target, error target and Open count of a Load call.
func assertLoadResult(t *testing.T, got Target, err, wantErr error, opens, wantOpens int32) {
	t.Helper()
	if opens != wantOpens {
		t.Fatalf("Open calls = %d, want %d (err = %v)", opens, wantOpens, err)
	}
	if wantErr != nil {
		if !errors.Is(err, wantErr) {
			t.Fatalf("Load error = %v, want %v", err, wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("Load unexpected error: %v", err)
	}
	roots := got.RootCAs
	got.RootCAs = nil
	want := Target{BaseURL: "https://10.96.0.1:443", Namespace: testNS, Name: testName, Token: testToken}
	if got != want || roots == nil {
		t.Fatalf("Load = %+v (roots=%v); want %+v with RootCAs", got, roots != nil, want)
	}
}

// TestLoadDelayedFilesystem verifies Load stops waiting at ctx deadline and opens no further file.
func TestLoadDelayedFilesystem(t *testing.T) {
	t.Parallel()
	ca := otherCA(t)
	env := map[string]string{"KUBERNETES_SERVICE_HOST": "10.96.0.1", "KUBERNETES_SERVICE_PORT": "443"}
	getenv := func(k string) string { return env[k] }
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		fsys := newGatedFS(ca, release)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := Load(ctx, testName, getenv, fsys)
		if !errors.Is(err, context.DeadlineExceeded) ||
			!strings.Contains(err.Error(), "strategymigrate: read service account files:") {
			t.Fatalf("Load error = %v; want wrapped %v", err, context.DeadlineExceeded)
		}
		close(release)
		synctest.Wait()
		if got := fsys.opens.Load(); got != 1 {
			t.Fatalf("Open calls = %d, want 1", got)
		}
	})
}

// TestPatchBody pins the patch: a JSON merge patch (RFC 7396) removes a member only through an
// explicit null, so the body must set type Recreate and rollingUpdate null and touch nothing else.
func TestPatchBody(t *testing.T) {
	t.Parallel()
	var p map[string]map[string]map[string]json.RawMessage
	if err := json.Unmarshal([]byte(Patch), &p); err != nil {
		t.Fatalf("Patch %s is not a spec.strategy object: %v", Patch, err)
	}
	strategy, ok := p["spec"]["strategy"]
	if len(p) != 1 || len(p["spec"]) != 1 || !ok {
		t.Fatalf("Patch %s touches more than spec.strategy", Patch)
	}
	ru, set := strategy["rollingUpdate"]
	if len(strategy) != 2 || string(strategy["type"]) != `"Recreate"` || !set || string(ru) != "null" {
		t.Fatalf("Patch %s: want strategy type Recreate and rollingUpdate null, nothing else", Patch)
	}
}

func TestErrRefusedWraps(t *testing.T) {
	t.Parallel()
	srv := apiServer(t, reply{403, `{}`})
	ctx, cancel := context.WithTimeout(t.Context(), Timeout)
	defer cancel()
	target, err := Load(ctx, testName, envFor(t, srv), secretsFor(srv))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, err = Migrate(t.Context(), NewClient(target.RootCAs), target)
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("Migrate error %v does not wrap ErrRefused", err)
	}
}
