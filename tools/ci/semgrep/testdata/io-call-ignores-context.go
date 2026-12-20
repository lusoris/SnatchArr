//go:build semgrep_fixture

package fixture

import (
	"context"
	"net"
	"net/http"
	"os/exec"
	"time"

	stdctx "context"
	nethttp "net/http"
	osexec "os/exec"
)

// Semgrep resolves an import alias to its package, so a renamed context type
// or API package is matched like the plain spelling. Dot imports are not
// matched; revive's dot-imports rule bans them in this repository.
func aliased(c stdctx.Context) {
	// ruleid: io-call-ignores-context
	_, _ = nethttp.NewRequest(http.MethodGet, "https://example.invalid", nil)
	// ruleid: io-call-ignores-context
	_ = osexec.Command("git", "status")
	// ok: io-call-ignores-context
	_, _ = nethttp.NewRequestWithContext(c, http.MethodGet, "https://example.invalid", nil)
}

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
	_, _ = net.LookupPort("tcp", "http")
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

func dialers(ctx context.Context) {
	var d net.Dialer
	p := &net.Dialer{}
	// ruleid: io-call-ignores-context
	_, _ = d.Dial("tcp", "example.invalid:80")
	// ruleid: io-call-ignores-context
	_, _ = p.Dial("tcp", "example.invalid:80")
	// ruleid: io-call-ignores-context
	_, _ = (&net.Dialer{Timeout: time.Second}).Dial("tcp", "example.invalid:80")
}

// A request that the same block gives the context through WithContext is
// cancellable; one whose WithContext result is dropped is not.
func requests(ctx context.Context) {
	// ok: io-call-ignores-context
	req, _ := http.NewRequest(http.MethodGet, "https://example.invalid", nil)
	req = req.WithContext(ctx)
	_ = req
}

func requestsDropped(ctx context.Context) {
	// ruleid: io-call-ignores-context
	req, _ := http.NewRequest(http.MethodGet, "https://example.invalid", nil)
	_ = req.WithContext(ctx)
}

// A literal nested in a function that holds a context sees that context as a
// captured variable, so ignoring it there is the case the rule targets.
func nested(ctx context.Context) {
	run := func() error {
		// ruleid: io-call-ignores-context
		return exec.Command("git", "status").Run()
	}
	_ = run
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
	// ok: io-call-ignores-context
	_, _ = net.DefaultResolver.LookupIPAddr(ctx, "example.invalid")
	// ok: io-call-ignores-context
	_, _ = net.DefaultResolver.LookupPort(ctx, "tcp", "http")
	// ok: io-call-ignores-context
	_, _ = net.DefaultResolver.LookupAddr(ctx, "192.0.2.1")
	// ok: io-call-ignores-context
	_, _ = net.DefaultResolver.LookupCNAME(ctx, "example.invalid")
	// ok: io-call-ignores-context
	_, _ = net.DefaultResolver.LookupMX(ctx, "example.invalid")
	// ok: io-call-ignores-context
	_, _ = net.DefaultResolver.LookupNS(ctx, "example.invalid")
	// ok: io-call-ignores-context
	_, _ = net.DefaultResolver.LookupTXT(ctx, "example.invalid")
	// ok: io-call-ignores-context
	_, _, _, _ = net.DefaultResolver.LookupSRV(ctx, "svc", "tcp", "example.invalid")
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
