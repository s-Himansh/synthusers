package synthusers

import (
	"strings"
	"sync"
	"time"
)

// BrowserStatus describes a component that drives a real browser.
type BrowserStatus struct {
	State   string `json:"state"`             // "starting" | "ready" | "unavailable"
	Backend string `json:"backend,omitempty"` // e.g. "remote http://chrome:9222"
	Reason  string `json:"reason,omitempty"`  // why it is unavailable
}

// BrowserComponent is implemented by runners and JS checkers that drive a
// real browser (browserjourney, jserror), so the dashboard can show whether
// that browser is actually up.
type BrowserComponent interface {
	BrowserStatus() BrowserStatus
}

// BrowserResult is one journey replay or JS page check.
type BrowserResult struct {
	At       time.Time `json:"at"`
	TargetID string    `json:"target_id"`
	Persona  string    `json:"persona,omitempty"`
	Name     string    `json:"name,omitempty"` // journey name
	URL      string    `json:"url,omitempty"`
	Failed   bool      `json:"failed,omitempty"`
	Errors   int       `json:"errors,omitempty"`  // JS errors found on the page
	Summary  string    `json:"summary,omitempty"` // first problem, or why the check could not run
}

// BrowserPart reports one kind of browser work since the engine started.
type BrowserPart struct {
	Enabled     bool            `json:"enabled"`
	RealBrowser bool            `json:"real_browser"`     // false: journeys run over plain HTTP
	Status      *BrowserStatus  `json:"status,omitempty"` // nil when no browser is involved
	Total       int             `json:"total"`
	Failed      int             `json:"failed"`
	Recent      []BrowserResult `json:"recent"` // newest first
}

// BrowserReport answers "are the browser checks actually running?".
type BrowserReport struct {
	JS       BrowserPart `json:"js"`
	Journeys BrowserPart `json:"journeys"`
}

const browserRecent = 20 // results kept per kind

// browserLog keeps recent browser results in memory (reset on restart).
type browserLog struct {
	mu                sync.Mutex
	js                []BrowserResult
	journeys          []BrowserResult
	jsTotal, jsFailed int
	jTotal, jFailed   int
}

func pushRecent(list []BrowserResult, r BrowserResult) []BrowserResult {
	list = append([]BrowserResult{r}, list...)
	if len(list) > browserRecent {
		list = list[:browserRecent]
	}
	return list
}

// recordJourneys logs and streams every journey verdict among a runner's findings.
func (e *Engine) recordJourneys(t *Target, runID, persona string, findings []Finding) {
	_, browser := e.journeyRunner.(BrowserComponent)
	for _, f := range findings {
		if f.Type != TypeJourneyFail {
			continue
		}
		// shortcut: journey runners key verdicts as "<runner>:<journey name>"; add a Finding field if that changes.
		_, name, _ := strings.Cut(f.URLKey, ":")
		r := BrowserResult{At: e.cfg.Now(), TargetID: t.ID, Persona: persona, Name: name, URL: f.URL, Failed: !f.Pass}
		if !f.Pass {
			r.Summary = f.Summary
		}
		e.browser.mu.Lock()
		e.browser.journeys = pushRecent(e.browser.journeys, r)
		e.browser.jTotal++
		if r.Failed {
			e.browser.jFailed++
		}
		e.browser.mu.Unlock()
		e.live.emit(LiveEvent{Kind: LiveJourney, RunID: runID, TargetID: t.ID, Persona: persona,
			URL: f.URL, Name: name, Failed: r.Failed, Browser: browser, Summary: r.Summary})
	}
}

// recordJSCheck logs and streams one JS page check; err means it could not run.
func (e *Engine) recordJSCheck(t *Target, runID, persona, pageURL string, findings []Finding, err error) {
	r := BrowserResult{At: e.cfg.Now(), TargetID: t.ID, Persona: persona, URL: pageURL}
	if err != nil {
		r.Failed, r.Summary = true, "could not check: "+err.Error()
	}
	for _, f := range findings {
		if !f.Pass {
			if r.Errors == 0 {
				r.Summary = f.Summary
			}
			r.Errors++
		}
	}
	r.Failed = r.Failed || r.Errors > 0
	e.browser.mu.Lock()
	e.browser.js = pushRecent(e.browser.js, r)
	e.browser.jsTotal++
	if r.Failed {
		e.browser.jsFailed++
	}
	e.browser.mu.Unlock()
	e.live.emit(LiveEvent{Kind: LiveJSCheck, RunID: runID, TargetID: t.ID, Persona: persona,
		URL: pageURL, Failed: r.Failed, Browser: true, Count: r.Errors, Summary: r.Summary})
}

// Browser reports whether the real-browser checks are configured, whether
// their browser is up, and what they did recently.
func (e *Engine) Browser() BrowserReport {
	var rep BrowserReport
	if e.jsRunner != nil {
		rep.JS.Enabled, rep.JS.RealBrowser = true, true
		if bc, ok := e.jsRunner.(BrowserComponent); ok {
			st := bc.BrowserStatus()
			rep.JS.Status = &st
		}
	}
	if e.journeyRunner != nil {
		rep.Journeys.Enabled = true
		if bc, ok := e.journeyRunner.(BrowserComponent); ok {
			st := bc.BrowserStatus()
			rep.Journeys.RealBrowser, rep.Journeys.Status = true, &st
		}
	}
	e.browser.mu.Lock()
	defer e.browser.mu.Unlock()
	rep.JS.Total, rep.JS.Failed = e.browser.jsTotal, e.browser.jsFailed
	rep.JS.Recent = append([]BrowserResult{}, e.browser.js...)
	rep.Journeys.Total, rep.Journeys.Failed = e.browser.jTotal, e.browser.jFailed
	rep.Journeys.Recent = append([]BrowserResult{}, e.browser.journeys...)
	return rep
}
