package synthusers

import (
	"context"
	"testing"
)

// browserJourneyStub reports one passing and one failing journey, as a
// real-browser runner would.
type browserJourneyStub struct{}

func (browserJourneyStub) BrowserStatus() BrowserStatus {
	return BrowserStatus{State: "ready", Backend: "remote http://chrome:9222"}
}

func (browserJourneyStub) Run(_ context.Context, req *RunRequest) ([]Finding, RunSummary, error) {
	return []Finding{
		{Type: TypeJourneyFail, URL: req.Target.StartURL, URLKey: "browserjourney:login", Pass: true},
		{Type: TypeJourneyFail, Severity: SevCritical, URL: req.Target.StartURL, URLKey: "browserjourney:checkout",
			Summary: "browser journey \"checkout\" failed at step 2"},
		{Type: "broken_link", URL: req.Target.StartURL + "x"}, // not a journey verdict
	}, RunSummary{}, nil
}

// jsErrorStub finds one JS error on every page it loads.
type jsErrorStub struct{}

func (jsErrorStub) Healthy() bool { return true }
func (jsErrorStub) CheckURL(_ context.Context, _ *Target, u string, _ Persona) ([]Finding, error) {
	return []Finding{{Type: TypeJSError, Severity: SevCritical, URL: u, Summary: "uncaught TypeError"}}, nil
}

func TestBrowserReportAndLiveEvents(t *testing.T) {
	srv := jsSamplingSite(t)
	defer srv.Close()

	e := New(Config{DisableDelays: true}, NewMemoryStore())
	e.SetRunner(ModeExplorer, explorerStub{})
	e.SetRunner(ModeJourney, browserJourneyStub{})
	e.UseJS(jsErrorStub{})
	_ = e.AddTarget(Target{ID: "shop", StartURL: srv.URL + "/", Mode: ModeBoth, Enabled: true, JS: JSOptions{Sample: 1}})

	_, live, cancel := e.SubscribeLive()
	defer cancel()
	if _, err := e.RunOnce(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}

	rep := e.Browser()
	j := rep.Journeys
	if !j.Enabled || !j.RealBrowser || j.Status == nil || j.Status.State != "ready" {
		t.Fatalf("journeys part: %+v", j)
	}
	if j.Total != 2 || j.Failed != 1 || len(j.Recent) != 2 {
		t.Fatalf("journeys: total=%d failed=%d recent=%d, want 2/1/2", j.Total, j.Failed, len(j.Recent))
	}
	if j.Recent[0].Name != "checkout" || !j.Recent[0].Failed || j.Recent[1].Name != "login" || j.Recent[1].Failed {
		t.Fatalf("journey results (newest first): %+v", j.Recent)
	}
	js := rep.JS
	if !js.Enabled || js.Status != nil || js.Total != 1 || js.Failed != 1 || js.Recent[0].Errors != 1 {
		t.Fatalf("js part: %+v", js) // jsErrorStub is not a BrowserComponent: no status
	}

	kinds := map[string]int{}
	for done := false; !done; {
		ev := <-live
		kinds[ev.Kind]++
		if (ev.Kind == LiveJourney || ev.Kind == LiveJSCheck) && !ev.Browser {
			t.Errorf("%s event not marked as browser: %+v", ev.Kind, ev)
		}
		done = ev.Kind == LiveRunEnd
	}
	if kinds[LiveJourney] != 2 || kinds[LiveJSCheck] != 1 {
		t.Fatalf("live events: %v, want 2 journey + 1 js_check", kinds)
	}
}

func TestBrowserReportHTTPJourneys(t *testing.T) {
	e := New(Config{}, NewMemoryStore())
	e.SetRunner(ModeJourney, explorerStub{}) // any non-browser runner
	rep := e.Browser()
	if !rep.Journeys.Enabled || rep.Journeys.RealBrowser || rep.Journeys.Status != nil || rep.JS.Enabled {
		t.Fatalf("HTTP-only engine report: %+v", rep)
	}
}
