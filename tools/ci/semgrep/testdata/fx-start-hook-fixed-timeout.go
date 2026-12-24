//go:build semgrep_fixture

package fixture

import (
	"context"
	"time"

	"go.uber.org/fx"
)

const bootTimeout = 5 * time.Second

func ensure(context.Context) error { return nil }

// fxStartHookFixedTimeout holds the start hooks the fx-start-hook-fixed-timeout
// rule must refuse: a fixed deadline on the hook's start context. It must allow
// a hook that passes its start context on.
func fxStartHookFixedTimeout(lc fx.Lifecycle) {
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			// ruleid: fx-start-hook-fixed-timeout
			bCtx, cancel := context.WithTimeout(ctx, bootTimeout)
			defer cancel()
			return ensure(bCtx)
		},
	})
	lc.Append(fx.Hook{
		OnStop: func(context.Context) error { return nil },
		OnStart: func(start context.Context) error {
			// ruleid: fx-start-hook-fixed-timeout
			bCtx, cancel := context.WithDeadline(start, time.Unix(0, 0))
			defer cancel()
			return ensure(bCtx)
		},
	})
	lc.Append(fx.StartHook(func(ctx context.Context) error {
		// ruleid: fx-start-hook-fixed-timeout
		bCtx, cancel := context.WithTimeoutCause(ctx, bootTimeout, context.Canceled)
		defer cancel()
		return ensure(bCtx)
	}))
	lc.Append(fx.StartStopHook(func(ctx context.Context) error {
		// ruleid: fx-start-hook-fixed-timeout
		bCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return ensure(bCtx)
	}, func(context.Context) error { return nil }))
	lc.Append(fx.StartHook(func(ctx context.Context) {
		// ruleid: fx-start-hook-fixed-timeout
		bCtx, cancel := context.WithTimeout(ctx, bootTimeout)
		defer cancel()
		_ = ensure(bCtx)
	}))
	lc.Append(fx.StartStopHook(func(start context.Context) {
		// ruleid: fx-start-hook-fixed-timeout
		bCtx, cancel := context.WithDeadline(start, time.Unix(0, 0))
		defer cancel()
		_ = ensure(bCtx)
	}, func(context.Context) {}))
	// A copy of the start context, or a context derived from it, is the same start context.
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			startCtx := ctx
			// ruleid: fx-start-hook-fixed-timeout
			bCtx, cancel := context.WithTimeout(startCtx, bootTimeout)
			defer cancel()
			return ensure(bCtx)
		},
	})
	lc.Append(fx.StartHook(func(ctx context.Context) error {
		dCtx, stop := context.WithCancel(ctx)
		defer stop()
		// ruleid: fx-start-hook-fixed-timeout
		bCtx, cancel := context.WithTimeout(dCtx, bootTimeout)
		defer cancel()
		return ensure(bCtx)
	}))
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			startCtx := ctx
			// ok: fx-start-hook-fixed-timeout
			return ensure(startCtx)
		},
	})
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			// ok: fx-start-hook-fixed-timeout
			return ensure(ctx)
		},
	})
	lc.Append(fx.StartHook(func(ctx context.Context) {
		// ok: fx-start-hook-fixed-timeout
		_ = ensure(ctx)
	}))
	// A stop function is no start hook, with or without a result.
	lc.Append(fx.StartStopHook(func(ctx context.Context) {
		// ok: fx-start-hook-fixed-timeout
		_ = ensure(ctx)
	}, func(ctx context.Context) {
		// ok: fx-start-hook-fixed-timeout
		sCtx, cancel := context.WithTimeout(ctx, bootTimeout)
		defer cancel()
		_ = ensure(sCtx)
	}))
}

// seed is no start hook: a caller outside fx may bound one step with a fixed
// deadline of its own.
func seed(ctx context.Context) error {
	// ok: fx-start-hook-fixed-timeout
	bCtx, cancel := context.WithTimeout(ctx, bootTimeout)
	defer cancel()
	return ensure(bCtx)
}
