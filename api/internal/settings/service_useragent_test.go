// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package settings

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lusoris/SnatchArr/api/internal/domain"
)

// TestBuildUpdateParamsUserAgentFieldValue covers HTTP byte rules at the save boundary.
func TestBuildUpdateParamsUserAgentFieldValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, value string
		valid       bool
	}{
		{"negative NUL", "a\x00b", false},
		{"negative DEL", "a\x7fb", false},
		{"negative trailing CR", "a\r", false},
		{"negative trailing LF", "a\n", false},
		{"positive HTAB", "a\tb", true},
		{"positive obs-text", "a\u0080\u00ff", true},
		{"boundary 200 bytes", strings.Repeat("a", 200), true},
		{"boundary 201 bytes", strings.Repeat("a", 201), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := domain.Settings{
				HistoryRetentionDays:   30,
				UserAgent:              tc.value,
				SearchPriorityPreset:   domain.MediaFirstPreset(),
				DownloadPriorityPreset: domain.MediaFirstPreset(),
			}
			params, err := buildUpdateParams(in, time.Time{})
			if tc.valid && (err != nil || params.UserAgent != tc.value) {
				t.Errorf("buildUpdateParams(%q) = %q, %v; want value", tc.value, params.UserAgent, err)
			}
			if !tc.valid && !errors.Is(err, domain.ErrInvalid) {
				t.Errorf("buildUpdateParams(%q) error = %v, want ErrInvalid", tc.value, err)
			}
		})
	}
}
