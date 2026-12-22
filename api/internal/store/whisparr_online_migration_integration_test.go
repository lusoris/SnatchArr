// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jonboulle/clockwork"

	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

// TestWhisparrMigrationKeepsReadersResponsive checks the staged upgrade against a live reader.
func TestWhisparrMigrationKeepsReadersResponsive(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	migrator := storetest.Migrator(t, st)
	stepDownToVersion(t, migrator, 63)
	pool := st.Pool()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	parentID := uuid.New()
	if _, err := pool.Exec(ctx, insertStashBoxInstanceSQL, parentID, "online-migration"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insertExternalRefSQL, uuid.New(), "stashbox", parentID); err != nil {
		t.Fatal(err)
	}
	const seed = `INSERT INTO adult_external_refs(entity_type,entity_id,source_kind,foreign_id,fetched_at,last_seen_at)
SELECT 'scene',gen_random_uuid(),'stashbox',n::text,now(),now() FROM generate_series(1,50000) AS n`
	if _, err := pool.Exec(ctx, seed); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	readDone := make(chan error, 1)
	var active atomic.Bool
	var readsDuringMigration atomic.Int64
	go func() {
		readDone <- readWhileMigrating(ctx, pool, clockwork.NewRealClock(), started, &active, &readsDuringMigration)
	}()
	<-started
	migrationDone := make(chan error, 1)
	go func() {
		active.Store(true)
		err := migrator.Steps(9)
		active.Store(false)
		migrationDone <- err
	}()
	select {
	case err := <-migrationDone:
		if err != nil {
			t.Fatalf("apply staged migrations: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("apply staged migrations: %v", ctx.Err())
	}
	cancel()
	if err := <-readDone; err != nil {
		t.Fatal(err)
	}
	if readsDuringMigration.Load() == 0 {
		t.Fatal("reader made no successful query while migration ran")
	}
	assertOnlineMigrationEndState(t, pool, parentID)
}

// readWhileMigrating records whether a query succeeds during the migration window.
func readWhileMigrating(ctx context.Context, pool *pgxpool.Pool, clk clockwork.Clock, started chan<- struct{}, active *atomic.Bool, reads *atomic.Int64) error {
	first := true
	for range 1_000_000 {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		readCtx, cancel := context.WithTimeout(ctx, time.Second)
		begin := clk.Now()
		var value int
		err := pool.QueryRow(readCtx, `SELECT 1 FROM adult_external_refs LIMIT 1`).Scan(&value)
		elapsed := clk.Since(begin)
		cancel()
		if first {
			close(started)
			first = false
		}
		if elapsed >= time.Second {
			return fmt.Errorf("reader query took %s, want under 1s", elapsed)
		}
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		if err != nil {
			return fmt.Errorf("reader query after %s: %w", elapsed, err)
		}
		if active.Load() {
			reads.Add(1)
		}
	}
	return errors.New("reader exceeded 1000000 queries before migration completed")
}

// assertOnlineMigrationEndState checks the catalog and provider data after cutover.
func assertOnlineMigrationEndState(t *testing.T, pool *pgxpool.Pool, parentID uuid.UUID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, column := range []string{"stashbox_instance_id", "whisparr_instance_id"} {
		// attgenerated is a "char": a plain column holds the zero byte, a generated one 's' (stored) or 'v' (virtual).
		var plain bool
		err := pool.QueryRow(ctx, `SELECT attgenerated NOT IN ('s', 'v') FROM pg_attribute
WHERE attrelid = 'adult_external_refs'::regclass AND attname = $1`, column).Scan(&plain)
		if err != nil || !plain {
			t.Fatalf("%s plain column = %v, err %v; want plain (not generated) column", column, plain, err)
		}
	}
	for _, name := range []string{"adult_external_refs_instance_scope_check", "adult_external_refs_stashbox_instance_id_fkey", "adult_external_refs_whisparr_instance_fkey"} {
		var valid bool
		err := pool.QueryRow(ctx, `SELECT convalidated FROM pg_constraint WHERE conname = $1`, name).Scan(&valid)
		if err != nil || !valid {
			t.Fatalf("%s validated = %v, err %v", name, valid, err)
		}
	}
	var oldFKCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE conname = 'adult_external_refs_source_instance_id_fkey'`).Scan(&oldFKCount); err != nil || oldFKCount != 0 {
		t.Fatalf("old StashBox-only FK count = %d, err %v", oldFKCount, err)
	}
	for _, name := range []string{"idx_adult_external_refs_stashbox_instance", "idx_adult_external_refs_whisparr_instance", "instances_kind_id_key"} {
		var valid bool
		err := pool.QueryRow(ctx, `SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass($1)`, name).Scan(&valid)
		if err != nil || !valid {
			t.Fatalf("%s index valid = %v, err %v", name, valid, err)
		}
	}
	var count int
	err := pool.QueryRow(ctx, `SELECT count(*) FROM adult_external_refs WHERE source_kind = 'stashbox'
AND source_instance_id = $1 AND stashbox_instance_id = $1 AND whisparr_instance_id IS NULL`, parentID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("mapped StashBox rows = %d, err %v", count, err)
	}
	var mismatched int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM adult_external_refs WHERE
stashbox_instance_id IS DISTINCT FROM CASE WHEN source_kind IN ('stashbox','tpdb_rest','stash_local','local_fs') THEN source_instance_id END
OR whisparr_instance_id IS DISTINCT FROM CASE WHEN source_kind IN ('whisparr_v2','whisparr_v3') THEN source_instance_id END`).Scan(&mismatched)
	if err != nil || mismatched != 0 {
		t.Fatalf("mismatched provider columns = %d, err %v", mismatched, err)
	}
}
