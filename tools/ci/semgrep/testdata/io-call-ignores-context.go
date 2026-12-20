//go:build semgrep_fixture

package fixture

import (
	"context"
	"net"
	"net/http"
	"os/exec"
	"time"
)

func plain(ctx context.Context) {
	// ruleid: io-call-ignores-context
	_ = exec.Command("git", "status")
	// ruleid: io-call-ignores-context
	_, _ = http.NewRequest(http.MethodGet, "https://example.invalid", nil)
	// ruleid: io-call-ignores-context
	_, _ = net.Dial("tcp", "example.invalid:80")
	// ruleid: io-call-ignores-context
	_, _ = net.DialTimeout("tcp", "example.invalid:80", time.Second)
	// ruleid: io-call-ignores-context
	_, _ = net.Listen("tcp", "127.0.0.1:0")
	// ruleid: io-call-ignores-context
	_, _ = net.ListenPacket("udp", "127.0.0.1:0")
	// ruleid: io-call-ignores-context
	_, _ = net.LookupHost("example.invalid")
	// ruleid: io-call-ignores-context
	_, _ = net.LookupIP("example.invalid")
	// ruleid: io-call-ignores-context
	_, _ = net.LookupAddr("192.0.2.1")
	// ruleid: io-call-ignores-context
	_, _ = net.LookupCNAME("example.invalid")
	// ruleid: io-call-ignores-context
	_, _ = net.LookupMX("example.invalid")
	// ruleid: io-call-ignores-context
	_, _ = net.LookupTXT("example.invalid")
	// ruleid: io-call-ignores-context
	_, _, _, _ = net.LookupSRV("svc", "tcp", "example.invalid")
	// ruleid: io-call-ignores-context
	_, _ = net.LookupNS("example.invalid")
}

type runner struct{}

func (r *runner) method(ctx context.Context) error {
	// ruleid: io-call-ignores-context
	cmd := exec.Command("git", "status")
	return cmd.Run()
}

func (r runner) methodTwo(name string, ctx context.Context) (net.Conn, error) {
	// ruleid: io-call-ignores-context
	return net.Dial("tcp", name)
}

func literal() {
	run := func(ctx context.Context) error {
		// ruleid: io-call-ignores-context
		return exec.Command("git", "status").Run()
	}
	_ = run
}

func variants(ctx context.Context) {
	var d net.Dialer
	var lc net.ListenConfig
	// ok: io-call-ignores-context
	_ = exec.CommandContext(ctx, "git", "status")
	// ok: io-call-ignores-context
	_, _ = http.NewRequestWithContext(ctx, http.MethodGet, "https://example.invalid", nil)
	// ok: io-call-ignores-context
	_, _ = d.DialContext(ctx, "tcp", "example.invalid:80")
	// ok: io-call-ignores-context
	_, _ = lc.Listen(ctx, "tcp", "127.0.0.1:0")
	// ok: io-call-ignores-context
	_, _ = lc.ListenPacket(ctx, "udp", "127.0.0.1:0")
	// ok: io-call-ignores-context
	_, _ = net.DefaultResolver.LookupHost(ctx, "example.invalid")
}

// A function without a context parameter has nothing to pass: boundary.
func noContext() {
	// ok: io-call-ignores-context
	_ = exec.Command("git", "status")
	// ok: io-call-ignores-context
	_, _ = net.Dial("tcp", "example.invalid:80")
}

func noContextLiteral() {
	run := func(name string) error {
		// ok: io-call-ignores-context
		return exec.Command(name).Run()
	}
	_ = run
}
