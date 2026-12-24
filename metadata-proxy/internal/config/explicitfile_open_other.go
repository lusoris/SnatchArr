// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

//go:build !unix

package config

import (
	"fmt"
	"os"
)

// openConfigFile opens path for reading.
func openConfigFile(path string) (*os.File, error) {
	// #nosec G304 -- operator-supplied config path from APP_METADATA_PROXY_CONFIG_FILE
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	return f, nil
}
