// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package modules_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"go.uber.org/fx"

	"github.com/golusoris/golusoris/core/clock"

	"github.com/lusoris/SnatchArr/api/internal/modules"
	"github.com/lusoris/SnatchArr/api/internal/store"
	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

// bootCase starts the modules fx module the way main.go's fx Run does: under the app's
// start deadline, with one module's seeding insert slowed by a planted trigger.
type bootCase struct {
	name    string
	slow    time.Duration // sleep planted on the first module's insert; 0 plants none
	start   time.Duration // fx.StartTimeout; 0 keeps fx.DefaultTimeout, as main.go does
	wantErr error
}

// Seeding slower than the old fixed 5 s boot deadline starts inside the default 15 s
// start deadline, and a start deadline shorter than the seeding still fails start (#1499).
func TestBootSeedingRunsUnderTheStartDeadline(t *testing.T) {
	t.Parallel()
	reg, err := modules.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry() error = %v", err)
	}
	descs := reg.Descriptors()
	cases := []bootCase{
		{name: "positive: seeding starts under the default start deadline"},
		{name: "boundary: a 6 s insert past the old 5 s boot deadline starts under the default start deadline", slow: 6 * time.Second},
		{name: "negative: a 2 s start deadline below the 6 s insert fails start", slow: 6 * time.Second, start: 2 * time.Second, wantErr: context.DeadlineExceeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, descs[0].ID, len(descs))
		})
	}
}

func (tc bootCase) run(t *testing.T, slowID string, want int) {
	t.Helper()
	st := storetest.New(t)
	if tc.slow > 0 {
		plantSlowInsert(t, st, slowID, tc.slow)
	}
	opts := []fx.Option{
		fx.NopLogger,
		fx.Supply(st),
		fx.Provide(func() clock.Clock { return clock.NewFake() }),
		modules.Module,
	}
	if tc.start > 0 {
		opts = append(opts, fx.StartTimeout(tc.start))
	}
	app := fx.New(opts...)
	if err := app.Err(); err != nil {
		t.Fatalf("fx.New() error = %v", err)
	}
	if !startApp(t, app, tc.slow, tc.wantErr) {
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if stopErr := app.Stop(ctx); stopErr != nil {
		t.Errorf("Stop() error = %v", stopErr)
	}
	rows, err := st.Q().ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules() error = %v", err)
	}
	if len(rows) != want {
		t.Fatalf("ListModules() returned %d rows after start, want %d", len(rows), want)
	}
}

// startApp starts app under its own start deadline, as fx Run does, logs the deadline and
// how long start took, checks the start error against wantErr, and reports whether app started.
func startApp(t *testing.T, app *fx.App, slow time.Duration, wantErr error) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), app.StartTimeout())
	defer cancel()
	wall := clockwork.NewRealClock()
	began := wall.Now()
	err := app.Start(ctx)
	t.Logf("start deadline %s (fx.DefaultTimeout %s), planted insert sleep %s: start took %s, error %v",
		app.StartTimeout(), fx.DefaultTimeout, slow, wall.Since(began).Round(time.Millisecond), err)
	if !errors.Is(err, wantErr) {
		t.Fatalf("Start() error = %v, want %v", err, wantErr)
	}
	return err == nil
}

// plantSlowInsert makes the seeding insert of module id sleep for d: a BEFORE INSERT
// trigger on modules sleeps for every id listed in slow_module_ids.
func plantSlowInsert(t *testing.T, st *store.Store, id string, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	plant := [...]string{
		`CREATE TABLE slow_module_ids (id text PRIMARY KEY, secs double precision NOT NULL)`,
		`CREATE FUNCTION slow_module_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	PERFORM pg_sleep(s.secs) FROM slow_module_ids s WHERE s.id = NEW.id;
	RETURN NEW;
END
$$`,
		`CREATE TRIGGER slow_module_insert BEFORE INSERT ON modules
	FOR EACH ROW EXECUTE FUNCTION slow_module_insert()`,
	}
	for _, q := range plant {
		if _, err := st.Pool().Exec(ctx, q); err != nil {
			t.Fatalf("plant slow insert: %v", err)
		}
	}
	_, err := st.Pool().Exec(ctx, `INSERT INTO slow_module_ids (id, secs) VALUES ($1, $2)`, id, d.Seconds())
	if err != nil {
		t.Fatalf("plant slow insert for %q: %v", id, err)
	}
}
