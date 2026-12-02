package synthusers

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func TestJSURLsAlwaysFirstThenSample(t *testing.T) {
	tg := &Target{StartURL: "https://shop.example/", JS: JSOptions{Sample: 1,
		Always: []string{"/checkout", "https://cdn.example/widget", "/checkout"}}}
	visited := []string{"https://shop.example/checkout", "https://shop.example/a", "https://shop.example/b"}

	got := jsURLs(tg, visited)
	if len(got) != 3 || got[0] != "https://shop.example/checkout" || got[1] != "https://cdn.example/widget" {
		t.Fatalf("jsURLs = %v, want both always pages first (deduped) then 1 sampled page", got)
	}
	if got[2] != "https://shop.example/a" && got[2] != "https://shop.example/b" {
		t.Fatalf("sampled %q, want a visited page not already in js.always", got[2])
	}
}

// urlRecorder is a JS runner that records which pages it was asked to load.
type urlRecorder struct {
	mu   sync.Mutex
	urls []string
}

func (r *urlRecorder) Healthy() bool { return true }
func (r *urlRecorder) CheckURL(_ context.Context, _ *Target, u string, _ Persona) ([]Finding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.urls = append(r.urls, u)
	return nil, nil
}

func TestJSAlwaysRunsWithoutSample(t *testing.T) {
	srv := jsSamplingSite(t)
	defer srv.Close()

	js := &urlRecorder{}
	e := New(Config{DisableDelays: true}, NewMemoryStore())
	e.UseJS(js)
	e.SetRunner(ModeExplorer, explorerStub{})
	if err := e.AddTarget(Target{ID: "shop", StartURL: srv.URL + "/", Enabled: true,
		JS: JSOptions{Always: []string{"/p2"}}}); err != nil { // Sample 0: only the always page
		t.Fatal(err)
	}
	if _, err := e.RunOnce(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
	if len(js.urls) != 1 || js.urls[0] != srv.URL+"/p2" {
		t.Fatalf("browser loaded %v, want just %s/p2", js.urls, srv.URL)
	}
}

func TestAddTargetRejectsBadJSAlways(t *testing.T) {
	e := New(Config{}, NewMemoryStore())
	for _, bad := range []string{"ftp://files.example/x", "http://[::1", "mailto:me@example.com"} {
		err := e.AddTarget(Target{ID: "t", StartURL: "https://shop.example/", JS: JSOptions{Always: []string{bad}}})
		if err == nil || !strings.Contains(err.Error(), "js.always") {
			t.Errorf("AddTarget accepted js.always %q (err %v)", bad, err)
		}
	}
	if err := e.AddTarget(Target{ID: "t", StartURL: "https://shop.example/", JS: JSOptions{Always: []string{"/ok", "https://x.example/y"}}}); err != nil {
		t.Fatalf("valid js.always rejected: %v", err)
	}
}

func TestJSSampleDefault(t *testing.T) {
	srv := jsSamplingSite(t)
	defer srv.Close()
	for sample, want := range map[int]int{0: 1, -1: 0} { // 0 = default, -1 = off
		js := &urlRecorder{}
		e := New(Config{DisableDelays: true, JSSampleDefault: 3}, NewMemoryStore())
		e.UseJS(js)
		e.SetRunner(ModeExplorer, explorerStub{})
		// As stored by the dashboard, which sends no js settings.
		if err := e.AddTarget(Target{ID: "shop", StartURL: srv.URL + "/", Enabled: true, JS: JSOptions{Sample: sample}}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.RunOnce(context.Background(), "shop"); err != nil {
			t.Fatal(err)
		}
		if len(js.urls) != want {
			t.Errorf("sample %d: browser loaded %v, want %d page(s)", sample, js.urls, want)
		}
	}
}
