package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/s-Himansh/synthusers"
)

func testEngine(t *testing.T) *synthusers.Engine {
	t.Helper()
	eng := synthusers.New(synthusers.Config{DisableDelays: true, RateLimit: 500, Interval: time.Hour},
		synthusers.NewMemoryStore())
	eng.SetRunner("explorer", nopRunner{})
	ctx := context.Background()
	if err := eng.AddTarget(synthusers.Target{ID: "shop", Name: "Shop", StartURL: "https://shop.test/", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Seed one issue and one run through the store.
	_, err := eng.Store().ReportFinding(ctx, "shop", synthusers.Finding{
		Type: synthusers.TypeBrokenAsset, Severity: synthusers.SevWarning,
		URL: "https://shop.test/logo.png", Summary: "broken logo (404)",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Store().SaveRun(ctx, &synthusers.Run{
		TargetID: "shop", Mode: "explorer", StartedAt: time.Now(),
		Pages: 3, Requests: 12, Persona: "chrome-windows",
	}); err != nil {
		t.Fatal(err)
	}
	return eng
}

type nopRunner struct{}

func (nopRunner) Run(ctx context.Context, req *synthusers.RunRequest) ([]synthusers.Finding, synthusers.RunSummary, error) {
	return nil, synthusers.RunSummary{}, nil
}

func get(t *testing.T, h http.Handler, path string) (*http.Response, []byte) {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf strings.Builder
	buf2 := make([]byte, 4096)
	for {
		n, e := resp.Body.Read(buf2)
		buf.Write(buf2[:n])
		if e != nil {
			break
		}
	}
	return resp, []byte(buf.String())
}

func TestDashboardEndpoints(t *testing.T) {
	eng := testEngine(t)
	h := Handler(eng)
	ctx := context.Background()

	// Health.
	resp, body := get(t, h, "/healthz")
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"status": "ok"`) && !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("healthz: %d %s", resp.StatusCode, body)
	}

	// UI page.
	resp, body = get(t, h, "/")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "Synth Users") {
		t.Fatalf("index: %d (len %d)", resp.StatusCode, len(body))
	}
	if strings.Contains(string(body), "<script src=") {
		t.Fatal("UI must not reference external assets")
	}

	// Embedded fonts the page's @font-face rules load.
	for _, f := range []string{"Geist-Variable.woff2", "GeistMono-Variable.woff2"} {
		resp, body = get(t, h, "/static/fonts/"+f)
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "font/woff2" || len(body) < 10000 {
			t.Fatalf("font %s: %d %q (%d bytes)", f, resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
		}
	}

	// Browser report: the UI reads both parts by name.
	resp, body = get(t, h, "/api/browser")
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"js"`) || !strings.Contains(string(body), `"journeys"`) {
		t.Fatalf("browser: %d %s", resp.StatusCode, body)
	}

	// Stats.
	resp, body = get(t, h, "/api/stats")
	if resp.StatusCode != 200 {
		t.Fatalf("stats: %d", resp.StatusCode)
	}
	var stats synthusers.Stats
	if err := json.Unmarshal(body, &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Targets != 1 || stats.OpenIssues != 1 {
		t.Fatalf("stats = %+v", stats)
	}

	// Issues filter.
	_, body = get(t, h, "/api/issues?status=open&severity=warning")
	var issues []synthusers.Issue
	if err := json.Unmarshal(body, &issues); err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Type != synthusers.TypeBrokenAsset {
		t.Fatalf("issues = %+v", issues)
	}

	// Runs.
	_, body = get(t, h, "/api/runs?limit=10")
	var runs []synthusers.Run
	if err := json.Unmarshal(body, &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Pages != 3 {
		t.Fatalf("runs = %+v", runs)
	}

	// Add target via API.
	srv := httptest.NewServer(h)
	defer srv.Close()
	addBody := `{"start_url":"https://blog.test/","name":"Blog","mode":"explorer","interval":"10m"}`
	resp2, err := http.Post(srv.URL+"/api/targets", "application/json", strings.NewReader(addBody))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Fatalf("add target: %d", resp2.StatusCode)
	}
	targets, _ := eng.Targets()
	if len(targets) != 2 {
		t.Fatalf("targets = %d, want 2", len(targets))
	}
	for _, tgt := range targets {
		if tgt.ID == "blog-test" && tgt.Interval.Std() != 10*time.Minute {
			t.Fatalf("blog target interval = %v", tgt.Interval)
		}
	}

	// Invalid URL rejected.
	badResp, err := http.Post(srv.URL+"/api/targets", "application/json", strings.NewReader(`{"start_url":"notaurl"}`))
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != 400 {
		t.Fatalf("bad url must 400, got %d", badResp.StatusCode)
	}

	// Delete target.
	delReq, _ := http.NewRequest("DELETE", srv.URL+"/api/targets/blog-test", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != 200 {
		t.Fatalf("delete: %d", delResp.StatusCode)
	}
	targets, _ = eng.Targets()
	if len(targets) != 1 {
		t.Fatalf("after delete targets = %d, want 1", len(targets))
	}

	// Resolve issue.
	issues, _ = eng.Store().ListIssues(ctx, synthusers.IssueFilter{Status: synthusers.StatusOpen})
	resResp, err := http.Post(fmt.Sprintf("%s/api/issues/%s/resolve", srv.URL, issues[0].Fingerprint), "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resResp.Body.Close()
	open, _ := eng.Store().ListIssues(ctx, synthusers.IssueFilter{Status: synthusers.StatusOpen})
	if len(open) != 0 {
		t.Fatalf("issue not resolved, %d still open", len(open))
	}

	// Unknown API route → 404 (not the SPA).
	resp, _ = get(t, h, "/api/nope")
	if resp.StatusCode != 404 {
		t.Fatalf("unknown api route must 404, got %d", resp.StatusCode)
	}
}

func TestLiveStream(t *testing.T) {
	eng := testEngine(t)
	srv := httptest.NewServer(Handler(eng))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/live", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type %q", ct)
	}
	// Run after connecting: the events must arrive over the open stream.
	go eng.RunOnce(context.Background(), "shop")

	sc := bufio.NewScanner(resp.Body)
	var kinds []string
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev synthusers.LiveEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad event %q: %v", line, err)
		}
		kinds = append(kinds, ev.Kind)
		if ev.Kind == synthusers.LiveRunEnd {
			break
		}
	}
	if len(kinds) < 2 || kinds[0] != synthusers.LiveRunStart || kinds[len(kinds)-1] != synthusers.LiveRunEnd {
		t.Fatalf("stream kinds = %v (scan err %v)", kinds, sc.Err())
	}
}

func TestTargetsHideSecrets(t *testing.T) {
	eng := testEngine(t)
	if err := eng.AddTarget(synthusers.Target{
		ID: "secret", StartURL: "https://secret.test/",
		Headers: map[string]string{"Authorization": "Bearer s3cret"},
		Journeys: []synthusers.Journey{{Name: "login", Steps: []synthusers.Step{
			{Goto: "/login"},
			{Fill: &synthusers.FillStep{Selector: "[name=password]", Value: "s3cret"}},
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, Handler(eng), "/api/targets")
	if strings.Contains(string(body), "s3cret") {
		t.Errorf("response contains a secret:\n%s", body)
	}
	for _, want := range []string{"Authorization", "[name=password]", "/login"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("response lost %q", want)
		}
	}

	// The saved target must keep its values, or visits would stop logging in.
	targets, err := eng.Targets()
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		if tg.ID == "secret" && (tg.Headers["Authorization"] != "Bearer s3cret" || tg.Journeys[0].Steps[1].Fill.Value != "s3cret") {
			t.Errorf("reading the API changed the saved target: %+v", tg)
		}
	}
}

func TestOtherWebsitesCannotChangeAnything(t *testing.T) {
	h := Handler(testEngine(t), "dash.test")
	for _, c := range []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"another website", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.test"}, http.StatusForbidden},
		{"another website, plain http", map[string]string{"Origin": "http://evil.test"}, http.StatusForbidden},
		{"the dashboard", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://dash.test"}, http.StatusOK},
		{"the dashboard, plain http", map[string]string{"Origin": "http://dash.test"}, http.StatusOK},
		{"a script", nil, http.StatusOK},
	} {
		req := httptest.NewRequest("POST", "http://dash.test/api/targets", strings.NewReader(`{"start_url":"https://new.test/"}`))
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: status %d, want %d", c.name, rec.Code, c.want)
		}
		if c.want == http.StatusForbidden && !strings.Contains(rec.Body.String(), `"error"`) {
			t.Errorf("%s: no JSON error in %q", c.name, rec.Body)
		}
	}
}

// DNS rebinding: a website points its own name at this machine, so the browser
// treats the dashboard as part of that website.
func TestUnknownHostsRefused(t *testing.T) {
	h := Handler(testEngine(t), "dash.test")
	for host, want := range map[string]int{
		"localhost:8080":           http.StatusOK,
		"LOCALHOST":                http.StatusOK,
		"127.0.0.1:8080":           http.StatusOK,
		"192.168.1.20:8080":        http.StatusOK,
		"[::1]:8080":               http.StatusOK,
		"[::1]":                    http.StatusOK,
		"dash.test":                http.StatusOK,
		"Dash.test:8443":           http.StatusOK,
		"evil.test:8080":           http.StatusForbidden,
		"localhost.evil.test":      http.StatusForbidden,
		"127.0.0.1.evil.test:8080": http.StatusForbidden,
		"sub.dash.test":            http.StatusForbidden,
		"dash.test.evil.test":      http.StatusForbidden,
		"":                         http.StatusForbidden,
	} {
		for _, path := range []string{"/", "/api/targets", "/healthz"} {
			req := httptest.NewRequest("GET", path, nil)
			req.Host = host
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			want := want
			if path == "/healthz" {
				want = http.StatusOK // says nothing worth hiding, and monitors use any name
			}
			if rec.Code != want {
				t.Errorf("%s with host %q: status %d, want %d", path, host, rec.Code, want)
			}
		}
	}
}
