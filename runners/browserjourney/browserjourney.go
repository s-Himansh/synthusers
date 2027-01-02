// Package browserjourney replays scripted critical flows — login, checkout,
// search, signup — in a real headless browser via chromedp. Unlike the HTTP
// journey runner (synthusers/journey) which talks raw HTTP and parses HTML,
// this runner types into real inputs, clicks real buttons and lets the
// site's own JavaScript drive the flow, so it fits frontend-heavy sites
// (React, Vue, Angular, ...) where client-side logic owns navigation.
//
// The browser is either launched locally (any Chrome/Chromium on PATH, or
// Options.ExecPath) or reached over the Chrome DevTools Protocol at
// Options.RemoteURL (e.g. a headless-shell sidecar:
// http://chrome:9222). The first successful check starts one browser that
// all later runs share; when no browser is available, Healthy() is false
// and the engine silently skips browser journeys instead of failing runs.
//
// Wire it with engine.SetRunner("journey", r), replacing or sitting alongside
// the HTTP journey runner:
//
//	eng.SetRunner("explorer", explorer.New(explorer.Options{MaxPages: 20}))
//	eng.SetRunner("journey", browserjourney.New(browserjourney.Options{}))
package browserjourney

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"

	"github.com/s-Himansh/synthusers"
)

// Options configure the real-browser journey runner.
type Options struct {
	// RemoteURL is a Chrome DevTools Protocol endpoint of an already
	// running browser, e.g. "http://chrome:9222" or "ws://127.0.0.1:9222".
	RemoteURL string
	// ExecPath overrides local browser discovery.
	ExecPath string
	// Timeout bounds one browser step, page load included. Default 45s.
	Timeout time.Duration
	// Wait is how long a step waits for its element to appear or its
	// expectation to hold. Default 10s, at most Timeout.
	Wait time.Duration
	// Logger receives warnings when the browser is unusable.
	Logger *slog.Logger
}

func (o Options) withDefaults() Options {
	if o.Timeout <= 0 {
		o.Timeout = 45 * time.Second
	}
	if o.Wait <= 0 {
		o.Wait = 10 * time.Second
	}
	o.Wait = min(o.Wait, o.Timeout)
	return o
}

// Runner implements synthusers.Runner using a real headless browser.
type Runner struct {
	opts       Options
	logger     *slog.Logger
	probeOnce  sync.Once
	probed     atomic.Bool // set after probe; healthy/reason are final then
	healthy    bool
	reason     string
	baseCtx    context.Context
	baseCancel context.CancelFunc
}

// New builds a synthusers.Runner that replays journeys in a real browser.
// Call Close on shutdown to release the browser.
func New(opts Options) *Runner {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Runner{opts: opts.withDefaults(), logger: opts.Logger}
}

// Name implements synthusers.Runner.
func (r *Runner) Name() string { return "browserjourney" }

// Run executes every journey configured on the target in a real browser.
func (r *Runner) Run(ctx context.Context, req *synthusers.RunRequest) ([]synthusers.Finding, synthusers.RunSummary, error) {
	if !r.Healthy() {
		return nil, synthusers.RunSummary{}, errors.New(r.reason)
	}
	var findings []synthusers.Finding
	summary := synthusers.RunSummary{Persona: req.Persona.Name}

	// Journeys of one visit share a session, like a person's browser window.
	s, closeSession, err := r.openSession(ctx, req.Target.InsecureSkipVerify)
	if err != nil {
		return nil, summary, err
	}
	defer closeSession()

	for _, j := range req.Target.Journeys {
		if ctx.Err() != nil {
			break
		}
		f, visited, err := r.runOne(ctx, req, j, s)
		findings = append(findings, f...)
		summary.Visited = append(summary.Visited, visited...)
		if err != nil {
			summary.Error = fmt.Sprintf("journey %q: %v", j.Name, err)
			return findings, summary, nil
		}
		if !req.NoDelays && req.Persona.ThinkMin > 0 {
			_ = sleepCtx(ctx, req.Persona.ThinkMin.Std())
		}
	}
	summary.Pages = len(summary.Visited)
	return findings, summary, nil
}

// Healthy reports whether a browser is usable (checked lazily, once).
func (r *Runner) Healthy() bool {
	r.probeOnce.Do(r.probe)
	return r.healthy
}

var _ synthusers.BrowserComponent = (*Runner)(nil)

// BrowserStatus reports the browser's state for the dashboard. The first
// call starts the browser in the background instead of waiting for a run.
func (r *Runner) BrowserStatus() synthusers.BrowserStatus {
	if !r.probed.Load() {
		go r.Healthy()
		return synthusers.BrowserStatus{State: "starting", Backend: r.backendName()}
	}
	if r.healthy {
		return synthusers.BrowserStatus{State: "ready", Backend: r.backendName()}
	}
	return synthusers.BrowserStatus{State: "unavailable", Backend: r.backendName(), Reason: r.reason}
}

// Close shuts the shared browser down.
func (r *Runner) Close() {
	r.probeOnce.Do(func() { r.healthy = false })
	if r.baseCancel != nil {
		r.baseCancel()
	}
}

func (r *Runner) probe() {
	defer r.probed.Store(true)
	actx, acancel := r.allocator()
	if actx == nil {
		r.healthy = false
		r.logger.Warn("browserjourney disabled: " + r.reason)
		return
	}
	bcx, bcancel := chromedp.NewContext(actx)
	if err := chromedp.Do(bcx); err != nil {
		r.healthy = false
		r.reason = "browser probe failed: " + err.Error()
		r.logger.Warn("browserjourney disabled: " + r.reason)
		bcancel()
		acancel()
		return
	}
	r.healthy = true
	r.baseCtx, r.baseCancel = bcx, func() { bcancel(); acancel() }
	r.logger.Info("browserjourney ready", "backend", r.backendName())
}

func (r *Runner) backendName() string {
	if r.opts.RemoteURL != "" {
		return "remote " + r.opts.RemoteURL
	}
	return "local " + r.execPath()
}

func (r *Runner) allocator() (context.Context, context.CancelFunc) {
	if r.opts.RemoteURL != "" {
		return remote.NewAllocator(context.Background(), r.opts.RemoteURL,
			remote.WithDialTimeout(8*time.Second))
	}
	path := r.execPath()
	if path == "" {
		r.reason = "no local Chrome/Chromium found on PATH (set browser_journey.exec_path, or deploy a headless-shell sidecar and set browser_journey.remote_url)"
		return nil, func() {}
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(path),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-gpu", true),
	)
	return chromedp.NewExecAllocator(context.Background(), opts...)
}

func (r *Runner) execPath() string {
	if r.opts.ExecPath != "" {
		return r.opts.ExecPath
	}
	for _, name := range []string{
		"google-chrome", "google-chrome-stable", "google-chrome-beta",
		"chromium", "chromium-browser", "chrome", "headless-shell",
	} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// runOne replays a single journey in one tab, visiting pages and interacting
// with the live DOM exactly like a real user.
func (r *Runner) runOne(ctx context.Context, req *synthusers.RunRequest, j synthusers.Journey, s *session) ([]synthusers.Finding, []string, error) {
	t := req.Target
	scope := "browserjourney:" + j.Name
	if j.AllowURL != nil {
		ctx = synthusers.WithURLFilter(ctx, j.AllowURL)
	}

	base, err := url.Parse(t.StartURL)
	if err != nil || base.Host == "" {
		return nil, nil, fmt.Errorf("invalid start_url %q: %w", t.StartURL, err)
	}

	var pageFindings []synthusers.Finding
	var visited []string
	current := t.StartURL

	fail := func(step int, why string) ([]synthusers.Finding, []string, error) {
		if ctx.Err() != nil { // the visit was stopped; the site did nothing wrong
			return pageFindings, visited, ctx.Err()
		}
		if req.OnStep != nil {
			req.OnStep(step, why)
		}
		return append(pageFindings, synthusers.Finding{
			Type:     synthusers.TypeJourneyFail,
			Severity: synthusers.SevCritical,
			URL:      t.StartURL,
			URLKey:   scope,
			Summary:  fmt.Sprintf("browser journey %q failed at step %d: %s", j.Name, step+1, why),
			Detail:   describeJourney(j, step),
		}), nil, nil
	}

	for i, step := range j.Steps {
		if ctx.Err() != nil {
			return nil, visited, ctx.Err()
		}
		switch {
		case step.Goto != "":
			next, err := s.goTo(resolveURL(base, current, step.Goto))
			if err != nil {
				return fail(i, "goto "+step.Goto+": "+err.Error())
			}
			if j.AllowURL != nil {
				u, err := url.Parse(next)
				if err != nil || !j.AllowURL(u) {
					return fail(i, "navigation outside the allowed site")
				}
			}
			current = next
			visited = append(visited, current)
			pageFindings = append(pageFindings, s.checkPage(ctx, req, current)...)

		case step.Fill != nil:
			find, what := byCSS(step.Fill.Selector), "fill "+step.Fill.Selector+": "
			if step.Fill.Label != "" {
				find, what = byWords("field", step.Fill.Label), ""
			}
			if err := s.fill(find, step.Fill.Value); err != nil {
				return fail(i, what+err.Error())
			}

		case step.Submit != "":
			if err := s.submit(step.Submit, j.AllowURL); err != nil {
				return fail(i, "submit "+step.Submit+": "+err.Error())
			}
			current = s.location(current)
			visited = append(visited, current)
			pageFindings = append(pageFindings, s.checkPage(ctx, req, current)...)

		case step.Click != "" || step.ClickText != "":
			find, what := byCSS(step.Click), "click "+step.Click+": "
			if step.ClickText != "" {
				find, what = byWords("button or link", step.ClickText), ""
			}
			if err := s.click(find); err != nil {
				return fail(i, what+err.Error())
			}
			current = s.location(current)
			visited = append(visited, current)
			pageFindings = append(pageFindings, s.checkPage(ctx, req, current)...)

		case step.Expect != nil:
			if err := s.expect(step.Expect); err != nil {
				return fail(i, "expectation unmet: "+err.Error())
			}

		default: // bare think pause
			if !req.NoDelays && step.Think > 0 {
				_ = sleepCtx(ctx, step.Think.Std())
			}
		}
		if req.OnStep != nil {
			req.OnStep(i, "")
		}
	}

	return append(pageFindings, synthusers.Finding{
		Type:     synthusers.TypeJourneyFail,
		Severity: synthusers.SevInfo,
		URL:      t.StartURL,
		URLKey:   scope,
		Pass:     true,
	}), visited, nil
}

var bareAttrValue = regexp.MustCompile(`\[\s*([\w-]+)\s*([~|^$*]?=)\s*([^\]"'\s]+)\s*\]`)

// cssSelector quotes bare attribute values so the journey package's lenient
// dialect (form[action=/login]) is valid CSS for the browser.
func cssSelector(s string) string {
	return bareAttrValue.ReplaceAllString(s, `[$1$2"$3"]`)
}

// checkPage runs the registered checkers over the rendered DOM, so broken
// assets, HTTP errors, slow pages and content assertions are caught during
// browser journeys too.
func (s *session) checkPage(ctx context.Context, req *synthusers.RunRequest, pageURL string) []synthusers.Finding {
	if req.CheckPage == nil {
		return nil
	}
	html, err := s.html()
	if err != nil {
		return nil
	}
	doc, _ := s.nav.state()
	findings := req.CheckPage(ctx, req.Target, &synthusers.FetchedPage{
		URL:      pageURL,
		FinalURL: pageURL,
		Status:   doc.status,
		Header:   doc.header,
		Latency:  doc.latency,
		Body:     []byte(html),
		Persona:  req.Persona.Name,
	}, req.Fetch)
	return slices.DeleteFunc(findings, needsLogin)
}

var deniedStatus = regexp.MustCompile(`\bstatus=(401|403)\b`)

// needsLogin spots links and assets refused only because checkers probe them
// over HTTP, without the login this browser session holds.
func needsLogin(f synthusers.Finding) bool {
	return !f.Pass && (f.Type == synthusers.TypeBrokenLink || f.Type == synthusers.TypeBrokenAsset) &&
		deniedStatus.MatchString(f.Detail)
}

// expect waits until the page meets every condition. MaxMS bounds how long
// that may take.
func (s *session) expect(e *synthusers.ExpectStep) error {
	start := time.Now()
	err := s.step(func(ctx context.Context) error {
		return s.poll(ctx, func(ctx context.Context) (string, error) {
			body, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body ? document.body.innerText : ""`))
			if err != nil {
				return "", err
			}
			doc, _ := s.nav.state()
			return checkExpectation(body, doc, e), nil
		})
	})
	if d := time.Since(start); err == nil && e.MaxMS > 0 && d.Milliseconds() > int64(e.MaxMS) {
		return fmt.Errorf("took %dms, max %dms", d.Milliseconds(), e.MaxMS)
	}
	return err
}

// checkExpectation compares the visible text and the page's HTTP response
// with the step, returning "" when everything holds.
func checkExpectation(body string, doc document, e *synthusers.ExpectStep) string {
	var unmet []string
	if e.Status != 0 && doc.status != e.Status {
		unmet = append(unmet, fmt.Sprintf("status is %d, want %d", doc.status, e.Status))
	}
	if e.Contains != "" && !strings.Contains(body, e.Contains) {
		unmet = append(unmet, fmt.Sprintf("body does not contain %q", e.Contains))
	}
	if e.NotContains != "" && strings.Contains(body, e.NotContains) {
		unmet = append(unmet, fmt.Sprintf("body unexpectedly contains %q", e.NotContains))
	}
	if e.Regex != "" {
		re, err := regexp.Compile(e.Regex)
		if err != nil {
			unmet = append(unmet, "invalid regex "+e.Regex)
		} else if !re.MatchString(body) {
			unmet = append(unmet, "body does not match "+e.Regex)
		}
	}
	for name, want := range e.Headers {
		if got := doc.header.Get(name); !strings.Contains(got, want) {
			unmet = append(unmet, fmt.Sprintf("header %s=%q lacks %q", name, got, want))
		}
	}
	return strings.Join(unmet, "; ")
}

// describeJourney renders a journey with a marker at the failed step.
func describeJourney(j synthusers.Journey, failedStep int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "journey %q, %d steps:", j.Name, len(j.Steps))
	for i, s := range j.Steps {
		fmt.Fprintf(&b, "\n  %d. %s", i+1, stepLabel(s))
		if i == failedStep {
			b.WriteString("   <-- failed here")
		}
	}
	return b.String()
}

func stepLabel(s synthusers.Step) string {
	switch {
	case s.Goto != "":
		return "goto " + s.Goto
	case s.Fill != nil && s.Fill.Label != "":
		return fmt.Sprintf("fill %q", s.Fill.Label)
	case s.Fill != nil:
		return fmt.Sprintf("fill %s", s.Fill.Selector)
	case s.Submit != "":
		return "submit " + s.Submit
	case s.ClickText != "":
		return fmt.Sprintf("click %q", s.ClickText)
	case s.Click != "":
		return "click " + s.Click
	case s.Expect != nil:
		return "expect " + expectLabel(s.Expect)
	default:
		return "think " + s.Think.String()
	}
}

func expectLabel(e *synthusers.ExpectStep) string {
	parts := []string{}
	if e.Status != 0 {
		parts = append(parts, fmt.Sprintf("status=%d", e.Status))
	}
	if e.Contains != "" {
		parts = append(parts, "contains="+e.Contains)
	}
	if e.Regex != "" {
		parts = append(parts, "regex="+e.Regex)
	}
	if e.MaxMS > 0 {
		parts = append(parts, fmt.Sprintf("max_ms=%d", e.MaxMS))
	}
	return strings.Join(parts, " ")
}

// resolveURL turns a journey step's target into an absolute URL: absolute
// targets pass through; relative ones resolve against the current page,
// falling back to the start URL.
func resolveURL(base *url.URL, current, raw string) string {
	if u, err := url.Parse(raw); err == nil && u.IsAbs() {
		return u.String()
	}
	anchor, err := url.Parse(current)
	if err != nil || anchor.Host == "" {
		anchor = base
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return anchor.ResolveReference(ref).String()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
