// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"strings"
	"testing"
)

// limitModule is a module whose hook passes its start context through a chain of helpers, each
// returning a child of its argument, so that the summaries need several rounds and the walk of
// the hook visits several values.
var limitModule = map[string]string{"app.go": reviewHeader + boundedHelper + `
type key struct{}

func c1(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, 1) }
func c2(ctx context.Context) context.Context { return c1(ctx) }
func c3(ctx context.Context) context.Context { return c2(ctx) }
func c4(ctx context.Context) context.Context { return c3(ctx) }
func c5(ctx context.Context) context.Context { return c4(ctx) }
func c6(ctx context.Context) context.Context { return c5(ctx) }
func c7(ctx context.Context) context.Context { return c6(ctx) }
func c8(ctx context.Context) context.Context { return c7(ctx) }

var hook = fx.Hook{OnStart: func(ctx context.Context) error { // want
	return bounded(c8(ctx))
}}
`, "go.mod": reviewMod}

// TestScanLimitsReported covers thread 4993246972 for the flow walk and the summaries: a scan
// that stops at a limit is an error, never a clean result; the same module with the default
// limits reports its finding.
func TestScanLimitsReported(t *testing.T) {
	t.Parallel()
	tgt := fixtureTargets[0]
	cases := []struct {
		name string
		caps caps
		want string // substring of the error, empty: the finding is reported
	}{
		{"default", caps{}, ""},
		{"summary-rounds", caps{rounds: 1}, "result summaries"},
		{"walk-steps", caps{steps: 1}, "flow walk"},
		{"boundary-steps", caps{steps: maxWalkSteps}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testContext(t)
			prog, err := loadProgram(ctx, writeModule(t, limitModule), tgt)
			if err != nil {
				t.Fatalf("loadProgram() err = %v", err)
			}
			prog.caps = tc.caps
			if aerr := prog.analyze(ctx); aerr != nil {
				t.Fatalf("analyze() err = %v", aerr)
			}
			err = prog.caps.hit
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("limit error = %v, want one containing %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("limit error = %v, want none", err)
			}
		})
	}
}
