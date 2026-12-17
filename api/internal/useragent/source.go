// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package useragent resolves the configured outbound identity and its versioned default.
package useragent

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.uber.org/fx"

	"github.com/golusoris/golusoris/cache/singleflight"
	"github.com/golusoris/golusoris/core/clock"

	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/domain"
)

const (
	cacheTTL    = 30 * time.Second
	readTimeout = 5 * time.Second
)

// Default returns the built-in identity for this build.
func Default(info buildinfo.Info) string {
	version := info.Version
	if version == "" {
		version = "dev"
	}
	return buildinfo.Name + "/" + version + " (+https://github.com/lusoris/SnatchArr)"
}

// Effective uses a trimmed, valid override, falling back to the build identity.
func Effective(setting string, info buildinfo.Info) string {
	return effective(setting, Default(info))
}

// effective guards the lease against invalid values already present in storage.
func effective(setting, fallback string) string {
	if !ValidFieldValue(setting) {
		return fallback
	}
	if value := strings.TrimSpace(setting); value != "" && len(value) <= 200 {
		return value
	}
	return fallback
}

// ValidFieldValue applies RFC 9110 section 5.5: HTAB, SP, VCHAR and obs-text are
// allowed in field content; other control bytes and DEL are not.
func ValidFieldValue(value string) bool {
	for i := range len(value) {
		b := value[i]
		if b != '\t' && (b < ' ' || b == 0x7f) {
			return false
		}
	}
	return true
}

// Reader is the settings read needed by Source; it avoids a settings import cycle.
type Reader interface {
	Get(context.Context) (domain.Settings, error)
}

// Provider supplies an effective identity at the point of use.
type Provider interface{ Current(context.Context) string }

// Source caches one settings read (or, after a failed read, the fallback) for 30 seconds and coalesces concurrent reloads.
type Source struct {
	mu       sync.Mutex
	reader   Reader
	clk      clock.Clock
	logger   *slog.Logger
	flight   *singleflight.Group[uint64, string]
	fallback string
	value    string
	expires  time.Time
	gen      uint64
}

// New builds a source, computing the fallback once for the running build.
func New(reader Reader, info buildinfo.Info, clk clock.Clock, logger *slog.Logger) *Source {
	return &Source{
		reader:   reader,
		clk:      clk,
		logger:   logger,
		flight:   singleflight.New[uint64, string](),
		fallback: Default(info),
	}
}

// Current returns the cached identity, logging read failures and using the default.
// The shared read runs detached from every caller's ctx and is bounded by readTimeout, so a
// canceled caller never cancels it for the others. A caller that joined a running read stops
// waiting at its own deadline or cancellation, gets the default, and leaves no goroutine behind.
// The caller whose ctx the read started under (the starter) follows golusoris cache/singleflight
// DoCancelable: on v0.22.3 a canceled starter returns the default at once like any joiner;
// from v0.22.4 it waits for the read it started, bounded by readTimeout, then gets the default.
// Reads are shared per generation: a caller that arrives after Invalidate never joins an older read.
func (s *Source) Current(ctx context.Context) string {
	val, gen, ok := s.cached()
	if ok {
		return val
	}
	// Joiners stop when their ctx ends; from golusoris v0.22.4 a canceled starter waits for its read (readTimeout).
	val, _, err := s.flight.DoCancelable(ctx, gen, func(flightCtx context.Context) (string, error) {
		return s.load(flightCtx, gen)
	})
	if err != nil {
		return s.fallback
	}
	return val
}

// cached returns the cached identity, if unexpired, and the generation it was read under.
func (s *Source) cached() (string, uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clk.Now().Before(s.expires) {
		return s.value, s.gen, true
	}
	return "", s.gen, false
}

// load reads settings for the flight of generation gen; store drops the result if Invalidate ran since.
func (s *Source) load(ctx context.Context, gen uint64) (string, error) {
	if val, _, ok := s.cached(); ok {
		return val, nil
	}

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readTimeout)
	defer cancel()
	cfg, err := s.reader.Get(readCtx)
	if err != nil {
		wrapped := fmt.Errorf("useragent: read settings: %w", err)
		s.logger.ErrorContext(readCtx, "useragent: settings read failed", slog.Any("error", wrapped))
		s.store(gen, s.fallback)
		return "", wrapped
	}
	resolved := effective(cfg.UserAgent, s.fallback)
	s.store(gen, resolved)
	return resolved, nil
}

// store caches value for cacheTTL unless Invalidate ran after the read began.
func (s *Source) store(gen uint64, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen == gen {
		s.value = value
		s.expires = s.clk.Now().Add(cacheTTL)
	}
}

// Invalidate forces the next request to reload after a successful settings write.
// Bumping the generation gives later callers a new flight key, and store drops the result
// of any read that began under an older generation, so no flight is evicted.
func (s *Source) Invalidate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	s.expires = time.Time{}
}

// Transport applies the current identity without mutating the caller's request.
type Transport struct {
	Base   http.RoundTripper
	Source Provider
}

// RoundTrip resolves the header immediately before dispatch.
func (t Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	copyReq := req.Clone(req.Context())
	copyReq.Header.Set("User-Agent", t.Source.Current(req.Context()))
	resp, err := t.Base.RoundTrip(copyReq)
	if err != nil {
		return nil, fmt.Errorf("useragent: transport: %w", err)
	}
	return resp, nil
}

// HTTPClient preserves the standard HTTP policy while optionally resolving the identity.
func HTTPClient(timeout time.Duration, source Provider) *http.Client {
	client := &http.Client{Timeout: timeout}
	if source != nil {
		client.Transport = Transport{Base: http.DefaultTransport, Source: source}
	}
	return client
}

// Module provides the shared Source and its Provider interface; settings provides its Reader.
var Module = fx.Module("snatcharr.useragent",
	fx.Provide(New, func(s *Source) Provider { return s }),
)
