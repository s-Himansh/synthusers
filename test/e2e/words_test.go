package e2e

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/runners/browserjourney"
	"github.com/s-Himansh/synthusers/runners/journey"
)

// TestFindByWords runs every case through both runners: one reads raw HTML,
// the other runs in Chrome, and they must agree.
func TestFindByWords(t *testing.T) {
	fill := func(label, value string) synthusers.Step {
		return synthusers.Step{Fill: &synthusers.FillStep{Label: label, Value: value}}
	}
	click := func(text string) synthusers.Step { return synthusers.Step{ClickText: text} }
	shows := func(text string) synthusers.Step {
		return synthusers.Step{Expect: &synthusers.ExpectStep{Contains: text}}
	}
	const send = `<button>Send</button></form>`
	cases := []struct {
		name, page string
		steps      []synthusers.Step
		fails      string // part of the failure; "" = must pass
	}{
		{"every way to name a field", `<form action="/sent" method="post">
			<label>Wrapped <input name="a"></label>
			<label for="b">Linked</label><input id="b" name="b">
			<span id="c1">Pointed</span> <span id="c2">at</span><input name="c" aria-labelledby="c1 c2">
			<input name="d" aria-label="Described">
			<textarea name="e" placeholder="Hinted"></textarea>` + send,
			[]synthusers.Step{fill("Wrapped", "1"), fill("Linked", "2"), fill("Pointed at", "3"), fill("Described", "4"), fill("Hinted", "5"), click("Send"),
				shows("[a=1]"), shows("[b=2]"), shows("[c=3]"), shows("[d=4]"), shows("[e=5]")}, ""},
		{"case, spaces and markers", `<form action="/sent" method="post"><label><div>Email</div><div>address: *</div><input name="a"></label>` + send,
			[]synthusers.Step{fill("  email   ADDRESS ", "x"), click("send"), shows("[a=x]")}, ""},
		{"field name keeps its case", `<form action="/sent" method="post"><label>User <input name="userName"></label>` + send,
			[]synthusers.Step{fill("User", "x"), click("Send"), shows("[userName=x]")}, ""},
		{"submit input", `<form action="/sent" method="post"><input type="submit" value="Go now"></form>`,
			[]synthusers.Step{click("Go now"), shows("Sent")}, ""},
		{"icon button", `<form action="/sent" method="post"><button aria-label="Search"><svg></svg></button></form>`,
			[]synthusers.Step{click("Search"), shows("Sent")}, ""},
		{"image link", `<a href="/sent"><img src="data:," alt="Cart"></a>`,
			[]synthusers.Step{click("Cart"), shows("Sent")}, ""},
		{"dropdown by visible text", `<form action="/sent" method="post"><label>Size <select name="s"><option value="1">Small</option><option value="2">Large</option></select></label>` + send,
			[]synthusers.Step{fill("Size", "large"), click("Send"), shows("[s=2]")}, ""},
		{"dropdown without the option", `<form><label>Size <select name="s"><option>Small</option><option>Large</option></select></label></form>`,
			[]synthusers.Step{fill("Size", "Huge")}, `"Size" has no option like that. It has: Small, Large`},
		{"misspelt field", `<form><input type="hidden" name="h"><label>Username <input name="u"></label><label>Password <input name="p" type="password"></label></form>`,
			[]synthusers.Step{fill("Pasword", "x")}, `no field called "Pasword". This page has: Username, Password`},
		{"misspelt button", `<a href="/sent">Help</a><button>Sign in</button>`,
			[]synthusers.Step{click("Log in")}, `no button or link called "Log in". This page has: Help, Sign in`},
		{"part of the text is not enough", `<a href="/sent">Sign in to your account</a>`,
			[]synthusers.Step{click("Sign in")}, `no button or link called "Sign in"`},
		{"two fields", `<label>Email <input name="a"></label><label>Email <input name="b"></label>`,
			[]synthusers.Step{fill("Email", "x")}, `2 fields are called "Email"`},
		{"link and button", `<a href="/sent">Sign in</a><form action="/sent"><button>Sign in</button></form>`,
			[]synthusers.Step{click("Sign in")}, `2 buttons or links are called "Sign in"`},
		{"two links to one place", `<a href="/sent">Shop</a><a href="/sent">Shop</a>`,
			[]synthusers.Step{click("Shop"), shows("Sent")}, ""},
		{"hidden copies are ignored", `<div style="display: none"><a href="/gone">Shop</a></div><p hidden><a href="/gone">Shop</a></p><a href="/sent">Shop</a>`,
			[]synthusers.Step{click("Shop"), shows("Sent")}, ""},
		{"quotes in the words", `<a href="/sent">Say "hi" \ it's</a>`,
			[]synthusers.Step{click(`Say "hi" \ it's`), shows("Sent")}, ""},
		{"text split by tags and entities", `<h1>Tom &amp; <b>Jerry</b>'s</h1>`,
			[]synthusers.Step{shows("Tom & Jerry's")}, ""},
	}

	mux := http.NewServeMux()
	for i, c := range cases {
		mux.HandleFunc(fmt.Sprintf("GET /%d", i), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "<html><body>%s</body></html>", c.page)
		})
	}
	mux.HandleFunc("/sent", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>Sent ")
		for k, v := range r.PostForm {
			fmt.Fprintf(w, "[%s=%s] ", html.EscapeString(k), html.EscapeString(v[0]))
		}
		fmt.Fprint(w, "</body></html>")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	chrome := browserjourney.New(browserjourney.Options{Wait: time.Second})
	t.Cleanup(chrome.Close)
	for name, runner := range map[string]synthusers.Runner{"http": journey.New(), "chrome": chrome} {
		t.Run(name, func(t *testing.T) {
			if name == "chrome" && !chrome.Healthy() {
				t.Skip("no Chrome/Chromium available")
			}
			for i, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					eng := synthusers.New(synthusers.Config{DisableDelays: true, RateLimit: 1000}, synthusers.NewMemoryStore())
					eng.SetRunner("journey", runner)
					if err := eng.AddTarget(synthusers.Target{ID: "t", StartURL: srv.URL, Mode: synthusers.ModeJourney, Enabled: true,
						Journeys: []synthusers.Journey{{Name: "j", Steps: slices.Concat([]synthusers.Step{{Goto: fmt.Sprintf("/%d", i)}}, c.steps)}},
					}); err != nil {
						t.Fatal(err)
					}
					run, err := eng.RunOnce(t.Context(), "t")
					if err != nil || run.Error != "" {
						t.Fatalf("run: %v %s", err, run.Error)
					}
					issues, err := eng.Store().ListIssues(t.Context(), synthusers.IssueFilter{Type: synthusers.TypeJourneyFail})
					if err != nil {
						t.Fatal(err)
					}
					got := ""
					if len(issues) > 0 {
						got = issues[0].Summary
					}
					if (c.fails == "") != (got == "") || !strings.Contains(got, c.fails) {
						t.Errorf("failure = %q, want %q", got, c.fails)
					}
				})
			}
		})
	}
}
