// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestUnexpectedStop(t *testing.T) {
	t.Parallel()
	deadlineErr := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	resetErr := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	pipeErr := fmt.Errorf("proxy: tunnel write: %w",
		&net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)})
	cases := []struct {
		name    string
		stop    pumpStop
		peerEOF bool
		want    bool
	}{
		{name: "positive: clean EOF is expected", stop: pumpStop{err: io.EOF}},
		{name: "positive: idle or lifetime deadline is expected", stop: pumpStop{err: deadlineErr}},
		{name: "positive: connection closed by the proxy is expected", stop: pumpStop{err: fmt.Errorf("read: %w", net.ErrClosed)}},
		{name: "positive: closed pipe is expected", stop: pumpStop{err: io.ErrClosedPipe, write: true}},
		{name: "positive: read cap without error is expected", stop: pumpStop{}},
		{name: "negative: connection reset on read is a transfer error", stop: pumpStop{err: resetErr}, want: true},
		{name: "negative: broken pipe while the peer still sends is a transfer error", stop: pumpStop{err: pipeErr, write: true}, want: true},
		{name: "negative: short write is a transfer error", stop: pumpStop{err: io.ErrShortWrite, write: true}, want: true},
		{name: "boundary: broken pipe after the peer sent EOF is expected", stop: pumpStop{err: pipeErr, write: true}, peerEOF: true},
		{name: "boundary: reset on read stays a transfer error after peer EOF", stop: pumpStop{err: resetErr}, peerEOF: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := unexpectedStop(tc.stop, tc.peerEOF); got != tc.want {
				t.Fatalf("unexpectedStop(%v, peerEOF=%v) = %v, want %v", tc.stop.err, tc.peerEOF, got, tc.want)
			}
		})
	}
}

type endStateCase struct {
	name      string
	client    func(c *net.TCPConn) string // client peer behaviour; returns the bytes it received
	upstream  func(c *net.TCPConn) string // upstream peer behaviour; returns the bytes it received
	wantDown  string
	wantUp    string
	wantState bridgeState
}

func TestCopyBothWaysEndState(t *testing.T) {
	t.Parallel()
	cases := []endStateCase{
		{
			name:      "positive: half-closed request still gets the whole reply",
			client:    clientHalfClose,
			upstream:  upstreamReplyAfterEOF,
			wantDown:  "response:request",
			wantUp:    "request",
			wantState: bridgeOK,
		},
		{
			name:      "negative: upstream reset is a transfer error",
			client:    clientKeepOpen,
			upstream:  upstreamReset,
			wantDown:  "",
			wantUp:    "request",
			wantState: bridgeTransferError,
		},
		{
			name:      "boundary: upstream half-close first still carries the late client request",
			client:    clientReadFirst,
			upstream:  upstreamBannerFirst,
			wantDown:  "banner",
			wantUp:    "request",
			wantState: bridgeOK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runEndStateCase(t, tc)
		})
	}
}

func runEndStateCase(t *testing.T, tc endStateCase) {
	t.Helper()
	const bound = 5 * time.Second
	svc := newIdleTuneTestService(t, 2*time.Second, bound)
	clientConn, clientPeer := tcpPair(t)
	upstreamConn, upstreamPeer := tcpPair(t)
	gotDown := make(chan string, 1)
	gotUp := make(chan string, 1)
	go func() { gotDown <- tc.client(clientPeer) }()
	go func() { gotUp <- tc.upstream(upstreamPeer) }()

	done := make(chan struct{})
	maxTimerStart := make(chan struct{})
	go watchTunnel(done, maxTimerStart, svc.clock, bound, svc.stopCh, svc.logger, clientConn, upstreamConn)
	resCh := make(chan bridgeResult, 1)
	go func() {
		defer close(done)
		resCh <- svc.copyBothWays(clientConn, upstreamConn, 0, svc.clock.Now().Add(bound), maxTimerStart)
	}()
	res := receiveWithin(t, resCh, "copyBothWays")
	if res.state != tc.wantState {
		t.Errorf("state = %v, want %v", res.state, tc.wantState)
	}
	if got := receiveWithin(t, gotDown, "client peer"); got != tc.wantDown {
		t.Errorf("client peer received %q, want %q", got, tc.wantDown)
	}
	if got := receiveWithin(t, gotUp, "upstream peer"); got != tc.wantUp {
		t.Errorf("upstream peer received %q, want %q", got, tc.wantUp)
	}
}

func receiveWithin[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	var v T
	select {
	case v = <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish within 5s", what)
	}
	return v
}

// tcpPair returns both ends of one loopback TCP connection: the proxy side and the peer side.
// The peer side gets a 5 s deadline; both close at test end.
func tcpPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, acceptErr := ln.Accept()
		if acceptErr != nil {
			c = nil
		}
		accepted <- c
	}()
	dialed, err := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	var peer net.Conn
	select {
	case peer = <-accepted:
	case <-ctx.Done():
	}
	proxySide, okProxy := dialed.(*net.TCPConn)
	peerSide, okPeer := peer.(*net.TCPConn)
	if !okProxy || !okPeer {
		_ = dialed.Close()
		t.Fatalf("tcpPair conns = %T, %T, want *net.TCPConn", dialed, peer)
	}
	t.Cleanup(func() {
		_ = proxySide.Close()
		_ = peerSide.Close()
	})
	if err = peerSide.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("peer SetDeadline: %v", err)
	}
	return proxySide, peerSide
}

// readUpTo reads at most 1 KiB until EOF, an error or the peer deadline.
func readUpTo(c net.Conn) string {
	data, _ := io.ReadAll(io.LimitReader(c, 1024))
	return string(data)
}

// clientHalfClose sends the request, half-closes and reads the reply to EOF.
func clientHalfClose(c *net.TCPConn) string {
	if _, err := c.Write([]byte("request")); err != nil {
		return "write: " + err.Error()
	}
	if err := c.CloseWrite(); err != nil {
		return "close write: " + err.Error()
	}
	return readUpTo(c)
}

// clientKeepOpen sends the request and reads until the proxy closes the connection.
func clientKeepOpen(c *net.TCPConn) string {
	if _, err := c.Write([]byte("request")); err != nil {
		return "write: " + err.Error()
	}
	return readUpTo(c)
}

// clientReadFirst reads the server banner to EOF, then sends the request and half-closes.
func clientReadFirst(c *net.TCPConn) string {
	banner := readUpTo(c)
	if _, err := c.Write([]byte("request")); err != nil {
		return "write: " + err.Error()
	}
	if err := c.CloseWrite(); err != nil {
		return "close write: " + err.Error()
	}
	return banner
}

// upstreamReplyAfterEOF reads the request to EOF, answers "response:"+request and half-closes.
func upstreamReplyAfterEOF(c *net.TCPConn) string {
	req := readUpTo(c)
	_, _ = c.Write([]byte("response:" + req))
	_ = c.CloseWrite()
	return req
}

// upstreamReset reads the 7-byte request and aborts the connection with a TCP reset.
func upstreamReset(c *net.TCPConn) string {
	buf := make([]byte, len("request"))
	n, _ := io.ReadFull(c, buf)
	_ = c.SetLinger(0)
	_ = c.Close()
	return string(buf[:n])
}

// upstreamBannerFirst sends a banner, half-closes, then reads the request to EOF.
func upstreamBannerFirst(c *net.TCPConn) string {
	_, _ = c.Write([]byte("banner"))
	_ = c.CloseWrite()
	return readUpTo(c)
}
