//go:build semgrep_fixture

// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package fixture

import (
	"errors"
	"net/http"
)

type missingValueForwarder struct{ base http.RoundTripper }

// ruleid: roundtripper-forwards-close-idle
func (t missingValueForwarder) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

type missingPointerForwarder struct{ base http.RoundTripper }

// ruleid: roundtripper-forwards-close-idle
func (t *missingPointerForwarder) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.base != nil {
		return t.base.RoundTrip(req)
	}
	return nil, errors.New("no base transport")
}

type mismatchedForwarder struct{ base http.RoundTripper }

// A value assigned to Client.Transport lacks the pointer-receiver method.
// ruleid: roundtripper-forwards-close-idle
func (t mismatchedForwarder) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *mismatchedForwarder) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

type forwarderAfter struct{ base http.RoundTripper }

// ok: roundtripper-forwards-close-idle
func (t *forwarderAfter) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *forwarderAfter) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

type forwarderBefore struct{ base http.RoundTripper }

func (t forwarderBefore) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// ok: roundtripper-forwards-close-idle
func (t forwarderBefore) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

type terminalTransport struct{}

// ok: roundtripper-forwards-close-idle
func (terminalTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("transport unavailable")
}
