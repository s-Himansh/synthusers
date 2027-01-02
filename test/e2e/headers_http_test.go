package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/checks"
	"github.com/s-Himansh/synthusers/runners/explorer"
	"github.com/s-Himansh/synthusers/runners/journey"
)

// Over plain HTTP too, a site's headers go to that site alone: not to the
// images and links checked elsewhere, nor along a redirect, and they are
// back when a redirect returns to the site.
func TestHTTPSendsSiteHeadersOnlyToSite(t *testing.T) {
	var mu sync.Mutex
	var refused, leaked []string
	otherSaw := map[string]bool{}
	var site *httptest.Server
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		otherSaw[r.URL.Path] = true
		for _, name := range []string{"X-Access", "Authorization", "Cookie"} {
			if r.Header.Get(name) != "" {
				leaked = append(leaked, r.URL.Path+" "+name)
			}
		}
		if r.UserAgent() == "site-check" {
			leaked = append(leaked, r.URL.Path+" User-Agent")
		}
		if r.URL.Path == "/bounce" {
			http.Redirect(w, r, site.URL+"/back", http.StatusFound)
		}
	}))
	t.Cleanup(other.Close)
	site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Access") != "let-me-in" || r.Header.Get("Authorization") != "Bearer t" ||
			!strings.Contains(r.Header.Get("Cookie"), "preview=1") || r.UserAgent() != "site-check" {
			mu.Lock()
			refused = append(refused, r.URL.Path)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL+"/landed", http.StatusFound)
		case "/round-trip":
			http.Redirect(w, r, other.URL+"/bounce", http.StatusFound)
		case "/form":
			fmt.Fprintf(w, `<form id="f" action="%s/form" method="post"><input name="a"></form>`, other.URL)
		case "/back":
			fmt.Fprint(w, "back home")
		default:
			fmt.Fprintf(w, `<img src="%s/pixel.png"><a href="%s/link">x</a><a href="/away">y</a>`, other.URL, other.URL)
		}
	}))
	t.Cleanup(site.Close)

	eng := synthusers.New(synthusers.Config{DisableDelays: true, RateLimit: 1000}, synthusers.NewMemoryStore())
	eng.SetRunner("explorer", explorer.New(explorer.Options{}))
	eng.SetRunner("journey", journey.New())
	eng.Use(checks.Assets(checks.AssetsOptions{}))
	if err := eng.AddTarget(synthusers.Target{ID: "site", StartURL: site.URL, Mode: synthusers.ModeBoth, Enabled: true,
		Headers: map[string]string{"x-access": "let-me-in", "Authorization": "Bearer t", "Cookie": "preview=1", "User-Agent": "site-check"},
		Journeys: []synthusers.Journey{{Name: "j", Steps: []synthusers.Step{
			{Goto: "/round-trip"},
			{Expect: &synthusers.ExpectStep{Contains: "back home"}},
			{Goto: "/form"},
			{Submit: "#f"},
		}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunOnce(t.Context(), "site"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(refused) > 0 {
		t.Errorf("requests to the site without its headers: %s", strings.Join(refused, ", "))
	}
	if len(leaked) > 0 {
		t.Errorf("sent to another site: %s", strings.Join(leaked, ", "))
	}
	for _, path := range []string{"/pixel.png", "/link", "/landed", "/bounce", "/form"} {
		if !otherSaw[path] {
			t.Errorf("the other site never got %s, so the check proves nothing", path)
		}
	}
}
