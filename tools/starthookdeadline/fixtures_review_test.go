// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"slices"
	"strconv"
	"strings"
)

// reviewCase is one module of the review-round tests. Every line that ends in "// want" must carry
// exactly one finding, and no other line may; err, when set, is a substring of the scan error.
type reviewCase struct {
	files   map[string]string
	targets []target // fixtureTargets when empty
	err     string
}

// reviewHeader opens a fixture file that holds hooks.
const reviewHeader = `package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)
`

const reviewMod = "module example.com/m\n\ngo 1.27\n"

// reviewFixtures holds one module per accepted finding of the review round; each fails on the
// code before the fix.
var reviewFixtures = map[string]reviewCase{
	// A closure no instruction uses never runs; one that is called does.
	"unused-closure": {files: map[string]string{"app.go": reviewHeader + boundedHelper + `
var unused = fx.Hook{OnStart: func(ctx context.Context) error {
	_ = func() error { return bounded(ctx) }
	return nil
}}

var used = fx.Hook{OnStart: func(ctx context.Context) error { // want
	run := func() error { return bounded(ctx) }
	return run()
}}
`, "go.mod": reviewMod}},
	// A store of another value into a variable that holds the start context overwrites it for
	// the loads it reaches, in the function and in a closure bound after it.
	"overwritten-cell": {files: map[string]string{"app.go": reviewHeader + boundedHelper + `
var closureAfter = fx.Hook{OnStart: func(ctx context.Context) error {
	ctx = context.Background()
	run := func() error { return bounded(ctx) }
	return run()
}}

var loadAfter = fx.Hook{OnStart: func(ctx context.Context) error {
	defer func() { _ = ctx }()
	ctx = context.Background()
	return bounded(ctx)
}}

var oneArm = fx.Hook{OnStart: func(ctx context.Context) error { // want
	if time.Now().IsZero() {
		ctx = context.Background()
	}
	run := func() error { return bounded(ctx) }
	return run()
}}

var loadOneArm = fx.Hook{OnStart: func(ctx context.Context) error { // want
	defer func() { _ = ctx }()
	if time.Now().IsZero() {
		ctx = context.Background()
	}
	return bounded(ctx)
}}
`, "go.mod": reviewMod}},
	// A helper that returns a child of its argument passes the start context on; one that returns
	// a fresh context does not.
	"returned-context": {files: map[string]string{"app.go": reviewHeader + boundedHelper + `
type key struct{}

func child(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, 1) }

func fresh(ctx context.Context) context.Context {
	_ = ctx
	return context.Background()
}

func pair(ctx context.Context) (context.Context, error) { return child(ctx), nil }

var viaChild = fx.Hook{OnStart: func(ctx context.Context) error { // want
	return bounded(child(ctx))
}}

var viaFresh = fx.Hook{OnStart: func(ctx context.Context) error {
	return bounded(fresh(ctx))
}}

var viaPair = fx.Hook{OnStart: func(ctx context.Context) error { // want
	c, err := pair(ctx)
	if err != nil {
		return err
	}
	return bounded(c)
}}
`, "go.mod": reviewMod}},
	// A start hook held in a variable is the function assigned to it.
	"hook-variable": {files: map[string]string{"app.go": reviewHeader + boundedHelper + `
var start = bounded

var fromVar = fx.Hook{OnStart: start} // want

func register(lc fx.Lifecycle) {
	own := func(ctx context.Context) error { return bounded(ctx) }
	lc.Append(fx.Hook{OnStart: own}) // want
	clean := func(ctx context.Context) error { return ctx.Err() }
	lc.Append(fx.Hook{OnStart: clean})
	lc.Append(fx.StartHook(start)) // want
}
`, "go.mod": reviewMod}},
	// Methods of a generic receiver are indexed, and its instances take part in interface dispatch.
	"generic-receiver": {files: map[string]string{"app.go": reviewHeader + `
type box[T any] struct{ v T }

func (b box[T]) Start(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_ = b.v
	return child.Err()
}

type starter interface {
	Start(ctx context.Context) error
}

func run(s starter, ctx context.Context) error { return s.Start(ctx) }

var direct = fx.Hook{OnStart: func(ctx context.Context) error { // want
	return box[int]{}.Start(ctx)
}}

var dispatch = fx.Hook{OnStart: func(ctx context.Context) error { // want
	return run(box[string]{}, ctx)
}}
`, "go.mod": reviewMod}},
	// An interface call on a value converted in the same function reaches that type's method only.
	"known-receiver": {files: map[string]string{"app.go": reviewHeader + `
type starter interface {
	Start(ctx context.Context) error
}

type safe struct{}

func (safe) Start(ctx context.Context) error { return ctx.Err() }

type timed struct{}

func (*timed) Start(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}

var known = fx.Hook{OnStart: func(ctx context.Context) error {
	var s starter = safe{}
	return s.Start(ctx)
}}

var knownPtr = fx.Hook{OnStart: func(ctx context.Context) error { // want
	var s starter = &timed{}
	return s.Start(ctx)
}}
`, "go.mod": reviewMod}},
	// The only file with the tag sits in a directory that no load without the tag lists.
	"tag-only-directory": {files: map[string]string{
		"go.mod": reviewMod,
		"app.go": "package app\n\nvar _ = 1\n",
		"hooks/h.go": "//go:build alpha\n\n" + reviewHeader + boundedHelper + `
var hook = fx.Hook{OnStart: func(ctx context.Context) error { // want
	return bounded(ctx)
}}
`,
	}},
	// A file behind two tags needs a load with both.
	"tag-combination": {files: map[string]string{
		"app.go":   "package app\n\nvar _ = 1\n",
		"alpha.go": "//go:build alpha\n\npackage app\n\nvar _ = 2\n",
		"beta.go":  "//go:build beta\n\npackage app\n\nvar _ = 3\n",
		"go.mod":   reviewMod,
		"both.go": "//go:build alpha && beta\n\n" + reviewHeader + boundedHelper + `
var hook = fx.Hook{OnStart: func(ctx context.Context) error { // want
	return bounded(ctx)
}}
`,
	}},
	// A file behind a tag and an architecture needs the load of that architecture with the tag.
	"tag-on-second-target": {targets: []target{{goos: "linux", goarch: "amd64"}, {goos: "linux", goarch: "arm64"}}, files: map[string]string{
		"app.go": "package app\n\nvar _ = 1\n",
		"go.mod": reviewMod,
		"arm.go": "//go:build arm64 && alpha\n\n" + reviewHeader + boundedHelper + `
var hook = fx.Hook{OnStart: func(ctx context.Context) error { // want
	return bounded(ctx)
}}
`,
	}},
	// No load selects the file: it needs a and b without d, and the loads have a, b or d alone, or all.
	"tag-gap": {err: "build tag set the scan does not load", files: map[string]string{
		"app.go": "package app\n\nvar _ = 1\n",
		"ab.go":  "//go:build a && b && !d\n\npackage app\n\nvar _ = 2\n",
		"d.go":   "//go:build d\n\npackage app\n\nvar _ = 3\n",
		"go.mod": reviewMod,
	}},
	// A type error in a package under web/, which nothing imports, does not fail the scan.
	"excluded-broken": {files: map[string]string{
		"app.go":            reviewHeader + "\nvar hook = fx.Hook{OnStart: func(ctx context.Context) error { return ctx.Err() }}\n\nvar _ = time.Second\n",
		"web/broken/bad.go": "package broken\n\nvar x int = \"s\"\n",
		"go.mod":            reviewMod,
	}},
	// The same package, imported by a scanned package, does.
	"imported-broken": {err: "load packages", files: map[string]string{
		"app.go":            "package app\n\nimport _ \"example.com/m/web/broken\"\n",
		"web/broken/bad.go": "package broken\n\nvar x int = \"s\"\n",
		"go.mod":            reviewMod,
	}},
}

// reviewWant lists the "file:line" of every "// want" line of a fixture, sorted.
func reviewWant(files map[string]string) []string {
	var want []string
	for name, body := range files {
		for i, text := range strings.Split(body, "\n") {
			if strings.HasSuffix(text, "// want") {
				want = append(want, name+":"+strconv.Itoa(i+1))
			}
		}
	}
	slices.Sort(want)
	return want
}
