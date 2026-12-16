// Package autoflow automatically discovers forms on a website and turns them
// into synthetic user journeys (login, signup, contact, search, ...). It wraps
// the configured journey runner (HTTP-level or real-browser) so manual
// journeys keep working while auto-discovered flows are exercised alongside
// them with zero configuration.
//
// Wire it with engine.SetRunner("journey", autoflow.New(opts, innerRunner)).
package autoflow

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/s-Himansh/synthusers"
)

// Options control automatic flow discovery and execution.
type Options struct {
	Enabled   bool              `yaml:"enabled" json:"enabled"`
	MaxFlows  int               `yaml:"max_flows" json:"max_flows"`
	MaxPages  int               `yaml:"max_pages" json:"max_pages"`
	MaxDepth  int               `yaml:"max_depth" json:"max_depth"`
	AllowPOST bool              `yaml:"allow_post" json:"allow_post"`
	IgnorePaths []string        `yaml:"ignore_paths" json:"ignore_paths"`
	Credentials map[string]map[string]string `yaml:"credentials" json:"credentials"`
}

func (o Options) withDefaults() Options {
	if o.MaxFlows <= 0 {
		o.MaxFlows = 5
	}
	if o.MaxPages <= 0 {
		o.MaxPages = 8
	}
	if o.MaxDepth <= 0 {
		o.MaxDepth = 2
	}
	if o.Credentials == nil {
		o.Credentials = map[string]map[string]string{}
	}
	return o
}

// Runner is a synthusers.Runner that discovers forms on a site and turns them
// into synthetic journeys. It wraps the real journey runner so manual
// journeys keep working.
type Runner struct {
	opts  Options
	inner synthusers.Runner
}

// New builds an AutoFlow runner. inner is the journey runner to delegate
// manual journeys to (journey.New() for HTTP-level, browserjourney.New for
// real-browser).
func New(opts Options, inner synthusers.Runner) *Runner {
	return &Runner{opts: opts.withDefaults(), inner: inner}
}

func (r *Runner) Name() string { return "autoflow" }

func (r *Runner) Run(ctx context.Context, req *synthusers.RunRequest) ([]synthusers.Finding, synthusers.RunSummary, error) {
	if !r.opts.Enabled {
		return r.inner.Run(ctx, req)
	}
	if req.Target.ModeOr("") == synthusers.ModeExplorer {
		return r.inner.Run(ctx, req)
	}

	flows, err := r.discover(ctx, req)
	if err != nil {
		return r.inner.Run(ctx, req)
	}

	autoJourneys := r.buildJourneys(req.Target, flows)
	if len(autoJourneys) == 0 {
		return r.inner.Run(ctx, req)
	}

	combined := *req.Target
	combined.Journeys = append(combined.Journeys, autoJourneys...)
	combinedReq := *req
	combinedReq.Target = &combined

	return r.inner.Run(ctx, &combinedReq)
}

func (r *Runner) ignorePath(actionURL string) bool {
	u, err := url.Parse(actionURL)
	if err != nil {
		return false
	}
	path := strings.ToLower(u.Path)
	for _, prefix := range r.opts.IgnorePaths {
		if strings.HasPrefix(path, strings.ToLower(prefix)) {
			return true
		}
	}
	for _, bad := range []string{"/logout", "/signout", "/delete", "/remove", "/cancel"} {
		if strings.HasPrefix(path, bad) {
			return true
		}
	}
	return false
}

func inputSelector(in Input) string {
	return fmt.Sprintf("[name=%s]", in.Name)
}

func formSelector(f Form) string {
	u, _ := url.Parse(f.Action)
	path := strings.Trim(u.Path, "/")
	if path == "" {
		u2, _ := url.Parse(f.URL)
		path = strings.Trim(u2.Path, "/")
	}
	parts := strings.Split(path, "/")
	marker := parts[len(parts)-1]
	if marker == "" {
		marker = "form"
	}
	return fmt.Sprintf("form[action*=%s]", marker)
}

func (r *Runner) discover(ctx context.Context, req *synthusers.RunRequest) ([]Flow, error) {
	t := req.Target
	base, err := url.Parse(t.StartURL)
	if err != nil || base.Host == "" {
		return nil, err
	}

	maxPages := r.opts.MaxPages
	if t.MaxPages > 0 && t.MaxPages < maxPages {
		maxPages = t.MaxPages
	}
	maxDepth := r.opts.MaxDepth
	if t.MaxDepth > 0 && t.MaxDepth < maxDepth {
		maxDepth = t.MaxDepth
	}

	visited := map[string]bool{synthusers.NormalizeURLKey(base.String()): true}
	queue := []struct {
		raw   string
		depth int
	}{{raw: base.String(), depth: 0}}

	var allForms []Form
	seenForms := map[string]bool{}

	pages := 0
	for len(queue) > 0 && pages < maxPages {
		if ctx.Err() != nil {
			break
		}
		item := queue[0]
		queue = queue[1:]

		page, err := req.Fetch.FetchPage(ctx, item.raw)
		if page == nil || err != nil || page.Err != nil || page.Status == 0 {
			continue
		}
		pages++

		if page.IsHTML() {
			forms := extractForms(page.Body, page.FinalURL)
			for _, f := range forms {
				key := f.Action + "|" + f.Method + "|" + f.URL
				if seenForms[key] {
					continue
				}
				if r.ignorePath(f.Action) {
					continue
				}
				seenForms[key] = true
				allForms = append(allForms, f)
			}

			if item.depth < maxDepth {
				final, perr := url.Parse(page.FinalURL)
				if perr != nil || final == nil {
					final = base
				}
				for _, link := range extractLinks(page.Body, final) {
					u, err := url.Parse(link)
					if err != nil {
						continue
					}
					if !sameHost(u.Host, base.Host) {
						continue
					}
					key := synthusers.NormalizeURLKey(link)
					if visited[key] {
						continue
					}
					visited[key] = true
					queue = append(queue, struct {
						raw   string
						depth int
					}{raw: link, depth: item.depth + 1})
				}
			}
		}
	}

	return inferFlows(allForms, r.opts.MaxFlows, r.opts.Credentials), nil
}

func (r *Runner) buildJourneys(t *synthusers.Target, flows []Flow) []synthusers.Journey {
	var out []synthusers.Journey
	for _, fl := range flows {
		if len(fl.Forms) == 0 {
			continue
		}
		f := fl.Forms[0]
		var steps []synthusers.Step

		steps = append(steps, synthusers.Step{Goto: f.URL})

		for _, in := range f.Inputs {
			steps = append(steps, synthusers.Step{
				Fill: &synthusers.FillStep{
					Selector: inputSelector(in),
					Value:    valueFor(in, fl.Kind, fl.Creds),
				},
			})
		}

		steps = append(steps, synthusers.Step{
			Submit: formSelector(f),
		})

		expect := &synthusers.ExpectStep{}
		switch fl.Kind {
		case "login", "signup":
			expect.Contains = "welcome"
		case "contact":
			expect.Contains = "thank"
		}
		if expect.Contains != "" || expect.NotContains != "" || expect.Regex != "" || expect.Status != 0 {
			steps = append(steps, synthusers.Step{Expect: expect})
		}

		out = append(out, synthusers.Journey{
			Name:  fl.Name,
			Steps: steps,
		})
	}
	return out
}

var _ synthusers.Runner = (*Runner)(nil)