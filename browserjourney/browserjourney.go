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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/security"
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
	// Timeout bounds one browser step. Default 45s.
	Timeout time.Duration
	// Logger receives warnings when the browser is unusable.
	Logger *slog.Logger
}

func (o Options) withDefaults() Options {
	if o.Timeout <= 0 {
		o.Timeout = 45 * time.Second
	}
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

	tab, tabCancel := chromedp.NewContext(r.baseCtx)
	defer tabCancel()
	if req.Target.InsecureSkipVerify {
		// Per-tab, so other targets sharing this browser keep TLS verification.
		if err := chromedp.Do(tab, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			_, err := cdp.Call(ctx, t, security.SetIgnoreCertificateErrors, security.SetIgnoreCertificateErrorsParams{Ignore: true})
			return err
		})); err != nil {
			return nil, summary, fmt.Errorf("open browser tab: %w", err)
		}
	}

	for _, j := range req.Target.Journeys {
		if ctx.Err() != nil {
			break
		}
		f, visited, err := r.runOne(ctx, req, j, tab)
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
func (r *Runner) runOne(ctx context.Context, req *synthusers.RunRequest, j synthusers.Journey, tab context.Context) ([]synthusers.Finding, []string, error) {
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
			next, err := r.navigate(tab, current, step.Goto, base)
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
			pageFindings = append(pageFindings, r.checkPage(ctx, req, t, current)...)

		case step.Fill != nil:
			if err := r.fill(tab, step.Fill.Selector, step.Fill.Value); err != nil {
				return fail(i, "fill "+step.Fill.Selector+": "+err.Error())
			}

		case step.Submit != "":
			if err := r.submit(tab, step.Submit, j.AllowURL); err != nil {
				return fail(i, "submit "+step.Submit+": "+err.Error())
			}
			if cur, e := currentURL(tab); e == nil {
				current = cur
			}
			visited = append(visited, current)
			pageFindings = append(pageFindings, r.checkPage(ctx, req, t, current)...)

		case step.Click != "":
			if err := r.click(tab, step.Click); err != nil {
				return fail(i, "click "+step.Click+": "+err.Error())
			}
			if cur, e := currentURL(tab); e == nil {
				current = cur
			}
			visited = append(visited, current)
			pageFindings = append(pageFindings, r.checkPage(ctx, req, t, current)...)

		case step.Expect != nil:
			start := time.Now()
			body, err := chromedp.Run(tab, chromedp.Text("body"))
			if err != nil {
				return fail(i, "expect: cannot read page body: "+err.Error())
			}
			if why := checkExpectationBody(body, step.Expect); why != "" {
				return fail(i, "expectation unmet: "+why)
			}
			if step.Expect.MaxMS > 0 {
				if d := time.Since(start); d.Milliseconds() > int64(step.Expect.MaxMS) {
					return fail(i, fmt.Sprintf("expect took %dms, max %dms", d.Milliseconds(), step.Expect.MaxMS))
				}
			}

		default: // bare think pause
			if !req.NoDelays && step.Think > 0 {
				_ = sleepCtx(ctx, step.Think.Std())
			}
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

// navigate opens abs in the tab and returns the final URL after redirects.
func (r *Runner) navigate(tab context.Context, current, raw string, base *url.URL) (string, error) {
	abs := resolveURL(base, current, raw)
	if err := chromedp.Do(tab,
		chromedp.Navigate(abs),
		chromedp.WaitReady("html"),
		chromedp.Sleep(300*time.Millisecond), // let hydration / JS settle
	); err != nil {
		return "", err
	}
	final, err := chromedp.Run(tab, chromedp.Location())
	if err != nil {
		return "", err
	}
	return final, nil
}

var bareAttrValue = regexp.MustCompile(`\[\s*([\w-]+)\s*([~|^$*]?=)\s*([^\]"'\s]+)\s*\]`)

// cssSelector quotes bare attribute values so the journey package's lenient
// dialect (form[action=/login]) is valid CSS for the browser.
func cssSelector(s string) string {
	return bareAttrValue.ReplaceAllString(s, `[$1$2"$3"]`)
}

// fill sets a real input's value and fires input/change events so React,
// Vue, Angular and vanilla JS change handlers all fire.
func (r *Runner) fill(tab context.Context, selector, value string) error {
	selector = cssSelector(selector)
	js := fmt.Sprintf(`(function(){
		var el = document.querySelector(%s);
		if (!el) throw new Error("element not found: " + %s);
		el.value = %s;
		el.dispatchEvent(new Event("input", { bubbles: true }));
		el.dispatchEvent(new Event("change", { bubbles: true }));
		return true;
	})();`, strconv.Quote(selector), strconv.Quote(selector), strconv.Quote(value))
	_, err := chromedp.Run(tab, chromedp.Evaluate[bool](js))
	return err
}

// click waits for the element to be visible and enabled, then clicks it.
func (r *Runner) click(tab context.Context, selector string) error {
	selector = cssSelector(selector)
	return chromedp.Do(tab,
		chromedp.WaitVisible(selector),
		chromedp.WaitEnabled(selector),
		chromedp.Click(selector),
		chromedp.Sleep(300*time.Millisecond), // let navigation / JS settle
	)
}

// submit rechecks a generated form's live destination before clicking.
// A script or submit control may have changed the action since discovery.
func (r *Runner) submit(tab context.Context, selector string, allow func(*url.URL) bool) error {
	selector = cssSelector(selector)
	expected := ""
	if allow != nil {
		js := fmt.Sprintf(`document.querySelector(%s)?.action || ""`, strconv.Quote(selector))
		action, err := chromedp.Run(tab, chromedp.Evaluate[string](js))
		if err != nil {
			return err
		}
		u, err := url.Parse(action)
		if err != nil || !allow(u) {
			return errors.New("form action outside the allowed site")
		}
		expected = action
	}
	js := fmt.Sprintf(`(function(){
		var el = document.querySelector(%s);
		if (!el) throw new Error("form not found: " + %s);
		var expected = %s;
		if (expected && (el.action !== expected || el.querySelector('[formaction],[formmethod]'))) {
			throw new Error("form action changed");
		}
		var btn = el.querySelector('input[type=submit], button[type=submit], button:not([type])');
		if (btn) { btn.click(); return "clicked"; }
		if (expected) HTMLFormElement.prototype.requestSubmit.call(el);
		else el.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
		return "submitted";
	})();`, strconv.Quote(selector), strconv.Quote(selector), strconv.Quote(expected))
	_, err := chromedp.Run(tab, chromedp.Evaluate[string](js))
	return err
}

// currentURL returns the tab's current location URL.
func currentURL(tab context.Context) (string, error) {
	return chromedp.Run(tab, chromedp.Location())
}

// checkPage snapshots the current DOM as a FetchedPage and runs the
// registered checkers over it, so broken assets, slow pages, content
// assertions and HTTP checks still work during browser journeys.
func (r *Runner) checkPage(ctx context.Context, req *synthusers.RunRequest, t *synthusers.Target, pageURL string) []synthusers.Finding {
	html, err := chromedp.Run(ctx, chromedp.OuterHTML("html"))
	if err != nil {
		return nil
	}
	page := &synthusers.FetchedPage{
		URL:      pageURL,
		FinalURL: pageURL,
		Status:   200, // page loaded in the browser
		Body:     []byte(html),
		Persona:  req.Persona.Name,
	}
	return req.CheckPage(ctx, t, page, req.Fetch)
}

// checkExpectationBody asserts facts about the rendered page body. HTTP
// status isn't visible to a browser tab, so a status expectation is
// silently skipped (the page already loaded to get here).
func checkExpectationBody(body string, e *synthusers.ExpectStep) string {
	var unmet []string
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
	case s.Fill != nil:
		return fmt.Sprintf("fill %s", s.Fill.Selector)
	case s.Submit != "":
		return "submit " + s.Submit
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
