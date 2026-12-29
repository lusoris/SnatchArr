// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golusoris/golusoris/core/clock"
	"github.com/golusoris/golusoris/core/retry"
)

const (
	// brokenReply makes the scripted upstream announce more bytes than it sends.
	brokenReply = -1
	// closedConnection makes it close the connection without a reply.
	closedConnection = -2
	// silence makes it keep the connection open without a reply until the client gives up.
	silence = -3
)

// scripted answers the first requests with the given statuses and every later one with the last
// of them. A 200 carries body.
func scripted(t *testing.T, body []byte, statuses ...int) *mockServer {
	t.Helper()
	var ms mockServer
	ms.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answered := int(ms.requests.Add(1))
		switch status := statuses[min(answered, len(statuses))-1]; status {
		case http.StatusOK:
			_, _ = w.Write(body)
		case brokenReply:
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte("cut"))
		case closedConnection:
			panic(http.ErrAbortHandler)
		case silence:
			<-r.Context().Done()
		default:
			w.WriteHeader(status)
		}
	}))
	t.Cleanup(ms.Close)
	return &ms
}

// skipWaits returns a clock whose waits end at once, and the number of waits it ended.
func skipWaits(t *testing.T) (clock.Clock, *atomic.Int32) {
	t.Helper()
	clk := clock.NewFake()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	var waits atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 2 * maxAttempts {
			if clk.BlockUntilContext(ctx, 1) != nil {
				return
			}
			waits.Add(1)
			clk.Advance(time.Minute)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return clk, &waits
}

// TestTransient checks which failures are tried again and which stand as final.
func TestTransient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"429", statusError(429), true},
		{"428", statusError(428), false},
		{"430", statusError(430), false},
		{"499", statusError(499), false},
		{"500", statusError(500), true},
		{"599", statusError(599), true},
		{"600", statusError(600), false},
		{"999", statusError(999), false},
		{"404", statusError(404), false},
		{"non-status error", io.ErrUnexpectedEOF, true},
		{"wrapped 503", fmt.Errorf("reply: %w", statusError(503)), true},
		{"wrapped 600", fmt.Errorf("reply: %w", statusError(600)), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := transient(test.err); got != test.want {
				t.Errorf("transient(%v) = %t, want %t", test.err, got, test.want)
			}
		})
	}
}

// TestFetchRetries checks retry, exhaustion and permanent-failure handling across download attempts.
func TestFetchRetries(t *testing.T) {
	t.Parallel()
	body := []byte(sampleSpec)
	tests := []struct {
		name     string
		statuses []int
		served   []byte
		requests int32
		want     string // part of the error; empty when the fetch passes
		is       error
	}{
		{"503 then 200", []int{503, 200}, body, 2, "", nil},
		{"429 then 200", []int{429, 200}, body, 2, "", nil},
		{"a cut reply then 200", []int{brokenReply, 200}, body, 2, "", nil},
		{"a closed connection then 200", []int{closedConnection, 200}, body, 2, "", nil},
		{"200 on the last attempt", []int{500, 502, 503, 504, 429, 200}, body, maxAttempts, "", nil},
		{"an endless 503", []int{503}, body, maxAttempts, "HTTP 503", retry.ErrExhausted},
		{"404 is final", []int{404, 200}, body, 1, "HTTP 404", retry.ErrPermanent},
		{"600 is final", []int{600, 200}, body, 1, "HTTP 600", retry.ErrPermanent},
		{"wrong content is final", []int{200}, []byte("other"), 1, "the manifest pins " + digest(body), nil},
		{"a file above the size bound is final", []int{200}, bytes.Repeat([]byte("#"), maxSpecBytes+1), 1, "is larger than", nil},
		{"wrong content after a 503", []int{503, 200}, []byte("other"), 2, "the manifest pins " + digest(body), nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			up := scripted(t, test.served, test.statuses...)
			clk, waits := skipWaits(t)
			cache := filepath.Join(t.TempDir(), "cache")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := fetcher{client: up.Client(), clk: clk, base: up.URL, cache: cache, out: &bytes.Buffer{}}.all(ctx, []pin{fetchPin(body)})
			if got := up.requests.Load(); got != test.requests {
				t.Errorf("requests = %d, want %d", got, test.requests)
			}
			if got := waits.Load(); got != test.requests-1 {
				t.Errorf("waits = %d, want %d", got, test.requests-1)
			}
			if test.want == "" {
				if err != nil {
					t.Fatalf("fetch: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) || (test.is != nil && !errors.Is(err, test.is)) {
				t.Fatalf("fetch = %v, want an error with %q that is %v", err, test.want, test.is)
			}
			if left := entries(t, cache); len(left) != 0 {
				t.Errorf("a failed fetch left %v in the cache", left)
			}
		})
	}
}

func TestSourceManifestRetries(t *testing.T) {
	t.Parallel()
	upstreamBody := []byte(defaultUpstreamSpec(nil))
	file := filepath.Join(t.TempDir(), "specs.yaml")
	writeFile(t, file, defaultLocalSpec(digest(upstreamBody), nil))
	tests := []struct {
		name     string
		statuses []int
		served   []byte
		requests int32
		want     string
	}{
		{"503 then 200", []int{503, 200}, upstreamBody, 2, ""},
		{"an endless 503", []int{503}, upstreamBody, maxAttempts, "HTTP 503"},
		{"wrong content", []int{200}, []byte("other"), 1, "specs.yaml pins"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			up := scripted(t, test.served, test.statuses...)
			clk, _ := skipWaits(t)
			cache := filepath.Join(t.TempDir(), "cache")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			pins, err := readManifest(ctx, file, cache, up.URL, up.Client(), clk)
			if got := up.requests.Load(); got != test.requests {
				t.Errorf("requests = %d, want %d", got, test.requests)
			}
			if test.want == "" {
				if err != nil || len(pins) != 1 {
					t.Fatalf("readManifest = %d pin(s), %v, want one pin", len(pins), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("readManifest = %v, want an error with %q", err, test.want)
			}
			if left := entries(t, cache); len(left) != 0 {
				t.Errorf("a refused manifest left %v in the cache", left)
			}
		})
	}
}

// The wait between two requests ends with the context, long before its own time is up.
func TestRetryWaitEndsWithContext(t *testing.T) {
	t.Parallel()
	up := scripted(t, nil, http.StatusServiceUnavailable)
	clk := clock.NewFake()
	limit, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(limit)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := get(ctx, up.Client(), clk, up.URL)
		ended <- err
	}()
	if err := clk.BlockUntilContext(limit, 1); err != nil {
		t.Fatalf("no wait began: %v", err)
	}
	cancel()
	wantCanceled(limit, t, ended)
	if got := up.requests.Load(); got != 1 {
		t.Errorf("requests = %d, want 1", got)
	}
}

// A request whose reply never comes ends with the context and is not sent again.
func TestRequestEndsWithContext(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	arrived, release := make(chan struct{}, maxAttempts), make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
		arrived <- struct{}{}
		<-release
	}))
	t.Cleanup(up.Close)
	t.Cleanup(func() { close(release) })
	limit, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(limit)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := get(ctx, up.Client(), clock.NewFake(), up.URL)
		ended <- err
	}()
	select {
	case <-arrived:
	case <-limit.Done():
		t.Fatal("no request arrived")
	}
	cancel()
	wantCanceled(limit, t, ended)
	if got := requests.Load(); got != 1 {
		t.Errorf("requests = %d, want 1", got)
	}
}

// A server that takes the request and never replies uses up one attempt, not the whole run.
func TestSilentServerIsAskedAgain(t *testing.T) {
	t.Parallel()
	up := scripted(t, []byte("late"), silence, http.StatusOK)
	client := up.Client()
	client.Timeout = time.Second
	clk, _ := skipWaits(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data, err := get(ctx, client, clk, up.URL)
	if err != nil || string(data) != "late" {
		t.Fatalf("get = %q, %v, want the second reply", data, err)
	}
	// A busy machine may let a later attempt run into its timeout too.
	if got := up.requests.Load(); got < 2 {
		t.Errorf("requests = %d, want at least 2", got)
	}
}

// wantCanceled fails the test unless context.Canceled arrives on ended before limit is done.
func wantCanceled(limit context.Context, t *testing.T, ended <-chan error) {
	t.Helper()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("get = %v, want context.Canceled", err)
		}
	case <-limit.Done():
		t.Fatal("get did not end with its context")
	}
}

// The longest waits for one file leave most of the deadline of a run to the downloads, and even a
// server that never replies cannot keep one file past the deadline.
func TestRetryBudgetFitsDeadline(t *testing.T) {
	t.Parallel()
	policy := downloadPolicy()
	if err := policy.Validate(); err != nil {
		t.Fatalf("policy: %v", err)
	}
	var total time.Duration
	wait := policy.Initial
	for range policy.MaxAttempts - 1 {
		total += wait
		wait = min(time.Duration(float64(wait)*policy.Multiplier), policy.Max)
	}
	if want := 31 * time.Second; total != want || total > deadline/3 {
		t.Errorf("the waits add up to %s, want %s and at most a third of %s", total, want, deadline)
	}
	if perAttempt := newClient().Timeout; perAttempt <= 0 || total+time.Duration(policy.MaxAttempts)*perAttempt > deadline {
		t.Errorf("%d attempts of %s and waits of %s do not fit into %s", policy.MaxAttempts, perAttempt, total, deadline)
	}
}
