// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package tvdbprovider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golusoris/golusoris/cache/memory"

	"github.com/lusoris/SnatchArr/api/internal/domain"
)

// pipeListener serves in-memory connections, so a synctest bubble sees every wait of a request.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, errors.Join(net.ErrClosed, client.Close(), server.Close())
	case <-ctx.Done():
		return nil, errors.Join(ctx.Err(), client.Close(), server.Close())
	}
}

// sharedLookupRequests runs callers concurrent lookups of one item inside a synctest bubble, spread
// over providers with a cache each, and returns the logins and requests the origin saw. The last
// caller starts late by the given time. The origin answers after a delay on the bubble clock, which
// moves only while every goroutine waits: with no late caller, each request is still running when
// the last caller joins it, on a loaded host too. The caches are made outside the bubble and serve
// no stored response inside it: a caller that arrives after an item request ended sends its own. The
// login is not repeated, because the provider keeps its token.
func sharedLookupRequests(t *testing.T, callers, providers int, late time.Duration) (logins, requests int64) {
	t.Helper()
	// The stub's own server waits on the network and a pool's cleanup goroutine never ends: both
	// stay outside the bubble, which needs waits it can see and no goroutine left behind.
	s := newStub(t)
	s.delay = 20 * time.Millisecond
	pools := make([]*memory.Cache, providers)
	for i := range pools {
		pools[i] = testPool(t)
	}
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		ps := make([]*Provider, providers)
		for i, pool := range pools {
			ps[i] = s.providerWith(t, plantedKey, plantedPIN, nil, pool)
			ps[i].transport.DialContext = listener.dial
		}
		srv := &http.Server{Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: time.Minute}
		served := make(chan error, 1)
		go func() { served <- srv.Serve(listener) }()

		errs := make(chan error, callers)
		for i := range callers {
			go func() {
				if i == callers-1 {
					time.Sleep(late)
				}
				got, err := ps[i%providers].TitlesFor(t.Context(), sonarrRef(), "de")
				if err == nil && len(got) != 2 {
					err = fmt.Errorf("got %d titles", len(got))
				}
				errs <- err
			}()
		}
		for range callers {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
		logins, requests = s.logins.Load(), s.total.Load()
		for _, p := range ps {
			if err := p.Close(); err != nil {
				t.Errorf("Close() error = %v", err)
			}
		}
		if err := srv.Close(); err != nil {
			t.Errorf("close server: %v", err)
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve() error = %v, want %v", err, http.ErrServerClosed)
		}
	})
	return logins, requests
}

func TestConcurrentCallsShareOneLookup(t *testing.T) {
	t.Parallel()
	const callers = 10
	for _, tc := range []struct {
		name                     string
		providers                int
		late                     time.Duration
		wantLogins, wantRequests int64
	}{
		{name: "one provider shares the lookup", providers: 1, wantLogins: 1, wantRequests: 3},
		// Planted: nothing is shared between providers, so the counts must show every lookup.
		{name: "planted: a provider per caller", providers: callers, wantLogins: callers, wantRequests: 3 * callers},
		// Planted: the last caller has no request to join and, in the bubble, no stored response, so
		// its two item requests must show.
		{name: "planted: a caller after the lookup", providers: 1, late: time.Second, wantLogins: 1, wantRequests: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logins, requests := sharedLookupRequests(t, callers, tc.providers, tc.late)
			if logins != tc.wantLogins {
				t.Errorf("logins = %d, want %d", logins, tc.wantLogins)
			}
			if requests != tc.wantRequests {
				t.Errorf("requests = %d, want %d", requests, tc.wantRequests)
			}
		})
	}
}

func TestConcurrentDistinctItemsRace(t *testing.T) {
	t.Parallel()
	s := newStub(t)
	for id := 100; id < 108; id++ {
		s.series[id] = fmt.Sprintf("Serie %d", id)
	}
	p := s.provider(t, plantedKey, "", nil)
	var wg sync.WaitGroup
	for id := 100; id < 108; id++ {
		wg.Go(func() {
			if _, err := p.TitlesFor(context.Background(), Ref{Kind: domain.KindSonarr, TVDBID: id}, "de"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := s.logins.Load(); n != 1 {
		t.Fatalf("logins = %d, want 1", n)
	}
}

func TestWaitingLookupHonoursDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		callerDeadline bool
		lookup         time.Duration
	}{
		{name: "caller deadline", callerDeadline: true},
		{name: "provider lookup bound", lookup: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStub(t)
			s.started = make(chan struct{}, 1)
			s.canceled = make(chan struct{}, 1)
			release := make(chan struct{})
			s.release = release
			t.Cleanup(func() { close(release) })
			p := s.provider(t, plantedKey, plantedPIN, nil)
			if tc.lookup > 0 {
				p.lookup = tc.lookup
			}
			lookupCtx := t.Context()
			cancel := func() {}
			if tc.callerDeadline {
				lookupCtx, cancel = context.WithTimeout(t.Context(), time.Second)
			}
			defer cancel()
			result := make(chan error, 1)
			go func() { _, err := p.TitlesFor(lookupCtx, sonarrRef(), "de"); result <- err }()

			outer, cancelOuter := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancelOuter()
			select {
			case <-s.started:
			case <-outer.Done():
				t.Fatalf("upstream request did not start: %v", outer.Err())
			}
			select {
			case err := <-result:
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("TitlesFor() error = %v, want %v", err, ErrUnavailable)
				}
				if tc.callerDeadline && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("TitlesFor() error = %v, want context.DeadlineExceeded", err)
				}
			case <-outer.Done():
				t.Fatalf("TitlesFor() did not stop waiting for upstream: %v", outer.Err())
			}
			if !tc.callerDeadline {
				select {
				case <-s.canceled:
				case <-time.After(2 * time.Second):
					t.Fatal("upstream request did not observe provider lookup bound")
				}
			}
		})
	}
}
