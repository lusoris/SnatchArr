// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"slices"
	"testing"
)

// sourceryFlowFixtures holds one module per accepted Sourcery thread of the flow walk; each fails
// on the code before the fix. The format is that of reviewFixtures.
var sourceryFlowFixtures = map[string]reviewCase{
	// Thread 4993247002: a variable of the function that is read, or whose closure is called,
	// before the only store of the start context holds nothing then.
	"cell-read-before-store": {files: map[string]string{"app.go": reviewHeader + boundedHelper + `
var beforeStore = fx.Hook{OnStart: func(ctx context.Context) error {
	var c context.Context
	read := func() error { return bounded(c) }
	err := read()
	c = ctx
	return err
}}

var afterStore = fx.Hook{OnStart: func(ctx context.Context) error { // want
	var c context.Context
	c = ctx
	read := func() error { return bounded(c) }
	return read()
}}

var storeInOneArm = fx.Hook{OnStart: func(ctx context.Context) error { // want
	var c context.Context
	if time.Now().IsZero() {
		c = ctx
	}
	read := func() error { return bounded(c) }
	return read()
}}

var storeAfterEscape = fx.Hook{OnStart: func(ctx context.Context) error { // want
	var c context.Context
	read := func() error { return bounded(c) }
	go func() { _ = read() }()
	c = ctx
	return nil
}}
`, "go.mod": reviewMod}},
	// Thread 4993247013: the start context boxed into an interface and asserted back is still the
	// start context, with and without the comma-ok form; a fresh context boxed is not.
	"interface-roundtrip": {files: map[string]string{"app.go": reviewHeader + boundedHelper + `
var viaAssert = fx.Hook{OnStart: func(ctx context.Context) error { // want
	var x any = ctx
	return bounded(x.(context.Context))
}}

var viaAssertOk = fx.Hook{OnStart: func(ctx context.Context) error { // want
	var x any = ctx
	c, ok := x.(context.Context)
	if !ok {
		return nil
	}
	return bounded(c)
}}

var viaFreshBox = fx.Hook{OnStart: func(ctx context.Context) error {
	_ = ctx
	var x any = context.Background()
	return bounded(x.(context.Context))
}}

var otherAssert = fx.Hook{OnStart: func(ctx context.Context) error {
	var x any = ctx
	_, _ = x.(interface{ String() string })
	return nil
}}
`, "go.mod": reviewMod}},
	// Thread 4993247020: a deferred closure sees the variable as it is at the exit, so a store
	// between the defer and the exit wins; a true escape stays conservative.
	"deferred-at-exit": {files: map[string]string{"app.go": reviewHeader + boundedHelper + `
var sink []func()

var deferReassigned = fx.Hook{OnStart: func(ctx context.Context) error {
	defer func() { _ = bounded(ctx) }()
	ctx = context.Background()
	return nil
}}

var deferKept = fx.Hook{OnStart: func(ctx context.Context) error { // want
	defer func() { _ = bounded(ctx) }()
	return nil
}}

var deferOneArm = fx.Hook{OnStart: func(ctx context.Context) error { // want
	defer func() { _ = bounded(ctx) }()
	if time.Now().IsZero() {
		ctx = context.Background()
	}
	return nil
}}

var deferRestored = fx.Hook{OnStart: func(ctx context.Context) error { // want
	start := ctx
	defer func() { _ = bounded(ctx) }()
	ctx = context.Background()
	ctx = start
	return nil
}}

var escapeReassigned = fx.Hook{OnStart: func(ctx context.Context) error { // want
	sink = append(sink, func() { _ = bounded(ctx) })
	ctx = context.Background()
	return nil
}}
`, "go.mod": reviewMod}},
}

// TestScanSourceryFlow replays the flow-walk fixtures of the Sourcery threads.
func TestScanSourceryFlow(t *testing.T) {
	t.Parallel()
	for name, tc := range sourceryFlowFixtures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := scanTargets(testContext(t), writeModule(t, tc.files), fixtureTargets)
			if err != nil {
				t.Fatalf("Scan() err = %v", err)
			}
			var have []string
			for _, f := range got {
				have = append(have, f.Pos)
			}
			if want := reviewWant(tc.files); !slices.Equal(have, want) {
				t.Fatalf("Scan() = %v, want findings at %v", got, want)
			}
		})
	}
}
