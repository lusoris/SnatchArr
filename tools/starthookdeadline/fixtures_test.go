// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

// fixtures holds one Go module per test case, written to a temp dir by writeModule. The
// sources live in strings so that the repository's own scanners (Semgrep over tracked Go
// files, golangci-lint) do not read them as code: several plant the pattern on purpose.
var fixtures = map[string]map[string]string{
	"clean": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

// fresh bounds a context of its own, not the one it is given.
func fresh(ctx context.Context) error {
	own, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = ctx
	return own.Err()
}

// second bounds its second context parameter only.
func second(ctx, other context.Context) error {
	o, cancel := context.WithTimeout(other, time.Second)
	defer cancel()
	return o.Err()
}

// stop bounds the stop context, which no start hook reaches.
func stop(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func cancelOnly(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	return ctx.Err()
}

func loop(ctx context.Context, n int) error {
	if n == 0 {
		return cancelOnly(ctx)
	}
	return loop(ctx, n-1)
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			if err := fresh(ctx); err != nil {
				return err
			}
			if err := second(ctx, context.Background()); err != nil {
				return err
			}
			return loop(ctx, 3)
		},
		OnStop: func(ctx context.Context) error { return stop(ctx) },
	})
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
	"cross-package": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"

	"go.uber.org/fx"

	"example.com/m/sub"
)

func register(lc fx.Lifecycle) {
	lc.Append(fx.StartStopHook(func(ctx context.Context) error { return sub.Check(ctx) }, func() {}))
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
		"sub/sub.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package sub

import (
	"context"
	"time"
)

// Check bounds its own work.
func Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}
`,
	},
	"field-receiver": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

type dep struct{}

func (*dep) Warm(ctx context.Context) error {
	ctx, cancel := context.WithDeadline(ctx, time.Now())
	defer cancel()
	return ctx.Err()
}

type server struct{ cache *dep }

func (s *server) start(ctx context.Context) error { return s.cache.Warm(ctx) }

func register(lc fx.Lifecycle, s *server) {
	lc.Append(fx.StartHook(func(ctx context.Context) error { return s.start(ctx) }))
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
	"helper": {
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
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error { return check(ctx) }})
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
	"helper-alias": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

func check(parent context.Context) error {
	base := parent
	ctx, cancel := context.WithDeadline(base, time.Time{})
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		start := ctx
		return check(start)
	}})
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
	"inline": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	fxa "go.uber.org/fx"
)

func register(lc fxa.Lifecycle) {
	lc.Append(fxa.Hook{OnStart: func(c context.Context) error {
		c, cancel := context.WithTimeout(c, time.Second)
		defer cancel()
		return c.Err()
	}})
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
	"interface-dispatch": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

type checker interface {
	Get(ctx context.Context) error
	IsEnabled(ctx context.Context) bool
}

type store struct{}

func (store) IsEnabled(context.Context) bool { return true }

func (store) Get(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func boot(ctx context.Context, c checker) error { return c.Get(ctx) }

func register(lc fx.Lifecycle, c checker) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error { return boot(ctx, c) }})
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
	"method-value": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

type svc struct{}

func (svc) start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle, s svc) {
	lc.Append(fx.Hook{OnStart: s.start})
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
	"same-name-other-type": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

type checker interface {
	Get(ctx context.Context) error
	IsEnabled(ctx context.Context) bool
}

// modules implements checker and keeps the context as it comes.
type modules struct{}

func (modules) IsEnabled(context.Context) bool { return true }

func (modules) Get(ctx context.Context) error { return ctx.Err() }

// requests has a Get of its own that bounds its I/O, but no IsEnabled: it is not a checker.
type requests struct{}

func (requests) Get(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

func boot(ctx context.Context, c checker) error { return c.Get(ctx) }

func register(lc fx.Lifecycle, m *modules) {
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error { return boot(ctx, m) }})
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
	"two-level": {
		"app.go": `// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package app

import (
	"context"
	"time"

	"go.uber.org/fx"
)

type svc struct{}

func (svc) boot(name string, ctx context.Context) error { return probe(ctx) }

func probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeoutCause(ctx, time.Second, nil)
	defer cancel()
	return ctx.Err()
}

func register(lc fx.Lifecycle, s svc) {
	lc.Append(fx.StartHook(func(ctx context.Context) error { return s.boot("x", ctx) }))
}
`,
		"go.mod": `module example.com/m

go 1.27
`,
	},
}
