package autoflow

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/checks"
	"github.com/s-Himansh/synthusers/runners/browserjourney"
	"github.com/s-Himansh/synthusers/runners/journey"
)

func testEngine(t *testing.T, start string, opts Options, manual ...synthusers.Journey) *synthusers.Engine {
	t.Helper()
	e := synthusers.New(synthusers.Config{DisableDelays: true, RateLimit: 10000}, synthusers.NewMemoryStore())
	e.SetRunner("journey", New(opts, journey.New()))
	e.Use(checks.Assets(checks.AssetsOptions{}))
	if err := e.AddTarget(synthusers.Target{ID: "shop", Enabled: true, StartURL: start, Mode: synthusers.ModeJourney, Journeys: manual}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func visit(t *testing.T, e *synthusers.Engine) synthusers.Run {
	t.Helper()
	run, err := e.RunOnce(t.Context(), "shop")
	if err != nil || run.Error != "" {
		t.Fatalf("visit: %+v, %v", run, err)
	}
	return run
}

func TestDiscoveryOnlyPreservesManualJourneys(t *testing.T) {
	var crawled, manual, submitted atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<a href="/forms">forms</a>`)
	})
	mux.HandleFunc("GET /forms", func(w http.ResponseWriter, r *http.Request) {
		crawled.Add(1)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<form action="/login" method="post"><input name="username"></form>
            <form action="/search"><input name="q"></form>`)
	})
	mux.HandleFunc("/manual", func(w http.ResponseWriter, r *http.Request) { manual.Add(1) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { submitted.Add(1) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	e := testEngine(t, srv.URL, Options{Enabled: true}, synthusers.Journey{Name: "manual", Steps: []synthusers.Step{{Goto: "/manual"}}})
	run := visit(t, e)
	if crawled.Load() != 1 || manual.Load() != 1 || submitted.Load() != 0 || run.Requests != 3 {
		t.Fatalf("discovery=%d manual=%d submissions=%d requests=%d", crawled.Load(), manual.Load(), submitted.Load(), run.Requests)
	}
	if b := e.Browser().Journeys; b.RealBrowser || b.Total != 1 || b.Failed != 0 {
		t.Fatalf("unexpected report %+v", b)
	}
}

func TestAutoFlowIssueLifecycle(t *testing.T) {
	var fixed atomic.Bool
	var posts, searches, manual atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<form action="/login" method="post">
            <input name="csrf" type="hidden" value="token">
            <input name="username">
            <input type="password" name="password">
            <button type="submit">signin</button></form>
            <a href="/find">search</a>`)
	})
	mux.HandleFunc("GET /manual", func(w http.ResponseWriter, r *http.Request) { manual.Add(1) })
	mux.HandleFunc("GET /find", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<form action="/search"><input name="q" type="search"></form>`)
	})
	mux.HandleFunc("GET /search", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("q") != "autoflow" {
			t.Error("missing search query")
		}
		searches.Add(1)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		if r.PostFormValue("csrf") != "token" || r.PostFormValue("username") != "bob" || r.PostFormValue("password") != "test-pass" {
			t.Error("wrong credentials or CSRF token")
		}
		if fixed.Load() {
			fmt.Fprint(w, "Welcome back")
		} else {
			fmt.Fprint(w, "Invalid credentials")
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	opts := Options{Enabled: true, AllowPOST: true, Credentials: map[string]map[string]string{"login": {"username": "bob", "password": "test-pass"}}}
	e := testEngine(t, srv.URL, opts, synthusers.Journey{Name: "manual", Steps: []synthusers.Step{{Goto: "/manual"}}})
	var fp string
	for i := range 3 {
		fixed.Store(i == 2)
		run := visit(t, e)
		issues, err := e.Store().ListIssues(t.Context(), synthusers.IssueFilter{})
		if err != nil || len(issues) != 1 {
			t.Fatalf("issues: %+v err=%v", issues, err)
		}
		issue := issues[0]
		if i == 0 {
			fp = issue.Fingerprint
		}
		if issue.Type != synthusers.TypeJourneyFail || !strings.HasPrefix(issue.URLKey, "journey:autoflow:login:") || issue.Fingerprint != fp {
			t.Fatalf("unexpected identity on visit %d: %+v", i, issue)
		}
		wantNew := []int{1, 0, 0}
		wantCount := []int64{1, 2, 2}
		wantStatus := []string{"open", "open", "resolved"}
		if run.NewIssues != wantNew[i] || issue.Occurrences != wantCount[i] || issue.Status != wantStatus[i] {
			t.Fatalf("visit %d: %+v %+v", i, run, issue)
		}
	}
	if posts.Load() != 3 || manual.Load() != 3 || searches.Load() != 3 {
		t.Fatalf("posts %d manual %d searches %d", posts.Load(), manual.Load(), searches.Load())
	}
	targets, _ := e.Targets()
	if len(targets[0].Journeys) != 1 {
		t.Fatal("generated journeys persisted")
	}
}

func TestAutoFlowExclusions(t *testing.T) {
	var forbidden, allowed atomic.Int32
	deny := func(w http.ResponseWriter, r *http.Request) { forbidden.Add(1) }
	external := httptest.NewServer(http.HandlerFunc(deny))
	defer external.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<a href="/logout">out</a><a href="/account/delete">delete</a>
            <a href="/Private/staff">ignored</a><a href="/jump">redirect</a>
            <a href="%s">external</a>
            <form action="/private/login" method="post"><input name="username"></form>
            <form action="%s/login" method="post"><input name="username"></form>
            <form action="/delete" method="post"><input name="id"></form>
            <form action="/also-login" method="post"><input name="username"><button formaction="/delete"></button></form>
            <form action="/login" method="post"><input name="username"></form>`, external.URL, external.URL)
	})
	mux.HandleFunc("/jump", http.RedirectHandler("/logout", http.StatusFound).ServeHTTP)
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		allowed.Add(1)
		if r.PostFormValue("username") == "private-user" {
			t.Error("untrusted site received configured credentials")
		}
		http.Redirect(w, r, external.URL, http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/", deny)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	opts := Options{Enabled: true, AllowPOST: true, IgnorePaths: []string{"/private"},
		Credentials: map[string]map[string]string{"login": {"username": "private-user"}}, CredentialSites: map[string]bool{}}
	e := testEngine(t, srv.URL, opts)
	visit(t, e)
	if allowed.Load() != 1 || forbidden.Load() != 0 {
		t.Fatalf("allowed=%d forbidden=%d", allowed.Load(), forbidden.Load())
	}
}

type browserStub struct{ *journey.Runner }

func (browserStub) BrowserStatus() synthusers.BrowserStatus {
	return synthusers.BrowserStatus{State: "ready"}
}

func TestBrowserReporting(t *testing.T) {
	r := New(Options{Enabled: true}, browserStub{journey.New()})
	if b, ok := r.(synthusers.BrowserComponent); !ok || b.BrowserStatus().State != "ready" {
		t.Fatal("lost browser reporting")
	}
}

func TestAutoFlowBrowser(t *testing.T) {
	b := browserjourney.New(browserjourney.Options{})
	defer b.Close()
	if !b.Healthy() {
		t.Skip("Chrome unavailable")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<form action="/login" method="post"><input name="username"></form>`)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("username") != "autoflow_user" {
			t.Error("missing browser input")
		}
		fmt.Fprint(w, "<h1>Welcome</h1>")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	e := testEngine(t, srv.URL, Options{})
	e.SetRunner("journey", New(Options{Enabled: true, AllowPOST: true}, b))
	visit(t, e)
	if report := e.Browser().Journeys; !report.RealBrowser || report.Total != 1 || report.Failed != 0 {
		t.Fatalf("unexpected browser results %+v", report)
	}
}
