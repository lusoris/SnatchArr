// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

//go:build unix

package starthookdeadline

import "syscall"

// makeFifo creates a named pipe at path; the bool says whether this platform has them.
func makeFifo(path string) (bool, error) {
	return true, syscall.Mkfifo(path, 0o600)
}
