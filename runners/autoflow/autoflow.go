// Package autoflow discovers HTML forms and optionally replays them through
// the configured HTTP or browser journey runner. Use only on test sites
// where automated form submissions are safe.
package autoflow

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/checks"
)

// Options control automatic flow discovery and execution.
type Options struct {
	Enabled  bool `yaml:"enabled" json:"enabled"`
	MaxFlows int  `yaml:"max_flows" json:"max_flows"`
	MaxPages int  `yaml:"max_pages" json:"max_pages"`
	MaxDepth int  `yaml:"max_depth" json:"max_depth"`
	// AllowPOST opts into generated journeys, including GET forms.
	// When false, discovery still runs and manual journeys are unchanged.
	AllowPOST   bool                         `yaml:"allow_post" json:"allow_post"`
	IgnorePaths []string                     `yaml:"ignore_paths" json:"ignore_paths"`
	Credentials map[string]map[string]string `yaml:"credentials" json:"-"`
	// CredentialSites limits test credentials to these exact start URLs.
	// A nil map trusts all targets supplied by the embedding application.
	CredentialSites map[string]bool `yaml:"-" json:"-"`
}

// Runner wraps the journey runner without changing stored targets.
type Runner struct {
	opts  Options
	inner synthusers.Runner
}

// New preserves browser reporting only when the underlying runner supports it.
func New(opts Options, inner synthusers.Runner) synthusers.Runner {
	if opts.MaxFlows <= 0 {
		opts.MaxFlows = 5
	}
	if opts.MaxPages <= 0 {
		opts.MaxPages = 8
	}
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 2
	}
	r := &Runner{opts: opts, inner: inner}
	if browser, ok := inner.(synthusers.BrowserComponent); ok {
		return struct {
			*Runner
			synthusers.BrowserComponent
		}{r, browser}
	}
	return r
}

func (r *Runner) Name() string { return "autoflow" }

func (r *Runner) Run(ctx context.Context, req *synthusers.RunRequest) ([]synthusers.Finding, synthusers.RunSummary, error) {
	t := req.Target
	if !r.opts.Enabled || t.Mode == synthusers.ModeExplorer || req.OnStep != nil { // OnStep: one journey is being tried
		return r.inner.Run(ctx, req)
	}
	base, err := url.Parse(t.StartURL)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return r.inner.Run(ctx, req)
	}
	allowed := func(u *url.URL) bool {
		return u.User == nil && u.Scheme == base.Scheme && strings.EqualFold(u.Host, base.Host) &&
			!strings.Contains(u.Path, "\\") && !r.ignorePath(u.Path)
	}
	flows := r.discover(synthusers.WithURLFilter(ctx, allowed), req, base, allowed)
	if req.Logger != nil {
		req.Logger.Info("autoflow discovery", "target", t.ID, "flows", len(flows), "replay", r.opts.AllowPOST)
	}
	if !r.opts.AllowPOST || len(flows) == 0 || ctx.Err() != nil {
		return r.inner.Run(ctx, req)
	}

	// Visitors share a target, including the backing array of its journeys.
	combined := *t
	combined.Journeys = slices.Clone(t.Journeys)
	for _, fl := range flows {
		j := buildJourney(fl)
		j.AllowURL = allowed
		combined.Journeys = append(combined.Journeys, j)
	}
	replay := *req
	replay.Target = &combined
	return r.inner.Run(ctx, &replay)
}

func (r *Runner) ignorePath(p string) bool {
	p = strings.ToLower(path.Clean("/" + p))
	for _, prefix := range r.opts.IgnorePaths {
		if prefix != "" && strings.HasPrefix(p, strings.ToLower(prefix)) {
			return true
		}
	}
	for _, segment := range strings.Split(p, "/") {
		for _, bad := range []string{"logout", "signout", "delete", "remove", "cancel"} {
			if strings.HasPrefix(segment, bad) {
				return true
			}
		}
	}
	return false
}

func (r *Runner) discover(ctx context.Context, req *synthusers.RunRequest, base *url.URL, allowed func(*url.URL) bool) []Flow {
	t := req.Target
	if !allowed(base) {
		return nil
	}
	maxPages, maxDepth := r.opts.MaxPages, r.opts.MaxDepth
	if t.MaxPages > 0 {
		maxPages = min(t.MaxPages, maxPages)
	}
	if t.MaxDepth > 0 {
		maxDepth = min(t.MaxDepth, maxDepth)
	}

	type candidate struct {
		raw   string
		depth int
	}
	queue := []candidate{{base.String(), 0}}
	visited := map[string]bool{synthusers.NormalizeURLKey(base.String()): true}
	seenForms := map[string]bool{}
	var forms []Form
	// Every attempt consumes budget, including failed requests.
	for len(queue) > 0 && maxPages > 0 && len(forms) < r.opts.MaxFlows && ctx.Err() == nil {
		item := queue[0]
		queue = queue[1:]
		maxPages--
		page, err := req.Fetch.FetchPage(ctx, item.raw)
		if err != nil || page == nil || page.Err != nil || page.Status < 200 || page.Status >= 300 || !page.IsHTML() {
			continue
		}
		final, err := url.Parse(page.FinalURL)
		if err != nil || !allowed(final) {
			continue
		}
		for _, f := range extractForms(page.Body, page.FinalURL) {
			action, err := url.Parse(f.Action)
			if err != nil || !allowed(action) {
				continue
			}
			key := f.Method + " " + synthusers.NormalizeURLKey(f.Action)
			if seenForms[key] {
				continue
			}
			seenForms[key] = true
			forms = append(forms, f)
			if len(forms) == r.opts.MaxFlows {
				break
			}
		}
		if item.depth >= maxDepth || len(forms) == r.opts.MaxFlows {
			continue
		}
		for _, link := range checks.ExtractLinks(page.Body, final) {
			u, err := url.Parse(link)
			if err != nil || !allowed(u) {
				continue
			}
			key := synthusers.NormalizeURLKey(link)
			if !visited[key] {
				visited[key] = true
				queue = append(queue, candidate{link, item.depth + 1})
			}
		}
	}

	creds := r.opts.Credentials
	if r.opts.CredentialSites != nil && !r.opts.CredentialSites[t.StartURL] {
		creds = nil
	}
	return inferFlows(forms, r.opts.MaxFlows, creds)
}

func buildJourney(fl Flow) synthusers.Journey {
	f := fl.Forms[0]
	steps := []synthusers.Step{{Goto: f.URL}}
	for _, in := range f.Inputs {
		// Preserve the form's live hidden fields, checked controls and defaults.
		switch in.Type {
		case "text", "email", "password", "search", "tel", "textarea":
		default:
			continue
		}
		var creds map[string]string
		if f.Method == "POST" {
			creds = fl.Creds
		}
		steps = append(steps, synthusers.Step{Fill: &synthusers.FillStep{
			Selector: f.Selector + " " + inputSelector(in),
			Value:    valueFor(in, fl.Kind, creds),
		}})
	}
	steps = append(steps, synthusers.Step{Submit: f.Selector})
	expect := &synthusers.ExpectStep{Status: 200}
	switch fl.Kind {
	case "login", "signup":
		expect.Regex = "(?i)welcome"
	case "contact":
		expect.Regex = "(?i)thank"
	}
	steps = append(steps, synthusers.Step{Expect: expect})
	return synthusers.Journey{Name: fl.Name, Steps: steps}
}

func inputSelector(in Input) string { return fmt.Sprintf("[name=%s]", in.Name) }
