// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package idleconn forwards idle connection cleanup through HTTP transport wrappers.
package idleconn

import "net/http"

// maxChain bounds the Unwrap walk (HISS-02); real wrapper chains are one to three deep.
const maxChain = 16

// unwrapper is a RoundTripper wrapper that names the transport it delegates to.
type unwrapper interface {
	Unwrap() http.RoundTripper
}

// Close closes idle connections of the first transport under rt that is not a wrapper.
// It walks the Unwrap chain in a loop, so no wrapper's CloseIdleConnections runs again,
// then calls CloseIdleConnections once when that transport implements it.
// http.Client.CloseIdleConnections stops at a transport that lacks the method.
// This follows golusoris v0.22.3 httpx/client/client.go:238-252.
// A chain deeper than maxChain closes nothing.
func Close(rt http.RoundTripper) {
	for range maxChain {
		wrapped, ok := rt.(unwrapper)
		if !ok {
			break
		}
		rt = wrapped.Unwrap()
	}
	if _, wrapped := rt.(unwrapper); wrapped {
		return
	}
	if closer, ok := rt.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
