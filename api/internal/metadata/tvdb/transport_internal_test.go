// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package tvdbprovider

import (
	"errors"
	"net/http"
	"testing"

	"golang.org/x/time/rate"

	httpclient "github.com/golusoris/golusoris/httpx/client"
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
		base func(*countingIdleTransport) http.RoundTripper
		want int
	}{
		{"with closer", func(t *countingIdleTransport) http.RoundTripper { return t }, 1},
		{"without closer", func(*countingIdleTransport) http.RoundTripper { return roundTripperWithoutClose{} }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inner := &countingIdleTransport{}
			client := httpclient.New(httpclient.Options{
				Timeout: callTimeout,
				Retry:   httpclient.RetryOptions{Max: retryMax},
				Transport: &limitTransport{
					next:    &capTransport{next: tc.base(inner), max: maxBodyBytes},
					limiter: rate.NewLimiter(defaultRate, defaultBurst),
				},
			})
			client.CloseIdleConnections()
			if inner.calls != tc.want {
				t.Errorf("CloseIdleConnections calls = %d, want %d", inner.calls, tc.want)
			}
		})
	}
}
