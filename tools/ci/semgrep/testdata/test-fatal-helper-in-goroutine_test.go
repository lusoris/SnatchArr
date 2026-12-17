//go:build semgrep_fixture

package fixture

import (
	"testing"

	"github.com/lusoris/SnatchArr/api/internal/testkit/await"
	"github.com/lusoris/SnatchArr/api/internal/testkit/refuse"
)

// fatalAwaitInGoroutine documents a fatal-capable await from a goroutine.
func fatalAwaitInGoroutine(t *testing.T) {
	done := make(chan struct{})
	go func() {
		// ruleid: test-fatal-helper-in-goroutine
		await.Await(t, done, "goroutine completion")
	}()
}

// fatalListenerInGoroutine documents a fatal-capable listener from a goroutine.
func fatalListenerInGoroutine(t *testing.T) {
	go func() {
		// ruleid: test-fatal-helper-in-goroutine
		refuse.Listener(t)
	}()
}

// directFatalInGoroutine documents a direct fatal call from a goroutine.
func directFatalInGoroutine(t *testing.T) {
	go func() {
		// ruleid: test-fatal-helper-in-goroutine
		t.Fatalf("goroutine failed")
	}()
}

// fatalAwaitInDirectGo documents a directly launched fatal-capable await.
func fatalAwaitInDirectGo(t *testing.T) {
	done := make(chan struct{})
	// ruleid: test-fatal-helper-in-goroutine
	go await.Await(t, done, "signal")
}

// fatalMethodInDirectGo documents a directly launched fatal method.
func fatalMethodInDirectGo(t *testing.T) {
	// ruleid: test-fatal-helper-in-goroutine
	go t.Fatalf("goroutine failed")
}

// fatalHelperInGoArgument documents a helper evaluated before the goroutine starts.
func fatalHelperInGoArgument(t *testing.T) {
	// ok: test-fatal-helper-in-goroutine
	go func(u string) { _ = u }(refuse.Listener(t))
}

// helperArgInImmediateLiteral documents a helper argument in an immediate literal.
func helperArgInImmediateLiteral(t *testing.T) {
	func() {
		// ok: test-fatal-helper-in-goroutine
		go func(u string) { _ = u }(refuse.Listener(t))
	}()
}

// helperArgInDeferredLiteral documents a helper argument in a deferred literal.
func helperArgInDeferredLiteral(t *testing.T) {
	defer func() {
		// ok: test-fatal-helper-in-goroutine
		go func(u string) { _ = u }(refuse.Listener(t))
	}()
}

// helperArgInNestedGoroutine documents a helper argument in a nested goroutine.
func helperArgInNestedGoroutine(t *testing.T) {
	go func() {
		// ruleid: test-fatal-helper-in-goroutine
		go func(u string) { _ = u }(refuse.Listener(t))
	}()
}

// fatalBodyInImmediateLiteral documents a fatal call in an immediate literal goroutine.
func fatalBodyInImmediateLiteral(t *testing.T) {
	func() {
		go func(u string) {
			// ruleid: test-fatal-helper-in-goroutine
			t.Fatal(u)
		}("x")
	}()
}

// fatalInNestedBlock documents a fatal call in a nested block.
func fatalInNestedBlock(t *testing.T) {
	go func() {
		if true {
			// ruleid: test-fatal-helper-in-goroutine
			t.Fatal("x")
		}
	}()
}

// fatalBodyWithHelperArgument documents a fatal body with a helper argument.
func fatalBodyWithHelperArgument(t *testing.T) {
	go func(u string) {
		// ruleid: test-fatal-helper-in-goroutine
		t.Fatal(u)
		// ok: test-fatal-helper-in-goroutine
	}(refuse.Listener(t))
}

// helperSecondArgInImmediateLiteral documents a helper in a later argument position.
func helperSecondArgInImmediateLiteral(t *testing.T) {
	func() {
		// ok: test-fatal-helper-in-goroutine
		go func(a, u string) { _ = a + u }("x", refuse.Listener(t))
	}()
}

// fatalBodyWithGoArgument documents a fatal call in a goroutine body with an argument.
func fatalBodyWithGoArgument(t *testing.T) {
	// ruleid: test-fatal-helper-in-goroutine
	go func(u string) { t.Fatal(u) }("x")
}

// fatalOnSubtestReceiver documents a fatal call owned by the child test.
func fatalOnSubtestReceiver(t *testing.T) {
	go func() {
		t.Run("child", func(st *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			st.Fatal("child failed")
		})
	}()
}

// awaitOnSubtestReceiver documents a fatal-capable helper owned by the child test.
func awaitOnSubtestReceiver(t *testing.T) {
	done := make(chan struct{})
	go func() {
		t.Run("child", func(st *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			await.Await(st, done, "child")
		})
	}()
}

// fatalOnParentInSubtest documents a parent fatal call from the child callback.
func fatalOnParentInSubtest(t *testing.T) {
	go func() {
		t.Run("child", func(_ *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.Fatalf("parent failed")
		})
	}()
}

// fatalOnSubtestReceiverInNestedGo documents a child fatal from a nested goroutine.
func fatalOnSubtestReceiverInNestedGo(t *testing.T) {
	go func() {
		t.Run("child", func(st *testing.T) {
			go func() {
				// ruleid: test-fatal-helper-in-goroutine
				st.Fatal("nested goroutine failed")
			}()
		})
	}()
}

// awaitInTestGoroutine documents an await in the test goroutine.
func awaitInTestGoroutine(t *testing.T) {
	done := make(chan struct{})
	// ok: test-fatal-helper-in-goroutine
	await.Await(t, done, "test completion")
}

// errorInGoroutine documents a non-fatal report from a goroutine.
func errorInGoroutine(t *testing.T) {
	go func() {
		// ok: test-fatal-helper-in-goroutine
		t.Errorf("goroutine failed")
	}()
}

// awaitInCleanup documents an await in a cleanup callback.
func awaitInCleanup(t *testing.T) {
	done := make(chan struct{})
	t.Cleanup(func() {
		// ok: test-fatal-helper-in-goroutine
		await.Await(t, done, "cleanup completion")
	})
}

// parentFatalfInRun fails the parent from the child goroutine.
func parentFatalfInRun(t *testing.T) {
	t.Run("c", func(_ *testing.T) {
		// ruleid: test-fatal-helper-in-goroutine
		t.Fatalf("parent")
	})
}

// parentAwaitInRun passes the parent to a fatal-capable helper.
func parentAwaitInRun(t *testing.T, done <-chan struct{}) {
	t.Run("c", func(st *testing.T) {
		// ruleid: test-fatal-helper-in-goroutine
		await.Await(t, done, "parent")
	})
}

// parentListenerInGoArgument evaluates the listener on the subtest goroutine.
func parentListenerInGoArgument(t *testing.T, consume func(string)) {
	t.Run("c", func(st *testing.T) {
		// ruleid: test-fatal-helper-in-goroutine
		go consume(refuse.Listener(t))
	})
}

// parentSkipInBenchmarkRun skips the enclosing benchmark from its child.
func parentSkipInBenchmarkRun(bm *testing.B) {
	bm.Run("c", func(_ *testing.B) {
		// ruleid: test-fatal-helper-in-goroutine
		bm.SkipNow()
	})
}

// parentFatalInNestedRun fails the parent of a nested subtest.
func parentFatalInNestedRun(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		st.Run("b", func(_ *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			st.Fatal("parent")
		})
	})
}

// parentFatalInTableRun fails the enclosing subtest from a table case.
func parentFatalInTableRun(t *testing.T, names []string) {
	t.Run("a", func(st *testing.T) {
		for _, name := range names {
			st.Run(name, func(_ *testing.T) {
				// ruleid: test-fatal-helper-in-goroutine
				st.Fatal("parent")
			})
		}
	})
}

// shadowedReceiverInRun fails the child whose parameter shadows the parent.
func shadowedReceiverInRun(t *testing.T) {
	t.Run("c", func(t *testing.T) {
		// ok: test-fatal-helper-in-goroutine
		t.Fatal("own")
	})
}

// ownReceiverInRun fails the current subtest.
func ownReceiverInRun(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		// ok: test-fatal-helper-in-goroutine
		st.Fatal("own")
	})
}

// nonfatalParentInRun reports to the parent without stopping its goroutine.
func nonfatalParentInRun(t *testing.T) {
	t.Run("c", func(_ *testing.T) {
		// ok: test-fatal-helper-in-goroutine
		t.Errorf("parent")
		// ok: test-fatal-helper-in-goroutine
		t.Log("x")
	})
}

// ownReceiverInNestedRun fails only the innermost subtest.
func ownReceiverInNestedRun(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		st.Run("b", func(st2 *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			st2.Fatal("own")
		})
	})
}

// ownReceiverInTableRun fails only the current table case.
func ownReceiverInTableRun(t *testing.T, names []string) {
	t.Run("a", func(st *testing.T) {
		for _, name := range names {
			st.Run(name, func(st2 *testing.T) {
				// ok: test-fatal-helper-in-goroutine
				st2.Fatal("own")
			})
		}
	})
}

// ownReceiverInBenchmarkRun fails the current sub-benchmark.
func ownReceiverInBenchmarkRun(bm *testing.B) {
	bm.Run("c", func(sb *testing.B) {
		// ok: test-fatal-helper-in-goroutine
		sb.Fatal("own")
	})
}

// mixedRunOwnership evaluates the subtest name in the benchmark, then runs the callback on the subtest.
func mixedRunOwnership(t *testing.T, b *testing.B) {
	b.Run("child", func(sb *testing.B) {
		// ruleid: test-fatal-helper-in-goroutine
		if !t.Run(refuse.Listener(b), func(st *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			st.Fatal("own")
		}) {
			sb.Log("subtest failed")
		}
	})
}

// parentFatalInParentCleanup registers a parent fatal call on the parent's Cleanup.
func parentFatalInParentCleanup(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		t.Cleanup(func() {
			// ok: test-fatal-helper-in-goroutine
			t.Fatal("parent cleanup")
		})
	})
}

// parentFatalInChildCleanup fails the parent from the child's Cleanup callback.
func parentFatalInChildCleanup(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		st.Cleanup(func() {
			// ruleid: test-fatal-helper-in-goroutine
			t.Fatal("parent from child cleanup")
		})
	})
}

// aliasedReceiverInRun fails the current subtest through a local alias.
func aliasedReceiverInRun(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		tt := st
		// ok: test-fatal-helper-in-goroutine
		tt.Fatal("alias")
	})
}

type syncRunner struct{}

// Run invokes f synchronously on a non-testing receiver.
func (syncRunner) Run(name string, f func(*testing.T)) {
	_ = name
	_ = f
}

// parentFatalInCustomRunner calls Fatal inside a synchronous non-testing Run method.
func parentFatalInCustomRunner(t *testing.T) {
	var r syncRunner
	r.Run("c", func(st *testing.T) {
		// ok: test-fatal-helper-in-goroutine
		t.Fatal("sync wrapper")
	})
}

// reboundParameterInRun re-binds the callback parameter name to the parent receiver.
func reboundParameterInRun(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		{
			st := t
			// ruleid: test-fatal-helper-in-goroutine
			st.Fatal("shadow")
		}
	})
}

// enclosingFatalInNamedNestedRun fails the enclosing subtest from a named nested callback.
func enclosingFatalInNamedNestedRun(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		st.Run("b", func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			st.Fatal("enclosing")
		})
	})
}

// parentFatalInStoredRunCallback fails the parent from a stored callback passed to Run.
func parentFatalInStoredRunCallback(t *testing.T) {
	f := func(st *testing.T) {
		// ruleid: test-fatal-helper-in-goroutine
		t.Fatal("stored parent")
	}
	t.Run("c", f)
}

// ownReceiverInStoredRunCallback fails the subtest's own parameter in a stored callback.
func ownReceiverInStoredRunCallback(t *testing.T) {
	f := func(st *testing.T) {
		// ok: test-fatal-helper-in-goroutine
		st.Fatal("stored own")
	}
	t.Run("c", f)
}

// parentFatalInUnnamedTestRun fails the parent from a Run callback with an unnamed *testing.T parameter.
func parentFatalInUnnamedTestRun(t *testing.T) {
	t.Run("c", func(*testing.T) {
		// ruleid: test-fatal-helper-in-goroutine
		t.Fatal("unnamed")
	})
}

// parentFatalInUnnamedBenchmarkRun fails the parent from a Run callback with an unnamed *testing.B parameter.
func parentFatalInUnnamedBenchmarkRun(b *testing.B) {
	b.Run("c", func(*testing.B) {
		// ruleid: test-fatal-helper-in-goroutine
		b.Fatal("unnamed")
	})
}

// parentFatalInNestedCustomRunner fails the parent from a synchronous Run inside a subtest.
func parentFatalInNestedCustomRunner(t *testing.T) {
	var r syncRunner
	t.Run("a", func(st *testing.T) {
		r.Run("b", func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.Fatal("nested sync wrapper")
		})
	})
}

// ownReceiverInStoredNestedRun fails the nested subtest and sub-benchmark through stored callbacks.
func ownReceiverInStoredNestedRun(t *testing.T, b *testing.B) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			u.Fatal("stored nested own")
		}
		st.Run("b", g)
	})
	b.Run("a", func(sb *testing.B) {
		h := func(ub *testing.B) {
			// ok: test-fatal-helper-in-goroutine
			ub.Fatal("stored nested benchmark own")
		}
		sb.Run("b", h)
	})
}

// parentFatalInUnnamedCustomRunner calls Fatal inside an unnamed callback on a synchronous Run method.
func parentFatalInUnnamedCustomRunner(t *testing.T) {
	var r syncRunner
	r.Run("c", func(*testing.T) {
		// ok: test-fatal-helper-in-goroutine
		t.Fatal("unnamed sync wrapper")
	})
}

// nestedRunOwnershipInUnnamedRun checks inline, stored, and custom nested Run callbacks inside unnamed callbacks.
func nestedRunOwnershipInUnnamedRun(t *testing.T, b *testing.B) {
	var r syncRunner
	t.Run("c", func(*testing.T) {
		t.Run("d", func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			u.Fatal("inline nested own")
		})
		g := func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			u.Fatal("stored nested own")
		}
		t.Run("e", g)
		r.Run("f", func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.Fatal("nested sync wrapper in unnamed")
		})
	})
	b.Run("c", func(*testing.B) {
		b.Run("d", func(ub *testing.B) {
			// ok: test-fatal-helper-in-goroutine
			ub.Fatal("inline nested benchmark own")
		})
		h := func(ub *testing.B) {
			// ok: test-fatal-helper-in-goroutine
			ub.Fatal("stored nested benchmark own")
		}
		b.Run("e", h)
	})
}

// parentFatalInCleanupUnderUnnamedRun registers a parent fatal call on the parent's Cleanup inside an unnamed callback.
func parentFatalInCleanupUnderUnnamedRun(t *testing.T) {
	t.Run("c", func(*testing.T) {
		t.Cleanup(func() {
			// ok: test-fatal-helper-in-goroutine
			t.Fatal("parent cleanup in unnamed")
		})
	})
}

// aliasedInnerWithOuterParameterName aliases the nested subtest parameter under the outer parameter's name.
func aliasedInnerWithOuterParameterName(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		st.Run("b", func(u *testing.T) {
			st := u
			// ok: test-fatal-helper-in-goroutine
			st.Fatal("inner alias with outer name")
		})
	})
}

// storedRunCallbackReplaced replaces a stored callback before Run uses it.
func storedRunCallbackReplaced(t *testing.T) {
	f := func(st *testing.T) {
		// ok: test-fatal-helper-in-goroutine
		t.Fatal("unused")
	}
	f = func(st *testing.T) {
		// ok: test-fatal-helper-in-goroutine
		st.Fatal("own")
	}
	t.Run("c", f)
}

// storedBenchmarkRunCallbackReplaced replaces a stored callback before Run uses it.
func storedBenchmarkRunCallbackReplaced(b *testing.B) {
	f := func(sb *testing.B) {
		// ok: test-fatal-helper-in-goroutine
		b.Fatal("unused")
	}
	f = func(sb *testing.B) {
		// ok: test-fatal-helper-in-goroutine
		sb.Fatal("own")
	}
	b.Run("c", f)
}

// nestedAssignedRunCallback assigns a stored callback before a nested Run uses it.
func nestedAssignedRunCallback(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		var g func(*testing.T)
		g = func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			u.Fatal("own")
		}
		st.Run("b", g)
	})
}

// nestedAssignedBenchmarkRunCallback assigns a stored callback before a nested Run uses it.
func nestedAssignedBenchmarkRunCallback(b *testing.B) {
	b.Run("a", func(sb *testing.B) {
		var g func(*testing.B)
		g = func(ub *testing.B) {
			// ok: test-fatal-helper-in-goroutine
			ub.Fatal("own")
		}
		sb.Run("b", g)
	})
}

// aliasReassignedInRun reassigns an alias of the callback parameter to the parent.
func aliasReassignedInRun(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		tt := st
		tt = t
		// ruleid: test-fatal-helper-in-goroutine
		tt.Fatal("parent")
	})
}

// parameterReassignedToOwnAlias reassigns the callback parameter from its stable alias.
func parameterReassignedToOwnAlias(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		own := st
		st = own
		// ok: test-fatal-helper-in-goroutine
		st.Fatal("own")
	})
}

// stableAliasAfterUnrelatedStatement keeps the callback parameter alias unchanged before use.
func stableAliasAfterUnrelatedStatement(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		tt := st
		message := "own"
		// ok: test-fatal-helper-in-goroutine
		tt.Fatal(message)
	})
}

// nestedAssignedRunCallbackUnderUnnamedRun assigns nested callbacks inside unnamed Run callbacks.
func nestedAssignedRunCallbackUnderUnnamedRun(t *testing.T, b *testing.B) {
	t.Run("a", func(*testing.T) {
		var g func(*testing.T)
		g = func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			u.Fatal("own")
		}
		t.Run("b", g)
	})
	b.Run("a", func(*testing.B) {
		var g func(*testing.B)
		g = func(ub *testing.B) {
			// ok: test-fatal-helper-in-goroutine
			ub.Fatal("own")
		}
		b.Run("b", g)
	})
}

// reassignedAliasUsedForParameter binds the callback parameter from an alias that now points to the parent.
func reassignedAliasUsedForParameter(t *testing.T) {
	t.Run("c", func(st *testing.T) {
		own := st
		own = t
		st = own
		// ruleid: test-fatal-helper-in-goroutine
		st.Fatal("parent")
	})
}

// calledStoredCallbackBeforeReassignment runs the stored literal before it is replaced and passed to a nested Run.
func calledStoredCallbackBeforeReassignment(t *testing.T, b *testing.B) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g(st)
		g = func(u *testing.T) {}
		st.Run("b", g)
	})
	b.Run("a", func(sb *testing.B) {
		g := func(ub *testing.B) {
			// ruleid: test-fatal-helper-in-goroutine
			b.FailNow()
		}
		g(sb)
		g = func(ub *testing.B) {}
		sb.Run("b", g)
	})
}

// calledAssignedCallbackBeforeReassignment runs an assigned literal inside a branch before it is replaced.
func calledAssignedCallbackBeforeReassignment(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		var g func(*testing.T)
		g = func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.Fatal("parent")
		}
		if st != nil {
			g(st)
		}
		g = func(u *testing.T) {}
		st.Run("b", g)
	})
}

// calledStoredCallbackAlsoRun runs the stored literal in the callback and again as the nested Run's callback.
func calledStoredCallbackAlsoRun(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g(st)
		st.Run("b", g)
	})
}

// calledBeforeAndAfterReassignment runs the first literal before the variable is replaced and called again.
func calledBeforeAndAfterReassignment(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g(st)
		g = func(u *testing.T) {}
		g(st)
		st.Run("b", g)
	})
}

// calledStoredCallbackOwnReceiver calls only the literal's own parameter, so both runs stay on their own test.
func calledStoredCallbackOwnReceiver(t *testing.T, b *testing.B) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			u.FailNow()
		}
		g(st)
		st.Run("b", g)
	})
	b.Run("a", func(sb *testing.B) {
		var g func(*testing.B)
		g = func(ub *testing.B) {
			// ok: test-fatal-helper-in-goroutine
			ub.FailNow()
		}
		g(sb)
		sb.Run("b", g)
	})
}

// calledStoredCallbackCallbackReceiver calls the callback's own parameter from a literal run only in the callback.
func calledStoredCallbackCallbackReceiver(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			st.FailNow()
		}
		g(st)
		g = func(u *testing.T) {}
		st.Run("b", g)
	})
}

// replacedBeforeOnlyCall replaces the stored literal before its only call, so its body never runs.
func replacedBeforeOnlyCall(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g = func(u *testing.T) {}
		g(st)
		st.Run("b", g)
	})
}

// c1RunSameSite passes the replaced literal to a Run with the same receiver and name as the enclosing one.
func c1RunSameSite(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g(st)
		g = func(u *testing.T) {}
		t.Run("a", g)
	})
}

// c2Defer defers the first call, then reassigns and calls again.
func c2Defer(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		defer g(st)
		g = func(u *testing.T) {}
		g(st)
	})
}

// c2Go starts the first call on a goroutine, then reassigns and calls again.
func c2Go(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		go g(st)
		g = func(u *testing.T) {}
		g(st)
	})
}

// c3Cleanup registers a parent cleanup from the stored literal.
func c3Cleanup(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			t.Cleanup(func() {
				// ok: test-fatal-helper-in-goroutine
				t.FailNow()
			})
		}
		g(st)
	})
}

// c3InnerRun runs a nested subtest from the stored literal; its own parameter is local.
func c3InnerRun(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			st.Run("b", func(v *testing.T) {
				// ok: test-fatal-helper-in-goroutine
				v.FailNow()
			})
		}
		g(st)
	})
}

// c4Alias calls a stable alias of the callback parameter.
func c4Alias(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			own := st
			// ok: test-fatal-helper-in-goroutine
			own.FailNow()
		}
		g(st)
	})
}

// c5AssignCalledAfter assigns with = and calls before and after reassignment.
func c5AssignCalledAfter(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		var g func(*testing.T)
		g = func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g(st)
		g = func(u *testing.T) {}
		g(st)
	})
}

type fakeLog struct{}

func (fakeLog) Fatal(...any) {}

// k1CustomFatal calls Fatal on a non-testing value inside a subtest.
func k1CustomFatal(t *testing.T) {
	logger := fakeLog{}
	t.Run("a", func(st *testing.T) {
		// ok: test-fatal-helper-in-goroutine
		logger.Fatal("x")
	})
}

// k2ReplacedBeforeCall replaces the literal before its only direct call.
func k2ReplacedBeforeCall(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g = func(u *testing.T) {}
		g(st)
	})
}

// k2AssignReplacedBefore assigns with = and replaces the literal before its only direct call.
func k2AssignReplacedBefore(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		var g func(*testing.T)
		g = func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g = func(u *testing.T) {}
		g(st)
	})
}

// k3CleanupAlias registers a parent cleanup through a stable alias of the parent.
func k3CleanupAlias(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		a := t
		a.Cleanup(func() {
			// ok: test-fatal-helper-in-goroutine
			t.FailNow()
		})
	})
}

// k3CleanupChildAlias registers the cleanup on the subtest through an alias; it runs on the subtest goroutine.
func k3CleanupChildAlias(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		a := st
		a.Cleanup(func() {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		})
	})
}

// k4GoHelperParam runs a helper that fails its own parameter on a new goroutine.
func k4GoHelperParam(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			u.FailNow()
		}
		go g(st)
	})
}

// o5RebindBeforeCopy rebinds the parameter to the parent before copying it.
func o5RebindBeforeCopy(t *testing.T) {
	t.Run("child", func(st *testing.T) {
		st = t
		tt := st
		// ruleid: test-fatal-helper-in-goroutine
		tt.FailNow()
	})
}

// o5CopyWithoutRebind copies the parameter without an earlier rebind.
func o5CopyWithoutRebind(t *testing.T) {
	t.Run("child", func(st *testing.T) {
		tt := st
		// ok: test-fatal-helper-in-goroutine
		tt.FailNow()
	})
}

// o7UnnamedStored passes a stored callback with an unnamed parameter.
func o7UnnamedStored(t *testing.T) {
	f := func(*testing.T) {
		// ruleid: test-fatal-helper-in-goroutine
		t.Fatal("parent")
	}
	t.Run("c", f)
}

// o7UnnamedStoredB passes a stored benchmark callback with an unnamed parameter, assigned with =.
func o7UnnamedStoredB(b *testing.B) {
	var f func(*testing.B)
	f = func(*testing.B) {
		// ruleid: test-fatal-helper-in-goroutine
		b.FailNow()
	}
	b.Run("c", f)
}

// f3DirectParentArgument passes the parent to a callback also used by a nested Run.
func f3DirectParentArgument(t *testing.T, b *testing.B) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			u.FailNow()
		}
		st.Run("b", g)
		g(t)
	})
	b.Run("a", func(sb *testing.B) {
		g := func(ub *testing.B) {
			// ruleid: test-fatal-helper-in-goroutine
			ub.FailNow()
		}
		sb.Run("b", g)
		g(b)
	})
}

// f3DirectChildArgument passes the current test to a callback also used by a nested Run.
func f3DirectChildArgument(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func(u *testing.T) {
			// ok: test-fatal-helper-in-goroutine
			u.FailNow()
		}
		st.Run("b", g)
		g(st)
	})
}

// f4ReplacedParameterless replaces a parameterless literal before its only call.
func f4ReplacedParameterless(t *testing.T, b *testing.B) {
	t.Run("a", func(st *testing.T) {
		g := func() {
			// ok: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g = func() {}
		g()
	})
	b.Run("a", func(*testing.B) {
		g := func() {
			// ok: test-fatal-helper-in-goroutine
			b.FailNow()
		}
		g = func() {}
		g()
	})
}

// f4CalledBeforeReplacement runs the original parameterless literal before replacing it.
func f4CalledBeforeReplacement(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func() {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g()
		g = func() {}
		g()
	})
}

// f3AssignedDirectParent passes the parent through an assigned stored callback.
func f3AssignedDirectParent(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		var g func(*testing.T)
		g = func(u *testing.T) {
			// ruleid: test-fatal-helper-in-goroutine
			u.Fatal("parent")
		}
		st.Run("b", g)
		g(t)
	})
}

// f4AssignedParameterless replaces an assigned parameterless literal before its only call.
func f4AssignedParameterless(t *testing.T) {
	t.Run("a", func(*testing.T) {
		var g func()
		g = func() {
			// ok: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		g = func() {}
		g()
	})
}

// f4DeferredBeforeReplacement defers the original parameterless literal before replacing it.
func f4DeferredBeforeReplacement(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func() {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		defer g()
		g = func() {}
		g()
	})
}

// f4GoroutineBeforeReplacement starts the original parameterless literal before replacing it.
func f4GoroutineBeforeReplacement(t *testing.T) {
	t.Run("a", func(st *testing.T) {
		g := func() {
			// ruleid: test-fatal-helper-in-goroutine
			t.FailNow()
		}
		go g()
		g = func() {}
		g()
	})
}
