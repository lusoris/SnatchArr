// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/metrics"
)

const dnsQuestionBufferSize = 16

func TestDialUpstreamUsesRootedResolverNames(t *testing.T) {
	t.Parallel()
	server, questions := startNXDomainServer(t)
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server)
		},
	}
	svc := newDialControlTestService(t, WithDialControl(AllowAllDialControl))
	svc.resolver = resolver
	for _, target := range []string{"skyhook.sonarr.tv:443", "skyhook.sonarr.tv.:443"} {
		dialParsedTarget(t, svc, target)
	}
	waitForDNSQuestions(t, questions)
}

func dialParsedTarget(t *testing.T, svc *Service, target string) {
	t.Helper()
	dialHost, _, port, ok := splitTargetAuthority(target)
	if !ok {
		t.Fatalf("splitTargetAuthority(%q) rejected target", target)
	}
	addr := net.JoinHostPort(dialHost, strconv.FormatUint(uint64(port), 10))
	_, status, result, err := svc.dialUpstream(context.Background(), addr)
	if err == nil || status != 502 || result != metrics.ResultDialError {
		t.Fatalf("dialUpstream(%q) = status %d, result %q, err %v; want dial_error", addr, status, result, err)
	}
}

func startNXDomainServer(t *testing.T) (string, <-chan string) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for DNS: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	questions := make(chan string, dnsQuestionBufferSize)
	go serveNXDomain(conn, questions)
	return conn.LocalAddr().String(), questions
}

func serveNXDomain(conn net.PacketConn, questions chan<- string) {
	for range dnsQuestionBufferSize {
		query := make([]byte, 1500)
		n, addr, err := conn.ReadFrom(query)
		if err != nil {
			return
		}
		name, ok := dnsQuestionName(query[:n])
		if !ok {
			continue
		}
		questions <- name
		response := append([]byte(nil), query[:n]...)
		response[2] |= 0x80
		response[3] = 0x83
		_, _ = conn.WriteTo(response, addr)
	}
}

func dnsQuestionName(message []byte) (string, bool) {
	if len(message) < 17 {
		return "", false
	}
	labels := make([]string, 0, 4)
	for offset := 12; offset < len(message); {
		length := int(message[offset])
		offset++
		if length == 0 {
			return strings.Join(labels, ".") + ".", len(labels) > 0
		}
		if length > 63 || offset+length > len(message) {
			return "", false
		}
		labels = append(labels, string(message[offset:offset+length]))
		offset += length
	}
	return "", false
}

func waitForDNSQuestions(t *testing.T, questions <-chan string) {
	t.Helper()
	seen := false
	for range dnsQuestionBufferSize {
		select {
		case name := <-questions:
			seen = true
			if name != "skyhook.sonarr.tv." {
				t.Errorf("DNS question = %q, want only approved rooted name", name)
			}
		default:
			if !seen {
				t.Fatal("DNS server recorded no question")
			}
			return
		}
	}
}
