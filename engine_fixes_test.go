package synthusers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// ---- Fix #4: pickN must return distinct personas and skip unknown names ----

func TestPickNDistinctPersonas(t *testing.T) {
	pool := newPersonaPool(nil)
	warned := []string{}
	tgt := &Target{ID: "t", Personas: []string{"ghost-one", "ghost-two", "chrome-linux", "chrome-linux", "iphone-safari"}}

	got := pool.pickN(tgt, 10, func(name string) { warned = append(warned, name) })

	// Regression: unknown names used to map to the fallback persona, so two
	// unknown names yielded two visitors sharing one persona and cookie jar.
	if len(warned) != 2 || warned[0] != "ghost-one" || warned[1] != "ghost-two" {
		t.Fatalf("unknown personas must be warned once each, got %v", warned)
	}
	names := map[string]int{}
	for _, p := range got {
		names[p.Name]++
	}
	if len(got) != 2 { // only the two valid registry names remain
		t.Fatalf("got %d personas, want 2 (%v)", len(got), got)
	}
	for name, n := range names {
		if n != 1 {
			t.Fatalf("persona %q appears %d times: duplicates break cookie-jar isolation", name, n)
		}
	}
	if names["chrome-linux"] != 1 || names["iphone-safari"] != 1 {
		t.Fatalf("unexpected persona set: %v", names)
	}

	// All-unknown list falls back to exactly one persona, not several copies.
	unknown := &Target{ID: "t", Personas: []string{"ghost-one", "ghost-two"}}
	got = pool.pickN(unknown, 5, nil)
	if len(got) != 1 || got[0].Name != pool.fallback.Name {
		t.Fatalf("want single fallback persona, got %+v", got)
	}
}

// ---- Fix #5: engine loads one target without listing everything ----

// fakeStore implements Store without GetTarget, so the engine must fall back
// to ListTargets.
type fakeStore struct {
	Store
	targets map[string]Target
}

func (f *fakeStore) UpsertTarget(_ context.Context, t Target) error { f.targets[t.ID] = t; return nil }
func (f *fakeStore) DeleteTarget(_ context.Context, id string) error {
	delete(f.targets, id)
	return nil
}
func (f *fakeStore) ListTargets(_ context.Context) ([]Target, error) {
	out := make([]Target, 0, len(f.targets))
	for _, t := range f.targets {
		out = append(out, t)
	}
	return out, nil
}
func (f *fakeStore) SaveRun(_ context.Context, r *Run) error { return nil }
func (f *fakeStore) ListRuns(_ context.Context, _ string, _ int) ([]Run, error) {
	return nil, nil
}
func (f *fakeStore) ReportFinding(_ context.Context, _ string, _ Finding) (bool, error) {
	return true, nil
}
func (f *fakeStore) ResolveIssues(_ context.Context, _ []string) (int, error) { return 0, nil }
func (f *fakeStore) ListIssues(_ context.Context, _ IssueFilter) ([]Issue, error) {
	return nil, nil
}
func (f *fakeStore) Stats(_ context.Context) (Stats, error) { return Stats{}, nil }
func (f *fakeStore) Close() error                           { return nil }

func TestEngineGetTargetFallback(t *testing.T) {
	ctx := context.Background()
	e := New(Config{}, &fakeStore{targets: map[string]Target{}})
	_ = e.AddTarget(Target{ID: "shop", Name: "Shop", StartURL: "https://shop.test/", Enabled: true})

	tGot, err := e.getTarget(ctx, "shop")
	if err != nil || tGot == nil || tGot.ID != "shop" {
		t.Fatalf("fallback getTarget: %+v %v", tGot, err)
	}
	if _, err := e.getTarget(ctx, "nope"); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("want ErrTargetNotFound, got %v", err)
	}

	// Stores implementing GetTarget take the fast path (MemoryStore does).
	e2 := New(Config{}, NewMemoryStore())
	_ = e2.AddTarget(Target{ID: "shop", Name: "Shop", StartURL: "https://shop.test/", Enabled: true})
	tGot, err = e2.getTarget(ctx, "shop")
	if err != nil || tGot == nil || tGot.ID != "shop" {
		t.Fatalf("fast-path getTarget: %+v %v", tGot, err)
	}
}

// ---- Fix #2: runner summary errors must surface on the run record ----

type failingRunner struct{}

func (failingRunner) Run(_ context.Context, _ *RunRequest) ([]Finding, RunSummary, error) {
	return nil, RunSummary{Persona: "test", Error: "explorer could not fetch the start URL"}, nil
}

func TestRunErrorSurfacesSummaryError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	e := New(Config{DisableDelays: true}, NewMemoryStore())
	e.SetRunner(ModeExplorer, failingRunner{})
	_ = e.AddTarget(Target{ID: "shop", Name: "Shop", StartURL: srv.URL + "/", Enabled: true})

	run, err := e.RunOnce(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	// Regression: runners return recoverable failures via RunSummary.Error;
	// runVisit used to drop it, leaving Run.Error empty.
	if run.Error != "explorer could not fetch the start URL" {
		t.Fatalf("run.Error = %q, want the runner's summary error", run.Error)
	}
}

// ---- Fix #6: GET form submission must keep multi-value fields ----

func TestSubmitFormGetKeepsMultiValues(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body>ok</body></html>`))
	}))
	defer srv.Close()

	e := New(Config{}, NewMemoryStore())
	tgt := &Target{ID: "shop", StartURL: srv.URL + "/", Enabled: true}
	f := e.NewFetcher(tgt, Persona{Name: "test"}).(*runFetcher)

	_, err := f.SubmitForm(context.Background(), srv.URL+"/search", "GET", url.Values{
		"tag": {"go", "monitoring"}, // multi-select style: two values, one field
		"q":   {"synth"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Regression: q.Set kept only the last value of repeated fields.
	if tags := gotQuery["tag"]; len(tags) != 2 || tags[0] != "go" || tags[1] != "monitoring" {
		t.Fatalf("multi-value field lost: %v", gotQuery)
	}
	if gotQuery.Get("q") != "synth" {
		t.Fatalf("scalar field wrong: %v", gotQuery)
	}
}

// ---- Fix #6b: Target.RateLimit reaches the limiting transport ----

func TestWithRPSOverride(t *testing.T) {
	// Default limiter pace is 2 rps (500 ms between requests to one host);
	// a per-request override of 1000 rps must effectively remove the wait.
	lim := newRateLimiter(2)
	rt := &limitingTransport{base: stubTransport{}, limiter: lim}

	start := time.Now()
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequestWithContext(WithRPS(context.Background(), 1000), "GET", "http://slow.test/x", nil)
		if _, err := rt.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("override ignored: 3 requests took %s", d)
	}

	// Without the override, the same limiter enforces its 500 ms pace.
	lim2 := newRateLimiter(2)
	rt2 := &limitingTransport{base: stubTransport{}, limiter: lim2}
	start = time.Now()
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequestWithContext(context.Background(), "GET", "http://slow.test/x", nil)
		if _, err := rt2.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d < 400*time.Millisecond {
		t.Fatalf("rate limit not enforced: 2 requests took %s", d)
	}
}

type stubTransport struct{}

func (stubTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
}

// Target.RateLimit must actually pace the fetcher: at 1 rps the second
// request to the same host waits ~1 s (the engine default of 2 rps would
// let it through in ~500 ms).
func TestTargetRateLimitPacesRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	e := New(Config{DisableDelays: true}, NewMemoryStore())
	tgt := &Target{ID: "shop", StartURL: srv.URL + "/", Enabled: true, RateLimit: 1}
	f := e.NewFetcher(tgt, Persona{Name: "test"})

	start := time.Now()
	for i := 0; i < 2; i++ {
		page, err := f.FetchPage(context.Background(), srv.URL+"/p")
		if err != nil || page == nil || page.Status != 200 {
			t.Fatalf("fetch %d: page=%v err=%v", i, page, err)
		}
	}
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Fatalf("target rate_limit ignored: 2 requests took %s, want >= 1s pacing", d)
	}
}
