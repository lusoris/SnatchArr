// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package strategymigrate is the Helm hook behind `snatcharr-api migrate-deployment-strategy`.
//
// Chart 0.9.0 switched the API Deployment from RollingUpdate to Recreate (#1359). A Deployment
// created under RollingUpdate keeps a defaulted spec.strategy.rollingUpdate that no field manager
// owns, so a server-side apply of type Recreate cannot remove it and the API server rejects the
// upgrade. Before the chart's resources are applied, this subcommand sends one JSON merge patch
// that sets type Recreate and deletes rollingUpdate on the named Deployment, with the pod's
// service account token. A Deployment that does not exist yet (fresh install) is left alone.
package strategymigrate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Command is the first argument that selects the migration instead of the server.
const Command = "migrate-deployment-strategy"

// FieldManager names this migration in the Deployment's managedFields.
const FieldManager = "snatcharr-strategy-migration"

// Timeout bounds the whole run (HISS-02); the hook Job retries a failed run.
const Timeout = 30 * time.Second

// requestTimeout bounds the one PATCH request.
const requestTimeout = 10 * time.Second

// Patch is the exact JSON merge patch body sent to the API server.
const Patch = `{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}`

// maxSecretFile bounds each service account file read; a token is far smaller.
const maxSecretFile = 64 << 10

// maxBody bounds how much of the API server's answer is read.
const maxBody = 1 << 20

// maxReport bounds how much of an unexpected answer reaches stderr.
const maxReport = 512

// maxName is the longest DNS-1123 subdomain, the Kubernetes object name limit.
const maxName = 253

// ErrRefused is returned when the API server's answer does not prove the migration.
var ErrRefused = errors.New("strategymigrate: refused")

// Target is one Deployment and the credentials to patch it.
type Target struct {
	BaseURL   string
	Namespace string
	Name      string
	Token     string
	RootCAs   *x509.CertPool
}

// Run is the subcommand: args holds exactly one Deployment name, the service account files come
// from secrets, the API server address from getenv. It returns the process exit code: 0 migrated
// or nothing to migrate, 1 failed, 2 usage error.
func Run(ctx context.Context, args []string, getenv func(string) string, secrets fs.FS,
	stdout, stderr io.Writer,
) int {
	if len(args) != 1 || !ValidName(args[0]) {
		return report(stderr, 2, "usage: snatcharr-api "+Command+" <deployment-name>")
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	target, err := Load(ctx, args[0], getenv, secrets)
	if err != nil {
		return report(stderr, 1, err.Error())
	}
	done, err := Migrate(ctx, NewClient(target.RootCAs), target)
	if err != nil {
		return report(stderr, 1, err.Error())
	}
	return report(stdout, 0, done)
}

// report writes line to w and returns code.
func report(w io.Writer, code int, line string) int {
	if _, err := fmt.Fprintln(w, line); err != nil {
		return code // the exit code carries the outcome even when the line is lost
	}
	return code
}

// ValidName reports whether name is a DNS-1123 subdomain: dot-separated non-empty labels of
// lowercase letters, digits or '-', each starting and ending with a letter or digit, at most 253
// bytes in total.
func ValidName(name string) bool {
	if name == "" || len(name) > maxName {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if !validLabel(label) {
			return false
		}
	}
	return true
}

// validLabel reports whether label is non-empty, starts and ends with [a-z0-9], and holds only
// [a-z0-9-] in between.
func validLabel(label string) bool {
	if label == "" {
		return false
	}
	for i := range len(label) {
		if !nameByte(label[i], i == 0 || i == len(label)-1) {
			return false
		}
	}
	return true
}

// nameByte reports whether c may stand in a DNS-1123 label; edge marks the first or last byte.
func nameByte(c byte, edge bool) bool {
	if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
		return true
	}
	return !edge && c == '-'
}

// Load builds the Target for name from the service account files (token, ca.crt, namespace) and
// KUBERNETES_SERVICE_HOST / KUBERNETES_SERVICE_PORT. ctx must carry a deadline; a context without
// one is refused with ErrRefused before any file is opened. When ctx ends while a read is blocked
// in secrets, Load returns ctx.Err() at once; the blocked read ends when the filesystem call
// returns, and no further file is opened.
func Load(ctx context.Context, name string, getenv func(string) string, secrets fs.FS) (Target, error) {
	if _, ok := ctx.Deadline(); !ok {
		return Target{}, fmt.Errorf("%w: context must carry a deadline", ErrRefused)
	}
	if err := ctx.Err(); err != nil {
		return Target{}, fmt.Errorf("strategymigrate: read service account files: %w", err)
	}
	host, port := getenv("KUBERNETES_SERVICE_HOST"), getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return Target{}, fmt.Errorf("%w: KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT must be set", ErrRefused)
	}
	files, err := awaitSecrets(ctx, secrets)
	if err != nil {
		return Target{}, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(files.ca)) {
		return Target{}, fmt.Errorf("%w: ca.crt holds no PEM certificate", ErrRefused)
	}
	return Target{
		BaseURL: "https://" + net.JoinHostPort(host, port), Namespace: files.namespace, Name: name,
		Token: files.token, RootCAs: pool,
	}, nil
}

// secretRead holds the service account values read by readSecrets.
type secretRead struct {
	token     string
	namespace string
	ca        string
	err       error
}

// awaitSecrets reads the service account files in a goroutine and waits for them or ctx.Done().
func awaitSecrets(ctx context.Context, secrets fs.FS) (secretRead, error) {
	ch := make(chan secretRead, 1)
	go func() {
		ch <- readSecrets(ctx, secrets)
	}()
	select {
	case files := <-ch:
		return files, files.err
	case <-ctx.Done():
		return secretRead{}, fmt.Errorf("strategymigrate: read service account files: %w", ctx.Err())
	}
}

// readSecrets reads token, namespace and ca.crt, checking ctx.Err() before each Open.
func readSecrets(ctx context.Context, secrets fs.FS) secretRead {
	read := func(name string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("strategymigrate: read service account files: %w", err)
		}
		return readSecret(secrets, name)
	}
	token, err := read("token")
	if err != nil {
		return secretRead{err: err}
	}
	namespace, err := read("namespace")
	if err != nil {
		return secretRead{err: err}
	}
	if !ValidName(namespace) {
		return secretRead{err: fmt.Errorf("%w: namespace %q is not a valid name", ErrRefused, namespace)}
	}
	ca, err := read("ca.crt")
	if err != nil {
		return secretRead{err: err}
	}
	return secretRead{token: token, namespace: namespace, ca: ca}
}

// readSecret reads one service account file, refusing an empty file or one over maxSecretFile.
func readSecret(secrets fs.FS, name string) (value string, err error) {
	f, err := secrets.Open(name)
	if err != nil {
		return "", fmt.Errorf("strategymigrate: open %s: %w", name, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("strategymigrate: close %s: %w", name, cerr)
		}
	}()
	data, err := io.ReadAll(io.LimitReader(f, maxSecretFile+1))
	if err != nil {
		return "", fmt.Errorf("strategymigrate: read %s: %w", name, err)
	}
	if len(data) > maxSecretFile {
		return "", fmt.Errorf("%w: %s is larger than %d bytes", ErrRefused, name, maxSecretFile)
	}
	value = strings.TrimSpace(string(data))
	if value == "" {
		return "", fmt.Errorf("%w: %s is empty", ErrRefused, name)
	}
	return value, nil
}

// NewClient builds the client for the one request: only roots trusted, TLS 1.2 or newer, no proxy.
func NewClient(roots *x509.CertPool) *http.Client {
	return &http.Client{
		Timeout: requestTimeout,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			DisableKeepAlives: true,
		},
	}
}

// PatchURL is the Deployment's address with the field manager query.
func PatchURL(t Target) string {
	return t.BaseURL + "/apis/apps/v1/namespaces/" + url.PathEscape(t.Namespace) +
		"/deployments/" + url.PathEscape(t.Name) + "?fieldManager=" + url.QueryEscape(FieldManager)
}

// Migrate sends Patch to the Deployment and returns the line to print. It succeeds when the
// answer is that Deployment with type Recreate without rollingUpdate, or when it does not exist.
func Migrate(ctx context.Context, client *http.Client, t Target) (string, error) {
	code, body, err := send(ctx, client, t)
	if err != nil {
		return "", err
	}
	id := t.Namespace + "/" + t.Name
	switch {
	case code == http.StatusOK && recreated(body, t.Name):
		return id + ": strategy Recreate", nil
	case code == http.StatusNotFound && missing(body, t.Name):
		return id + ": not found, nothing to migrate", nil
	}
	if len(body) > maxReport {
		body = body[:maxReport]
	}
	return "", fmt.Errorf("%w: PATCH %s answered %d: %q", ErrRefused, id, code, body)
}

// send issues the PATCH and returns the status and at most maxBody bytes of the answer.
func send(ctx context.Context, client *http.Client, t Target) (code int, body []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, PatchURL(t), strings.NewReader(Patch))
	if err != nil {
		return 0, nil, fmt.Errorf("strategymigrate: request: %w", err)
	}
	req.Header.Set("Content-Type", "application/merge-patch+json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.Token)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("strategymigrate: PATCH %s/%s: %w", t.Namespace, t.Name, err)
	}
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("strategymigrate: close answer: %w", cerr)
		}
	}()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return 0, nil, fmt.Errorf("strategymigrate: read answer: %w", err)
	}
	if len(body) > maxBody {
		return 0, nil, fmt.Errorf("%w: answer larger than %d bytes", ErrRefused, maxBody)
	}
	return resp.StatusCode, body, nil
}

// deployment is the part of an apps/v1 Deployment the migration checks. The strategy stays a map
// keyed by the API's own field names (type, rollingUpdate).
type deployment struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Strategy map[string]json.RawMessage `json:"strategy"`
	} `json:"spec"`
}

// recreated reports whether body is the Deployment name with type Recreate and no rollingUpdate.
func recreated(body []byte, name string) bool {
	var d deployment
	if err := json.Unmarshal(body, &d); err != nil {
		return false
	}
	if d.Kind != "Deployment" || d.Metadata.Name != name {
		return false
	}
	var kind string
	if err := json.Unmarshal(d.Spec.Strategy["type"], &kind); err != nil {
		return false
	}
	ru, set := d.Spec.Strategy["rollingUpdate"]
	return kind == "Recreate" && (!set || strings.TrimSpace(string(ru)) == "null")
}

// apiStatus is the part of a meta/v1 Status the migration checks.
type apiStatus struct {
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	Details struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"details"`
}

// missing reports whether body is the NotFound Status for the Deployment name.
func missing(body []byte, name string) bool {
	var s apiStatus
	if err := json.Unmarshal(body, &s); err != nil {
		return false
	}
	return s.Kind == "Status" && s.Reason == "NotFound" && s.Details.Kind == "deployments" &&
		s.Details.Name == name
}
