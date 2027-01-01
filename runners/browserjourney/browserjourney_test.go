package browserjourney

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s-Himansh/synthusers"
)

// testFetch is a minimal PageFetcher for tests (cookie-aware GET/POST).
type testFetch struct {
	client *http.Client
}

func newTestFetch() *testFetch {
	jar, _ := cookiejar.New(nil)
	return &testFetch{client: &http.Client{Jar: jar}}
}

func (f *testFetch) FetchPage(ctx context.Context, raw string) (*synthusers.FetchedPage, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return &synthusers.FetchedPage{URL: raw, Err: err}, nil
	}
	defer resp.Body.Close()
	return &synthusers.FetchedPage{URL: raw, FinalURL: resp.Request.URL.String(), Status: resp.StatusCode}, nil
}

func (f *testFetch) Fetch(ctx context.Context, raw string) (*synthusers.FetchedPage, error) {
	return f.FetchPage(ctx, raw)
}

func (f *testFetch) SubmitForm(ctx context.Context, action, method string, values url.Values) (*synthusers.FetchedPage, error) {
	return nil, nil // unused by browser journeys
}

func (f *testFetch) Client() *http.Client { return f.client }

// loginSite is a demo site with a cookie-based login.
func loginSite(t *testing.T) *httptest.Server {
	t.Helper()
	var mut sync.Mutex
	sessions := map[string]bool{}
	cookie := func(w http.ResponseWriter, id string) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: id, Path: "/"})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<html><body><a href="/login">Login</a></body></html>`))
	})
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<html><head><title>Sign in</title></head><body>
<form action="/login" method="post">
<input type="hidden" name="csrf" value="tok" />
<input type="text" name="username" />
<input type="password" name="password" />
<button type="submit">Sign in</button>
</form></body></html>`))
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.FormValue("username") == "demo" && r.FormValue("password") == "hunter2" {
			id := "sid-1"
			mut.Lock()
			sessions[id] = true
			mut.Unlock()
			cookie(w, id)
			http.Redirect(w, r, "/account", http.StatusSeeOther)
			return
		}
		w.Write([]byte(`<html><body><p>Invalid credentials</p></body></html>`))
	})
	mux.HandleFunc("GET /account", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("sid")
		if err != nil || !sessions[c.Value] {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		w.Write([]byte(`<html><body><h1>Welcome back, demo user!</h1><a href="/logout">Sign out</a></body></html>`))
	})
	mux.HandleFunc("GET /logout", func(w http.ResponseWriter, r *http.Request) {
		mut.Lock()
		delete(sessions, "sid-1")
		mut.Unlock()
		w.Write([]byte(`<html><body>Signed out. <a href="/">Home</a></body></html>`))
	})
	return httptest.NewServer(mux)
}

func newRunner(t *testing.T) *Runner {
	t.Helper()
	r := New(Options{Wait: 2 * time.Second}) // failing steps wait this long
	if !r.Healthy() {
		t.Skip("no Chrome/Chromium available for browserjourney tests")
	}
	t.Cleanup(r.Close)
	return r
}

func runBrowserJourney(t *testing.T, base string, j synthusers.Journey) ([]synthusers.Finding, synthusers.RunSummary) {
	t.Helper()
	r := newRunner(t)
	target := &synthusers.Target{ID: "t", StartURL: base, Journeys: []synthusers.Journey{j}}
	req := &synthusers.RunRequest{
		Target:   target,
		Persona:  synthusers.Persona{Name: "test", ThinkMin: 0, ThinkMax: 0},
		Fetch:    newTestFetch(),
		NoDelays: true,
		Logger:   slog.Default(),
		CheckPage: func(ctx context.Context, target *synthusers.Target, page *synthusers.FetchedPage, fetch synthusers.Fetcher) []synthusers.Finding {
			return nil
		},
	}
	findings, summary, err := r.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return findings, summary
}

func journeyFailed(findings []synthusers.Finding) *synthusers.Finding {
	for i := range findings {
		if findings[i].Type == synthusers.TypeJourneyFail && !findings[i].Pass {
			return &findings[i]
		}
	}
	return nil
}

func journeyPassed(findings []synthusers.Finding) bool {
	for _, f := range findings {
		if f.Type == synthusers.TypeJourneyFail && f.Pass {
			return true
		}
	}
	return false
}

func TestBrowserJourneyLoginFlow(t *testing.T) {
	srv := loginSite(t)
	defer srv.Close()

	j := synthusers.Journey{Name: "login", Steps: []synthusers.Step{
		{Goto: "/login"},
		{Expect: &synthusers.ExpectStep{Contains: "Sign in"}},
		{Fill: &synthusers.FillStep{Selector: "input[name=username]", Value: "demo"}},
		{Fill: &synthusers.FillStep{Selector: "input[name=password]", Value: "hunter2"}},
		{Submit: "form[action=/login]"},
		{Expect: &synthusers.ExpectStep{Contains: "Welcome back"}},
		{Click: "a[href=/logout]"},
		{Expect: &synthusers.ExpectStep{Contains: "Signed out"}},
	}}
	findings, summary := runBrowserJourney(t, srv.URL, j)
	if journeyFailed(findings) != nil {
		t.Fatalf("journey should pass, got: %+v", journeyFailed(findings))
	}
	if !journeyPassed(findings) {
		t.Fatalf("missing pass finding: %+v", findings)
	}
	found := false
	for _, v := range summary.Visited {
		if strings.Contains(v, "/account") {
			found = true
		}
	}
	if !found {
		t.Fatalf("journey must have visited /account, visited: %v", summary.Visited)
	}
}

func TestBrowserJourneyBadPasswordFails(t *testing.T) {
	srv := loginSite(t)
	defer srv.Close()

	j := synthusers.Journey{Name: "wrong-password", Steps: []synthusers.Step{
		{Goto: "/login"},
		{Fill: &synthusers.FillStep{Selector: "input[name=username]", Value: "demo"}},
		{Fill: &synthusers.FillStep{Selector: "input[name=password]", Value: "letmein"}},
		{Submit: "form[action=/login]"},
		{Expect: &synthusers.ExpectStep{Contains: "Welcome back"}},
	}}
	findings, _ := runBrowserJourney(t, srv.URL, j)
	iss := journeyFailed(findings)
	if iss == nil || !strings.Contains(iss.Summary, "expectation unmet") {
		t.Fatalf("want journey_failed for bad password, got %+v", findings)
	}
	if !strings.Contains(iss.Detail, "wrong-password") || !strings.Contains(iss.Detail, "failed here") {
		t.Fatalf("failure detail must describe the journey: %q", iss.Detail)
	}
}

func TestBrowserJourneyMissingSelectorFails(t *testing.T) {
	srv := loginSite(t)
	defer srv.Close()

	j := synthusers.Journey{Name: "missing", Steps: []synthusers.Step{
		{Goto: "/login"},
		{Fill: &synthusers.FillStep{Selector: "input[name=doesnotexist]", Value: "x"}},
	}}
	findings, _ := runBrowserJourney(t, srv.URL, j)
	iss := journeyFailed(findings)
	if iss == nil || !strings.Contains(iss.Summary, "element not found") {
		t.Fatalf("want element-not-found failure, got %+v", iss)
	}
}

func TestCSSSelectorQuotesBareAttrValues(t *testing.T) {
	for in, want := range map[string]string{
		"form[action=/login]":                       `form[action="/login"]`,
		"a[href=/logout]":                           `a[href="/logout"]`,
		"form[action*=/login] input[name=username]": `form[action*="/login"] input[name="username"]`,
		`input[name="already"]`:                     `input[name="already"]`,
		"button[disabled]":                          "button[disabled]",
		"#id.cls":                                   "#id.cls",
	} {
		if got := cssSelector(in); got != want {
			t.Errorf("cssSelector(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBrowserJourneyInsecureSkipVerifyIsPerTarget(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<html><body>self-signed ok</body></html>`))
	}))
	defer srv.Close()
	j := synthusers.Journey{Name: "tls", Steps: []synthusers.Step{
		{Goto: "/"},
		{Expect: &synthusers.ExpectStep{Contains: "self-signed ok"}},
	}}
	for _, insecure := range []bool{true, false} {
		r := newRunner(t)
		req := &synthusers.RunRequest{
			Target:   &synthusers.Target{ID: "t", StartURL: srv.URL, InsecureSkipVerify: insecure, Journeys: []synthusers.Journey{j}},
			Persona:  synthusers.Persona{Name: "test"},
			Fetch:    newTestFetch(),
			NoDelays: true,
			Logger:   slog.Default(),
		}
		findings, _, err := r.Run(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if failed := journeyFailed(findings) != nil; failed == insecure {
			t.Errorf("insecure_skip_verify=%v: journey failed=%v, findings %+v", insecure, failed, findings)
		}
	}
}

func TestBrowserStatusStates(t *testing.T) {
	r := New(Options{ExecPath: "/nonexistent/chrome-binary-xyz"})
	defer r.Close()
	if st := r.BrowserStatus(); st.State != "starting" && st.State != "unavailable" {
		t.Fatalf("first status = %+v, want starting (or unavailable if the probe already ended)", st)
	}
	r.Healthy() // wait for the probe the status call started
	if st := r.BrowserStatus(); st.State != "unavailable" || st.Reason == "" {
		t.Fatalf("status with missing binary = %+v, want unavailable with a reason", st)
	}

	ok := newRunner(t) // skips without Chrome
	if st := ok.BrowserStatus(); st.State != "ready" || st.Backend == "" {
		t.Fatalf("status with Chrome = %+v, want ready", st)
	}
}
