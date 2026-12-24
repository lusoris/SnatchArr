// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

//go:build !unix

package starthookdeadline

// makeFifo reports that this platform has no named pipes to create.
func makeFifo(string) (bool, error) {
	return false, nil
}
