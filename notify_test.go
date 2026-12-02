package synthusers

import (
	"context"
	"fmt"
	"testing"
)

// toggleRunner reports the same check as failing or passing.
type toggleRunner struct{ broken bool }

func (r *toggleRunner) Run(_ context.Context, req *RunRequest) ([]Finding, RunSummary, error) {
	return []Finding{{Type: TypeJourneyFail, Severity: SevCritical, URL: req.Target.StartURL,
		URLKey: "journey:checkout", Summary: "checkout failed", Pass: !r.broken}}, RunSummary{}, nil
}

type recordingNotifier struct{ got []string }

func (n *recordingNotifier) Notify(t *Target, opened, resolved []Issue) {
	for _, i := range append(opened, resolved...) {
		if i.Summary != "checkout failed" {
			panic("issue details missing: " + i.Summary)
		}
	}
	n.got = append(n.got, fmt.Sprintf("%s +%d -%d", t.ID, len(opened), len(resolved)))
}

func TestNotifierOpenResolveReopen(t *testing.T) {
	r, n := &toggleRunner{}, &recordingNotifier{}
	e := New(Config{DisableDelays: true}, NewMemoryStore())
	e.SetRunner(ModeJourney, r).UseNotifier(n)
	if err := e.AddTarget(Target{ID: "shop", StartURL: "https://shop.example/", Mode: ModeJourney, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, broken := range []bool{false, true, true, false, false, true} {
		r.broken = broken
		if _, err := e.RunOnce(context.Background(), "shop"); err != nil {
			t.Fatal(err)
		}
	}
	// Opened, still broken (silent), fixed, still fine (silent), broken again.
	if want := "[shop +1 -0 shop +0 -1 shop +1 -0]"; fmt.Sprint(n.got) != want {
		t.Fatalf("notifications = %v, want %s", n.got, want)
	}
}
