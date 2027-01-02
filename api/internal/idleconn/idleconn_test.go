// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package idleconn_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/lusoris/SnatchArr/api/internal/idleconn"
)

type roundTripper struct{}

func (roundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected round trip")
}

type countingTransport struct {
	roundTripper
	calls int
}

func (t *countingTransport) CloseIdleConnections() { t.calls++ }

// wrapper forwards cleanup but names no base, as a wrapper from another module may.
type wrapper struct{ http.RoundTripper }

func (t wrapper) CloseIdleConnections() { idleconn.Close(t.RoundTripper) }

// unwrapWrapper forwards cleanup like the repository wrappers and counts every call back into it.
type unwrapWrapper struct {
	base  http.RoundTripper
	calls *int
}

func (t unwrapWrapper) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t unwrapWrapper) CloseIdleConnections() {
	*t.calls++
	idleconn.Close(t.base)
}

func (t unwrapWrapper) Unwrap() http.RoundTripper { return t.base }

// maxChain mirrors idleconn.maxChain, the deepest Unwrap chain Close walks.
const maxChain = 16

func unwrapChain(depth int, leaf http.RoundTripper, calls *int) http.RoundTripper {
	rt := leaf
	for range depth {
		rt = unwrapWrapper{base: rt, calls: calls}
	}
	return rt
}

func TestClose(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		base func(*countingTransport, *int) http.RoundTripper
		want int
	}{
		{"closer", func(t *countingTransport, _ *int) http.RoundTripper { return t }, 1},
		{"without closer", func(*countingTransport, *int) http.RoundTripper { return roundTripper{} }, 0},
		{"nil", func(*countingTransport, *int) http.RoundTripper { return nil }, 0},
		{"wrappers without Unwrap", func(t *countingTransport, _ *int) http.RoundTripper { return wrapper{wrapper{t}} }, 1},
		{"one Unwrap wrapper", func(t *countingTransport, c *int) http.RoundTripper { return unwrapChain(1, t, c) }, 1},
		{"three Unwrap wrappers", func(t *countingTransport, c *int) http.RoundTripper { return unwrapChain(3, t, c) }, 1},
		{"Unwrap to nil", func(_ *countingTransport, c *int) http.RoundTripper { return unwrapChain(2, nil, c) }, 0},
		{"chain at bound", func(t *countingTransport, c *int) http.RoundTripper { return unwrapChain(maxChain, t, c) }, 1},
		{"chain past bound", func(t *countingTransport, c *int) http.RoundTripper { return unwrapChain(maxChain+1, t, c) }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inner := &countingTransport{}
			wrapperCalls := 0
			idleconn.Close(tc.base(inner, &wrapperCalls))
			if inner.calls != tc.want {
				t.Errorf("%s: leaf CloseIdleConnections calls = %d, want %d", tc.name, inner.calls, tc.want)
			}
			if wrapperCalls != 0 {
				t.Errorf("%s: wrapper CloseIdleConnections re-entered %d times, want 0", tc.name, wrapperCalls)
			}
		})
	}
}
