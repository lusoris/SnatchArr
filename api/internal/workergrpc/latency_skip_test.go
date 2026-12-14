// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package workergrpc

import "testing"

const (
	latencySkipRace = "wall-clock latency bounds are checked in the serial latency step " +
		"(Makefile target api-latency), not under the race detector"
	latencySkipCover = "wall-clock latency bounds are checked in the serial latency step " +
		"(Makefile target api-latency), not in the coverage run"
)

// latencySkipReason returns why a wall-clock latency test must skip in this build, or "" to run.
// The race message wins when both the race detector and a coverage mode are set.
func latencySkipReason(race bool, coverMode string) string {
	if race {
		return latencySkipRace
	}
	if coverMode != "" {
		return latencySkipCover
	}
	return ""
}

// TestLatencySkipReason covers the skip decision: plain run, race, each cover mode, both set.
func TestLatencySkipReason(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		race      bool
		coverMode string
		want      string
	}{
		{"plain run", false, "", ""},
		{"race detector", true, "", latencySkipRace},
		{"cover atomic", false, "atomic", latencySkipCover},
		{"cover set", false, "set", latencySkipCover},
		{"cover count", false, "count", latencySkipCover},
		{"race wins over cover", true, "atomic", latencySkipRace},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := latencySkipReason(tc.race, tc.coverMode); got != tc.want {
				t.Fatalf("latencySkipReason(%v, %q) = %q, want %q", tc.race, tc.coverMode, got, tc.want)
			}
		})
	}
}
