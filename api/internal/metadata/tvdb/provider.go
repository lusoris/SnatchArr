// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package tvdbprovider is the opt-in TheTVDB metadata provider (ADR-0048). It only reads
// translated titles and aliases through the goenvoy TVDB client and never writes to TVDB.
//
// Data courtesy of TheTVDB.com (https://thetvdb.com): TVDB requires its attribution
// wherever its data is shown; the operator docs and the foreign-titles API carry it.
package tvdbprovider

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/golusoris/goenvoy/metadata"
	tvdb "github.com/golusoris/goenvoy/metadata/video/tvdb"
	"golang.org/x/text/language"
	"golang.org/x/time/rate"

	"github.com/golusoris/golusoris/cache/memory"
	"github.com/golusoris/golusoris/cache/singleflight"
	"github.com/golusoris/golusoris/cache/twotier"
	"github.com/golusoris/golusoris/core/clock"
	httpclient "github.com/golusoris/golusoris/httpx/client"

	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/foreigntitle"
	"github.com/lusoris/SnatchArr/api/internal/useragent"
)

// Source names TVDB as the origin of a LanguageTitle.
const Source = "tvdb"

const (
	// PositiveTTL is how long a found title set stays cached.
	PositiveTTL = 24 * time.Hour
	// NegativeTTL is how long an unknown item stays cached before TVDB is asked again.
	NegativeTTL = time.Hour

	maxAliases  = 200
	callTimeout = 20 * time.Second
	// lookupTimeout bounds one load from its start: the wait for the slot plus at most
	// four calls (two remote-id searches, the movie, its translation) of callTimeout each.
	lookupTimeout = 4*callTimeout + 10*time.Second
	maxBodyBytes  = 4 << 20
	// maxScan bounds scans without truncating a decodable response: an array of N smallest
	// {} entries needs 3N+1 bytes ([{},{},…]), so maxBodyBytes cannot hold more than maxScan.
	maxScan = maxBodyBytes / 3
	// TVDB publishes no rate limit (api docs, checked 2026-11-13); this is a conservative
	// ceiling on every real HTTP request, retries and logins included.
	defaultRate  = rate.Limit(2)
	defaultBurst = 4
	retryMax     = 2

	// loginFailedMessage is the fixed text goenvoy puts on a refused /login answer. goenvoy
	// exports no sentinel for it yet (https://github.com/golusoris/goenvoy/issues/323);
	// switch to errors.Is once it does.
	loginFailedMessage = "login failed"
	// cachePrefix namespaces this provider's keys in the shared L1 pool.
	cachePrefix = "metadata.tvdb"
)

var (
	// ErrUnauthorized means TVDB refused the API key or PIN. The provider stops calling
	// TVDB until the process restarts with new credentials.
	ErrUnauthorized = errors.New("tvdb: credentials refused")
	// ErrRateLimited means TVDB answered 429 after the bounded retries.
	ErrRateLimited = errors.New("tvdb: rate limited")
	// ErrUnavailable means TVDB could not be reached or answered unusably.
	ErrUnavailable = errors.New("tvdb: unavailable")
	// ErrLanguage means the rule language has no TVDB language code.
	ErrLanguage = errors.New("tvdb: unsupported language")
	// errNoCache means an enabled provider was built without the shared L1 pool.
	errNoCache = errors.New("tvdb: no cache pool")
	// errRedirect keeps redirect destinations and credentials out of error text.
	errRedirect = errors.New("tvdb: redirect refused")
)

// Ref identifies one item by the IDs its *arr app holds.
type Ref struct {
	Kind   domain.AppKind
	TVDBID int
	TMDBID int
	IMDBID string
}

// Option tunes a Provider; tests use them to reach a stub server fast.
type Option func(*config)

type config struct {
	baseURL   string
	limit     rate.Limit
	burst     int
	retryWait time.Duration
	userAgent string
	uaSource  useragent.Provider
	tlsConfig *tls.Config
}

// WithBaseURL points the provider at another API root (tests).
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = u } }

// WithRate replaces the request-rate ceiling (tests).
func WithRate(limit rate.Limit, burst int) Option {
	return func(c *config) { c.limit, c.burst = limit, burst }
}

// WithRetryWait replaces the first retry back-off (tests).
func WithRetryWait(d time.Duration) Option { return func(c *config) { c.retryWait = d } }

// WithUserAgent sets the User-Agent header of every TVDB request.
func WithUserAgent(ua string) Option { return func(c *config) { c.userAgent = ua } }

// WithUserAgentSource resolves the User-Agent of every TVDB request through p, the same
// resolver the *arr clients use, so the editable user_agent setting applies to TVDB too.
// It overrides WithUserAgent; a nil p keeps the fixed value.
func WithUserAgentSource(p useragent.Provider) Option { return func(c *config) { c.uaSource = p } }

func withTLSConfig(tlsConfig *tls.Config) Option {
	return func(c *config) { c.tlsConfig = tlsConfig }
}

// entry is one cached lookup result; NotFound entries expire after NegativeTTL.
type entry struct {
	Titles   []foreigntitle.LanguageTitle
	NotFound bool
	At       time.Time
}

// Provider reads translated titles from TheTVDB. A nil or disabled Provider answers every
// call with no titles and makes no network request.
type Provider struct {
	enabled   bool
	client    *tvdb.Client
	clk       clock.Clock
	logger    *slog.Logger
	cache     *twotier.Typed[entry]
	refreshes *singleflight.Group[string, entry]
	// slot is a one-request semaphore around goenvoy calls: the client rewrites its
	// request auth in shared state on every call (https://github.com/golusoris/goenvoy/issues/321).
	// A channel instead of a mutex lets a waiting lookup give up at its context deadline.
	slot chan struct{}
	// lookup is lookupTimeout; a field so a test can wait on it without the full bound.
	lookup time.Duration
	failed atomic.Bool
}

// New builds the provider over l1, the process-wide in-process cache pool. An empty apiKey
// yields a disabled provider (no client, no cache, no network) and l1 may then be nil. The
// key and PIN are only handed to the goenvoy client.
func New(apiKey, pin string, l1 *memory.Cache, clk clock.Clock, logger *slog.Logger, opts ...Option) (*Provider, error) {
	if apiKey == "" {
		return &Provider{}, nil
	}
	if l1 == nil {
		return nil, errNoCache
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	cfg := config{limit: defaultRate, burst: defaultBurst}
	for _, o := range opts {
		o(&cfg)
	}
	tt, err := twotier.New(l1, twotier.Options{L1TTL: PositiveTTL, L2: twotier.L2None}, logger)
	if err != nil {
		return nil, fmt.Errorf("tvdb: cache: %w", err)
	}
	hc := httpclient.New(httpclient.Options{
		Name:    "snatcharr.metadata.tvdb",
		Timeout: callTimeout,
		Retry:   httpclient.RetryOptions{Max: retryMax, Wait: cfg.retryWait, MaxWait: 8 * time.Second},
		Logger:  logger,
		Transport: identityTransport(&limitTransport{
			next:    &capTransport{next: ownTransport(cfg.tlsConfig), max: maxBodyBytes},
			limiter: rate.NewLimiter(cfg.limit, cfg.burst),
		}, cfg.uaSource),
	})
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
	mopts := []metadata.Option{metadata.WithHTTPClient(hc)}
	if cfg.userAgent != "" {
		mopts = append(mopts, metadata.WithUserAgent(cfg.userAgent))
	}
	if cfg.baseURL != "" {
		mopts = append(mopts, metadata.WithBaseURL(cfg.baseURL))
	}
	var client *tvdb.Client
	if pin != "" {
		client = tvdb.NewWithPIN(apiKey, pin, mopts...)
	} else {
		client = tvdb.New(apiKey, mopts...)
	}
	return &Provider{
		enabled: true, client: client, clk: clk, logger: logger,
		cache: twotier.NewTyped[entry](tt, cachePrefix), slot: make(chan struct{}, 1),
		lookup:    lookupTimeout,
		refreshes: singleflight.New[string, entry](),
	}, nil
}

// identityTransport sets the resolved User-Agent on every request when a source is configured.
func identityTransport(next http.RoundTripper, source useragent.Provider) http.RoundTripper {
	if source == nil {
		return next
	}
	return useragent.Transport{Base: next, Source: source}
}

// Enabled reports whether the provider holds credentials. A provider TVDB locked out stays
// enabled; Failed reports the lockout.
func (p *Provider) Enabled() bool { return p != nil && p.enabled }

// Failed reports whether TVDB refused the credentials; the provider then makes no call.
func (p *Provider) Failed() bool { return p != nil && p.failed.Load() }

// LanguageCode maps a rule language code to the three-letter code TVDB uses ("de" to "deu").
func LanguageCode(rule string) (string, error) {
	tag, err := language.Parse(strings.TrimSpace(rule))
	if err != nil {
		return "", fmt.Errorf("%w: %q", ErrLanguage, rule)
	}
	base, _ := tag.Base()
	code := base.ISO3()
	if code == "" || code == "und" {
		return "", fmt.Errorf("%w: %q", ErrLanguage, rule)
	}
	return code, nil
}

// TitlesFor returns the titles TVDB holds for ref in the rule's language. Sonarr uses the
// series translation and aliases; Radarr finds the movie by remote ID first; every other
// kind answers empty without a call. An unknown item answers empty and nil.
func (p *Provider) TitlesFor(ctx context.Context, ref Ref, ruleCode string) ([]foreigntitle.LanguageTitle, error) {
	if !p.Enabled() {
		return nil, nil
	}
	key, ok := cacheKey(ref)
	if !ok {
		return nil, nil
	}
	lang, err := LanguageCode(ruleCode)
	if err != nil {
		return nil, err
	}
	if p.failed.Load() {
		return nil, ErrUnauthorized
	}
	rule := strings.ToLower(strings.TrimSpace(ruleCode))
	loader := func(ctx context.Context) (entry, error) { return p.load(ctx, ref, lang, rule) }
	k := key + ":" + lang
	e, err := p.cached(ctx, k, loader)
	if err == nil && p.staleNegative(e) {
		e, err = p.refreshed(ctx, k, loader)
	}
	if err != nil {
		return nil, unwrapLoad(err)
	}
	return append([]foreigntitle.LanguageTitle(nil), e.Titles...), nil
}

func (p *Provider) staleNegative(e entry) bool {
	return e.NotFound && p.clk.Since(e.At) >= NegativeTTL
}

func (p *Provider) cached(ctx context.Context, key string, loader func(context.Context) (entry, error)) (entry, error) {
	return waitEntry(ctx, p.lookup, func(ctx context.Context) (entry, error) { return p.cache.Get(ctx, key, loader) })
}

func (p *Provider) refreshed(ctx context.Context, key string, loader func(context.Context) (entry, error)) (entry, error) {
	return waitEntry(ctx, 2*p.lookup, func(ctx context.Context) (entry, error) {
		e, _, err := p.refreshes.Do(ctx, key, func(ctx context.Context) (entry, error) {
			return p.refreshNegative(ctx, key, loader)
		})
		if err != nil {
			return e, fmt.Errorf("tvdb: refresh %s: %w", key, err)
		}
		return e, nil
	})
}

// refreshNegative rechecks inside the flight so a late stale reader cannot evict a
// refreshed entry. twotier v0.20.0 Delete advances its flight epoch (twotier.go:278-295),
// so eviction and reload must share this separate per-key flight.
func (p *Provider) refreshNegative(ctx context.Context, key string, loader func(context.Context) (entry, error)) (entry, error) {
	e, err := p.cache.Get(ctx, key, loader)
	if err != nil {
		return e, fmt.Errorf("tvdb: recheck %s: %w", key, err)
	}
	if !p.staleNegative(e) {
		return e, nil
	}
	if deleteErr := p.cache.Delete(ctx, key); deleteErr != nil {
		p.logger.WarnContext(ctx, "tvdb: drop stale negative entry", slog.String("key", key))
	}
	e, err = p.cache.Get(ctx, key, loader)
	if err != nil {
		return e, fmt.Errorf("tvdb: reload %s: %w", key, err)
	}
	return e, nil
}

// waitEntry lets a waiter stop at its own deadline. In golusoris v0.20.0,
// cache/twotier/twotier.go:131-157 calls group.Do; cache/singleflight/singleflight.go:52-63
// calls x/sync singleflight.Group.Do synchronously without checking a waiter's context.
// The shared lookup is detached from any one waiter's cancellation and keeps its own
// explicit bound: an early departure never fails the lookup for others, and its result
// still reaches the cache. The buffered result lets it finish after this caller leaves.
func waitEntry(ctx context.Context, bound time.Duration, fn func(context.Context) (entry, error)) (entry, error) {
	type result struct {
		value entry
		err   error
	}
	done := make(chan result, 1)
	go func() {
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
		defer cancel()
		value, err := fn(shared)
		done <- result{value: value, err: err}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		return entry{}, fmt.Errorf("%w: %w", ErrUnavailable, ctx.Err())
	}
}

// unwrapLoad strips the cache layer's "loader:" prefix so callers match the sentinels.
func unwrapLoad(err error) error {
	for _, s := range []error{ErrUnauthorized, ErrRateLimited, ErrUnavailable} {
		if errors.Is(err, s) {
			return s
		}
	}
	return ErrUnavailable
}

// cacheKey is kind:id for the item, or false when the kind or the IDs give nothing to ask.
func cacheKey(ref Ref) (string, bool) {
	switch ref.Kind {
	case domain.KindSonarr:
		if ref.TVDBID > 0 {
			return "series:" + strconv.Itoa(ref.TVDBID), true
		}
	case domain.KindRadarr:
		if id := strings.TrimSpace(ref.IMDBID); id != "" {
			return "movie:imdb-" + id, true
		}
		if ref.TMDBID > 0 {
			return "movie:tmdb-" + strconv.Itoa(ref.TMDBID), true
		}
	case domain.KindLidarr, domain.KindReadarr, domain.KindWhisparrV2, domain.KindWhisparrV3, domain.KindStash:
		// TVDB holds no music, books or adult items.
	}
	return "", false
}

// load runs once per key (singleflight) while holding the provider slot. Its deadline
// starts before the slot wait, so a caller without one still gives up (HISS-02).
func (p *Provider) load(ctx context.Context, ref Ref, lang, rule string) (entry, error) {
	ctx, cancel := context.WithTimeout(ctx, p.lookup)
	defer cancel()
	select {
	case p.slot <- struct{}{}:
	case <-ctx.Done():
		return entry{}, fmt.Errorf("%w: %w", ErrUnavailable, ctx.Err())
	}
	defer func() { <-p.slot }()
	if p.failed.Load() {
		return entry{}, ErrUnauthorized
	}
	var titles []foreigntitle.LanguageTitle
	var err error
	if ref.Kind == domain.KindSonarr {
		titles, err = p.seriesTitles(ctx, ref.TVDBID, lang, rule)
	} else {
		titles, err = p.movieTitles(ctx, ref, lang, rule)
	}
	switch {
	case err == nil:
		return entry{Titles: titles, At: p.clk.Now()}, nil
	case errors.Is(err, errNotFound):
		return entry{NotFound: true, At: p.clk.Now()}, nil
	default:
		return entry{}, err
	}
}

var errNotFound = errors.New("tvdb: not found")

func (p *Provider) seriesTitles(ctx context.Context, id int, lang, rule string) ([]foreigntitle.LanguageTitle, error) {
	var base *tvdb.SeriesBase
	err := p.call(ctx, func(c context.Context) (err error) { base, err = p.client.GetSeries(c, id); return })
	if err != nil {
		return nil, err
	}
	fetch := func(c context.Context) (*tvdb.Translation, error) { return p.client.GetSeriesTranslation(c, id, lang) }
	return p.translated(ctx, fetch, base.Aliases, lang, rule)
}

func (p *Provider) movieTitles(ctx context.Context, ref Ref, lang, rule string) ([]foreigntitle.LanguageTitle, error) {
	id, err := p.findMovie(ctx, ref)
	if err != nil {
		return nil, err
	}
	var base *tvdb.MovieBase
	err = p.call(ctx, func(c context.Context) (err error) { base, err = p.client.GetMovie(c, id); return })
	if err != nil {
		return nil, err
	}
	fetch := func(c context.Context) (*tvdb.Translation, error) { return p.client.GetMovieTranslation(c, id, lang) }
	return p.translated(ctx, fetch, base.Aliases, lang, rule)
}

// translated fetches one translation through fetch and joins it with the entity's aliases.
// A missing translation (404) is no error: the aliases still count.
func (p *Provider) translated(ctx context.Context, fetch func(context.Context) (*tvdb.Translation, error), aliases []tvdb.Alias, lang, rule string) ([]foreigntitle.LanguageTitle, error) {
	var tr *tvdb.Translation
	err := p.call(ctx, func(c context.Context) (err error) { tr, err = fetch(c); return })
	if err != nil && !errors.Is(err, errNotFound) {
		return nil, err
	}
	return collect(rule, lang, tr, aliases), nil
}

// findMovie resolves the TVDB movie ID by IMDB ID first, then TMDB ID. Only a movie hit
// counts: a TMDB number can also name a series.
func (p *Provider) findMovie(ctx context.Context, ref Ref) (int, error) {
	remote := make([]string, 0, 2)
	if id := strings.TrimSpace(ref.IMDBID); id != "" {
		remote = append(remote, id)
	}
	if ref.TMDBID > 0 {
		remote = append(remote, strconv.Itoa(ref.TMDBID))
	}
	for i := range remote {
		var res []tvdb.SearchByRemoteIDResult
		err := p.call(ctx, func(c context.Context) (err error) { res, err = p.client.SearchByRemoteID(c, remote[i]); return })
		if err != nil && !errors.Is(err, errNotFound) {
			return 0, err
		}
		if id, ok := firstMovieID(res); ok {
			return id, nil
		}
	}
	return 0, errNotFound
}

func firstMovieID(results []tvdb.SearchByRemoteIDResult) (int, bool) {
	for i := range min(len(results), maxScan) {
		if movie := results[i].Movie; movie != nil && movie.ID > 0 {
			return movie.ID, true
		}
	}
	return 0, false
}

// call runs one goenvoy call under a deadline and maps its error to this package's
// sentinels. The goenvoy error text can quote a response body, so it is never returned.
func (p *Provider) call(ctx context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err := fn(ctx)
	if err == nil {
		return nil
	}
	if apiErr, ok := errors.AsType[*tvdb.APIError](err); ok {
		return p.mapStatus(apiErr)
	}
	if cerr := ctx.Err(); cerr != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, cerr)
	}
	return fmt.Errorf("%w: request failed", ErrUnavailable)
}

func (p *Provider) mapStatus(e *tvdb.APIError) error {
	switch e.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		if e.Message == loginFailedMessage {
			p.failed.Store(true)
			p.logger.Warn("tvdb: credentials refused, provider stopped until restart", slog.Int("status", e.StatusCode))
		}
		return ErrUnauthorized
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return ErrRateLimited
	default:
		return fmt.Errorf("%w: status %d", ErrUnavailable, e.StatusCode)
	}
}

// collect merges the translation name, its aliases and the item aliases of the language,
// deduplicated case-insensitively and bounded by maxAliases.
func collect(rule, lang string, tr *tvdb.Translation, aliases []tvdb.Alias) []foreigntitle.LanguageTitle {
	var out []foreigntitle.LanguageTitle
	seen := map[string]struct{}{}
	add := func(title string) {
		title = strings.Join(strings.Fields(title), " ")
		low := strings.ToLower(title)
		if _, dup := seen[low]; title == "" || dup || len(out) >= maxAliases {
			return
		}
		seen[low] = struct{}{}
		out = append(out, foreigntitle.LanguageTitle{Language: rule, Title: title, Source: Source})
	}
	if tr != nil {
		add(tr.Name)
		for i := range min(len(tr.Aliases), maxScan) {
			if len(out) >= maxAliases {
				break
			}
			add(tr.Aliases[i])
		}
	}
	for i := range min(len(aliases), maxScan) {
		if len(out) >= maxAliases {
			break
		}
		if strings.EqualFold(aliases[i].Language, lang) {
			add(aliases[i].Name)
		}
	}
	return out
}

// ownTransport is a private clone of the default transport, so closing idle connections
// elsewhere in the process cannot break an in-flight TVDB request.
func ownTransport(tlsConfig *tls.Config) http.RoundTripper {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport := base.Clone()
		if tlsConfig != nil {
			transport.TLSClientConfig = tlsConfig.Clone()
		}
		return transport
	}
	return http.DefaultTransport
}
