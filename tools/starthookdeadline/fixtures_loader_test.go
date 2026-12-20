// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

// boundedHelper is the helper most loader fixtures share: it wraps the context it is given in a
// fixed deadline.
const boundedHelper = `
func bounded(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
`

// loaderFixtures holds one module per accepted review thread of the loader, flow and resolution
// rewrite. Each is replayed by TestScanLoader against loaderCases.
var loaderFixtures = map[string]map[string]string{
	// Thread 2: two hooks on one line differ by column only.
	"same-line-hooks": {
		"app.go": `package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var a, b = fx.Hook{OnStart: func(ctx context.Context) error { c, f := context.WithTimeout(ctx, time.Second); f(); return c.Err() }}, fx.Hook{OnStart: func(ctx context.Context) error { c, f := context.WithTimeout(ctx, time.Second); f(); return c.Err() }}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 3: a tab after module and a trailing comment are valid go.mod grammar; the import of
	// example.com/m/sub must still resolve to the scanned package.
	"go-mod-grammar": {
		"app.go": `package app

import (
	"context"

	"example.com/m/sub"
	"go.uber.org/fx"
)

var hook = fx.Hook{OnStart: func(ctx context.Context) error { return sub.Check(ctx) }}
`,
		"sub/sub.go": `package sub

import (
	"context"
	"time"
)

func Check(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
`,
		"go.mod": "module\texample.com/m // owner\n\ngo 1.27\n",
	},
	// Thread 4: the post statement runs after the body, so bounded sees the start context.
	"for-post-statement": {
		"app.go": `package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)
` + boundedHelper + `
var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	c := ctx
	for i := 0; i < 1; c = context.Background() {
		if err := bounded(c); err != nil {
			return err
		}
		i++
	}
	return nil
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 5: the range assignment overwrites c before the only call.
	"range-assignment": {
		"app.go": `package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)
` + boundedHelper + `
var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	c := ctx
	for _, c = range []context.Context{context.Background()} {
		if err := bounded(c); err != nil {
			return err
		}
	}
	return nil
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 6: both arms overwrite c; a second hook overwrites it in one arm only.
	"branch-join": {
		"app.go": `package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)
` + boundedHelper + `
var both = fx.Hook{OnStart: func(ctx context.Context) error {
	c := ctx
	if time.Now().Unix() > 0 {
		c = context.Background()
	} else {
		c = context.TODO()
	}
	return bounded(c)
}}

var one = fx.Hook{OnStart: func(ctx context.Context) error {
	c := ctx
	if time.Now().Unix() > 0 {
		c = context.Background()
	}
	return bounded(c)
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 7: a child of the start context passed straight as an argument.
	"derived-argument": {
		"app.go": `package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

type key struct{}
` + boundedHelper + `
var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	return bounded(context.WithValue(ctx, key{}, 1))
}}

var detached = fx.Hook{OnStart: func(ctx context.Context) error {
	return bounded(context.WithoutCancel(ctx))
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 8: dot-imported fx, with a hook value and with explicit type arguments; a local
	// function named like an fx one stays out.
	"dot-import-fx": {
		"app.go": `package app

import (
	"context"
	"time"

	. "go.uber.org/fx"
)
` + boundedHelper + `
var literal = Hook{OnStart: bounded}

var helper = StartHook[func(context.Context) error](bounded)

func fine(ctx context.Context) error { return ctx.Err() }

var clean = StartHook[func(context.Context) error](fine)
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 9: Start is promoted from the embedded interface; the local implementation bounds it.
	"promoted-interface-method": {
		"app.go": `package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

type Starter interface {
	Start(ctx context.Context) error
}

type local struct{}

func (local) Start(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}

type Wrapper struct{ Starter }

var w = Wrapper{Starter: local{}}

var hook = fx.Hook{OnStart: func(ctx context.Context) error { return w.Start(ctx) }}

var method = fx.Hook{OnStart: w.Start}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 10: dot-imported context, directly and through a bound function value.
	"dot-import-context": {
		"app.go": `package app

import (
	. "context"
	"time"

	"go.uber.org/fx"
)

var direct = fx.Hook{OnStart: func(ctx Context) error {
	c, cancel := WithTimeout(ctx, time.Second)
	defer cancel()
	return c.Err()
}}

var bound = fx.Hook{OnStart: func(ctx Context) error {
	with := WithDeadline
	c, cancel := with(ctx, time.Now())
	defer cancel()
	return c.Err()
}}

func WithTimeoutLocal(ctx Context, d time.Duration) (Context, CancelFunc) { return ctx, func() {} }

var local = fx.Hook{OnStart: func(ctx Context) error {
	c, cancel := WithTimeoutLocal(ctx, time.Second)
	defer cancel()
	return c.Err()
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 11: package a imports b on Linux only, and b imports a on Windows only; each target
	// alone has an acyclic import graph.
	"exclusive-targets": {
		"app.go": `package app

import (
	"context"

	"example.com/m/a"
	"go.uber.org/fx"
)

var hook = fx.Hook{OnStart: func(ctx context.Context) error { return a.Run(ctx) }}
`,
		"a/a.go": `package a

import (
	"context"
	"time"
)

func Run(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
`,
		"a/a_linux.go": `package a

import "example.com/m/b"

var _ = b.Name
`,
		"b/b.go": `package b

const Name = "b"
`,
		"b/b_windows.go": `package b

import "example.com/m/a"

var _ = a.Run
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	// Thread 12: probe_linux.go and probe_windows.go define the same helper without any build
	// line; only the Windows one sets a deadline.
	"file-name-constraints": {
		"app.go": `package app

import (
	"context"

	"go.uber.org/fx"
)

var hook = fx.Hook{OnStart: func(ctx context.Context) error { return probe(ctx) }}
`,
		"probe_linux.go": `package app

import "context"

func probe(ctx context.Context) error { return ctx.Err() }
`,
		"probe_windows.go": `package app

import (
	"context"
	"time"
)

func probe(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
}

// loaderCases lists the findings each loader fixture must produce, in order.
var loaderCases = []struct {
	dir  string
	want []string
}{
	{"same-line-hooks", []string{"app.go:10: fx start hook wraps its start context in a fixed deadline", "app.go:10: fx start hook wraps its start context in a fixed deadline"}},
	{"go-mod-grammar", []string{"app.go:10: fx start hook passes its start context to example.com/m/sub.Check (argument 1)"}},
	{"for-post-statement", []string{"fx start hook passes its start context to example.com/m.bounded (argument 1)"}},
	{"range-assignment", []string{}},
	{"branch-join", []string{"app.go:26: fx start hook passes its start context to example.com/m.bounded (argument 1)"}},
	{"derived-argument", []string{"app.go:18: fx start hook passes its start context to example.com/m.bounded (argument 1)"}},
	{"dot-import-fx", []string{"app.go:16: fx start hook bounded wraps its start context", "app.go:18: fx start hook bounded wraps its start context"}},
	{"promoted-interface-method", []string{"app.go:26: fx start hook passes its start context to example.com/m.local.Start (argument 1)", "app.go:28: fx start hook w.Start wraps its start context"}},
	{"dot-import-context", []string{"app.go:10: fx start hook wraps its start context in a fixed deadline", "app.go:16: fx start hook wraps its start context in a fixed deadline"}},
	{"exclusive-targets", []string{"app.go:10: fx start hook passes its start context to example.com/m/a.Run (argument 1)"}},
	{"file-name-constraints", []string{"app.go:9: fx start hook passes its start context to example.com/m.probe (argument 1)"}},
}
