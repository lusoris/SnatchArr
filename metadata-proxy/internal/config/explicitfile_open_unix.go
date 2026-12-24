// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

//go:build unix

package config

import (
	"fmt"
	"os"
	"syscall"
)

// openConfigFile opens path for reading without waiting for a peer.
func openConfigFile(path string) (*os.File, error) {
	// O_NONBLOCK: a named pipe swapped in after the stat opens at once instead of blocking until a writer appears.
	// #nosec G304 -- operator-supplied config path from APP_METADATA_PROXY_CONFIG_FILE
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	return f, nil
}
