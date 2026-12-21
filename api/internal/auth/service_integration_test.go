// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package auth_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jonboulle/clockwork"

	"github.com/golusoris/golusoris/core/clock"
	"github.com/golusoris/golusoris/core/crypto"
	"github.com/golusoris/golusoris/core/id"
	"github.com/golusoris/golusoris/testutil/testctx"

	"github.com/lusoris/SnatchArr/api/internal/auth"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/jellyfin"
	"github.com/lusoris/SnatchArr/api/internal/store"
	"github.com/lusoris/SnatchArr/api/internal/store/sqlcgen"
	"github.com/lusoris/SnatchArr/api/internal/store/storetest"
)

const (
	adminName = "admin"
	adminPass = "correct-horse-battery"
)

func newService(t *testing.T) *auth.Service {
	t.Helper()
	svc, _ := newServiceWithClock(t)
	return svc
}

func newServiceWithClock(t *testing.T) (*auth.Service, *clockwork.FakeClock) {
	t.Helper()
	svc, clk, _ := newServiceWithStore(t)
	return svc, clk
}

func newServiceWithStore(t *testing.T) (*auth.Service, *clockwork.FakeClock, *store.Store) {
	t.Helper()
	clk := clock.NewFake()
	st := storetest.New(t)
	svc, err := auth.NewService(st, crypto.NewPasswordHasher(2), clk, id.New(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewService() = %v", err)
	}
	return svc, clk, st
}

func TestSetupCreatesTheFirstAdminOnce(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	if done, err := svc.SetupComplete(t.Context()); err != nil || done {
		t.Fatalf("SetupComplete() before setup = %v, %v; want false", done, err)
	}
	user, err := svc.Setup(t.Context(), "  "+adminName+"  ", adminPass)
	if err != nil {
		t.Fatalf("Setup() = %v", err)
	}
	if user.Username != adminName || user.Role != domain.RoleAdmin {
		t.Errorf("Setup() = %q role %q, want %q role %q", user.Username, user.Role, adminName, domain.RoleAdmin)
	}
	done, err := svc.SetupComplete(t.Context())
	if err != nil || !done {
		t.Fatalf("SetupComplete() after setup = %v, %v; want true", done, err)
	}
	if _, err = svc.Setup(t.Context(), "second", adminPass); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("second Setup() = %v, want %v", err, domain.ErrConflict)
	}
	loaded, err := svc.User(t.Context(), user.ID)
	if err != nil || loaded.Username != adminName {
		t.Errorf("User() = %+v, %v; want %q", loaded, err, adminName)
	}
}

func TestSetupValidatesTheCredentials(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, username, password string
		want                     error
	}{
		{"boundary shortest username", strings.Repeat("a", domain.MinUsernameLen), adminPass, nil},
		{"boundary longest username", strings.Repeat("a", domain.MaxUsernameLen), adminPass, nil},
		{"boundary shortest password", adminName, strings.Repeat("p", domain.MinPasswordLen), nil},
		{"boundary longest password", adminName, strings.Repeat("p", domain.MaxPasswordLen), nil},
		{"negative username too short", strings.Repeat("a", domain.MinUsernameLen-1), adminPass, domain.ErrInvalid},
		{"negative username too long", strings.Repeat("a", domain.MaxUsernameLen+1), adminPass, domain.ErrInvalid},
		{"negative username with a space inside", "ad min", adminPass, domain.ErrInvalid},
		{"negative password too short", adminName, strings.Repeat("p", domain.MinPasswordLen-1), domain.ErrInvalid},
		{"negative password too long", adminName, strings.Repeat("p", domain.MaxPasswordLen+1), domain.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := newService(t)
			_, err := svc.Setup(t.Context(), tc.username, tc.password)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("Setup() = %v, want %v", err, tc.want)
			}
			if done, _ := svc.SetupComplete(t.Context()); done != (tc.want == nil) {
				t.Errorf("SetupComplete() = %v after Setup() = %v", done, err)
			}
		})
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	admin, err := svc.Setup(t.Context(), adminName, adminPass)
	if err != nil {
		t.Fatalf("Setup() = %v", err)
	}
	cases := []struct {
		name, username, password string
		want                     error
	}{
		{"positive right credentials", adminName, adminPass, nil},
		{"positive username with surrounding spaces", " " + adminName + " ", adminPass, nil},
		{"negative wrong password", adminName, adminPass + "x", domain.ErrUnauthorized},
		{"negative unknown username", "nobody", adminPass, domain.ErrUnauthorized},
		{"negative username differs in case", strings.ToUpper(adminName), adminPass, domain.ErrUnauthorized},
		{"boundary empty password", adminName, "", domain.ErrUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			user, err := svc.Login(t.Context(), tc.username, tc.password, "192.0.2.1")
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("Login() = %v, want %v", err, tc.want)
			}
			if tc.want == nil && user.ID != admin.ID {
				t.Errorf("Login() user %s, want %s", user.ID, admin.ID)
			}
		})
	}
}

func TestUnknownUserIsNotFound(t *testing.T) {
	t.Parallel()
	if _, err := newService(t).User(t.Context(), uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("User() = %v, want %v", err, domain.ErrNotFound)
	}
}

func TestLoginThrottlingBoundary(t *testing.T) {
	t.Parallel()
	svc, clk := newServiceWithClock(t)
	ctx := t.Context()
	_, err := svc.Setup(ctx, adminName, adminPass)
	if err != nil {
		t.Fatalf("Setup() = %v", err)
	}

	clientIP := "192.0.2.1"

	// Boundary 1: MaxFails-1 (4) failures -> next login with right password succeeds
	for i := 1; i < auth.LockoutMaxFails; i++ {
		if _, err := svc.Login(ctx, adminName, "wrong-pass", clientIP); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("fail attempt %d: err = %v, want ErrUnauthorized", i, err)
		}
	}
	if _, err := svc.Login(ctx, adminName, adminPass, clientIP); err != nil {
		t.Fatalf("login after %d fails = %v, want success", auth.LockoutMaxFails-1, err)
	}

	// Boundary 2: exactly MaxFails (5) failures from a new IP -> locks both user and IP
	clientIP2 := "192.0.2.2"
	for i := 1; i <= auth.LockoutMaxFails; i++ {
		if _, err := svc.Login(ctx, adminName, "wrong-pass", clientIP2); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("fail attempt %d: err = %v, want ErrUnauthorized", i, err)
		}
	}
	// Right password refused with domain.ErrTooManyRequests from same IP and from clean IP (user key locked)
	if _, err := svc.Login(ctx, adminName, adminPass, clientIP2); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("Login() with right password when locked = %v, want ErrTooManyRequests", err)
	}
	if _, err := svc.Login(ctx, adminName, adminPass, "192.0.2.99"); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("Login() from clean IP when user locked = %v, want ErrTooManyRequests", err)
	}

	// Boundary 3: Cooldown expires -> right password succeeds
	clk.Advance(auth.LockoutCooldown - time.Second)
	if _, err := svc.Login(ctx, adminName, adminPass, clientIP2); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("Login() just before cooldown expiry = %v, want ErrTooManyRequests", err)
	}
	clk.Advance(2 * time.Second)
	if _, err := svc.Login(ctx, adminName, adminPass, clientIP2); err != nil {
		t.Fatalf("Login() after cooldown = %v, want success", err)
	}

	// Boundary 4: IP key locks a second username from the same IP
	testIPLockoutAcrossUsers(t, svc, clientIP)
}

func testIPLockoutAcrossUsers(t *testing.T, svc *auth.Service, clientIP string) {
	t.Helper()
	ctx := t.Context()
	otherIP := "192.0.2.3"

	// 5 failed logins for non-existent user from otherIP locks otherIP
	for i := 1; i <= auth.LockoutMaxFails; i++ {
		if _, err := svc.Login(ctx, "attacker-random-user", "bad-pass", otherIP); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("attacker attempt %d: err = %v, want ErrUnauthorized", i, err)
		}
	}

	// admin login from locked otherIP is refused even with correct password
	if _, err := svc.Login(ctx, adminName, adminPass, otherIP); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("admin login from locked IP = %v, want ErrTooManyRequests", err)
	}

	// admin login from clean clientIP succeeds
	if _, err := svc.Login(ctx, adminName, adminPass, clientIP); err != nil {
		t.Fatalf("admin login from clean IP = %v, want success", err)
	}
}

func TestChangePassword(t *testing.T) {
	t.Parallel()
	svc, clk, st := newServiceWithStore(t)
	ctx := t.Context()

	// Seed first admin
	user, err := svc.Setup(ctx, adminName, adminPass)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	// Seed 3 sessions for admin
	sessionTTL := 8 * time.Hour
	s1 := "sess-1"
	s2 := "sess-2"
	s3 := "sess-3"
	adminData := []byte(`{"user_id": "` + user.ID.String() + `"}`)
	for _, sid := range []string{s1, s2, s3} {
		if saveErr := st.Q().SaveSession(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.SaveSessionParams{ID: sid, Data: adminData, ExpiresAt: clk.Now().Add(sessionTTL)}); saveErr != nil {
			t.Fatalf("SaveSession(%s): %v", sid, saveErr)
		}
	}

	// Seed another user session
	otherID := uuid.New()
	sOther := "sess-other"
	otherData := []byte(`{"user_id": "` + otherID.String() + `"}`)
	if saveErr := st.Q().SaveSession(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.SaveSessionParams{ID: sOther, Data: otherData, ExpiresAt: clk.Now().Add(sessionTTL)}); saveErr != nil {
		t.Fatalf("SaveSession(%s): %v", sOther, saveErr)
	}

	// Negative 1: wrong current password -> refused, nothing changes
	err = svc.ChangePassword(ctx, user.ID, "wrong-password", "new-valid-password-123")
	if !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("ChangePassword wrong pass = %v, want ErrUnauthorized", err)
	}
	for _, sid := range []string{s1, s2, s3, sOther} {
		if _, loadErr := st.Q().LoadSession(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.LoadSessionParams{ID: sid, ExpiresAt: clk.Now()}); loadErr != nil {
			t.Fatalf("session %s unexpectedly missing after failed password change: %v", sid, loadErr)
		}
	}

	// Negative 2: invalid new password -> refused, nothing changes
	err = svc.ChangePassword(ctx, user.ID, adminPass, "short")
	if !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("ChangePassword short pass = %v, want ErrInvalid", err)
	}
	for _, sid := range []string{s1, s2, s3, sOther} {
		if _, loadErr := st.Q().LoadSession(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.LoadSessionParams{ID: sid, ExpiresAt: clk.Now()}); loadErr != nil {
			t.Fatalf("session %s unexpectedly missing after failed password change: %v", sid, loadErr)
		}
	}

	// Positive: correct current password + valid new password while on s1
	newPass := "brand-new-secret-password-123"
	if err := svc.ChangePassword(ctx, user.ID, adminPass, newPass); err != nil {
		t.Fatalf("ChangePassword success err = %v", err)
	}

	// Every session of the user is gone, the calling s1 included (#268); the handler issues a new id.
	for _, sid := range []string{s1, s2, s3} {
		if _, err := st.Q().LoadSession(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.LoadSessionParams{ID: sid, ExpiresAt: clk.Now()}); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("session %s should be deleted, got err = %v", sid, err)
		}
	}

	// Other user session sOther is untouched
	if _, err := st.Q().LoadSession(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.LoadSessionParams{ID: sOther, ExpiresAt: clk.Now()}); err != nil {
		t.Fatalf("other user's session was deleted: %v", err)
	}

	// User can log in with new password
	if _, err := svc.Login(ctx, adminName, newPass, "127.0.0.1"); err != nil {
		t.Fatalf("Login with new password failed: %v", err)
	}

	// User cannot log in with old password
	if _, err := svc.Login(ctx, adminName, adminPass, "127.0.0.1"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("Login with old password = %v, want ErrUnauthorized", err)
	}
}

func TestChangePasswordRollbackOnDeleteFailure(t *testing.T) {
	t.Parallel()
	svc, clk, st := newServiceWithStore(t)
	ctx := t.Context()

	user, err := svc.Setup(ctx, adminName, adminPass)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	sessionTTL := 8 * time.Hour
	s1 := "sess-1"
	s2 := "sess-2"
	adminData := []byte(`{"user_id": "` + user.ID.String() + `"}`)
	for _, sid := range []string{s1, s2} {
		if saveErr := st.Q().SaveSession(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.SaveSessionParams{ID: sid, Data: adminData, ExpiresAt: clk.Now().Add(sessionTTL)}); saveErr != nil {
			t.Fatalf("SaveSession(%s): %v", sid, saveErr)
		}
	}

	cancCtx, cancel := context.WithCancel(t.Context())
	svc.SetPostPasswordUpdateHook(func(_ context.Context) {
		cancel()
	})

	newPass := "brand-new-secret-password-123"
	err = svc.ChangePassword(cancCtx, user.ID, adminPass, newPass)
	if err == nil {
		t.Fatal("ChangePassword with cancelled context after update should have failed, got nil")
	}

	// Verify password was rolled back: old password still works, new password does not
	if _, err := svc.Login(ctx, adminName, adminPass, "127.0.0.1"); err != nil {
		t.Fatalf("Login with old password failed after rollback: %v", err)
	}
	if _, err := svc.Login(ctx, adminName, newPass, "127.0.0.1"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("Login with new password succeeded after rollback, got %v; want ErrUnauthorized", err)
	}

	// Both sessions still exist
	for _, sid := range []string{s1, s2} {
		if _, loadErr := st.Q().LoadSession(testctx.Deadline(t, storetest.DBTimeout), sqlcgen.LoadSessionParams{ID: sid, ExpiresAt: clk.Now()}); loadErr != nil {
			t.Fatalf("session %s missing after rollback: %v", sid, loadErr)
		}
	}
}

func TestProvisionExternalUser_BeforeSetupRefused(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	ctx := t.Context()

	_, err := svc.ProvisionExternalUser(ctx, "oidc-", "alice@example.com", domain.RoleRequester)
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ProvisionExternalUser before setup = %v, want ErrForbidden", err)
	}

	admin, err := svc.Setup(ctx, adminName, adminPass)
	if err != nil {
		t.Fatalf("Setup after failed provisioning: %v", err)
	}
	if admin.Role != domain.RoleAdmin {
		t.Fatalf("admin role = %v, want %v", admin.Role, domain.RoleAdmin)
	}

	requester, err := svc.ProvisionExternalUser(ctx, "oidc-", "alice@example.com", domain.RoleRequester)
	if err != nil {
		t.Fatalf("ProvisionExternalUser after setup: %v", err)
	}
	if requester.Role != domain.RoleRequester {
		t.Fatalf("requester role = %v, want %v", requester.Role, domain.RoleRequester)
	}
}

func TestProvisionExternalUser_PositiveAndReuse(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	ctx := t.Context()

	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	// First sign-in: requester row created.
	reqUser, err := svc.ProvisionExternalUser(ctx, "oidc-", "alice@example.com", domain.RoleRequester)
	if err != nil {
		t.Fatalf("ProvisionExternalUser requester: %v", err)
	}
	wantUsername := auth.ExternalUsername("oidc-", "alice@example.com")
	if reqUser.Role != domain.RoleRequester || reqUser.Username != wantUsername {
		t.Fatalf("reqUser = %+v, want role requester and username %q", reqUser, wantUsername)
	}

	// Same identity again with viewer: role updated to viewer, ID preserved.
	viewerUser, err := svc.ProvisionExternalUser(ctx, "oidc-", "alice@example.com", domain.RoleViewer)
	if err != nil {
		t.Fatalf("ProvisionExternalUser second call with viewer: %v", err)
	}
	if viewerUser.ID != reqUser.ID || viewerUser.Username != reqUser.Username {
		t.Fatalf("viewerUser = %+v, want same ID and username as reqUser %+v", viewerUser, reqUser)
	}
	if viewerUser.Role != domain.RoleViewer {
		t.Fatalf("viewerUser.Role = %v, want %v", viewerUser.Role, domain.RoleViewer)
	}
}

func TestProvisionExternalUser_AdminAndInvalidRoleRefused(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	ctx := t.Context()

	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	cases := []struct {
		name string
		role domain.Role
	}{
		{"negative admin role", domain.RoleAdmin},
		{"negative empty role", ""},
		{"negative invalid role string", "operator"},
		{"negative case-sensitive Admin", "Admin"},
		{"negative case-sensitive Requester", "Requester"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := svc.ProvisionExternalUser(ctx, "oidc-", "bob@example.com", tc.role)
			if !errors.Is(err, domain.ErrInvalid) {
				t.Fatalf("ProvisionExternalUser with role %q error = %v, want ErrInvalid", tc.role, err)
			}
		})
	}
}

func TestProvisionExternalUser_ConcurrentSignInsOneRow(t *testing.T) {
	t.Parallel()
	svc, _, st := newServiceWithStore(t)
	ctx := t.Context()

	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	const concurrency = 10
	var (
		wg      sync.WaitGroup
		userIDs = make([]uuid.UUID, concurrency)
		errs    = make([]error, concurrency)
	)

	wg.Add(concurrency)
	for i := range concurrency {
		go func(idx int) {
			defer wg.Done()
			u, pErr := svc.ProvisionExternalUser(ctx, "oidc-", "concurrent-identity@domain.invalid", domain.RoleRequester)
			userIDs[idx] = u.ID
			errs[idx] = pErr
		}(i)
	}
	wg.Wait()

	for i, pErr := range errs {
		if pErr != nil {
			t.Fatalf("worker %d failed: %v", i, pErr)
		}
		if userIDs[i] != userIDs[0] {
			t.Fatalf("worker %d got user ID %v, want %v", i, userIDs[i], userIDs[0])
		}
	}

	count, err := st.Q().CountUsers(testctx.Deadline(t, storetest.DBTimeout))
	if err != nil {
		t.Fatalf("CountUsers: %v", err)
	}
	if count != 2 {
		t.Fatalf("CountUsers = %d, want 2 (1 admin, 1 external user)", count)
	}
}

type provisionResult struct {
	user domain.User
	err  error
}

// waitForBlockedLock waits until some session waits on transaction xid. pg_locks spans every
// database of the shared test server, so the filter on xid keeps parallel tests out.
func waitForBlockedLock(t *testing.T, pool *pgxpool.Pool, xid string) {
	t.Helper()
	const (
		maxAttempts = 200
		interval    = 25 * time.Millisecond
	)
	acqCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pool.Acquire(acqCtx)
	if err != nil {
		t.Fatalf("acquire pool connection: %v", err)
	}
	defer conn.Release()

	for range maxAttempts {
		pollCtx, pollCancel := context.WithTimeout(t.Context(), 2*time.Second)
		var blocked int64
		scanErr := conn.QueryRow(pollCtx, `SELECT count(*) FROM pg_locks
			WHERE NOT granted AND locktype = 'transactionid' AND transactionid::text = $1`, xid).Scan(&blocked)
		pollCancel()
		if scanErr != nil {
			t.Fatalf("query pg_locks: %v", scanErr)
		}
		if blocked > 0 {
			return
		}
		time.Sleep(interval)
	}
	t.Fatal("timed out waiting for goroutine to block on pg_locks")
}

func receiveProvisionResult(t *testing.T, ctx context.Context, ch <-chan provisionResult) provisionResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-ctx.Done():
		t.Fatalf("timed out waiting for ProvisionExternalUser: %v", ctx.Err())
		return provisionResult{}
	}
}

func assertUserCount(t *testing.T, ctx context.Context, st *store.Store, want int64) {
	t.Helper()
	count, err := st.Q().CountUsers(ctx)
	if err != nil {
		t.Fatalf("CountUsers: %v", err)
	}
	if count != want {
		t.Fatalf("CountUsers = %d, want %d", count, want)
	}
}

func TestProvisionExternalUser_UsernameConflictRetried(t *testing.T) {
	t.Parallel()
	svc, _, st := newServiceWithStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	identity := "race-identity@domain.invalid"
	username := auth.ExternalUsername("oidc-", identity)

	txA, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	defer func() { _ = txA.Rollback(ctx) }()

	insertSQL := `INSERT INTO users (id, username, password_hash, role, external_id, created_at, updated_at)
		VALUES ($1, $2, $3, 'requester', NULL, now(), now())`
	if _, err = txA.Exec(ctx, insertSQL, uuid.New(), username, auth.ExternalAccountSentinelHash); err != nil {
		t.Fatalf("txA insert: %v", err)
	}
	var xidA string
	if err = txA.QueryRow(ctx, "SELECT pg_current_xact_id()::xid::text").Scan(&xidA); err != nil {
		t.Fatalf("txA xid: %v", err)
	}

	resCh := make(chan provisionResult, 1)
	go func() {
		u, pErr := svc.ProvisionExternalUser(ctx, "oidc-", identity, domain.RoleRequester)
		resCh <- provisionResult{user: u, err: pErr}
	}()

	waitForBlockedLock(t, st.Pool(), xidA)

	updateSQL := `UPDATE users SET external_id = $1 WHERE username = $2`
	if _, err = txA.Exec(ctx, updateSQL, identity, username); err != nil {
		t.Fatalf("txA update: %v", err)
	}
	if err = txA.Commit(ctx); err != nil {
		t.Fatalf("txA commit: %v", err)
	}

	res := receiveProvisionResult(t, ctx, resCh)
	if res.err != nil {
		t.Fatalf("ProvisionExternalUser = %v, want nil", res.err)
	}
	if res.user.Username != username {
		t.Fatalf("user.Username = %q, want %q", res.user.Username, username)
	}
	assertUserCount(t, ctx, st, 2)
}

func TestLogin_ViewerRowPasswordRefused401(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	ctx := t.Context()

	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	viewer, err := svc.ProvisionExternalUser(ctx, "oidc-", "alice@example.com", domain.RoleViewer)
	if err != nil {
		t.Fatalf("ProvisionExternalUser: %v", err)
	}

	_, err = svc.Login(ctx, viewer.Username, "some-password-attempt", "127.0.0.1")
	if !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("Login against viewer row = %v, want ErrUnauthorized", err)
	}
}

func TestExternalUsername_Boundary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		prefix   string
		identity string
	}{
		{"boundary standard oidc", "oidc-", "user-123"},
		{"boundary standard proxy", "proxy-", "user-456"},
		{"boundary subject longer than 64 characters", "oidc-", strings.Repeat("long-subject-segment-", 5)},
		{"boundary containing colons and at symbol", "oidc-", "auth0|user:123@sub.example.com"},
		{"boundary empty prefix", "", "user@example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			username := auth.ExternalUsername(tc.prefix, tc.identity)
			if !strings.HasPrefix(username, tc.prefix) {
				t.Fatalf("username %q missing prefix %q", username, tc.prefix)
			}
			if err := domain.ValidateUsername(username); err != nil {
				t.Fatalf("ValidateUsername(%q) = %v, want valid", username, err)
			}
		})
	}
}

type fakeJellyfinAuth struct {
	signInFunc  func(ctx context.Context, user, pw string) (jellyfin.Member, error)
	byTokenFunc func(ctx context.Context, token string) (jellyfin.Member, error)
}

func (f *fakeJellyfinAuth) SignIn(ctx context.Context, user, pw string) (jellyfin.Member, error) {
	if f.signInFunc != nil {
		return f.signInFunc(ctx, user, pw)
	}
	return jellyfin.Member{}, domain.ErrUnauthorized
}

func (f *fakeJellyfinAuth) ByToken(ctx context.Context, token string) (jellyfin.Member, error) {
	if f.byTokenFunc != nil {
		return f.byTokenFunc(ctx, token)
	}
	return jellyfin.Member{}, domain.ErrUnauthorized
}

func (f *fakeJellyfinAuth) QuickConnectEnabled(context.Context) (bool, error) {
	return false, nil
}

func (f *fakeJellyfinAuth) InitiateQuickConnect(context.Context) (string, string, error) {
	return "", "", nil
}

func (f *fakeJellyfinAuth) QuickConnectAuthorized(context.Context, string) (bool, error) {
	return false, nil
}

func (f *fakeJellyfinAuth) SignInQuickConnect(context.Context, string) (jellyfin.Member, error) {
	return jellyfin.Member{}, nil
}

func (f *fakeJellyfinAuth) User(context.Context, string) (jellyfin.Member, error) {
	return jellyfin.Member{}, nil
}

func TestProvisionJellyfinUser_Integration(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	ctx := t.Context()

	m1 := jellyfin.Member{ID: "jf-id-1", Name: "alice"}
	if _, err := svc.ProvisionJellyfinUser(ctx, m1, domain.RoleRequester); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ProvisionJellyfinUser before setup = %v, want ErrForbidden", err)
	}

	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	if _, err := svc.ProvisionJellyfinUser(ctx, m1, domain.RoleAdmin); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("ProvisionJellyfinUser with RoleAdmin = %v, want ErrInvalid", err)
	}

	u1, err := svc.ProvisionJellyfinUser(ctx, m1, domain.RoleRequester)
	if err != nil {
		t.Fatalf("ProvisionJellyfinUser m1: %v", err)
	}
	if u1.Username != "jf-alice" || u1.Role != domain.RoleRequester {
		t.Fatalf("u1 = %+v, want username jf-alice and role requester", u1)
	}

	m2 := jellyfin.Member{ID: "jf-id-2", Name: "alice"}
	u2, err := svc.ProvisionJellyfinUser(ctx, m2, domain.RoleRequester)
	if err != nil {
		t.Fatalf("ProvisionJellyfinUser m2: %v", err)
	}
	if u2.Username != "jf-alice-2" || u2.ID == u1.ID {
		t.Fatalf("u2 = %+v, want username jf-alice-2 and distinct id from u1", u2)
	}

	u1Again, err := svc.ProvisionJellyfinUser(ctx, m1, domain.RoleViewer)
	if err != nil {
		t.Fatalf("ProvisionJellyfinUser m1 again: %v", err)
	}
	if u1Again.ID != u1.ID || u1Again.Username != u1.Username || u1Again.Role != domain.RoleViewer {
		t.Fatalf("u1Again = %+v, want same id %s, same username %s, updated role viewer", u1Again, u1.ID, u1.Username)
	}

	mInvalidName := jellyfin.Member{ID: "jf-id-invalid", Name: "Bob With Spaces"}
	uInvalid, err := svc.ProvisionJellyfinUser(ctx, mInvalidName, domain.RoleRequester)
	if err != nil {
		t.Fatalf("ProvisionJellyfinUser invalid name: %v", err)
	}
	wantFallback := auth.ExternalUsername("jf-", "jf-id-invalid")
	if uInvalid.Username != wantFallback {
		t.Fatalf("uInvalid.Username = %q, want %q", uInvalid.Username, wantFallback)
	}
}

func TestLoginJellyfin_Lockout(t *testing.T) {
	t.Parallel()
	svc, clk := newServiceWithClock(t)
	ctx := t.Context()

	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	clientIP := "198.51.100.1"
	username := "bob"

	authMock := &fakeJellyfinAuth{
		signInFunc: func(ctx context.Context, u, pw string) (jellyfin.Member, error) {
			if pw == "secret" {
				return jellyfin.Member{ID: "jf-bob-id", Name: "bob", Admin: false}, nil
			}
			return jellyfin.Member{}, domain.ErrUnauthorized
		},
	}

	for i := 1; i < auth.LockoutMaxFails; i++ {
		if _, err := svc.LoginJellyfin(ctx, authMock, username, "wrong-pass", clientIP); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("fail attempt %d: err = %v, want ErrUnauthorized", i, err)
		}
	}
	if _, err := svc.LoginJellyfin(ctx, authMock, username, "secret", clientIP); err != nil {
		t.Fatalf("LoginJellyfin after 4 fails = %v, want success", err)
	}

	clientIP2 := "198.51.100.2"
	for i := 1; i <= auth.LockoutMaxFails; i++ {
		if _, err := svc.LoginJellyfin(ctx, authMock, username, "wrong-pass", clientIP2); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("fail attempt %d: err = %v, want ErrUnauthorized", i, err)
		}
	}
	if _, err := svc.LoginJellyfin(ctx, authMock, username, "secret", clientIP2); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("LoginJellyfin when locked = %v, want ErrTooManyRequests", err)
	}

	clk.Advance(auth.LockoutCooldown + time.Second)
	if _, err := svc.LoginJellyfin(ctx, authMock, username, "secret", clientIP2); err != nil {
		t.Fatalf("LoginJellyfin after cooldown = %v, want success", err)
	}

	authMock.signInFunc = func(ctx context.Context, u, pw string) (jellyfin.Member, error) {
		return jellyfin.Member{ID: "jf-disabled", Name: "disabled", Disabled: true}, nil
	}
	if _, err := svc.LoginJellyfin(ctx, authMock, "disabled", "any", "198.51.100.3"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("LoginJellyfin for disabled member = %v, want ErrUnauthorized", err)
	}
}

func TestLoginJellyfin_NonAuthErrorDoesNotLockOut(t *testing.T) {
	t.Parallel()
	svc, _ := newServiceWithClock(t)
	ctx := t.Context()

	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	clientIP := "198.51.100.10"
	username := "charlie"
	errUpstream := errors.New("upstream jellyfin connection refused")

	authMock := &fakeJellyfinAuth{
		signInFunc: func(_ context.Context, _, pw string) (jellyfin.Member, error) {
			if pw == "secret" {
				return jellyfin.Member{ID: "jf-charlie", Name: "charlie"}, nil
			}
			return jellyfin.Member{}, errUpstream
		},
	}

	for i := 1; i <= auth.LockoutMaxFails+2; i++ {
		_, err := svc.LoginJellyfin(ctx, authMock, username, "any-password", clientIP)
		if errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("attempt %d: err = %v, must not be ErrUnauthorized", i, err)
		}
		if !errors.Is(err, errUpstream) {
			t.Fatalf("attempt %d: err = %v, want wrap errUpstream", i, err)
		}
	}

	if _, err := svc.LoginJellyfin(ctx, authMock, username, "secret", clientIP); err != nil {
		t.Fatalf("LoginJellyfin with correct credentials after upstream errors = %v, want success", err)
	}
}

func TestLoginJellyfinToken_LockoutAndStatus(t *testing.T) {
	t.Parallel()
	svc, clk, authMock := newTokenLockoutService(t)
	testTokenLockoutBoundary(t, svc, authMock)
	testTokenLockoutCooldown(t, svc, clk, authMock)
	testTokenLockoutEmptyIP(t, svc, authMock)
	testTokenLockoutDisabledMember(t, svc, authMock)
	testTokenLockoutForbidden(t, svc, authMock)
}

const (
	validJellyfinToken = "valid-jf-access-token-abc"
	badJellyfinToken   = "bad-jf-access-token-xyz"

	// tokenLockoutTimeout bounds every store-backed call in the token lockout helpers.
	tokenLockoutTimeout = 15 * time.Second
)

func newTokenLockoutService(t *testing.T) (*auth.Service, *clockwork.FakeClock, *fakeJellyfinAuth) {
	t.Helper()
	svc, clk := newServiceWithClock(t)
	ctx, cancel := context.WithTimeout(t.Context(), tokenLockoutTimeout)
	defer cancel()
	if _, err := svc.Setup(ctx, adminName, adminPass); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	return svc, clk, &fakeJellyfinAuth{byTokenFunc: tokenLockoutMember}
}

func tokenLockoutMember(_ context.Context, token string) (jellyfin.Member, error) {
	switch token {
	case validJellyfinToken:
		return jellyfin.Member{ID: "jf-tok-bob", Name: "bob"}, nil
	case "disabled-tok":
		return jellyfin.Member{ID: "jf-tok-dis", Name: "dis", Disabled: true}, nil
	case "forbidden-tok":
		return jellyfin.Member{}, domain.ErrForbidden
	default:
		return jellyfin.Member{}, domain.ErrUnauthorized
	}
}

func testTokenLockoutBoundary(t *testing.T, svc *auth.Service, authMock *fakeJellyfinAuth) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), tokenLockoutTimeout)
	defer cancel()
	for i := 1; i < auth.LockoutMaxFails; i++ {
		_, err := svc.LoginJellyfinToken(ctx, authMock, badJellyfinToken, "198.51.100.41")
		if !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("ip1 fail %d: err = %v, want ErrUnauthorized", i, err)
		}
		if strings.Contains(err.Error(), badJellyfinToken) {
			t.Fatalf("error leaked raw token: %q", err.Error())
		}
	}
	m, err := svc.LoginJellyfinToken(ctx, authMock, validJellyfinToken, "198.51.100.41")
	if err != nil || m.ID != "jf-tok-bob" {
		t.Fatalf("LoginJellyfinToken after %d fails = (%+v, %v), want jf-tok-bob", auth.LockoutMaxFails-1, m, err)
	}
}

func testTokenLockoutCooldown(t *testing.T, svc *auth.Service, clk *clockwork.FakeClock, authMock *fakeJellyfinAuth) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), tokenLockoutTimeout)
	defer cancel()
	const clientIP = "198.51.100.42"
	for i := 1; i <= auth.LockoutMaxFails; i++ {
		if _, err := svc.LoginJellyfinToken(ctx, authMock, badJellyfinToken, clientIP); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("ip2 fail %d: err = %v, want ErrUnauthorized", i, err)
		}
	}
	if _, err := svc.LoginJellyfinToken(ctx, authMock, validJellyfinToken, clientIP); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("LoginJellyfinToken on locked ip2 = %v, want ErrTooManyRequests", err)
	}
	if _, err := svc.LoginJellyfinToken(ctx, authMock, validJellyfinToken, "198.51.100.43"); err != nil {
		t.Fatalf("LoginJellyfinToken on clean ip3 while ip2 locked = %v, want nil (no global lockout)", err)
	}
	clk.Advance(auth.LockoutCooldown + time.Second)
	if _, err := svc.LoginJellyfinToken(ctx, authMock, validJellyfinToken, clientIP); err != nil {
		t.Fatalf("LoginJellyfinToken on ip2 after cooldown = %v, want nil", err)
	}
}

func testTokenLockoutEmptyIP(t *testing.T, svc *auth.Service, authMock *fakeJellyfinAuth) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), tokenLockoutTimeout)
	defer cancel()
	for i := 1; i <= auth.LockoutMaxFails+3; i++ {
		ipArg := ""
		if i%2 == 0 {
			ipArg = "   "
		}
		if _, err := svc.LoginJellyfinToken(ctx, authMock, badJellyfinToken, ipArg); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("empty ip attempt %d: err = %v, want ErrUnauthorized", i, err)
		}
	}
	if _, err := svc.LoginJellyfinToken(ctx, authMock, validJellyfinToken, ""); err != nil {
		t.Fatalf("LoginJellyfinToken with empty ip after >MaxFails bad attempts = %v, want nil", err)
	}
}

func testTokenLockoutDisabledMember(t *testing.T, svc *auth.Service, authMock *fakeJellyfinAuth) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), tokenLockoutTimeout)
	defer cancel()
	for i := 1; i <= auth.LockoutMaxFails; i++ {
		_, err := svc.LoginJellyfinToken(ctx, authMock, "disabled-tok", "198.51.100.44")
		if !errors.Is(err, domain.ErrUnauthorized) || !errors.Is(err, auth.ErrMemberDisabled) {
			t.Fatalf("disabled attempt %d: err = %v, want ErrUnauthorized + ErrMemberDisabled", i, err)
		}
	}
	if _, err := svc.LoginJellyfinToken(ctx, authMock, validJellyfinToken, "198.51.100.44"); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("ipDis after disabled failures = %v, want ErrTooManyRequests", err)
	}
}

func testTokenLockoutForbidden(t *testing.T, svc *auth.Service, authMock *fakeJellyfinAuth) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), tokenLockoutTimeout)
	defer cancel()
	for i := 1; i <= auth.LockoutMaxFails+2; i++ {
		if _, err := svc.LoginJellyfinToken(ctx, authMock, "forbidden-tok", "198.51.100.45"); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("forbidden attempt %d: err = %v, want ErrForbidden", i, err)
		}
	}
	if _, err := svc.LoginJellyfinToken(ctx, authMock, validJellyfinToken, "198.51.100.45"); err != nil {
		t.Fatalf("LoginJellyfinToken after ErrForbidden attempts = %v, want nil", err)
	}
}

func TestIdentities_ServiceIntegration(t *testing.T) {
	t.Parallel()
	svc := newService(t)
	ctx := t.Context()

	if _, err := svc.Setup(ctx, "admin-user", "password-admin-1234"); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	userA, err := svc.ProvisionExternalUser(ctx, "oidc-", "usera@example.com", domain.RoleRequester)
	if err != nil {
		t.Fatalf("ProvisionExternalUser userA: %v", err)
	}
	userB, err := svc.ProvisionExternalUser(ctx, "oidc-", "userb@example.com", domain.RoleRequester)
	if err != nil {
		t.Fatalf("ProvisionExternalUser userB: %v", err)
	}

	testIdentitiesValidationAndLinking(ctx, t, svc, userA)
	testIdentitiesConflicts(ctx, t, svc, userA, userB)
	testIdentitiesQueryAndUnlink(ctx, t, svc, userA)
}

func testIdentitiesValidationAndLinking(ctx context.Context, t *testing.T, svc *auth.Service, userA domain.User) {
	t.Helper()
	// Invalid inputs
	if err := svc.LinkIdentity(ctx, userA.ID, "unknown", "subject1"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("LinkIdentity unknown provider = %v, want ErrInvalid", err)
	}
	if err := svc.LinkIdentity(ctx, userA.ID, domain.IdentityProviderJellyfin, "  "); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("LinkIdentity empty subject = %v, want ErrInvalid", err)
	}

	// Positive linking
	if err := svc.LinkIdentity(ctx, userA.ID, domain.IdentityProviderJellyfin, "jf-sub-a"); err != nil {
		t.Fatalf("LinkIdentity userA jellyfin: %v", err)
	}
	if err := svc.LinkIdentity(ctx, userA.ID, domain.IdentityProviderProxy, "proxy-sub-a"); err != nil {
		t.Fatalf("LinkIdentity userA proxy: %v", err)
	}

	// Idempotent re-link same user
	if err := svc.LinkIdentity(ctx, userA.ID, domain.IdentityProviderJellyfin, "jf-sub-a"); err != nil {
		t.Fatalf("LinkIdentity userA jellyfin again = %v, want nil", err)
	}

	// Linking identity that is user's own external_id -> nil
	proxyUser, err := svc.ProvisionExternalUser(ctx, "proxy-", "own-proxy-subject", domain.RoleRequester)
	if err != nil {
		t.Fatalf("ProvisionExternalUser proxy: %v", err)
	}
	if err := svc.LinkIdentity(ctx, proxyUser.ID, domain.IdentityProviderProxy, "own-proxy-subject"); err != nil {
		t.Fatalf("LinkIdentity own external_id = %v, want nil", err)
	}
}

func testIdentitiesConflicts(ctx context.Context, t *testing.T, svc *auth.Service, userA, userB domain.User) {
	t.Helper()
	// Conflict: identity already belongs to userA in user_identities
	if err := svc.LinkIdentity(ctx, userB.ID, domain.IdentityProviderJellyfin, "jf-sub-a"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("LinkIdentity userB with userA's identity = %v, want ErrConflict", err)
	}

	// Conflict: identity belongs to another user's external_id
	if err := svc.LinkIdentity(ctx, userA.ID, domain.IdentityProviderProxy, "own-proxy-subject"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("LinkIdentity with external_id of another account = %v, want ErrConflict", err)
	}

	// Conflict: userA already linked to a different subject of the same provider
	diffErr := svc.LinkIdentity(ctx, userA.ID, domain.IdentityProviderJellyfin, "jf-sub-different")
	if !errors.Is(diffErr, domain.ErrConflict) {
		t.Fatalf("LinkIdentity userA with second jellyfin identity = %v, want ErrConflict", diffErr)
	}
	if !strings.Contains(diffErr.Error(), "already linked to another jellyfin identity; unlink first") {
		t.Fatalf("LinkIdentity diffErr = %q, want mention of unlink first", diffErr.Error())
	}
}

func testIdentitiesQueryAndUnlink(ctx context.Context, t *testing.T, svc *auth.Service, userA domain.User) {
	t.Helper()
	// LinkedUser
	u, ok, err := svc.LinkedUser(ctx, domain.IdentityProviderJellyfin, "jf-sub-a")
	if err != nil || !ok || u.ID != userA.ID {
		t.Fatalf("LinkedUser jf-sub-a = (%+v, %v, %v), want userA ID %s", u, ok, err, userA.ID)
	}
	_, ok, err = svc.LinkedUser(ctx, domain.IdentityProviderJellyfin, "non-existent")
	if err != nil || ok {
		t.Fatalf("LinkedUser non-existent = ok %v, err %v, want false, nil", ok, err)
	}

	// ListIdentities (order by provider: jellyfin then proxy)
	list, err := svc.ListIdentities(ctx, userA.ID)
	if err != nil {
		t.Fatalf("ListIdentities: %v", err)
	}
	if len(list) != 2 || list[0].Provider != domain.IdentityProviderJellyfin || list[1].Provider != domain.IdentityProviderProxy {
		t.Fatalf("ListIdentities userA = %+v, want jellyfin then proxy", list)
	}

	// UnlinkIdentity
	if err := svc.UnlinkIdentity(ctx, userA.ID, domain.IdentityProviderJellyfin); err != nil {
		t.Fatalf("UnlinkIdentity: %v", err)
	}
	if err := svc.UnlinkIdentity(ctx, userA.ID, domain.IdentityProviderJellyfin); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("UnlinkIdentity again = %v, want ErrNotFound", err)
	}
}
