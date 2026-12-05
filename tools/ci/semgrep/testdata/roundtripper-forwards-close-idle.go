//go:build semgrep_fixture

// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package fixture

import (
	"errors"
	"net/http"

	"github.com/lusoris/SnatchArr/api/internal/idleconn"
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

func (t *mismatchedForwarder) CloseIdleConnections() { idleconn.Close(t.base) }

func (t mismatchedForwarder) Unwrap() http.RoundTripper { return t.base }

type emptyCloser struct{ base http.RoundTripper }

// CloseIdleConnections exists but forwards nothing.
// ruleid: roundtripper-forwards-close-idle
func (t emptyCloser) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t emptyCloser) CloseIdleConnections() {}

func (t emptyCloser) Unwrap() http.RoundTripper { return t.base }

type inlineCloser struct{ base http.RoundTripper }

// CloseIdleConnections forwards without idleconn.Close, so it re-enters each wrapper level.
// ruleid: roundtripper-forwards-close-idle
func (t *inlineCloser) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *inlineCloser) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t *inlineCloser) Unwrap() http.RoundTripper { return t.base }

type missingUnwrap struct{ base http.RoundTripper }

// ruleid: roundtripper-forwards-close-idle
func (t missingUnwrap) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t missingUnwrap) CloseIdleConnections() { idleconn.Close(t.base) }

type mismatchedUnwrap struct{ base http.RoundTripper }

// idleconn.Close holds the value, which lacks the pointer-receiver Unwrap.
// ruleid: roundtripper-forwards-close-idle
func (t mismatchedUnwrap) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t mismatchedUnwrap) CloseIdleConnections() { idleconn.Close(t.base) }

func (t *mismatchedUnwrap) Unwrap() http.RoundTripper { return t.base }

type forwarderAfter struct{ base http.RoundTripper }

// ok: roundtripper-forwards-close-idle
func (t *forwarderAfter) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *forwarderAfter) CloseIdleConnections() { idleconn.Close(t.base) }

func (t *forwarderAfter) Unwrap() http.RoundTripper { return t.base }

type forwarderBefore struct{ base http.RoundTripper }

func (t forwarderBefore) Unwrap() http.RoundTripper { return t.base }

func (t forwarderBefore) CloseIdleConnections() {
	idleconn.Close(t.base)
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
