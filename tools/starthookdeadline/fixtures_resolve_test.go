// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

// resolveFixtures holds one module per resolution case of the go/types rewrite. Each red one
// holds one start hook whose context reaches a fixed deadline; each green one a near miss.
var resolveFixtures = map[string]map[string]string{
	"loop-later-binding": {
		"app.go": `package app
import (
	"context"
	"time"
	"go.uber.org/fx"
)
func bounded(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	c := context.Background()
	for i := 0; i < 2; i++ {
		if err := bounded(c); err != nil { return err }
		c = ctx
	}
	return nil
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"range-later-binding": {
		"app.go": `package app
import (
	"context"
	"time"
	"go.uber.org/fx"
)
func bounded(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	c := context.Background()
	for range []int{1, 2} {
		if err := bounded(c); err != nil { return err }
		c = ctx
	}
	return nil
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"loop-then-overwrite": {
		"app.go": `package app
import (
	"context"
	"time"
	"go.uber.org/fx"
)
func bounded(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	c := context.Background()
	for range []int{1, 2} { c = ctx }
	c = context.Background()
	return bounded(c)
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"method-expression": {
		"app.go": `package app
import (
	"context"
	"time"
	"go.uber.org/fx"
)
type svc struct{}
func (svc) start(ctx context.Context) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	return svc.start(svc{}, ctx)
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"shadowed-fx": {
		"app.go": `package app
import (
	"context"
	"time"
	"go.uber.org/fx"
)
var _ = fx.Hook{}
type fakeFX struct{}
func (fakeFX) StartHook(fn func(context.Context) error) any { return fn }
func (fakeFX) StartStopHook(fn func(context.Context) error, stop func()) any { return fn }
func register() {
	fx := fakeFX{}
	_ = fx.StartHook(func(ctx context.Context) error {
		child, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return child.Err()
	})
	_ = fx.StartStopHook(func(ctx context.Context) error {
		child, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return child.Err()
	}, func(){})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"build-variants": {
		"app.go": `package app
import (
	"context"
	"go.uber.org/fx"
)
var hook = fx.Hook{OnStart: func(ctx context.Context) error { return probe(ctx) }}
`,
		"a.go": `//go:build !bounded

package app
import "context"
func probe(ctx context.Context) error { return ctx.Err() }
`,
		"z.go": `//go:build bounded

package app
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
	"alias-hook-context": {
		"app.go": `package app
import (
	"context"
	"time"
	"go.uber.org/fx"
)
type C = context.Context
var hook = fx.Hook{OnStart: func(ctx C) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"alias-helper-context": {
		"app.go": `package app
import (
	"context"
	"time"
	"go.uber.org/fx"
)
type C = context.Context
func bounded(ctx C) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
var hook = fx.Hook{OnStart: func(ctx context.Context) error { return bounded(ctx) }}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"defined-context": {
		"app.go": `package app
import (
	"context"
	"time"
	"go.uber.org/fx"
)
type D context.Context
func viaD(ctx D) error {
	child, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return child.Err()
}
var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	return viaD(ctx)
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"package-level-hook": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

type svc struct{}

func (svc) start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

var hook = fx.Hook{OnStart: func(ctx context.Context) error {
	s := svc{}
	return s.start(ctx)
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"sibling-block": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

type quiet struct{}

func (quiet) start(ctx context.Context) error { return ctx.Err() }

type bounded struct{}

func (bounded) start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle) {
	{
		s := bounded{}
		lc.Append(fx.Hook{OnStart: func(ctx context.Context) error { return s.start(ctx) }})
	}
	{
		s := quiet{}
		_ = s
	}
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"local-closure": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

func check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		check := func(context.Context) error { return nil }
		return check(ctx)
	}})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"overwritten-context": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

func check(ctx context.Context) error {
	ctx = context.Background()
	own, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return own.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error { return check(ctx) }})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"nested-block-overwrite": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

func check(ctx context.Context) error {
	{
		ctx = context.Background()
	}
	own, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return own.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error { return check(ctx) }})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"alias-before-overwrite": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

func check(ctx context.Context) error {
	start := ctx
	// The parameter is overwritten; start still holds the start context.
	ctx = context.Background()
	own, cancel := context.WithTimeout(start, time.Second)
	defer cancel()
	_ = ctx
	return own.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error { return check(ctx) }})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"nested-shadow": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

func check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		{
			ctx := context.Background()
			_ = ctx
		}
		return check(ctx)
	}})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"withcancel-child": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

func check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		return check(child)
	}})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"withcancel-background": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

func check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		child, cancel := context.WithCancel(context.Background())
		defer cancel()
		_ = ctx
		return check(child)
	}})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"errgroup-child": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
	"golang.org/x/sync/errgroup"
)

var _ = time.Second

func check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		g, child := errgroup.WithContext(ctx)
		_ = g
		return check(child)
	}})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"second-implementer": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

type starter interface {
	Start(ctx context.Context) error
}

type alpha struct{}

func (alpha) Start(ctx context.Context) error { return ctx.Err() }

type beta struct{}

func (beta) Start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle, s starter) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error { return s.Start(ctx) }})
}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
	"line-order": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

var _ = time.Second

var early = fx.Hook{OnStart: func(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}}

// padding line 0
// padding line 1
// padding line 2
// padding line 3
// padding line 4
// padding line 5
// padding line 6
// padding line 7
// padding line 8
// padding line 9
// padding line 10
// padding line 11
// padding line 12
// padding line 13
// padding line 14
// padding line 15
// padding line 16
// padding line 17
// padding line 18
// padding line 19
// padding line 20
// padding line 21
// padding line 22
// padding line 23
// padding line 24
// padding line 25
// padding line 26
// padding line 27
// padding line 28
// padding line 29
// padding line 30
// padding line 31
// padding line 32
// padding line 33
// padding line 34
// padding line 35
// padding line 36
// padding line 37
// padding line 38
// padding line 39
// padding line 40
// padding line 41
// padding line 42
// padding line 43
// padding line 44
// padding line 45
// padding line 46
// padding line 47
// padding line 48
// padding line 49
// padding line 50
// padding line 51
// padding line 52
// padding line 53
// padding line 54
// padding line 55
// padding line 56
// padding line 57
// padding line 58
// padding line 59
// padding line 60
// padding line 61
// padding line 62
// padding line 63
// padding line 64
// padding line 65
// padding line 66
// padding line 67
// padding line 68
// padding line 69
// padding line 70
// padding line 71
// padding line 72
// padding line 73
// padding line 74
// padding line 75
// padding line 76
// padding line 77
// padding line 78
// padding line 79
// padding line 80
// padding line 81
// padding line 82
// padding line 83
// padding line 84
// padding line 85
// padding line 86
// padding line 87
// padding line 88
// padding line 89

var late = fx.Hook{OnStart: func(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}}
`,
		"go.mod": "module example.com/m\n\ngo 1.27\n",
	},
}

// resolveCases lists the findings each resolve fixture must produce, in order.
var resolveCases = []struct {
	dir  string
	want []string
}{
	{"loop-later-binding", []string{"fx start hook passes its start context to example.com/m.bounded (argument 1)"}},
	{"range-later-binding", []string{"fx start hook passes its start context to example.com/m.bounded (argument 1)"}},
	{"loop-then-overwrite", []string{}},
	{"method-expression", []string{"fx start hook passes its start context to example.com/m.svc.start (argument 2)"}},
	{"shadowed-fx", []string{}},
	{"build-variants", []string{"fx start hook passes its start context to example.com/m.probe (argument 1)"}},
	{"alias-hook-context", []string{"fx start hook wraps its start context in a fixed deadline"}},
	{"alias-helper-context", []string{"fx start hook passes its start context to example.com/m.bounded (argument 1)"}},
	{"defined-context", []string{"fx start hook passes its start context to example.com/m.viaD (argument 1)"}},
	{"package-level-hook", []string{"app.go:24: fx start hook passes its start context to example.com/m.svc.start (argument 1)"}},
	{"sibling-block", []string{"app.go:31: fx start hook passes its start context to example.com/m.bounded.start (argument 1)"}},
	{"local-closure", []string{}},
	{"overwritten-context", []string{}},
	{"nested-block-overwrite", []string{}},
	{"alias-before-overwrite", []string{"app.go:27: fx start hook passes its start context to example.com/m.check (argument 1)"}},
	{"nested-shadow", []string{"app.go:23: fx start hook passes its start context to example.com/m.check (argument 1)"}},
	{"withcancel-child", []string{"app.go:23: fx start hook passes its start context to example.com/m.check (argument 1)"}},
	{"withcancel-background", []string{}},
	{"errgroup-child", []string{"app.go:24: fx start hook passes its start context to example.com/m.check (argument 1)"}},
	{"second-implementer", []string{"app.go:33: fx start hook passes its start context to example.com/m.beta.Start (argument 1)"}},
	{"line-order", []string{"app.go:16: fx start hook wraps its start context in a fixed deadline", "app.go:113: fx start hook wraps its start context in a fixed deadline"}},
}
