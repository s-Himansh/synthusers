package browserjourney

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/checkers"
)

// modernSite behaves like a JavaScript-heavy site.
func modernSite(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	page := func(path, body string) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><body>"+body+"</body></html>")
		})
	}
	// React replaces `value` on each input and drops input events whose
	// value it has already seen through that replacement.
	page("/controlled", `<form><input name="user"><button>Go</button></form><p></p><script>
		const input = document.querySelector("input"), proto = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value");
		let tracked = "", state = "";
		Object.defineProperty(input, "value", { configurable: true, get() { return proto.get.call(this) }, set(v) { tracked = v; proto.set.call(this, v) } });
		input.addEventListener("input", () => { const v = proto.get.call(input); if (v !== tracked) { tracked = v; state = v } });
		document.querySelector("form").addEventListener("submit", e => { e.preventDefault(); document.querySelector("p").textContent = "Hello [" + state + "]" });
		</script>`)
	page("/late", `<div></div><script>setTimeout(() => {
		document.querySelector("div").innerHTML = '<form><input name="q"><button disabled>Find</button></form>';
		document.querySelector("form").onsubmit = e => { e.preventDefault(); setTimeout(() => document.body.append("Results ready"), 700) };
		setTimeout(() => document.querySelector("button").disabled = false, 500);
	}, 700)</script>`)
	page("/session", `<script>document.write(document.cookie.includes("seen") ? "returning" : "first visit"); document.cookie = "seen=1"</script>`)
	page("/links", `<a id="slow" href="/slow">slow</a><a id="gone" href="/gone">gone</a><a id="dead" href="http://127.0.0.1:1/">dead</a>`)
	page("/broken", `<img src="/missing.png"><a href="/private">private</a>`)
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Second)
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, "arrived")
	})
	mux.HandleFunc("GET /gone", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, "nothing here")
	})
	mux.HandleFunc("GET /private", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func visitRequest(base string, steps ...synthusers.Step) *synthusers.RunRequest {
	return &synthusers.RunRequest{
		Target:   &synthusers.Target{ID: "t", StartURL: base, Journeys: []synthusers.Journey{{Name: "j", Steps: steps}}},
		Persona:  synthusers.Persona{Name: "test"},
		Fetch:    newTestFetch(),
		NoDelays: true,
		Logger:   slog.Default(),
	}
}

func contains(s string) synthusers.Step {
	return synthusers.Step{Expect: &synthusers.ExpectStep{Contains: s}}
}

func TestModernSites(t *testing.T) {
	srv, r := modernSite(t), newRunner(t)
	status := func(n int) synthusers.Step { return synthusers.Step{Expect: &synthusers.ExpectStep{Status: n}} }
	fill := func(sel, v string) synthusers.Step {
		return synthusers.Step{Fill: &synthusers.FillStep{Selector: sel, Value: v}}
	}
	for _, tc := range []struct {
		name  string
		steps []synthusers.Step
		fails string // part of the failure summary; "" = must pass
	}{
		{"controlled input", []synthusers.Step{{Goto: "/controlled"}, fill("input", `bob "é" 😀`), {Submit: "form"}, contains(`Hello [bob "é" 😀]`)}, ""},
		{"late elements and text", []synthusers.Step{{Goto: "/late"}, fill("input[name=q]", "x"), {Submit: "form"}, contains("Results ready")}, ""},
		{"late button click", []synthusers.Step{{Goto: "/late"}, {Click: "button"}, contains("Results ready")}, ""},
		{"text that never comes", []synthusers.Step{{Goto: "/late"}, contains("nope")}, "does not contain"},
		{"missing button", []synthusers.Step{{Goto: "/late"}, {Click: "#nope"}}, "element not found"},
		{"status of a slow navigation", []synthusers.Step{{Goto: "/links"}, {Click: "#slow"}, status(202), contains("arrived")}, ""},
		{"max_ms", []synthusers.Step{{Goto: "/late"}, {Submit: "form"}, {Expect: &synthusers.ExpectStep{Contains: "Results ready", MaxMS: 50}}}, "max 50ms"},
		{"404 is not a 200", []synthusers.Step{{Goto: "/gone"}, status(200)}, "status is 404, want 200"},
		{"404 after a click", []synthusers.Step{{Goto: "/links"}, {Click: "#gone"}, status(404)}, ""},
		{"unreachable link", []synthusers.Step{{Goto: "/links"}, {Click: "#dead"}}, "navigation failed"},
		{"wrong header", []synthusers.Step{{Goto: "/links"}, {Expect: &synthusers.ExpectStep{Headers: map[string]string{"content-type": "json"}}}}, "lacks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			findings, _, err := r.Run(t.Context(), visitRequest(srv.URL, tc.steps...))
			if err != nil {
				t.Fatal(err)
			}
			f := journeyFailed(findings)
			switch {
			case tc.fails == "" && (f != nil || !journeyPassed(findings)):
				t.Fatalf("want pass, got %+v", findings)
			case tc.fails != "" && (f == nil || !strings.Contains(f.Summary, tc.fails)):
				t.Fatalf("want failure with %q, got %+v", tc.fails, f)
			}
		})
	}
}

func TestVisitsDoNotShareCookies(t *testing.T) {
	srv, r := modernSite(t), newRunner(t)
	for i := range 2 {
		findings, _, err := r.Run(t.Context(), visitRequest(srv.URL,
			synthusers.Step{Goto: "/session"}, contains("first visit"),
			synthusers.Step{Goto: "/session"}, contains("returning")))
		if err != nil || !journeyPassed(findings) {
			t.Fatalf("visit %d: %+v, %v", i+1, findings, err)
		}
	}
}

func TestCheckersSeeBrowserPages(t *testing.T) {
	srv, r := modernSite(t), newRunner(t)
	e := synthusers.New(synthusers.Config{}, synthusers.NewMemoryStore())
	e.Use(checkers.HTTP(checkers.HTTPOptions{}))
	e.Use(checkers.Assets(checkers.AssetsOptions{}))
	req := visitRequest(srv.URL, synthusers.Step{Goto: "/broken"}, synthusers.Step{Goto: "/gone"})
	req.CheckPage = e.CheckPage
	findings, _, err := r.Run(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, f := range findings {
		if !f.Pass {
			problems = append(problems, f.Type+" "+strings.TrimPrefix(f.URL, srv.URL))
		}
	}
	slices.Sort(problems)
	// /private answers 403 to a probe without the browser's login: no issue.
	if want := []string{"broken_asset /missing.png", "http_status /gone"}; !slices.Equal(problems, want) {
		t.Fatalf("problems = %v, want %v", problems, want)
	}
}

func TestStoppedVisitIsNotASiteFailure(t *testing.T) {
	srv := modernSite(t)
	r := New(Options{Wait: 30 * time.Second})
	if !r.Healthy() {
		t.Skip("no Chrome/Chromium available for browserjourney tests")
	}
	defer r.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	start := time.Now()
	findings, summary, err := r.Run(ctx, visitRequest(srv.URL, synthusers.Step{Goto: "/late"}, synthusers.Step{Click: "#nope"}))
	if err != nil || journeyFailed(findings) != nil || !strings.Contains(summary.Error, context.DeadlineExceeded.Error()) {
		t.Fatalf("findings %+v, summary %+v, err %v", findings, summary, err)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Fatalf("visit outlived its deadline by %s", d-2*time.Second)
	}
}

func TestStepTimeout(t *testing.T) {
	stuck := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-stuck }))
	defer srv.Close()
	defer close(stuck)
	r := New(Options{Timeout: time.Second})
	if !r.Healthy() {
		t.Skip("no Chrome/Chromium available for browserjourney tests")
	}
	defer r.Close()
	findings, _, err := r.Run(t.Context(), visitRequest(srv.URL, synthusers.Step{Goto: "/"}))
	if f := journeyFailed(findings); errors.Is(err, context.DeadlineExceeded) || f == nil || !strings.Contains(f.Summary, "timed out after 1s") {
		t.Fatalf("want a step timeout, got %+v, %v", findings, err)
	}
}
