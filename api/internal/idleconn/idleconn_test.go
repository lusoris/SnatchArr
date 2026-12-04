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

type wrapper struct{ http.RoundTripper }

func (t wrapper) CloseIdleConnections() { idleconn.Close(t.RoundTripper) }

func TestClose(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		base func(*countingTransport) http.RoundTripper
		want int
	}{
		{"closer", func(t *countingTransport) http.RoundTripper { return t }, 1},
		{"without closer", func(*countingTransport) http.RoundTripper { return roundTripper{} }, 0},
		{"nil", func(*countingTransport) http.RoundTripper { return nil }, 0},
		{"two wrappers", func(t *countingTransport) http.RoundTripper { return wrapper{wrapper{t}} }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inner := &countingTransport{}
			idleconn.Close(tc.base(inner))
			if inner.calls != tc.want {
				t.Errorf("CloseIdleConnections calls = %d, want %d", inner.calls, tc.want)
			}
		})
	}
}
