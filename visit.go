package synthusers

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"sync"
)

// CheckPage runs all registered checkers over one fetched page and returns
// their combined findings. Runners call this for every page they load.
func (e *Engine) CheckPage(ctx context.Context, target *Target, page *FetchedPage, fetch Fetcher) []Finding {
	var out []Finding
	for _, c := range e.checkers {
		cc := &CheckContext{Ctx: ctx, Target: target, Page: page, Fetch: fetch}
		if rf, ok := fetch.(*runFetcher); ok {
			cc.ProbeCache = rf.probeCache
		}
		findings := c.Check(cc)
		for _, f := range findings {
			f.Source = c.Name()
		}
		out = append(out, findings...)
	}
	return out
}

// runTarget sends the target's visitors (Target.Visitors, distinct
// personas) to the site at once and returns one Run per visitor.
func (e *Engine) runTarget(ctx context.Context, t *Target, workerName string, force bool) []Run {
	defer e.watchIssues(ctx, t)()
	t = e.withTestPaths(ctx, t)
	if t.JS.Sample == 0 && e.cfg.JSSampleDefault > 0 {
		withDefault := *t
		withDefault.JS.Sample = e.cfg.JSSampleDefault
		t = &withDefault
	}
	personas := e.personas.pickN(t, t.Visitors, func(name string) {
		e.logger.Warn("target references unknown persona; ignoring", "target", t.ID, "persona", name)
	})
	// How many of the crowd sample pages in a real browser: default the
	// first visitor only (a crowd should not multiply browser load unless
	// asked to); SampleVisitors widens it, -1 means every visitor.
	jsVisitors := t.JS.SampleVisitors
	switch {
	case jsVisitors < 0:
		jsVisitors = len(personas)
	case jsVisitors == 0:
		jsVisitors = 1
	}
	if jsVisitors > len(personas) {
		jsVisitors = len(personas)
	}
	runs := make([]Run, len(personas))
	var wg sync.WaitGroup
	for i, p := range personas {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runs[i] = e.runVisit(ctx, t, p, workerName, i < jsVisitors)
		}()
	}
	wg.Wait()
	return runs
}

// runVisit performs one visitor's full visit: explorer crawl and/or
// journeys, plus optional JS-error sampling, feeding every finding through
// the issue pipeline.
func (e *Engine) runVisit(ctx context.Context, t *Target, persona Persona, workerName string, sampleJS bool) Run {
	mode := t.ModeOr(ModeBoth)
	started := e.cfg.Now()
	fetcher := e.fetcherFor(t, persona)
	fetcher.runID = e.live.newRunID(t.ID)
	e.live.emit(LiveEvent{Kind: LiveRunStart, RunID: fetcher.runID, TargetID: t.ID, Persona: persona.Name, Mode: mode, URL: t.StartURL})

	req := &RunRequest{
		Target:    t,
		Persona:   persona,
		Fetch:     fetcher,
		NoDelays:  e.cfg.DisableDelays,
		Logger:    e.logger,
		CheckPage: e.CheckPage,
	}

	var findings []Finding
	summary := RunSummary{Persona: persona.Name}
	var firstErr error
	var summaryErr string

	if mode == ModeExplorer || mode == ModeBoth {
		if r := e.explorerRunner; r != nil {
			f, s, err := r.Run(ctx, req)
			findings = append(findings, f...)
			summary.Pages += s.Pages
			summary.Requests += s.Requests
			summary.Visited = append(summary.Visited, s.Visited...)
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if s.Error != "" && summaryErr == "" {
				summaryErr = s.Error
			}
		}
	}
	if mode == ModeJourney || mode == ModeBoth {
		if r := e.journeyRunner; r != nil {
			f, s, err := r.Run(ctx, req)
			e.recordJourneys(t, fetcher.runID, persona.Name, f)
			findings = append(findings, f...)
			summary.Pages += s.Pages
			summary.Requests += s.Requests
			summary.Visited = append(summary.Visited, s.Visited...)
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if s.Error != "" && summaryErr == "" {
				summaryErr = s.Error
			}
		}
	}

	newIssues := e.pipeline(ctx, t, fetcher.runID, findings)
	e.resolveDeletedPaths(ctx, t, findings)

	// Load the always-checked pages plus a few visited ones in a real browser.
	if sampleJS && e.jsRunner != nil && (t.JS.Sample > 0 || len(t.JS.Always) > 0) && e.jsRunner.Healthy() {
		for _, u := range jsURLs(t, summary.Visited) {
			jsFindings, err := e.jsRunner.CheckURL(ctx, t, u, persona)
			e.recordJSCheck(t, fetcher.runID, persona.Name, u, jsFindings, err)
			if err != nil {
				e.logger.Warn("js check failed", "url", u, "err", err)
				continue
			}
			newIssues += e.pipeline(ctx, t, fetcher.runID, jsFindings)
		}
	}

	run := Run{
		TargetID:  t.ID,
		Mode:      mode,
		StartedAt: started,
		Duration:  Duration(e.cfg.Now().Sub(started)),
		Pages:     summary.Pages,
		Requests:  int(fetcher.requests.Load()),
		NewIssues: newIssues,
		Shard:     e.cfg.ShardIndex,
		Worker:    workerName,
		Persona:   persona.Name,
	}
	if firstErr != nil {
		run.Error = firstErr.Error()
	} else if summaryErr != "" {
		// Runners report recoverable failures (dead start URL, replay
		// aborted) in their summary — surface them on the run record too.
		run.Error = summaryErr
	}
	ended := run
	e.live.emit(LiveEvent{Kind: LiveRunEnd, RunID: fetcher.runID, TargetID: t.ID, Persona: persona.Name, Run: &ended})
	return run
}

// pipeline persists findings and resolves scopes that passed. Returns the
// number of newly created issues.
func (e *Engine) pipeline(ctx context.Context, t *Target, runID string, findings []Finding) int {
	var toResolve []string
	newIssues := 0
	for _, f := range findings {
		if f.URLKey == "" {
			f.URLKey = f.URL
		}
		if f.Pass {
			toResolve = append(toResolve, FingerprintOf(t.ID, f))
			continue
		}
		isNew, err := e.store.ReportFinding(ctx, t.ID, f)
		if err != nil {
			e.logger.Error("reporting finding", "err", err)
			continue
		}
		if isNew {
			newIssues++
			e.live.emit(LiveEvent{Kind: LiveIssue, RunID: runID, TargetID: t.ID, URL: f.URL,
				Severity: f.Severity, IssueType: f.Type, Summary: f.Summary})
			e.logger.Info("new issue",
				"target", t.ID, "type", f.Type, "severity", f.Severity,
				"url", f.URL, "summary", f.Summary)
		}
	}
	if len(toResolve) > 0 {
		if _, err := e.store.ResolveIssues(ctx, toResolve); err != nil {
			e.logger.Error("resolving issues", "err", err)
		}
	}
	return newIssues
}

// RunOnce performs a synchronous run of one target now (used by tests and
// the dashboard's "run now" button).
// Every visitor's run is saved; the first visitor's run is returned.
func (e *Engine) RunOnce(ctx context.Context, targetID string) (Run, error) {
	t, err := e.getTarget(ctx, targetID)
	if err != nil {
		if errors.Is(err, ErrTargetNotFound) {
			return Run{}, fmt.Errorf("unknown target %q", targetID)
		}
		return Run{}, err
	}
	if !t.Enabled {
		return Run{}, fmt.Errorf("target %q is disabled", targetID)
	}
	runs := e.runTarget(ctx, t, "manual", true)
	for i := range runs {
		if err := e.store.SaveRun(ctx, &runs[i]); err != nil {
			return runs[0], err
		}
	}
	return runs[0], nil
}

// sampleURLs picks up to n URLs pseudo-randomly from the visited list.
// jsURLs returns the pages to load in the browser: every js.always page,
// then a random js.sample of the visited pages not already among them.
func jsURLs(t *Target, visited []string) []string {
	var out []string
	seen := map[string]bool{}
	if base, err := url.Parse(t.StartURL); err == nil {
		for _, p := range t.JS.Always {
			u, err := base.Parse(p)
			if err != nil || seen[NormalizeURLKey(u.String())] { // AddTarget rejects unparsable entries
				continue
			}
			seen[NormalizeURLKey(u.String())] = true
			out = append(out, u.String())
		}
	}
	var rest []string
	for _, v := range visited {
		if !seen[NormalizeURLKey(v)] {
			rest = append(rest, v)
		}
	}
	return append(out, sampleURLs(rest, t.JS.Sample)...)
}

func sampleURLs(visited []string, n int) []string {
	if n <= 0 || len(visited) == 0 {
		return nil
	}
	visited = Uniq(visited)
	if len(visited) <= n {
		return visited
	}
	rand.Shuffle(len(visited), func(i, j int) { visited[i], visited[j] = visited[j], visited[i] })
	return visited[:n]
}
