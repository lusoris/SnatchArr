//go:build semgrep_fixture

package fixture

import (
	"context"
	"testing"
	"time"
)

type row struct{}

func (row) Scan(...any) error { return nil }

type conn struct{}

func (conn) Exec(context.Context, string, ...any) (int, error)            { return 0, nil }
func (conn) Query(context.Context, string, ...any) (int, error)           { return 0, nil }
func (conn) QueryRow(context.Context, string, ...any) row                 { return row{} }
func (conn) Begin(context.Context) (conn, error)                          { return conn{}, nil }
func (conn) BeginTx(context.Context, int) (conn, error)                   { return conn{}, nil }
func (conn) SendBatch(context.Context, int) int                           { return 0 }
func (conn) CopyFrom(context.Context, string, []string, int) (int, error) { return 0, nil }
func (conn) Ping(context.Context) error                                   { return nil }
func (conn) Acquire(context.Context) (conn, error)                        { return conn{}, nil }

type queries struct{}

func (queries) GetInstance(context.Context, int) (int, error) { return 0, nil }

type store struct{}

func (store) Pool() conn                  { return conn{} }
func (store) Q() queries                  { return queries{} }
func (store) Start(context.Context) error { return nil }

func deadline(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// testDBCallBareTContext holds the database calls the test-db-call-bare-t-context
// rule must refuse (bare t.Context()) and the calls it must allow (a deadline,
// or a call that is not a database call).
func testDBCallBareTContext(t *testing.T, st store) {
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(t.Context(), "SELECT 1")

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Query(t.Context(), "SELECT 1")

	// ruleid: test-db-call-bare-t-context
	_ = st.Pool().QueryRow(t.Context(), "SELECT 1").Scan()

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Begin(t.Context())

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().BeginTx(t.Context(), 0)

	// ruleid: test-db-call-bare-t-context
	_ = st.Pool().SendBatch(t.Context(), 0)

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().CopyFrom(t.Context(), "t", nil, 0)

	// ruleid: test-db-call-bare-t-context
	_ = st.Pool().Ping(t.Context())

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Acquire(t.Context())

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Q().GetInstance(t.Context(), 1)

	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(deadline(t), "SELECT 1")

	// ok: test-db-call-bare-t-context
	_, _ = st.Q().GetInstance(deadline(t), 1)

	// ok: test-db-call-bare-t-context
	_ = st.Start(t.Context())
}
