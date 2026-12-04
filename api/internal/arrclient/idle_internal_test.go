// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package arrclient

import (
	"errors"
	"net/http"
	"testing"
)

type roundTripperWithoutClose struct{}

func (roundTripperWithoutClose) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected round trip")
}

type countingIdleTransport struct {
	roundTripperWithoutClose
	calls int
}

func (t *countingIdleTransport) CloseIdleConnections() { t.calls++ }

func TestTransportCloseIdleConnections(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		wrap func(http.RoundTripper) http.RoundTripper
		want int
	}{
		{"API", func(base http.RoundTripper) http.RoundTripper { return apiTransport{base: base} }, 1},
		{"capped API", func(base http.RoundTripper) http.RoundTripper {
			return cappedTransport{base: apiTransport{base: base}, maxBytes: 1024}
		}, 1},
		{"without closer", func(http.RoundTripper) http.RoundTripper {
			return cappedTransport{base: apiTransport{base: roundTripperWithoutClose{}}, maxBytes: 1024}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inner := &countingIdleTransport{}
			client := &http.Client{Transport: tc.wrap(inner)}
			client.CloseIdleConnections()
			if inner.calls != tc.want {
				t.Errorf("CloseIdleConnections calls = %d, want %d", inner.calls, tc.want)
			}
		})
	}
}
