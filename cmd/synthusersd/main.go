// Command synthusersd is the ready-made daemon of the synthusers library:
// it loads targets from a YAML config, runs the synthetic users on a
// schedule and serves a dashboard (UI + JSON API) on one port.
//
// Usage:
//
//	synthusersd https://example.com        # no config: in-memory, Chrome if found
//	synthusersd -config config.yaml [url ...]
//
// Environment overrides: SYNTHUSERS_ADDR, SYNTHUSERS_DSN, SYNTHUSERS_SHARD,
// SYNTHUSERS_SHARDS, SYNTHUSERS_SLACK_URL, SYNTHUSERS_DISCORD_URL.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/checks"
	"github.com/s-Himansh/synthusers/checks/jserror"
	"github.com/s-Himansh/synthusers/internal/alerts"
	"github.com/s-Himansh/synthusers/internal/dashboard"
	"github.com/s-Himansh/synthusers/runners/autoflow"
	"github.com/s-Himansh/synthusers/runners/browserjourney"
	"github.com/s-Himansh/synthusers/runners/explorer"
	"github.com/s-Himansh/synthusers/runners/journey"
	"github.com/s-Himansh/synthusers/store/postgres"
)

// Config is the YAML schema of the daemon.
type Config struct {
	Server struct {
		Addr  string   `yaml:"addr"`
		Hosts []string `yaml:"hosts"` // names the dashboard may be opened under, besides localhost
	} `yaml:"server"`

	Store struct {
		Backend string `yaml:"backend"` // memory | postgres
		DSN     string `yaml:"dsn"`
	} `yaml:"store"`

	Engine struct {
		Interval      synthusers.Duration `yaml:"interval"`
		Workers       int                 `yaml:"workers"`
		ShardIndex    int                 `yaml:"shard"`
		ShardCount    int                 `yaml:"shards"`
		RateLimit     float64             `yaml:"rate_limit"`
		Timeout       synthusers.Duration `yaml:"timeout"`
		RunTimeout    synthusers.Duration `yaml:"run_timeout"`
		DisableDelays bool                `yaml:"disable_delays"` // tests/benchmarks only
	} `yaml:"engine"`

	Explorer struct {
		MaxPages int `yaml:"max_pages"`
		MaxDepth int `yaml:"max_depth"`
	} `yaml:"explorer"`

	Checks struct {
		SlowMS      int `yaml:"slow_ms"`
		SSLWarnDays int `yaml:"ssl_warn_days"`
		MaxAssets   int `yaml:"max_assets"`
		MaxLinks    int `yaml:"max_links"`
	} `yaml:"checks"`

	JS struct {
		Enabled       bool                `yaml:"enabled"`
		RemoteURL     string              `yaml:"remote_url"` // e.g. http://chrome:9222 (headless-shell sidecar)
		ExecPath      string              `yaml:"exec_path"`  // local chrome binary; empty = search PATH
		Timeout       synthusers.Duration `yaml:"timeout"`
		SampleDefault int                 `yaml:"sample_default"` // for targets without js.sample
	} `yaml:"js"`

	BrowserJourney struct {
		Enabled   bool                `yaml:"enabled"`
		RemoteURL string              `yaml:"remote_url"` // e.g. http://chrome:9222 (headless-shell sidecar)
		ExecPath  string              `yaml:"exec_path"`  // local chrome binary; empty = search PATH
		Timeout   synthusers.Duration `yaml:"timeout"`    // one step, page load included (45s)
		Wait      synthusers.Duration `yaml:"wait"`       // for an element or expectation to appear (10s)
	} `yaml:"browser_journey"`

	AutoFlow autoflow.Options `yaml:"autoflow"`

	Alerts struct {
		SlackURL    string              `yaml:"slack_url"`    // env SYNTHUSERS_SLACK_URL wins
		DiscordURL  string              `yaml:"discord_url"`  // env SYNTHUSERS_DISCORD_URL wins
		MinSeverity synthusers.Severity `yaml:"min_severity"` // critical (default) | warning | info
	} `yaml:"alerts"`

	Personas []synthusers.Persona `yaml:"personas"`
	Targets  []synthusers.Target  `yaml:"targets"`

	unknown []string // settings in the file that don't exist
}

// unknownSettings lists the keys in data that Config doesn't have, as
// "line 28: sample_defualt". They are most likely typos.
func unknownSettings(data []byte) []string {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var typeErr *yaml.TypeError
	if !errors.As(dec.Decode(&Config{}), &typeErr) {
		return nil
	}
	var out []string
	for _, e := range typeErr.Errors {
		where, _, _ := strings.Cut(e, " not found in type ") // the rest dumps a Go type
		out = append(out, strings.Replace(where, ": field ", ": ", 1))
	}
	return out
}

// loadConfig reads the YAML file and adds urls as targets. Without a path it
// uses built-in defaults if urls are given, else config.yaml.
func loadConfig(path string, urls []string) (*Config, error) {
	cfg := &Config{}
	var err error
	if path == "" && len(urls) > 0 {
		cfg.JS.Enabled, cfg.JS.SampleDefault = true, 3 // skipped without a Chrome
	} else {
		if path == "" {
			path = "config.yaml"
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("%w (to start without a config: synthusersd https://your-site.com)", err)
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		cfg.unknown = unknownSettings(data)
	}
	for name, dst := range map[string]*string{"SYNTHUSERS_SLACK_URL": &cfg.Alerts.SlackURL, "SYNTHUSERS_DISCORD_URL": &cfg.Alerts.DiscordURL} {
		if v := os.Getenv(name); v != "" {
			*dst = v
		}
	}
	for _, h := range cfg.Server.Hosts {
		if h == "" || strings.ContainsAny(h, ":/* ") {
			return nil, fmt.Errorf("server.hosts: %q is not a host name; use one like dash.example.com, without https:// or a port", h)
		}
	}
	// Never apply configured credentials to a dashboard-added site.
	cfg.AutoFlow.CredentialSites = make(map[string]bool)
	for _, t := range cfg.Targets {
		cfg.AutoFlow.CredentialSites[t.StartURL] = true
	}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("%q is not a site address; use a full one like https://example.com (flags go before it)", raw)
		}
		name := u.Host + strings.TrimSuffix(u.Path, "/")
		id := strings.Trim(strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				return r
			}
			return '-'
		}, strings.ToLower(name)), "-")
		cfg.Targets = append(cfg.Targets, synthusers.Target{ID: id, Name: name, StartURL: raw})
	}
	// Sharding via env (container-friendly); wins over the file.
	for name, dst := range map[string]*int{"SYNTHUSERS_SHARD": &cfg.Engine.ShardIndex, "SYNTHUSERS_SHARDS": &cfg.Engine.ShardCount} {
		if v := os.Getenv(name); v != "" {
			if *dst, err = strconv.Atoi(v); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	return cfg, nil
}

func main() {
	configPath := flag.String("config", "", "path to the YAML config (default config.yaml, or none when site URLs are given)")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: synthusersd [-config file.yaml] [https://your-site.com ...]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if err := run(*configPath, flag.Args()); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(configPath string, urls []string) error {
	cfg, err := loadConfig(configPath, urls)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	for _, u := range cfg.unknown {
		logger.Warn("unknown setting in the config is ignored; check its spelling", "setting", u)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Store.
	var store synthusers.Store
	switch cfg.Store.Backend {
	case "", "memory":
		store = synthusers.NewMemoryStore()
		logger.Info("store: in-memory (history resets on restart)")
	case "postgres":
		dsn := os.Getenv("SYNTHUSERS_DSN")
		if dsn == "" {
			dsn = cfg.Store.DSN
		}
		if dsn == "" {
			return errors.New("store.backend=postgres but no dsn (store.dsn or SYNTHUSERS_DSN)")
		}
		pg, err := postgres.New(ctx, dsn)
		if err != nil {
			return err
		}
		store = pg
		logger.Info("store: postgres")
	default:
		return fmt.Errorf("unknown store.backend %q", cfg.Store.Backend)
	}

	// Engine.
	eng := synthusers.New(synthusers.Config{
		Interval:        cfg.Engine.Interval.Std(),
		Workers:         cfg.Engine.Workers,
		ShardIndex:      cfg.Engine.ShardIndex,
		ShardCount:      cfg.Engine.ShardCount,
		RateLimit:       cfg.Engine.RateLimit,
		Timeout:         cfg.Engine.Timeout.Std(),
		RunTimeout:      cfg.Engine.RunTimeout.Std(),
		JSSampleDefault: cfg.JS.SampleDefault,
		DisableDelays:   cfg.Engine.DisableDelays,
		Personas:        cfg.Personas,
		Logger:          logger,
	}, store)

	if cfg.Engine.ShardCount > 1 {
		logger.Info("sharding", "shard", cfg.Engine.ShardIndex, "of", cfg.Engine.ShardCount)
	}

	// Cross-instance live events (postgres only): every shard's runs stream
	// to every dashboard via LISTEN/NOTIFY. In-memory stores stay local.
	if pg, ok := store.(*postgres.Store); ok {
		stopLive, err := pg.StartLiveBridge(ctx, eng, logger)
		if err != nil {
			logger.Warn("live bridge disabled (dashboards see local runs only)", "err", err)
		} else {
			defer stopLive()
			logger.Info("live bridge: postgres LISTEN/NOTIFY (all shards' runs visible)")
		}
	}

	// Checkers.
	eng.Use(checks.HTTP(checks.HTTPOptions{
		SlowThreshold: time.Duration(cfg.Checks.SlowMS) * time.Millisecond,
		SSLWarnDays:   cfg.Checks.SSLWarnDays,
	}))
	eng.Use(checks.Assets(checks.AssetsOptions{
		MaxAssets: cfg.Checks.MaxAssets,
		MaxLinks:  cfg.Checks.MaxLinks,
	}))
	eng.Use(checks.Content())

	// Runners.
	eng.SetRunner("explorer", explorer.New(explorer.Options{
		MaxPages: cfg.Explorer.MaxPages,
		MaxDepth: cfg.Explorer.MaxDepth,
	}))
	var bjRunner *browserjourney.Runner
	var journeyRunner synthusers.Runner
	if cfg.BrowserJourney.Enabled {
		bjRunner = browserjourney.New(browserjourney.Options{
			RemoteURL: cfg.BrowserJourney.RemoteURL,
			ExecPath:  cfg.BrowserJourney.ExecPath,
			Timeout:   cfg.BrowserJourney.Timeout.Std(),
			Wait:      cfg.BrowserJourney.Wait.Std(),
		})
		journeyRunner = bjRunner
		logger.Info("journey runner: real browser (browser_journey.enabled)")
	} else {
		journeyRunner = journey.New()
		logger.Info("journey runner: HTTP-level (set browser_journey.enabled: true for a real browser)")
	}

	// AutoFlow discovers forms before delegating to the selected journey runner.
	if cfg.AutoFlow.Enabled {
		journeyRunner = autoflow.New(cfg.AutoFlow, journeyRunner)
		logger.Info("autoflow: automatic form discovery enabled", "replay", cfg.AutoFlow.AllowPOST)
	}

	eng.SetRunner("journey", journeyRunner)

	// Optional real-browser JS checks.
	var jsChecker *jserror.Checker
	if cfg.JS.Enabled {
		jsChecker = jserror.New(jserror.Options{
			RemoteURL: cfg.JS.RemoteURL,
			ExecPath:  cfg.JS.ExecPath,
			Timeout:   cfg.JS.Timeout.Std(),
			Logger:    logger,
		})
		eng.UseJS(jsChecker)
	} else {
		logger.Info("js checks disabled (set js.enabled: true to turn them on)")
	}

	// Optional Slack/Discord alerts.
	if cfg.Alerts.SlackURL != "" || cfg.Alerts.DiscordURL != "" {
		n, err := alerts.New(alerts.Options{SlackURL: cfg.Alerts.SlackURL, DiscordURL: cfg.Alerts.DiscordURL,
			MinSeverity: cfg.Alerts.MinSeverity, Logger: logger})
		if err != nil {
			return err
		}
		eng.UseNotifier(n)
		logger.Info("alerts on", "slack", cfg.Alerts.SlackURL != "", "discord", cfg.Alerts.DiscordURL != "")
	}

	// Targets from config.
	for _, t := range cfg.Targets {
		t.Enabled = true
		if err := eng.AddTarget(t); err != nil {
			logger.Error("skipping target", "id", t.ID, "err", err)
			continue
		}
		logger.Info("target attached", "id", t.ID, "url", t.StartURL)
	}

	eng.Start(ctx)
	// Someone is waiting for the sites they just typed: skip the start-up jitter.
	for _, t := range cfg.Targets[len(cfg.Targets)-len(urls):] {
		if err := eng.TriggerRun(t.ID); err != nil {
			logger.Warn("first visit waits for the schedule", "target", t.ID, "err", err)
		}
	}

	// Dashboard.
	addr := os.Getenv("SYNTHUSERS_ADDR")
	if addr == "" {
		addr = cfg.Server.Addr
	}
	if addr == "" {
		addr = "127.0.0.1:8080" // no login: local only unless configured
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           dashboard.Handler(eng, cfg.Server.Hosts...),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()
	logger.Info("dashboard listening", "addr", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if jsChecker != nil {
		jsChecker.Close()
	}
	if bjRunner != nil {
		bjRunner.Close()
	}
	logger.Info("synthusersd stopped")
	return nil
}
