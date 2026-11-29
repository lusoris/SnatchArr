// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

const (
	sqlStateLockNotAvailable = "55P03"
	sqlStateForeignKey       = "23503"

	setLockTimeoutSQL = `SET LOCAL lock_timeout = '150ms'`

	insertWhisparrInstanceSQL = `INSERT INTO instances(id,kind,name,base_url,api_key_enc,created_at,updated_at)
VALUES($1,$2,$3,'local','',now(),now())`

	insertStashBoxInstanceSQL = `INSERT INTO adult_stashbox_instances(id,name,endpoint,api_key_enc,created_at,updated_at)
VALUES($1,$2,'local','',now(),now())`

	insertExternalRefSQL = `INSERT INTO adult_external_refs(entity_type,entity_id,source_kind,source_instance_id,foreign_id,fetched_at,last_seen_at)
VALUES('scene',$1,$2,$3,$1::uuid::text,now(),now())`

	deleteWhisparrInstanceSQL = `DELETE FROM instances WHERE id = $1`
)

// External references must wait for deletion of their own provider even when another provider shares the UUID.
func TestWhisparrExternalRefFKIsProviderSpecific(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, deleteParent string }{
		{"whisparr_v2", deleteWhisparrInstanceSQL},
		{"whisparr_v3", deleteWhisparrInstanceSQL},
		{"stashbox", "DELETE FROM adult_stashbox_instances WHERE id = $1"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			pool := storetest.New(t).Pool()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			connA := acquire(ctx, t, pool)
			defer connA.Release()
			connB := acquire(ctx, t, pool)
			defer connB.Release()

			kind := tc.kind
			if kind == "stashbox" {
				kind = "whisparr_v3"
			}
			id := uuid.New()
			seedCoincidentParents(t, ctx, connA, id, kind)
			err := pgx.BeginFunc(ctx, connA, func(a pgx.Tx) error {
				if _, err := a.Exec(ctx, tc.deleteParent, id); err != nil {
					return err
				}
				err := pgx.BeginFunc(ctx, connB, func(b pgx.Tx) error {
					if _, err := b.Exec(ctx, setLockTimeoutSQL); err != nil {
						return err
					}
					_, err := b.Exec(ctx, insertExternalRefSQL, uuid.New(), tc.kind, id)
					return err
				})
				requireSQLState(t, err, sqlStateLockNotAvailable)
				if tc.kind != "stashbox" {
					other := "whisparr_v2"
					if kind == other {
						other = "whisparr_v3"
					}
					_, err := connB.Exec(ctx, insertExternalRefSQL, uuid.New(), other, id)
					requireSQLState(t, err, sqlStateForeignKey)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("delete %s parent: %v", tc.kind, err)
			}
			_, err = connB.Exec(ctx, insertExternalRefSQL, uuid.New(), tc.kind, id)
			requireSQLState(t, err, sqlStateForeignKey)
		})
	}
}

func seedCoincidentParents(t *testing.T, ctx context.Context, connA *pgxpool.Conn, id uuid.UUID, kind string) {
	t.Helper()
	err := pgx.BeginFunc(ctx, connA, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, insertWhisparrInstanceSQL, id, kind, "fixture-whisparr"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, insertStashBoxInstanceSQL, id, "fixture-stashbox"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, insertExternalRefSQL, uuid.New(), "stashbox", id)
		return err
	})
	if err != nil {
		t.Fatalf("seed fixtures: %v", err)
	}
}

func acquire(ctx context.Context, t *testing.T, pool *pgxpool.Pool) *pgxpool.Conn {
	t.Helper()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection: %v", err)
	}
	return conn
}

func requireSQLState(t *testing.T, err error, want string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected *pgconn.PgError with SQLSTATE %s, got %T: %v", want, err, err)
	}
	if pgErr.Code != want {
		t.Fatalf("SQLSTATE = %s (%s), want %s", pgErr.Code, pgErr.Message, want)
	}
}

func TestWhisparrMigrationRefusesAmbiguousReferences(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		start      uint
		step       int
		wantMsg    string
		wantColumn bool
	}{
		{"upgrade", 59, 1, "ambiguous preexisting Whisparr source_instance_id references", false},
		{"downgrade", 60, -1, "nonnull Whisparr references cannot be mapped back to StashBox", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			db := storetest.New(t)
			pool := db.Pool()
			m := storetest.Migrator(t, db)
			stepDownToVersion(t, m, tc.start)

			id, entityID := uuid.New(), uuid.New()
			conn := acquire(ctx, t, pool)
			seedCoincidentParents(t, ctx, conn, id, "whisparr_v3")
			if _, err := conn.Exec(ctx, insertExternalRefSQL, entityID, "whisparr_v3", id); err != nil {
				conn.Release()
				t.Fatalf("seed whisparr ref: %v", err)
			}
			conn.Release()

			err := m.Steps(tc.step)
			if err == nil || !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("Steps(%d) error = %v, want substring %q", tc.step, err, tc.wantMsg)
			}
			assertRefSurvivedMigration(t, ctx, pool, entityID, id, tc.wantColumn)
		})
	}
}

func assertRefSurvivedMigration(t *testing.T, ctx context.Context, pool *pgxpool.Pool, entityID, id uuid.UUID, wantColumn bool) {
	t.Helper()
	var gotRef uuid.UUID
	var kind string
	var inst *uuid.UUID
	err := pool.QueryRow(ctx, `SELECT entity_id, source_kind, source_instance_id
FROM adult_external_refs WHERE entity_id = $1 AND source_kind = 'whisparr_v3'`, entityID).Scan(&gotRef, &kind, &inst)
	if err != nil {
		t.Fatalf("read surviving ref: %v", err)
	}
	if gotRef != entityID || kind != "whisparr_v3" || inst == nil || *inst != id {
		t.Fatalf("ref = (%s, %s, %v), want (%s, whisparr_v3, %s)", gotRef, kind, inst, entityID, id)
	}

	var hasCol bool
	err = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
WHERE table_schema = current_schema() AND table_name = 'adult_external_refs'
AND column_name = 'whisparr_instance_id')`).Scan(&hasCol)
	if err != nil {
		t.Fatalf("check generated column: %v", err)
	}
	if hasCol != wantColumn {
		t.Fatalf("whisparr_instance_id present = %v, want %v (migration not rolled back)", hasCol, wantColumn)
	}
}

func TestWhisparrProviderDeleteIsolation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"whisparr_v2", "whisparr_v3"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			pool := storetest.New(t).Pool()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			conn := acquire(ctx, t, pool)
			defer conn.Release()

			id, entityID := uuid.New(), uuid.New()
			seedCoincidentParents(t, ctx, conn, id, kind)
			for _, source := range []string{"tpdb_rest", "stash_local", "local_fs", kind} {
				if _, err := conn.Exec(ctx, insertExternalRefSQL, entityID, source, id); err != nil {
					t.Fatalf("seed %s reference: %v", source, err)
				}
			}
			if _, err := conn.Exec(ctx, insertExternalRefSQL, entityID, kind, nil); err != nil {
				t.Fatalf("seed unbound %s reference: %v", kind, err)
			}
			if tag, err := conn.Exec(ctx, "UPDATE instances SET name = 'renamed' WHERE id = $1", id); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("rename instance: rows %d, error %v", tag.RowsAffected(), err)
			}
			assertProviderRows(t, ctx, conn, id, entityID, kind, 6, 1)
			if _, err := conn.Exec(ctx, "DELETE FROM adult_stashbox_instances WHERE id = $1", id); err != nil {
				t.Fatalf("delete StashBox: %v", err)
			}
			assertProviderRows(t, ctx, conn, id, entityID, kind, 2, 1)
			if _, err := conn.Exec(ctx, deleteWhisparrInstanceSQL, id); err != nil {
				t.Fatalf("delete Whisparr: %v", err)
			}
			assertProviderRows(t, ctx, conn, id, entityID, kind, 1, 0)
		})
	}
}

func assertProviderRows(t *testing.T, ctx context.Context, conn *pgxpool.Conn, id, entityID uuid.UUID, kind string, wantAll, wantBound int) {
	t.Helper()
	const counts = `SELECT count(*),
	count(*) FILTER (WHERE source_kind = $1 AND entity_id = $2 AND source_instance_id = $3),
	count(*) FILTER (WHERE source_kind = $1 AND entity_id = $2 AND source_instance_id IS NULL)
FROM adult_external_refs`
	var all, bound, unbound int
	if err := conn.QueryRow(ctx, counts, kind, entityID, id).Scan(&all, &bound, &unbound); err != nil {
		t.Fatalf("count %s references: %v", kind, err)
	}
	if all != wantAll || bound != wantBound || unbound != 1 {
		t.Fatalf("%s total/bound/unbound = %d/%d/%d, want %d/%d/1", kind, all, bound, unbound, wantAll, wantBound)
	}
}
