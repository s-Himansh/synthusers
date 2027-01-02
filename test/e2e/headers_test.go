package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/checks/jserror"
	"github.com/s-Himansh/synthusers/runners/browserjourney"
)

// A site that only lets visitors in with its header, and that uses another
// site for an image, a script request and a redirect. The header often holds
// an access token, so the other site must never see it.
func TestChromeSendsSiteHeaders(t *testing.T) {
	chrome := browserjourney.New(browserjourney.Options{Wait: 2 * time.Second})
	t.Cleanup(chrome.Close)
	js := jserror.New(jserror.Options{})
	t.Cleanup(js.Close)
	if !chrome.Healthy() || !js.Healthy() {
		t.Skip("no Chrome/Chromium available")
	}

	var mu sync.Mutex
	var refused, leaked []string
	otherSaw := map[string]bool{}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		otherSaw[r.URL.Path] = true
		if r.Header.Get("X-Access") != "" || r.UserAgent() == "site-check" {
			leaked = append(leaked, r.URL.Path)
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		fmt.Fprint(w, "<p>other site</p>")
	}))
	t.Cleanup(other.Close)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Access") != "let-me-in" || r.UserAgent() != "site-check" {
			mu.Lock()
			refused = append(refused, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, "<script>console.error('access denied')</script>")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "seen", Value: "1", Path: "/"})
			fmt.Fprintf(w, `<img src="%s/pixel"><script>fetch("%s/track"); fetch("/data").then(r => r.text()).then(t => document.body.append(t))</script>
				<form action="/hop" method="post"><label>Name <input name="name"></label><button>Send</button></form>
				<a href="/leave">Leave</a>`, other.URL, other.URL)
		case "/data":
			fmt.Fprint(w, "data loaded")
		case "/hop":
			http.Redirect(w, r, "/done?name="+r.FormValue("name"), http.StatusSeeOther)
		case "/done":
			_, seen := r.Cookie("seen")
			_, preview := r.Cookie("preview")
			fmt.Fprintf(w, `Hello %s, cookies %v <a href="/leave">Leave</a>`, r.FormValue("name"), seen == nil && preview == nil)
		case "/leave":
			http.Redirect(w, r, other.URL+"/landed", http.StatusFound)
		}
	}))
	t.Cleanup(site.Close)

	eng := synthusers.New(synthusers.Config{DisableDelays: true, RateLimit: 1000}, synthusers.NewMemoryStore())
	eng.SetRunner("journey", chrome)
	target := synthusers.Target{ID: "site", StartURL: site.URL + "/app/start", Mode: synthusers.ModeJourney, Enabled: true,
		// Host is never sent over HTTP either; in Chrome it would fail the request.
		Headers: map[string]string{"x-access": "let-me-in", "User-Agent": "site-check", "Cookie": "preview=1", "Host": "elsewhere.test"},
		Journeys: []synthusers.Journey{{Name: "j", Steps: []synthusers.Step{
			{Goto: "/"},
			{Expect: &synthusers.ExpectStep{Status: 200, Contains: "data loaded"}},
			{Fill: &synthusers.FillStep{Label: "Name", Value: "Ada"}},
			{ClickText: "Send"},
			{Expect: &synthusers.ExpectStep{Contains: "Hello Ada, cookies true"}},
			{ClickText: "Leave"},
			{Expect: &synthusers.ExpectStep{Contains: "other site"}},
		}}}}
	if err := eng.AddTarget(target); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunOnce(t.Context(), "site"); err != nil {
		t.Fatal(err)
	}
	if j := eng.Browser().Journeys; j.Total != 1 || j.Failed != 0 {
		t.Errorf("journey: %+v", j.Recent)
	}
	findings, err := js.CheckURL(t.Context(), &target, site.URL+"/", synthusers.Persona{UserAgent: "persona"})
	if err != nil || len(findings) != 1 || !findings[0].Pass {
		t.Errorf("JavaScript check: %+v %v", findings, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(refused) > 0 {
		t.Errorf("requests to the site without its headers: %s", strings.Join(refused, " "))
	}
	if len(leaked) > 0 {
		t.Errorf("headers sent to another site: %s", strings.Join(leaked, " "))
	}
	for _, path := range []string{"/pixel", "/track", "/landed"} {
		if !otherSaw[path] {
			t.Errorf("the other site never got %s, so the check proves nothing", path)
		}
	}
}
