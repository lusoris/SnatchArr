// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package idleconn forwards idle connection cleanup through HTTP transport wrappers.
package idleconn

import "net/http"

// Close forwards CloseIdleConnections to rt when rt implements it.
// http.Client.CloseIdleConnections stops at a transport that lacks the method.
// This follows golusoris v0.22.3 httpx/client/client.go:238-252.
func Close(rt http.RoundTripper) {
	if closer, ok := rt.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
