// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package tvdbprovider

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"
)

// expiredDeadline is a fixed instant in the past. A connection given it as its deadline fails
// every pending and later read or write at once. time.Now is banned in this repository, so the
// instant is fixed.
var expiredDeadline = time.Unix(1, 0)

// dialCtxFn has the type of rueidis ClientOption.DialCtxFn.
type dialCtxFn = func(context.Context, string, *net.Dialer, *tls.Config) (net.Conn, error)

// errRedisConnsDrained refuses a connection dialled after the set drained during Provider.Close.
var errRedisConnsDrained = errors.New("tvdb: redis connection dialled after close")

// redisConns tracks the open connections of one Redis client, so Close can expire them before
// rueidis runs its teardown I/O (a PING, then the TLS close_notify write), then wait until they
// are closed (drain).
type redisConns struct {
	mu      sync.Mutex
	live    map[*trackedConn]struct{}
	expired bool
	// draining is set by drain; sealed is set once draining finds no live connection, and drained
	// closes at that moment.
	draining bool
	sealed   bool
	drained  chan struct{}
	logger   *slog.Logger
}

// newRedisConns returns an empty set that logs deadline failures to logger; a nil logger discards
// them.
func newRedisConns(logger *slog.Logger) *redisConns {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &redisConns{live: make(map[*trackedConn]struct{}), drained: make(chan struct{}), logger: logger}
}

// track wraps c and adds it to the set. A connection dialled after expire gets the past deadline
// at once. A connection dialled after the set drained is closed at once and refused with
// errRedisConnsDrained, so no socket outlives a drained set.
func (s *redisConns) track(c net.Conn) (*trackedConn, error) {
	t := &trackedConn{Conn: c, set: s}
	s.mu.Lock()
	sealed := s.sealed
	if !sealed {
		s.live[t] = struct{}{}
		if s.expired {
			s.expireLocked(t)
		}
	}
	s.mu.Unlock()
	if !sealed {
		return t, nil
	}
	if err := c.Close(); err != nil {
		return nil, errors.Join(errRedisConnsDrained, fmt.Errorf("close redis conn: %w", err))
	}
	return nil, errRedisConnsDrained
}

// drain returns a channel that closes once no tracked connection is open; from then on the set is
// sealed and track refuses new connections. Connections tracked before that, including ones
// dialled after drain was called, are waited for. A nil set, or one that was never expired, gives
// a closed channel and stays unsealed: only boundRedis.Close expires a set, and without it no
// teardown is running to wait for.
func (s *redisConns) drain() <-chan struct{} {
	if s == nil {
		return closedSignal()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.expired {
		return closedSignal()
	}
	s.draining = true
	s.signalDrainedLocked()
	return s.drained
}

// signalDrainedLocked seals the set and closes drained, exactly once, when drain has been called
// and no tracked connection is open; the caller holds s.mu.
func (s *redisConns) signalDrainedLocked() {
	if !s.draining || s.sealed || len(s.live) > 0 {
		return
	}
	s.sealed = true
	close(s.drained)
}

// closedSignal returns a channel that is already closed.
func closedSignal() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}

// expire gives every open connection the past deadline and marks the set, so later deadlines
// and connections get it too. A nil set does nothing.
func (s *redisConns) expire() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expired = true
	for t := range s.live {
		s.expireLocked(t)
	}
}

// expireLocked gives t the past deadline; the caller holds s.mu. A connection that is already
// closed needs no deadline. Any other failure is logged, and the bounded close wait in closeRedis
// stays the backstop for that connection.
func (s *redisConns) expireLocked(t *trackedConn) {
	err := t.Conn.SetDeadline(expiredDeadline)
	if err == nil || errors.Is(err, net.ErrClosed) {
		return
	}
	s.logger.Warn("tvdb: expire redis connection", slog.Any("error", err))
}

// liveCount reports how many tracked connections are open. A nil set has none.
func (s *redisConns) liveCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.live)
}

// setDeadline applies d through set, or the past deadline once the set is expired. It holds the
// lock, so a deadline set while expire runs cannot undo it.
func (s *redisConns) setDeadline(d time.Time, set func(time.Time) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.expired {
		d = expiredDeadline
	}
	if err := set(d); err != nil {
		return fmt.Errorf("redis conn deadline: %w", err)
	}
	return nil
}

// remove drops t from the set and signals drain when t was the last open connection.
func (s *redisConns) remove(t *trackedConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.live, t)
	s.signalDrainedLocked()
}

// trackedConn is one connection of a redisConns set. Once the set is expired, every deadline it
// is given becomes the past one, which also bounds the TLS close_notify write (crypto/tls sets
// its own 5 s write deadline there).
type trackedConn struct {
	net.Conn
	set *redisConns
}

// SetDeadline sets the read and write deadlines; see trackedConn.
func (t *trackedConn) SetDeadline(d time.Time) error {
	return t.set.setDeadline(d, t.Conn.SetDeadline)
}

// SetReadDeadline sets the read deadline; see trackedConn.
func (t *trackedConn) SetReadDeadline(d time.Time) error {
	return t.set.setDeadline(d, t.Conn.SetReadDeadline)
}

// SetWriteDeadline sets the write deadline; see trackedConn.
func (t *trackedConn) SetWriteDeadline(d time.Time) error {
	return t.set.setDeadline(d, t.Conn.SetWriteDeadline)
}

// Close removes the connection from the set, then closes it.
func (t *trackedConn) Close() error {
	t.set.remove(t)
	if err := t.Conn.Close(); err != nil {
		return fmt.Errorf("close redis conn: %w", err)
	}
	return nil
}

// dial wraps next so every connection it opens is tracked; a nil next dials plain TCP, as
// rueidis does. rueidis adds no TLS when DialCtxFn is set, so dial runs the handshake over the
// tracked connection: the TLS deadlines and Close then pass through the set.
func (s *redisConns) dial(next dialCtxFn) dialCtxFn {
	if next == nil {
		next = dialTCP
	}
	return func(
		ctx context.Context, dst string, dialer *net.Dialer, tlsConfig *tls.Config,
	) (net.Conn, error) {
		return s.dialTracked(ctx, next, dst, dialer, tlsConfig)
	}
}

// dialTCP dials plain TCP, as rueidis does when DialCtxFn is unset and TLS is off.
func dialTCP(ctx context.Context, dst string, d *net.Dialer, _ *tls.Config) (net.Conn, error) {
	conn, err := d.DialContext(ctx, "tcp", dst)
	if err != nil {
		return nil, fmt.Errorf("dial tcp %s: %w", dst, err)
	}
	return conn, nil
}

// dialBound bounds ctx by the dialer's Timeout and Deadline, as crypto/tls does for tls.Dialer,
// so one bound covers the TCP dial and the TLS handshake. rueidis starts its connections with
// context.Background (mux.Dial), so without the bound a peer that accepts TCP but never answers
// TLS would hang the dial. An earlier caller deadline still wins.
func dialBound(ctx context.Context, dialer *net.Dialer) (context.Context, context.CancelFunc) {
	if dialer == nil {
		return ctx, func() {}
	}
	cancelTimeout := context.CancelFunc(func() {})
	if dialer.Timeout != 0 {
		ctx, cancelTimeout = context.WithTimeout(ctx, dialer.Timeout)
	}
	if dialer.Deadline.IsZero() {
		return ctx, cancelTimeout
	}
	ctx, cancelDeadline := context.WithDeadline(ctx, dialer.Deadline)
	return ctx, func() {
		cancelDeadline()
		cancelTimeout()
	}
}

// dialTracked dials dst through next without TLS, tracks the connection, and runs the TLS
// handshake over it when tlsConfig is set (ServerName from dst when unset, as tls.Dialer does).
// The dialer's Timeout and Deadline bound the dial and the handshake together (dialBound).
func (s *redisConns) dialTracked(
	ctx context.Context, next dialCtxFn, dst string, dialer *net.Dialer, tlsConfig *tls.Config,
) (net.Conn, error) {
	ctx, cancel := dialBound(ctx, dialer)
	defer cancel()
	raw, err := next(ctx, dst, dialer, nil)
	if err != nil {
		return nil, fmt.Errorf("dial redis %s: %w", dst, err)
	}
	tracked, err := s.track(raw)
	if err != nil {
		return nil, fmt.Errorf("dial redis %s: %w", dst, err)
	}
	if tlsConfig == nil {
		return tracked, nil
	}
	cfg := tlsConfig.Clone()
	if cfg.ServerName == "" {
		if host, _, splitErr := net.SplitHostPort(dst); splitErr == nil {
			cfg.ServerName = host
		}
	}
	tc := tls.Client(tracked, cfg)
	if hsErr := tc.HandshakeContext(ctx); hsErr != nil {
		return nil, fmt.Errorf("redis tls handshake %s: %w", dst, errors.Join(hsErr, tc.Close()))
	}
	return tc, nil
}
