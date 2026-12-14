// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package tvdbprovider

import (
	"errors"
	"net/http"
	"testing"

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
		wrap func(*countingIdleTransport) http.RoundTripper
		want int
	}{
		{"cache metrics", func(b *countingIdleTransport) http.RoundTripper { return &cacheMetricsTransport{next: b} }, 1},
		{"origin guard", func(b *countingIdleTransport) http.RoundTripper { return &originGuard{next: b} }, 1},
		{"cap", func(b *countingIdleTransport) http.RoundTripper { return &capTransport{next: b, max: maxBodyBytes} }, 1},
		{"cache metrics without next", func(*countingIdleTransport) http.RoundTripper { return &cacheMetricsTransport{} }, 0},
		{"origin guard without next", func(*countingIdleTransport) http.RoundTripper { return &originGuard{} }, 0},
		{"cap without next", func(*countingIdleTransport) http.RoundTripper { return &capTransport{} }, 0},
		{"with closer", func(b *countingIdleTransport) http.RoundTripper {
			return &cacheMetricsTransport{next: &originGuard{next: &capTransport{next: b, max: maxBodyBytes}}}
		}, 1},
		{"without closer", func(*countingIdleTransport) http.RoundTripper {
			return &cacheMetricsTransport{
				next: &originGuard{next: &capTransport{next: roundTripperWithoutClose{}, max: maxBodyBytes}},
			}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inner := &countingIdleTransport{}
			client := httpclient.New(httpclient.Options{
				Timeout:   callTimeout,
				Retry:     httpclient.RetryOptions{Max: retryMax},
				Transport: tc.wrap(inner),
			})
			client.CloseIdleConnections()
			if inner.calls != tc.want {
				t.Errorf("CloseIdleConnections calls = %d, want %d", inner.calls, tc.want)
			}
		})
	}
}

func TestTransportUnwrap(t *testing.T) {
	t.Parallel()

	base := &countingIdleTransport{}
	for _, tc := range []struct {
		name string
		got  http.RoundTripper
		want http.RoundTripper
	}{
		{"cache metrics", (&cacheMetricsTransport{next: base}).Unwrap(), base},
		{"origin guard", (&originGuard{next: base}).Unwrap(), base},
		{"cap", (&capTransport{next: base, max: maxBodyBytes}).Unwrap(), base},
		{"cache metrics without next", (&cacheMetricsTransport{}).Unwrap(), nil},
		{"origin guard without next", (&originGuard{}).Unwrap(), nil},
		{"cap without next", (&capTransport{}).Unwrap(), nil},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: Unwrap() = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}
