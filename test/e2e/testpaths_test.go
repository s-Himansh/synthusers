package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/internal/dashboard"
	"github.com/s-Himansh/synthusers/runners/autoflow"
	"github.com/s-Himansh/synthusers/runners/browserjourney"
	"github.com/s-Himansh/synthusers/runners/journey"
)

const loginPath = `{"steps":[
	{"goto":"/login"},
	{"fill":{"label":"Username","value":"demo"}},
	{"fill":{"label":"Password","value":"hunter2"}},
	{"click_text":"Sign in"},
	{"expect":{"contains":"Welcome back"}}]}`

// withoutPassword is how the dashboard sends loginPath back: the API never
// gave it the password.
var withoutPassword = strings.Replace(loginPath, `"value":"hunter2"`, `"value":""`, 1)

type pathAPI struct {
	t   *testing.T
	eng *synthusers.Engine
	h   http.Handler
}

func newPathAPI(t *testing.T, runner synthusers.Runner) (pathAPI, string) {
	base, stop := startBrokensite(t)
	t.Cleanup(stop)
	eng := synthusers.New(synthusers.Config{DisableDelays: true, RateLimit: 1000}, synthusers.NewMemoryStore())
	eng.SetRunner("journey", runner)
	a := pathAPI{t, eng, dashboard.Handler(eng, "example.com")}
	a.addSite(base)
	return a, base
}

func (a pathAPI) addSite(base string, own ...synthusers.Journey) {
	a.t.Helper()
	if err := a.eng.AddTarget(synthusers.Target{ID: "shop", StartURL: base, Mode: synthusers.ModeJourney, Enabled: true,
		InsecureSkipVerify: true, Journeys: own, Personas: []string{"chrome-linux"}}); err != nil {
		a.t.Fatal(err)
	}
}

func (a pathAPI) call(method, path, body string, want int) string {
	a.t.Helper()
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, httptest.NewRequest(method, "/api/targets/"+path, strings.NewReader(body)))
	if rec.Code != want {
		a.t.Fatalf("%s %s: %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "hunter2") {
		a.t.Errorf("%s %s returned the password: %s", method, path, rec.Body)
	}
	return rec.Body.String()
}

func (a pathAPI) try(body string) synthusers.TryResult {
	a.t.Helper()
	var res synthusers.TryResult
	if err := json.Unmarshal([]byte(a.call("POST", "shop/journeys/try", body, 200)), &res); err != nil {
		a.t.Fatal(err)
	}
	return res
}

func (a pathAPI) failures(status string) []synthusers.Issue {
	a.t.Helper()
	issues, err := a.eng.Store().ListIssues(a.t.Context(), synthusers.IssueFilter{Type: synthusers.TypeJourneyFail, Status: status})
	if err != nil {
		a.t.Fatal(err)
	}
	return issues
}

func (a pathAPI) visit() {
	a.t.Helper()
	if run, err := a.eng.RunOnce(a.t.Context(), "shop"); err != nil || run.Error != "" {
		a.t.Fatal(err, run.Error)
	}
}

// Someone tries the demo shop's login using only words, saves it, and the
// next visit runs it.
func TestTestPathTrySaveVisit(t *testing.T) {
	chrome := browserjourney.New(browserjourney.Options{Wait: time.Second})
	t.Cleanup(chrome.Close)
	for name, runner := range map[string]synthusers.Runner{
		"http": journey.New(), "chrome": chrome,
		"autoflow": autoflow.New(autoflow.Options{Enabled: true, AllowPOST: true}, journey.New()),
	} {
		t.Run(name, func(t *testing.T) {
			if name == "chrome" && !chrome.Healthy() {
				t.Skip("no Chrome/Chromium available")
			}
			a, _ := newPathAPI(t, runner)
			named := strings.Replace(loginPath, "{", `{"name":"Login works",`, 1)
			for range 2 { // the second try must not start logged in
				if res := a.try(named); !res.Passed || res.Error != "" || len(res.Steps) != 5 || res.Steps[4].Status != synthusers.StepPassed {
					t.Fatalf("try = %+v", res)
				}
			}
			res := a.try(strings.Replace(named, "Password", "Pasword", 1))
			if res.Passed || res.Steps[1].Status != synthusers.StepPassed || res.Steps[2].Status != synthusers.StepFailed ||
				!strings.Contains(res.Steps[2].Problem, "Username, Password") || res.Steps[3].Status != synthusers.StepUnreached {
				t.Fatalf("misspelt try = %+v", res)
			}
			runs, _ := a.eng.Store().ListRuns(t.Context(), "", 10)
			if len(runs) != 0 || len(a.failures("")) != 0 || a.eng.Browser().Journeys.Total != 0 {
				t.Fatal("a try left a record")
			}

			a.call("PUT", "shop/journeys/Login%20works", loginPath, 200)
			a.visit()
			if j := a.eng.Browser().Journeys; len(j.Recent) == 0 || j.Recent[len(j.Recent)-1].Name != "Login works" || j.Recent[len(j.Recent)-1].Failed {
				t.Fatalf("visit = %+v", j)
			}
		})
	}
}

func TestTestPathSecrets(t *testing.T) {
	a, base := newPathAPI(t, journey.New())
	a.call("PUT", "shop/journeys/login", loginPath, 200)
	list := a.call("GET", "shop/journeys", "", 200)
	if !strings.Contains(list, `"secret": true`) || !strings.Contains(list, `"demo"`) {
		t.Errorf("the password must be marked secret and the username shown: %s", list)
	}

	// Saving without retyping keeps the password.
	a.call("PUT", "shop/journeys/login", withoutPassword, 200)
	if res := a.try(strings.Replace(withoutPassword, "{", `{"name":"login",`, 1)); !res.Passed {
		t.Errorf("the saved password was lost: %+v", res)
	}
	// It belongs to its field and path only.
	a.call("PUT", "shop/journeys/login", strings.Replace(withoutPassword, `"Password"`, `"Password again"`, 1), 400)
	a.call("PUT", "shop/journeys/other", withoutPassword, 400)
	// It must not be sent to another site.
	for _, page := range []string{"https://evil.test/", "//evil.test/", "http://" + strings.TrimPrefix(base, "https://")} {
		a.call("PUT", "shop/journeys/login", strings.Replace(withoutPassword, "/login", page, 1), 400)
		a.call("POST", "shop/journeys/try", strings.Replace(withoutPassword, `{"steps":[
	{"goto":"/login"`, `{"name":"login","steps":[{"goto":"`+page+`"`, 1), 400)
	}

	// The site moves: the password is forgotten and the path waits.
	a.addSite("https://moved.test/")
	a.addSite(base)
	if list := a.call("GET", "shop/journeys", "", 200); !strings.Contains(list, `"needs_secret"`) {
		t.Errorf("the path must wait for its password: %s", list)
	}
	a.visit()
	if n := a.eng.Browser().Journeys.Total; n != 0 {
		t.Errorf("a waiting path ran %d times", n)
	}
	a.call("PUT", "shop/journeys/login", loginPath, 200)
	a.visit()
	if j := a.eng.Browser().Journeys; j.Total != 1 || j.Failed != 0 {
		t.Errorf("after retyping: %+v", j)
	}
}

func TestTestPathLifecycle(t *testing.T) {
	a, base := newPathAPI(t, journey.New())
	failing := strings.Replace(loginPath, "Welcome back", "No such text", 1)
	a.call("PUT", "shop/journeys/login", failing, 200)
	a.addSite(base) // what a restart does to a config site
	a.visit()
	if n := len(a.failures("open")); n != 1 {
		t.Fatalf("%d open issues, want 1", n)
	}
	a.call("DELETE", "shop/journeys/login", "", 200)
	if n := len(a.failures("open")); n != 0 {
		t.Errorf("deleting the path left %d issues open", n)
	}
	a.call("DELETE", "shop/journeys/login", "", 404)

	// A config path with the same name wins.
	a.call("PUT", "shop/journeys/login", failing, 200)
	a.addSite(base, synthusers.Journey{Name: "login", Steps: []synthusers.Step{{Goto: "/"}, {Fill: &synthusers.FillStep{Selector: "x", Value: "hunter2"}}}})
	if list := a.call("GET", "shop/journeys", "", 200); !strings.Contains(list, `"config"`) || !strings.Contains(list, `"same_name"`) {
		t.Errorf("list = %s", list)
	}
	a.call("PUT", "shop/journeys/login", failing, 400)

	// Removing the site removes its paths.
	if err := a.eng.RemoveTarget("shop"); err != nil {
		t.Fatal(err)
	}
	a.addSite(base)
	if list := a.call("GET", "shop/journeys", "", 200); strings.TrimSpace(list) != "[]" {
		t.Errorf("paths outlived their site: %s", list)
	}
}

func TestTestPathBadInput(t *testing.T) {
	a, _ := newPathAPI(t, journey.New())
	steps := func(s string) string { return `{"steps":[{"goto":"/"},` + s + `]}` }
	for name, body := range map[string]string{
		"not JSON":             `nope`,
		"misspelt key":         steps(`{"clicktext":"x"}`),
		"no steps":             `{"steps":[]}`,
		"no page first":        `{"steps":[{"click_text":"x"}]}`,
		"empty step":           steps(`{}`),
		"two actions":          steps(`{"click":"a","click_text":"b"}`),
		"field without a name": steps(`{"fill":{"value":"x"}}`),
		"nothing to look for":  steps(`{"expect":{}}`),
		"broken regex":         steps(`{"expect":{"regex":"("}}`),
		"too many steps":       steps(strings.Repeat(`{"click_text":"x"},`, 50) + `{"click_text":"x"}`),
		"unsavable character":  steps(`{"click_text":"\u0000"}`),
	} {
		t.Run(name, func(t *testing.T) { a.call("PUT", "shop/journeys/x", body, 400) })
	}
	a.call("PUT", "shop/journeys/x", steps(`{"click_text":"`+strings.Repeat("x", 70<<10)+`"}`), 413)
	a.call("PUT", "shop/journeys/"+strings.Repeat("n", 81), loginPath, 400)
	a.call("GET", "nope/journeys", "", 404)
	a.call("PUT", "nope/journeys/x", loginPath, 404)
	for i := range 20 {
		a.call("PUT", "shop/journeys/"+string(rune('a'+i)), loginPath, 200)
	}
	a.call("PUT", "shop/journeys/one-too-many", loginPath, 400)
	a.call("PUT", "shop/journeys/a", loginPath, 200) // replacing still works
	a.call("PUT", "shop/journeys/a%2Fb", loginPath, 400)
}

// slowRunner holds a try open until released.
type slowRunner struct{ started, release chan struct{} }

func (s slowRunner) Run(ctx context.Context, _ *synthusers.RunRequest) ([]synthusers.Finding, synthusers.RunSummary, error) {
	s.started <- struct{}{}
	<-s.release
	return nil, synthusers.RunSummary{}, nil
}

func TestOneTryAtATime(t *testing.T) {
	r := slowRunner{make(chan struct{}), make(chan struct{})}
	a, _ := newPathAPI(t, r)
	named := strings.Replace(loginPath, "{", `{"name":"x",`, 1)
	done := make(chan struct{})
	go func() { a.try(named); close(done) }()
	<-r.started
	a.call("POST", "shop/journeys/try", named, 409)
	close(r.release)
	<-done
}

// Visits keep a persona's cookies. A try that started with them could pass a
// login path only because someone was already logged in.
func TestTryStartsWithoutCookies(t *testing.T) {
	a, _ := newPathAPI(t, journey.New())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie("seen"); err == nil {
			w.Write([]byte("returning"))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "seen", Value: "1", Path: "/"})
		w.Write([]byte("first visit"))
	}))
	t.Cleanup(srv.Close)
	a.addSite(srv.URL)
	body := `{"name":"x","steps":[{"goto":"/"},{"expect":{"contains":"first visit"}}]}`
	a.call("PUT", "shop/journeys/x", body, 200)
	a.visit()
	for range 2 {
		if res := a.try(body); !res.Passed {
			t.Fatalf("try = %+v", res)
		}
	}
}

// deletingRunner deletes a test path while a visit is running it.
type deletingRunner struct {
	synthusers.Runner
	during func()
}

func (r deletingRunner) Run(ctx context.Context, req *synthusers.RunRequest) ([]synthusers.Finding, synthusers.RunSummary, error) {
	r.during()
	return r.Runner.Run(ctx, req)
}

func TestTestPathDeletedDuringVisit(t *testing.T) {
	a, base := newPathAPI(t, journey.New())
	failing := strings.Replace(loginPath, "Welcome back", "No such text", 1)
	a.addSite(base, synthusers.Journey{Name: "from config", Steps: []synthusers.Step{
		{Goto: "/"}, {Expect: &synthusers.ExpectStep{Contains: "No such text"}}}})
	a.call("PUT", "shop/journeys/deleted", failing, 200)
	a.call("PUT", "shop/journeys/kept", failing, 200)
	a.eng.SetRunner("journey", deletingRunner{journey.New(), func() { a.call("DELETE", "shop/journeys/deleted", "", 200) }})
	a.visit()
	open := map[string]bool{}
	for _, i := range a.failures("open") {
		open[i.URLKey] = true
	}
	if len(open) != 2 || !open["journey:kept"] || !open["journey:from config"] {
		t.Errorf("open issues = %v, want only the two paths that still exist", open)
	}
}
