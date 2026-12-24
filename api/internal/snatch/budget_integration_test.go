// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package snatch

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jonboulle/clockwork"

	"github.com/golusoris/golusoris/testutil/testctx"

	"github.com/lusoris/SnatchArr/api/internal/store"
	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

// spendStart is 30 s into a minute, so a grant 59.5 minutes later lands in the next hour's
// first minute while the first spend still counts.
var spendStart = time.Date(2026, 10, 10, 10, 0, 30, 0, time.UTC)

func budgetAt(st *store.Store, now time.Time) *Budget {
	return NewBudget(st, clockwork.NewFakeClockAt(now))
}

// grantConcurrently fires one request of 1 item per budget at once and returns the total
// granted.
func grantConcurrently(t *testing.T, budgets []*Budget, instances []uuid.UUID, capacity, globalCap int) int64 {
	t.Helper()
	var granted atomic.Int64
	var wg sync.WaitGroup
	release := make(chan struct{})
	for i, b := range budgets {
		instanceID := instances[i%len(instances)]
		wg.Go(func() {
			<-release
			g, err := b.Acquire(testctx.Deadline(t, storetest.DBTimeout), instanceID, capacity, globalCap, 1)
			if err != nil {
				t.Errorf("Acquire() = %v", err)
				return
			}
			granted.Add(int64(g.Granted))
		})
	}
	close(release)
	wg.Wait()
	return granted.Load()
}

// straddling returns n budgets whose clocks alternate between one second before and one
// second after the minute boundary 59.5 minutes after spendStart.
func straddling(st *store.Store, n int) []*Budget {
	out := make([]*Budget, n)
	for i := range out {
		offset := 59*time.Minute + 29*time.Second // 10:59:59
		if i%2 == 1 {
			offset += 2 * time.Second // 11:00:01
		}
		out[i] = budgetAt(st, spendStart.Add(offset))
	}
	return out
}

// Concurrent grants on either side of a minute boundary never exceed the cap within 60
// minutes; the hourly-caps view reports the numbers the grant enforced; the first spend
// comes back once its bucket leaves the span.
func TestRollingCapAcrossBoundary(t *testing.T) {
	t.Parallel()
	const capacity = 10
	st := storetest.New(t)
	instanceID := newInstance(t, st)
	if g, err := budgetAt(st, spendStart).Acquire(testctx.Deadline(t, storetest.DBTimeout), instanceID, capacity, 0, 4); err != nil || g.Granted != 4 {
		t.Fatalf("first Acquire() = %+v, %v; want 4 granted", g, err)
	}
	if got := grantConcurrently(t, straddling(st, 12), []uuid.UUID{instanceID}, capacity, 0); got != capacity-4 {
		t.Fatalf("12 concurrent requests across the boundary granted %d, want %d", got, capacity-4)
	}
	used, resets, err := budgetAt(st, spendStart.Add(59*time.Minute+31*time.Second)).Used(testctx.Deadline(t, storetest.DBTimeout), instanceID)
	if want := FreesAt(Minute(spendStart)); err != nil || used != capacity || !resets.Equal(want) {
		t.Fatalf("Used() = %d, %v, %v; want %d, %v", used, resets, err, capacity, want)
	}
	later := budgetAt(st, spendStart.Add(60*time.Minute+30*time.Second)) // 11:01:00: the 10:00 bucket left the span
	if g, err := later.Acquire(testctx.Deadline(t, storetest.DBTimeout), instanceID, capacity, 0, capacity); err != nil || g.Granted != 4 {
		t.Fatalf("Acquire() after the first spend expired = %+v, %v; want 4 granted", g, err)
	}
}

// The global stamina follows the same rule across instances. Each request uses its own
// instance, so only the global lock stands between them.
func TestRollingGlobalCapAcrossBoundary(t *testing.T) {
	t.Parallel()
	const capacity, globalCap, requests = 10, 5, 10
	st := storetest.New(t)
	instances := make([]uuid.UUID, requests)
	for i := range instances {
		instances[i] = newInstance(t, st)
	}
	if g, err := budgetAt(st, spendStart).Acquire(testctx.Deadline(t, storetest.DBTimeout), instances[0], capacity, globalCap, 2); err != nil || g.Granted != 2 {
		t.Fatalf("first Acquire() = %+v, %v; want 2 granted", g, err)
	}
	if got := grantConcurrently(t, straddling(st, requests), instances, capacity, globalCap); got != globalCap-2 {
		t.Fatalf("%d concurrent requests on %d instances granted %d, want %d", requests, requests, got, globalCap-2)
	}
	used, _, err := budgetAt(st, spendStart.Add(59*time.Minute+31*time.Second)).GlobalUsed(testctx.Deadline(t, storetest.DBTimeout))
	if err != nil || used != globalCap {
		t.Fatalf("GlobalUsed() = %d, %v; want %d", used, err, globalCap)
	}
}

// newInstance creates an instance with storetest at spendStart.
func newInstance(t *testing.T, st *store.Store) uuid.UUID {
	t.Helper()
	return storetest.Instance(t, st, spendStart)
}

// Per-item grants against Postgres (#142): only what is granted is debited, on the instance
// and on the shared stamina alike.
func TestAcquireItemsDebitsOnlyWhatItGrants(t *testing.T) {
	t.Parallel()
	const capacity = 10
	cases := []struct {
		name      string
		globalCap int
		items     []BudgetItem
		want      []int
		used      int
	}{
		{"negative atomic over the instance cap", 0, []BudgetItem{{Cost: 11, Atomic: true}}, []int{0}, 0},
		{"negative atomic over the global cap", 5, []BudgetItem{{Cost: 6, Atomic: true}}, []int{0}, 0},
		{"positive smaller items after a waiting atomic one", 5, []BudgetItem{{Cost: 6, Atomic: true}, {Cost: 3}, {Cost: 1, Atomic: true}}, []int{0, 3, 1}, 4},
		{"boundary atomic exactly the global cap", 5, []BudgetItem{{Cost: 5, Atomic: true}, {Cost: 1}}, []int{5, 0}, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			instanceID := newInstance(t, st)
			b := budgetAt(st, spendStart)
			g, err := b.AcquireItems(testctx.Deadline(t, storetest.DBTimeout), instanceID, capacity, tc.globalCap, tc.items)
			if err != nil || !slices.Equal(g.GrantedItems, tc.want) || g.Granted != tc.used {
				t.Fatalf("AcquireItems() = %+v, %v; want items %v", g, err, tc.want)
			}
			if used, _, usedErr := b.Used(testctx.Deadline(t, storetest.DBTimeout), instanceID); usedErr != nil || used != tc.used {
				t.Fatalf("Used() = %d, %v; want %d", used, usedErr, tc.used)
			}
			if used, _, usedErr := b.GlobalUsed(testctx.Deadline(t, storetest.DBTimeout)); usedErr != nil || used != tc.used {
				t.Fatalf("GlobalUsed() = %d, %v; want %d", used, usedErr, tc.used)
			}
		})
	}
}

// Negative: a negative request or item cost is refused before anything is locked.
func TestAcquireRejectsNegativeCost(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	instanceID := newInstance(t, st)
	b := budgetAt(st, spendStart)
	if _, err := b.Acquire(testctx.Deadline(t, storetest.DBTimeout), instanceID, 10, 0, -1); err == nil {
		t.Error("Acquire(requested -1) = nil error")
	}
	if _, err := b.AcquireItems(testctx.Deadline(t, storetest.DBTimeout), instanceID, 10, 0, []BudgetItem{{Cost: 1}, {Cost: -1, Atomic: true}}); err == nil {
		t.Error("AcquireItems(cost -1) = nil error")
	}
	if used, _, err := b.Used(testctx.Deadline(t, storetest.DBTimeout), instanceID); err != nil || used != 0 {
		t.Fatalf("Used() = %d, %v; want 0", used, err)
	}
}
