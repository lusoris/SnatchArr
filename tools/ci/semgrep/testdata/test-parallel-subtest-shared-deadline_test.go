//go:build semgrep_fixture

package fixture

import (
	"context"
	ctxpkg "context"
	"testing"
	"time"
)

func useSharedDeadline(context.Context) error { return nil }

type deadlineKey struct{}

// testParallelSubtestSharedDeadline holds the shapes the
// test-parallel-subtest-shared-deadline rule must refuse: a deadline context
// made before t.Run and used inside a subtest that calls t.Parallel. It must
// allow a deadline made inside the subtest, a parent deadline used by a
// subtest that runs in sequence, and a parent context without a deadline.
func testParallelSubtestSharedDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// ruleid: test-parallel-subtest-shared-deadline
			if err := useSharedDeadline(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("single", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	// The finding sits on the context name, not on the literal around it.
	t.Run("multi-line literal", func(t *testing.T) {
		t.Parallel()
		// ok: test-parallel-subtest-shared-deadline
		_ = []context.Context{
			// ruleid: test-parallel-subtest-shared-deadline
			ctx,
		}
	})

	// ok: test-parallel-subtest-shared-deadline
	_ = useSharedDeadline(ctx)

	t.Run("sequential", func(t *testing.T) {
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

func testParallelSubtestSharedDeadlineAt(t *testing.T) {
	var ctx context.Context
	var cancel context.CancelFunc
	ctx, cancel = context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()

	t.Run("assigned", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

func testParallelSubtestOwnDeadline(t *testing.T) {
	base := t.Context()

	t.Run("own", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	t.Run("no deadline", func(t *testing.T) {
		t.Parallel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(base)
	})
}

// testParallelSubtestShadowedDeadline: a same-named context made inside the
// subtest is a new variable; uses before its declaration still reach the
// parent deadline.
func testParallelSubtestShadowedDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_ = useSharedDeadline(ctx)

	t.Run("shadow", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	t.Run("single shadow", func(t *testing.T) {
		t.Parallel()
		// ok: test-parallel-subtest-shared-deadline
		ctx := t.Context()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	t.Run("use before shadow", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

func testParallelSubtestGroupDeadline(t *testing.T) {
	t.Run("group", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()

		t.Run("leaf", func(t *testing.T) {
			t.Parallel()
			// ruleid: test-parallel-subtest-shared-deadline
			_ = useSharedDeadline(ctx)
		})
	})
}

// testParallelSubtestAliasedDeadline: a copy or a derived context of the
// parent deadline carries the same deadline.
func testParallelSubtestAliasedDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	shared := ctx

	t.Run("copy", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(shared)
	})

	t.Run("derived", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		inner, stop := context.WithCancel(ctx)
		defer stop()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(inner)
	})

	t.Run("method", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		<-ctx.Done()
	})
}

// testParallelSubtestDeadlineNames: other names for the testing.T parameters
// and for the context package import.
func testParallelSubtestDeadlineNames(tt *testing.T) {
	ctx, cancel := ctxpkg.WithTimeout(tt.Context(), 30*time.Second)
	defer cancel()

	tt.Run("names", func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

// testParallelSubtestDeadlineBeforeParallel: uses before t.Parallel() run
// while the deadline is fresh; a deadline the subtest makes before its own
// t.Parallel() still waits with it.
func testParallelSubtestDeadlineBeforeParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	t.Run("setup", func(t *testing.T) {
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
		t.Parallel()
	})

	t.Run("own before parallel", func(t *testing.T) {
		own, stop := context.WithTimeout(t.Context(), 30*time.Second)
		defer stop()
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(own)
	})
}

// testParallelSubtestUnrelatedDeadline: a parent deadline used only by the
// parent and by sequential subtests, next to parallel subtests that do not
// use it.
func testParallelSubtestUnrelatedDeadline(t *testing.T) {
	// ok: test-parallel-subtest-shared-deadline
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// ok: test-parallel-subtest-shared-deadline
	_ = useSharedDeadline(ctx)

	t.Run("sequential first", func(t *testing.T) {
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	t.Run("unrelated", func(t *testing.T) {
		t.Parallel()
		_ = useSharedDeadline(t.Context())
	})
}

// testParallelSubtestSequentialBeforeParallel: a subtest that runs in
// sequence may use the parent deadline before a parallel subtest; the
// parallel use of the same deadline is still refused.
func testParallelSubtestSequentialBeforeParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	t.Run("sequential", func(t *testing.T) {
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	t.Run("parallel", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

// testParallelSubtestParentDerivedDeadline: a context the parent derives from
// its deadline context before t.Run carries the same deadline, also through a
// chain of derivations; WithoutCancel drops the deadline and a context derived
// from one without a deadline has none.
func testParallelSubtestParentDerivedDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	derived, stop := context.WithCancel(ctx)
	defer stop()
	valued := ctxpkg.WithValue(derived, deadlineKey{}, "v")
	detached := context.WithoutCancel(ctx)
	plain, stopPlain := context.WithCancel(t.Context())
	defer stopPlain()

	t.Run("derived", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(derived)
	})

	t.Run("derived chain", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(valued)
	})

	t.Run("without cancel", func(t *testing.T) {
		t.Parallel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(detached)
	})

	t.Run("no deadline", func(t *testing.T) {
		t.Parallel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(plain)
	})
}

// testParallelSubtestFuncValue: a parallel subtest written as a func value,
// declared or assigned before t.Run receives it, with a *testing.T name of
// its own, captures the parent deadline the same way a func literal does.
// A func value that runs in sequence, or makes its own deadline after
// t.Parallel(), stays allowed.
func testParallelSubtestFuncValue(tt *testing.T) {
	ctx, cancel := context.WithTimeout(tt.Context(), 30*time.Second)
	defer cancel()

	sub := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	tt.Run("func value", sub)

	var assigned func(*testing.T)
	assigned = func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	tt.Run("func value assigned", assigned)

	sequential := func(st *testing.T) {
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	tt.Run("func value sequential", sequential)

	own := func(st *testing.T) {
		st.Parallel()
		ctx, cancel := context.WithTimeout(st.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	tt.Run("func value own deadline", own)
}

// testParallelSubtestLaterDeclaration: a same-named declaration in one
// subtest, or in a nested block of the same subtest, hides only its own
// uses; the sibling subtest and the uses after the block still reach the
// parent deadline.
func testParallelSubtestLaterDeclaration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	t.Run("own", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	t.Run("sibling", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	t.Run("after nested declaration", func(t *testing.T) {
		t.Parallel()
		if t.Name() != "" {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			// ok: test-parallel-subtest-shared-deadline
			_ = useSharedDeadline(ctx)
		}
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

// testParallelSubtestFuncValueForms: a parallel func value declared with var
// or with a type, or handed to t.Run in a loop, still hands the parent
// deadline to a parallel subtest.
func testParallelSubtestFuncValueForms(tt *testing.T) {
	ctx, cancel := context.WithTimeout(tt.Context(), 30*time.Second)
	defer cancel()

	var viaVar = func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	tt.Run("var", viaVar)

	var viaTypedVar func(*testing.T) = func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	tt.Run("typed var", viaTypedVar)

	looped := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	for _, name := range []string{"a", "b"} {
		tt.Run(name, looped)
	}
}

// testParallelSubtestFuncValueAlias: a parallel func value that reaches t.Run
// through an alias, written three ways, each with a callback of its own so a
// miss in one alias form shows.
func testParallelSubtestFuncValueAlias(tt *testing.T) {
	ctx, cancel := context.WithTimeout(tt.Context(), 30*time.Second)
	defer cancel()

	short := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	alias := short
	tt.Run("alias", alias)

	long := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	var varAlias = long
	tt.Run("var alias", varAlias)

	typed := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	var typedAlias func(*testing.T) = typed
	tt.Run("typed var alias", typedAlias)
}

// testParallelSubtestFuncValueNotRun: a parallel func value that no t.Run
// receives never waits in t.Parallel, and a parent use of the deadline
// before or after t.Run is not a subtest use.
func testParallelSubtestFuncValueNotRun(tt *testing.T) {
	ctx, cancel := context.WithTimeout(tt.Context(), 30*time.Second)
	defer cancel()

	unused := func(st *testing.T) {
		st.Parallel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	_ = unused

	between := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	// ok: test-parallel-subtest-shared-deadline
	_ = useSharedDeadline(ctx)
	tt.Run("between", between)
	// ok: test-parallel-subtest-shared-deadline
	_ = useSharedDeadline(ctx)
}

// testParallelSubtestRunInCondition: t.Run may stand in an if condition, as
// the operand of ! or &&, directly or through an alias; a parallel func value
// that an if condition only compares with nil is never run.
func testParallelSubtestRunInCondition(tt *testing.T) {
	ctx, cancel := context.WithTimeout(tt.Context(), 30*time.Second)
	defer cancel()

	ifNot := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	if !tt.Run("if not", ifNot) {
		return
	}

	viaAlias := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	ifNotAlias := viaAlias
	if !tt.Run("if not alias", ifNotAlias) {
		return
	}

	ifAnd := func(st *testing.T) {
		st.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	if tt.Name() != "" && !tt.Run("if and", ifAnd) {
		return
	}

	nilCheck := func(st *testing.T) {
		st.Parallel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	}
	if nilCheck == nil {
		tt.Fatal("missing subtest")
	}
}
