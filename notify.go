package synthusers

import (
	"context"
	"time"
)

// Notifier is told, after each visit of a site, which issues opened (new or
// back after being resolved) and which were resolved meanwhile. It must not
// block. See the alerts package.
type Notifier interface {
	Notify(t *Target, opened, resolved []Issue)
}

// UseNotifier registers the optional notifier. Call it before Start.
func (e *Engine) UseNotifier(n Notifier) *Engine {
	e.notifier = n
	return e
}

// watchIssues snapshots the target's open issues; the returned func compares
// them with the state after the visit and notifies about the difference.
func (e *Engine) watchIssues(ctx context.Context, t *Target) func() {
	if e.notifier == nil {
		return func() {}
	}
	before, err := e.openIssues(ctx, t.ID)
	if err != nil {
		e.logger.Error("alerts skipped for this visit", "target", t.ID, "err", err)
		return func() {}
	}
	return func() {
		// The visit may have used up its time budget; the comparison still has to run.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		after, err := e.openIssues(ctx, t.ID)
		if err != nil {
			e.logger.Error("alerts skipped for this visit", "target", t.ID, "err", err)
			return
		}
		opened, resolved := missingFrom(before, after), missingFrom(after, before)
		if len(opened)+len(resolved) > 0 {
			e.notifier.Notify(t, opened, resolved)
		}
	}
}

// shortcut: compares at most 10000 open issues per site; page through them if a site ever has more.
func (e *Engine) openIssues(ctx context.Context, targetID string) ([]Issue, error) {
	return e.store.ListIssues(ctx, IssueFilter{Status: StatusOpen, TargetID: targetID, Limit: 10000})
}

// missingFrom returns the issues of list that are not in base.
func missingFrom(base, list []Issue) []Issue {
	have := make(map[string]bool, len(base))
	for _, i := range base {
		have[i.Fingerprint] = true
	}
	var out []Issue
	for _, i := range list {
		if !have[i.Fingerprint] {
			out = append(out, i)
		}
	}
	return out
}
