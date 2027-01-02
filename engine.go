package synthusers

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Config tunes the engine. Zero values pick production-safe defaults.
type Config struct {
	Interval     time.Duration // default cadence between runs of a target (5m)
	Workers      int           // concurrent target runs (8)
	ShardIndex   int           // this instance's shard (0-based)
	ShardCount   int           // total shards across the fleet (1 = no sharding)
	RateLimit    float64       // requests/sec per target domain (2)
	Timeout      time.Duration // per-request timeout (30s)
	RunTimeout   time.Duration // wall-clock budget per run (15m)
	MaxBodyBytes int64         // max page body kept for checks (4 MiB)
	// JSSampleDefault is the js.sample of targets that leave it at 0.
	JSSampleDefault int
	DisableDelays   bool      // tests only: drop human think-time pauses
	Personas        []Persona // extra personas added to the built-in crowd
	Logger          *slog.Logger
	Now             func() time.Time
}

func (c *Config) fillDefaults() {
	if c.Interval <= 0 {
		c.Interval = 5 * time.Minute
	}
	if c.Workers <= 0 {
		c.Workers = 8
	}
	if c.ShardCount <= 0 {
		c.ShardCount = 1
	}
	if c.ShardIndex < 0 || c.ShardIndex >= c.ShardCount {
		c.ShardIndex = 0
	}
	if c.RateLimit <= 0 {
		c.RateLimit = 2
	}
	if c.Timeout <= 0 {
		c.Timeout = 30 * time.Second
	}
	if c.RunTimeout <= 0 {
		c.RunTimeout = 15 * time.Minute
	}
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = 4 << 20
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
}

// Engine is the synthetic-user fleet manager: it schedules target visits,
// executes them through runners, feeds the results through checkers and
// persists issues and runs in its Store.
type Engine struct {
	cfg      Config
	store    Store
	logger   *slog.Logger
	limiter  *rateLimiter
	personas *personaPool

	client *http.Client // shared base client (no jar; per-run copies add one)
	baseRT *http.Transport

	checkers []Checker
	jsRunner JSRunner
	notifier Notifier

	explorerRunner Runner
	journeyRunner  Runner

	mu       sync.Mutex
	lastRun  map[string]time.Time
	inFlight map[string]bool
	trying   map[string]bool // targets with a test path being tried
	jobs     chan job
	started  bool

	pathsMu sync.Mutex // serializes changes to test paths and target addresses

	live    liveHub    // in-memory fan-out of what runs are doing right now
	browser browserLog // recent real-browser results, for the dashboard
}

// New builds an Engine writing to the given store. Register checkers and
// runners before Start (see Engine.Use, Engine.SetRunner).
func New(cfg Config, store Store) *Engine {
	cfg.fillDefaults()
	tr := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		Proxy:               http.ProxyFromEnvironment,
	}
	limiter := newRateLimiter(cfg.RateLimit)
	client := &http.Client{
		Transport: &limitingTransport{base: tr, limiter: limiter},
		Timeout:   cfg.Timeout,
	}
	return &Engine{
		cfg:      cfg,
		store:    store,
		logger:   cfg.Logger,
		limiter:  limiter,
		personas: newPersonaPool(cfg.Personas),
		client:   client,
		baseRT:   tr,
		lastRun:  map[string]time.Time{},
		inFlight: map[string]bool{},
		trying:   map[string]bool{},
		jobs:     make(chan job, 512),
	}
}

// Use registers a page checker.
func (e *Engine) Use(c Checker) *Engine {
	e.checkers = append(e.checkers, c)
	return e
}

// UseJS registers the optional real-browser checker (jserror package).
func (e *Engine) UseJS(r JSRunner) *Engine {
	e.jsRunner = r
	return e
}

// SetRunner wires a visit runner ("explorer" for the crawler, "journey" for
// scripted flows).
func (e *Engine) SetRunner(kind string, r Runner) *Engine {
	switch kind {
	case ModeExplorer:
		e.explorerRunner = r
	case ModeJourney:
		e.journeyRunner = r
	}
	return e
}

// Store exposes the underlying store (the dashboard reads through it).
func (e *Engine) Store() Store { return e.store }

// Config returns the effective configuration.
func (e *Engine) Config() Config { return e.cfg }

// Personas returns the persona registry.
func (e *Engine) Personas() []Persona { return e.personas.list() }

// AddTarget registers a website with the fleet (persisted in the store and
// scheduled immediately).
func (e *Engine) AddTarget(t Target) error {
	if t.ID == "" {
		if t.Name == "" {
			return errors.New("target needs an id or a name")
		}
		t.ID = slugify(t.Name)
	}
	base, err := url.Parse(t.StartURL)
	if err != nil || t.StartURL == "" {
		return fmt.Errorf("target %q: invalid start_url %q", t.ID, t.StartURL)
	}
	for _, p := range t.JS.Always {
		if u, err := base.Parse(p); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("target %q: js.always entry %q is not a path or http(s) URL", t.ID, p)
		}
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = e.cfg.Now()
	}
	// Validate persona references at registration, not at first run: a
	// typo in config surfaces the moment the daemon starts.
	for _, name := range e.UnknownPersonas(&t) {
		e.logger.Warn("target references unknown persona",
			"target", t.ID, "persona", name,
			"hint", "names come from the persona registry (built-ins: chrome-windows, chrome-linux, firefox-windows, safari-mac, edge-windows, iphone-safari) plus config personas")
	}
	e.pathsMu.Lock()
	defer e.pathsMu.Unlock()
	if err := e.forgetSecrets(context.Background(), t); err != nil {
		return err
	}
	return e.store.UpsertTarget(context.Background(), t)
}

// UnknownPersonas returns the target's persona names that are not in the
// registry (duplicates removed). Empty slice = all known.
func (e *Engine) UnknownPersonas(t *Target) []string {
	known := map[string]bool{}
	for _, p := range e.personas.list() {
		known[p.Name] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, name := range t.Personas {
		if known[name] || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// RemoveTarget stops watching a site.
func (e *Engine) RemoveTarget(id string) error {
	return e.store.DeleteTarget(context.Background(), id)
}

// Targets lists the watched sites.
func (e *Engine) Targets() ([]Target, error) { return e.store.ListTargets(context.Background()) }

// targetGetter is implemented by stores that can fetch one target by ID
// directly (both built-in stores do). Optional: stores without it fall back
// to a full ListTargets scan, so third-party Store implementations keep
// working unchanged.
type targetGetter interface {
	GetTarget(ctx context.Context, id string) (*Target, error)
}

// getTarget loads one target by ID, preferring GetTarget when the store
// supports it.
func (e *Engine) getTarget(ctx context.Context, id string) (*Target, error) {
	if tg, ok := e.store.(targetGetter); ok {
		return tg.GetTarget(ctx, id)
	}
	targets, err := e.store.ListTargets(ctx)
	if err != nil {
		return nil, err
	}
	for i := range targets {
		if targets[i].ID == id {
			return &targets[i], nil
		}
	}
	return nil, ErrTargetNotFound
}

// Close releases the store.
func (e *Engine) Close() error { return e.store.Close() }

// slugify turns a name into a stable id slug.
func slugify(s string) string {
	var b []byte
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b = append(b, byte(r))
		case r == '-' || r == '_' || r == ' ' || r == '.':
			b = append(b, '-')
		}
	}
	out := strings.Trim(string(b), "-")
	if out == "" {
		out = fmt.Sprintf("target-%d", time.Now().UnixNano()%100000)
	}
	return out
}
