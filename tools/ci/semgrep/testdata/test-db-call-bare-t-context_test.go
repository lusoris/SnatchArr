//go:build semgrep_fixture

package fixture

import (
	"context"
	"testing"
	"time"

	"github.com/golusoris/golusoris/testutil/testctx"
	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

type row struct{}

func (row) Scan(...any) error { return nil }

type request struct{}

type contextKey struct{}

// Context returns a non-testing context for the false-positive case.
func (request) Context() context.Context { return context.Background() }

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

// AcquireItems models a budget debit.
func (conn) AcquireItems(context.Context, int) (int, error) { return 0, nil }

// QuoteItems models a budget quote.
func (conn) QuoteItems(context.Context, int) (int, error) { return 0, nil }

// Quote models a budget quote for one item.
func (conn) Quote(context.Context, int) (int, error) { return 0, nil }

// Used models an instance budget read.
func (conn) Used(context.Context) (int, error) { return 0, nil }

// GlobalUsed models a global budget read.
func (conn) GlobalUsed(context.Context) (int, error) { return 0, nil }

// Purge models a budget cleanup write.
func (conn) Purge(context.Context) (int, error) { return 0, nil }

type queries struct{}

func (queries) GetInstance(context.Context, int) (int, error) { return 0, nil }

type store struct{}

func (store) Pool() conn                  { return conn{} }
func (store) Q() queries                  { return queries{} }
func (store) Start(context.Context) error { return nil }

type Service struct{ st store }

// Get forwards the test context to a database query.
func (s *Service) Get(ctx context.Context, id int) (int, error) {
	return s.st.Q().GetInstance(ctx, id)
}

type holder struct{ svc *Service }

func deadline(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func derivedValue(context.Context) string { return "value" }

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
	_, _ = st.Pool().Exec(testctx.Deadline(t, storetest.DBTimeout), "SELECT 1")

	value := derivedValue(t.Context())
	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(deadline(t), "INSERT INTO example (value) VALUES ($1)", value)

	// ok: test-db-call-bare-t-context
	_, _ = st.Q().GetInstance(deadline(t), 1)

	// ok: test-db-call-bare-t-context
	_ = st.Start(t.Context())
}

// testDBCallBareTContextVariants covers budget methods, aliases, and a DB-backed service.
func testDBCallBareTContextVariants(t *testing.T, st store, svc *Service) {
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().AcquireItems(t.Context(), 1)

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().QuoteItems(t.Context(), 1)

	ctx := t.Context()
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(ctx, "SELECT 1")

	// ruleid: test-db-call-bare-t-context
	_, _ = svc.Get(t.Context(), 1)

	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(deadline(t), "SELECT 1")

	req := request{}
	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(req.Context(), "SELECT 1")
}

// testDBCallBareTContextSiblings covers the other database-backed budget methods.
func testDBCallBareTContextSiblings(t *testing.T, st store, svc *Service) {
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Quote(t.Context(), 1)

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Used(t.Context())

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().GlobalUsed(t.Context())

	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Purge(t.Context())

	ctx := t.Context()
	// ruleid: test-db-call-bare-t-context
	_, _ = svc.Get(ctx, 1)

	f := holder{svc: svc}
	// ruleid: test-db-call-bare-t-context
	_, _ = f.svc.Get(t.Context(), 1)

	alias := ctx
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Query(alias, "SELECT 1")
}

// testDBCallBareTContextDerived covers a context derived without a deadline.
func testDBCallBareTContextDerived(t *testing.T, st store) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(ctx, "SELECT 1")
}

// testDBCallWithoutCancel checks that removing a deadline is detected at a database call.
func testDBCallWithoutCancel(t *testing.T, st store) {
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(context.WithoutCancel(testctx.Deadline(t, storetest.DBTimeout)), "SELECT 1")

	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(context.WithValue(testctx.Deadline(t, storetest.DBTimeout), contextKey{}, "value"), "SELECT 1")
}

// testDBCallBareBContext covers the benchmark testing receiver.
func testDBCallBareBContext(b *testing.B, st store) {
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(b.Context(), "SELECT 1")
}

// testDBCallBareTBContext covers a testing interface receiver.
func testDBCallBareTBContext(tb testing.TB, st store) {
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(tb.Context(), "SELECT 1")
}

// testDBCallDeadlineContexts allows test contexts with explicit deadlines.
func testDBCallDeadlineContexts(t *testing.T, st store) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(ctx, "SELECT 1")

	base := t.Context()
	bounded, stop := context.WithDeadline(base, time.Now().Add(time.Second))
	defer stop()
	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Query(bounded, "SELECT 1")
}

// testDBCallContextCauseVariants covers deadline and non-deadline wrappers.
func testDBCallContextCauseVariants(t *testing.T, st store) {
	ctx, cancel := context.WithTimeoutCause(t.Context(), time.Second, nil)
	defer cancel()
	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(ctx, "SELECT 1")

	bounded, stop := context.WithDeadlineCause(t.Context(), time.Now().Add(time.Second), nil)
	defer stop()
	// ok: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(bounded, "SELECT 1")

	withoutDeadline := context.WithValue(t.Context(), contextKey{}, "value")
	// ruleid: test-db-call-bare-t-context
	_, _ = st.Pool().Exec(withoutDeadline, "SELECT 1")
}
