// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package tvdbprovider

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/rueidis"
)

// pipeIO reads or writes one byte on c in a goroutine and returns the result. The other pipe
// end never reads or writes, so the call blocks until a deadline or a close ends it.
func pipeIO(c net.Conn, read bool) <-chan error {
	done := make(chan error, 1)
	go func() {
		buf := []byte{1}
		var err error
		if read {
			_, err = c.Read(buf)
		} else {
			_, err = c.Write(buf)
		}
		done <- err
	}()
	return done
}

// waitDone returns the error from done, or fails the test at the backstop.
func waitDone(t *testing.T, done <-chan error) error {
	t.Helper()
	timer := time.NewTimer(redisTestBackstop)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		t.Fatal("blocked call did not end before the backstop")
		return nil
	}
}

// trackedPipe tracks one end of a pipe in a new set; both ends close at test end.
func trackedPipe(t *testing.T, set *redisConns) net.Conn {
	t.Helper()
	a, b := net.Pipe()
	c := set.track(a)
	t.Cleanup(func() {
		_ = c.Close()
		_ = b.Close()
	})
	return c
}

func TestRedisConnsExpireUnblocksWrite(t *testing.T) {
	t.Parallel()
	set := newRedisConns(nil)
	c := trackedPipe(t, set)
	done := pipeIO(c, false)
	set.expire()
	if err := waitDone(t, done); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("write after expire: err = %v, want os.ErrDeadlineExceeded", err)
	}
}

func TestRedisConnsClampDeadlineAfterExpire(t *testing.T) {
	t.Parallel()
	later := expiredDeadline.Add(1000000 * time.Hour)
	for _, tc := range []struct {
		name string
		set  func(net.Conn, time.Time) error
		read bool
	}{
		{name: "SetDeadline", set: net.Conn.SetDeadline},
		{name: "SetReadDeadline", set: net.Conn.SetReadDeadline, read: true},
		{name: "SetWriteDeadline", set: net.Conn.SetWriteDeadline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			set := newRedisConns(nil)
			c := trackedPipe(t, set)
			set.expire()
			if err := tc.set(c, later); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if err := waitDone(t, pipeIO(c, tc.read)); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("I/O after %s: err = %v, want os.ErrDeadlineExceeded", tc.name, err)
			}
		})
	}
}

func TestRedisConnsTrackAfterExpire(t *testing.T) {
	t.Parallel()
	set := newRedisConns(nil)
	set.expire()
	c := trackedPipe(t, set)
	if err := waitDone(t, pipeIO(c, false)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("write after a late track: err = %v, want os.ErrDeadlineExceeded", err)
	}
}

// deadlineErrConn is a connection whose SetDeadline returns err without setting a deadline.
type deadlineErrConn struct {
	net.Conn
	err error
}

func (c deadlineErrConn) SetDeadline(time.Time) error {
	return c.err
}

func TestRedisConnsExpireLogsDeadlineFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		late bool
		want int
	}{
		{name: "positive deadline set"},
		{name: "negative deadline refused", err: errors.New("deadline refused"), want: 1},
		{name: "negative late track refused", err: errors.New("deadline refused"), late: true, want: 1},
		{name: "boundary already closed", err: fmt.Errorf("set deadline: %w", net.ErrClosed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			set := newRedisConns(slog.New(slog.NewTextHandler(&buf, nil)))
			a, b := net.Pipe()
			t.Cleanup(func() {
				_ = a.Close()
				_ = b.Close()
			})
			conn := deadlineErrConn{Conn: a, err: tc.err}
			if tc.late {
				set.expire()
				set.track(conn)
			} else {
				set.track(conn)
				set.expire()
			}
			if got := strings.Count(buf.String(), "tvdb: expire redis connection"); got != tc.want {
				t.Fatalf("warn records = %d, want %d; log: %q", got, tc.want, buf.String())
			}
		})
	}
}

func TestRedisConnsCloseUntracks(t *testing.T) {
	t.Parallel()
	set := newRedisConns(nil)
	c := trackedPipe(t, set)
	if got := set.liveCount(); got != 1 {
		t.Fatalf("liveCount after track = %d, want 1", got)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := set.liveCount(); got != 0 {
		t.Fatalf("liveCount after Close = %d, want 0", got)
	}
}

func TestRedisConnsNilSet(t *testing.T) {
	t.Parallel()
	var set *redisConns
	set.expire()
	if got := set.liveCount(); got != 0 {
		t.Fatalf("nil set liveCount = %d, want 0", got)
	}
}

func TestRedisConnsDialPlain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), redisTestBackstop)
	defer cancel()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	set := newRedisConns(nil)
	c, err := set.dial(nil)(ctx, ln.Addr().String(), &net.Dialer{}, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if got := set.liveCount(); got != 1 {
		t.Fatalf("liveCount after dial = %d, want 1", got)
	}
}

func TestRedisConnsDialTLS(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	for _, tc := range []struct {
		name   string
		cfg    *tls.Config
		dialer *net.Dialer
		live   int
	}{
		{
			name: "positive trusted server", live: 1, dialer: &net.Dialer{},
			cfg: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool},
		},
		{
			name: "positive trusted server within the dialer timeout and deadline", live: 1,
			dialer: &net.Dialer{Timeout: redisTestBackstop, Deadline: time.Now().Add(redisTestBackstop)},
			cfg:    &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool},
		},
		{
			name: "negative untrusted server", dialer: &net.Dialer{},
			cfg: &tls.Config{MinVersion: tls.VersionTLS12},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), redisTestBackstop)
			defer cancel()
			set := newRedisConns(nil)
			c, err := set.dial(nil)(ctx, srv.Listener.Addr().String(), tc.dialer, tc.cfg)
			if (err == nil) != (tc.live == 1) {
				t.Fatalf("dial: err = %v, want success %t", err, tc.live == 1)
			}
			if err == nil {
				t.Cleanup(func() { _ = c.Close() })
				if _, ok := c.(*tls.Conn); !ok {
					t.Fatalf("dial returned %T, want *tls.Conn", c)
				}
			}
			if got := set.liveCount(); got != tc.live {
				t.Fatalf("liveCount = %d, want %d", got, tc.live)
			}
		})
	}
}

// silentPeer listens on loopback and accepts one connection that never writes, as a Redis host
// that accepts TCP but never answers TLS; the listener and the connection close at test end.
func silentPeer(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	held := make(chan net.Conn, 1)
	go func() {
		defer close(held)
		if c, acceptErr := ln.Accept(); acceptErr == nil {
			held <- c
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		if c, ok := <-held; ok {
			_ = c.Close()
		}
	})
	return ln.Addr().String()
}

func TestRedisConnsDialTLSSilentPeer(t *testing.T) {
	t.Parallel()
	const bound = 200 * time.Millisecond
	for _, tc := range []struct {
		name          string
		dialer        *net.Dialer
		callerTimeout time.Duration
	}{
		{name: "negative dialer timeout bounds the handshake", dialer: &net.Dialer{Timeout: bound}},
		{name: "negative dialer deadline bounds the handshake", dialer: &net.Dialer{Deadline: time.Now().Add(bound)}},
		{
			name:   "boundary earlier caller deadline wins over a long dialer timeout",
			dialer: &net.Dialer{Timeout: time.Hour}, callerTimeout: bound,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tc.callerTimeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.callerTimeout)
				defer cancel()
			}
			set := newRedisConns(nil)
			addr := silentPeer(t)
			done := make(chan error, 1)
			go func() {
				c, err := set.dial(nil)(ctx, addr, tc.dialer, &tls.Config{MinVersion: tls.VersionTLS12})
				if c != nil {
					_ = c.Close()
				}
				done <- err
			}()
			if err := waitDone(t, done); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("dial: err = %v, want context.DeadlineExceeded", err)
			}
			if got := set.liveCount(); got != 0 {
				t.Fatalf("liveCount after the failed handshake = %d, want 0", got)
			}
		})
	}
}

// pipeCloseClient is a rueidis.Client whose Close writes to a connection nobody reads, as the
// rueidis teardown PING does on a silent peer.
type pipeCloseClient struct {
	rueidis.Client
	conn net.Conn
}

func (c pipeCloseClient) Close() {
	// The write fails once the set is expired; that failure is the bound under test.
	_, _ = c.conn.Write([]byte("PING\r\n"))
}

func TestBoundRedisCloseExpiresTeardown(t *testing.T) {
	t.Parallel()
	set := newRedisConns(nil)
	conn := trackedPipe(t, set)
	bounds := redisBounds{lifetime: func() context.Context { return t.Context() }, conns: set}
	r := newBoundRedis(pipeCloseClient{conn: conn}, bounds)
	done := make(chan error, 1)
	go func() {
		r.Close()
		done <- nil
	}()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
