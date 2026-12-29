// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
)

type seededHijackResponseWriter struct {
	header   http.Header
	conn     net.Conn
	buffered string
	hijacked bool
}

func (w *seededHijackResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *seededHijackResponseWriter) Write(p []byte) (int, error) {
	return w.conn.Write(p)
}

func (w *seededHijackResponseWriter) WriteHeader(int) {}

func (w *seededHijackResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	br, err := newSeededBufferedReader(w.buffered)
	if err != nil {
		return nil, nil, err
	}
	w.hijacked = true
	return w.conn, bufio.NewReadWriter(br, bufio.NewWriter(w.conn)), nil
}

// newSeededBufferedReader returns a bufio.Reader pre-filled with buffered via Peek.
func newSeededBufferedReader(buffered string) (*bufio.Reader, error) {
	br := bufio.NewReaderSize(strings.NewReader(buffered), max(len(buffered), 16))
	if len(buffered) == 0 {
		return br, nil
	}
	if _, err := br.Peek(len(buffered)); err != nil {
		return nil, fmt.Errorf("seed buffered reader peek(%d): %w", len(buffered), err)
	}
	if br.Buffered() != len(buffered) {
		return nil, fmt.Errorf("seeded buffered bytes = %d, want %d", br.Buffered(), len(buffered))
	}
	return br, nil
}

// ServeSeededConnectForTest drives a CONNECT request on svc's first listener with a hijacked
// bufio.Reader deterministically pre-filled with buffered via Peek before flushBufferedClientBytes.
func ServeSeededConnectForTest(
	t *testing.T,
	svc *Service,
	target, buffered string,
) (*net.TCPConn, <-chan error) {
	t.Helper()
	if len(svc.listeners) == 0 {
		t.Fatal("service has no configured listeners")
	}
	al := svc.listeners[0]
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(rawReq)))
	if err != nil {
		t.Fatalf("parse synthetic CONNECT request: %v", err)
	}
	proxySide, peerSide := tcpPair(t)
	req = req.WithContext(t.Context())
	rw := &seededHijackResponseWriter{conn: proxySide, buffered: buffered}
	done := make(chan error, 1)
	go func() {
		al.srv.Handler.ServeHTTP(rw, req)
		if !rw.hijacked {
			done <- errors.New("CONNECT handler completed without hijacking connection")
			return
		}
		done <- nil
	}()
	return peerSide, done
}

type cappedUpstreamWriteConn struct {
	net.Conn
	buf   bytes.Buffer
	limit int
	err   error
}

func (c *cappedUpstreamWriteConn) SetWriteDeadline(time.Time) error { return nil }

func (c *cappedUpstreamWriteConn) Write(p []byte) (int, error) {
	if c.err != nil && c.limit == 0 {
		return 0, c.err
	}
	if c.limit > 0 && len(p) > c.limit {
		n, _ := c.buf.Write(p[:c.limit])
		return n, c.err
	}
	return c.buf.Write(p)
}

type seededFlushUnitCase struct {
	name     string
	buffered string
	limit    int
	writeErr error
	wantN    int64
	wantOK   bool
	wantWire string
}

// TestFlushBufferedClientBytesSeeded verifies flushBufferedClientBytes with a Peek-filled bufio.Reader.
func TestFlushBufferedClientBytesSeeded(t *testing.T) {
	t.Parallel()
	clk := clockwork.NewFakeClock()
	deadline := clk.Now().Add(time.Minute)

	cases := []seededFlushUnitCase{
		{name: "positive: complete Peek-seeded payload flushes in one write", buffered: "early-ping\n", wantN: 11, wantOK: true, wantWire: "early-ping\n"},
		{name: "negative: reset mid-flush returns partial written byte count and false", buffered: "early-\nremaining-bytes", limit: 7, writeErr: syscall.ECONNRESET, wantN: 7, wantOK: false, wantWire: "early-\n"},
		{name: "negative: closed upstream write returns zero bytes and false", buffered: "early-client-hello\n", writeErr: syscall.EPIPE, wantN: 0, wantOK: false},
		{name: "boundary: empty Peek-seeded reader succeeds without upstream write", buffered: "", writeErr: syscall.EPIPE, wantN: 0, wantOK: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			br, err := newSeededBufferedReader(tc.buffered)
			if err != nil {
				t.Fatalf("newSeededBufferedReader: %v", err)
			}
			rw := bufio.NewReadWriter(br, bufio.NewWriter(bytes.NewBuffer(nil)))
			dst := &cappedUpstreamWriteConn{limit: tc.limit, err: tc.writeErr}
			gotN, gotOK := flushBufferedClientBytes(dst, rw, clk, 10*time.Second, deadline)
			if gotN != tc.wantN || gotOK != tc.wantOK || dst.buf.String() != tc.wantWire {
				t.Fatalf("flushBufferedClientBytes = (%d, %v, wire=%q), want (%d, %v, wire=%q)",
					gotN, gotOK, dst.buf.String(), tc.wantN, tc.wantOK, tc.wantWire)
			}
		})
	}
}
