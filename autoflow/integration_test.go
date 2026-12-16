package autoflow

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/s-Himansh/synthusers"
)

type captureRunner struct {
	lastReq *synthusers.RunRequest
	calls   int
}

func (c *captureRunner) Run(ctx context.Context, req *synthusers.RunRequest) ([]synthusers.Finding, synthusers.RunSummary, error) {
	c.lastReq = req
	c.calls++
	return nil, synthusers.RunSummary{}, nil
}

type testFetcher struct {
	base *url.URL
}

func (f *testFetcher) FetchPage(ctx context.Context, rawURL string) (*synthusers.FetchedPage, error) {
	return f.fetch(rawURL, 4<<20)
}
func (f *testFetcher) Fetch(ctx context.Context, rawURL string) (*synthusers.FetchedPage, error) {
	return f.fetch(rawURL, 512 << 10)
}
func (f *testFetcher) Client() *http.Client { return http.DefaultClient }
func (f *testFetcher) SubmitForm(ctx context.Context, action, method string, values url.Values) (*synthusers.FetchedPage, error) {
	return f.fetch(action, 4<<20)
}

func (f *testFetcher) fetch(rawURL string, maxBytes int64) (*synthusers.FetchedPage, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if !u.IsAbs() {
		u = f.base.ResolveReference(u)
	}
	resp, err := http.Get(u.String())
	if err != nil {
		return &synthusers.FetchedPage{URL: rawURL, Err: err}, nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		body = nil
	}
	if int64(len(body)) > maxBytes {
		body = body[:maxBytes]
	}
	return &synthusers.FetchedPage{
		URL:      rawURL,
		FinalURL: u.String(),
		Status:   resp.StatusCode,
		Header:   resp.Header,
		Body:     body,
	}, nil
}

const testHTML = `<html><body>
<form action="/login" method="post">
  <input name="username" type="text">
  <input name="password" type="password">
  <button type="submit">Sign in</button>
</form>
<a href="/contact">Contact</a>
</body></html>`

const contactHTML = `<html><body>
<form action="/contact" method="post">
  <input name="name" type="text">
  <input name="email" type="email">
  <textarea name="message"></textarea>
  <button type="submit">Send</button>
</form>
</body></html>`

func TestDiscoverFindsForms(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/":
			w.Write([]byte(testHTML))
		case "/contact":
			w.Write([]byte(contactHTML))
		case "/login":
			w.Write([]byte("welcome back"))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	target := &synthusers.Target{
		ID:       "test",
		StartURL: srv.URL,
		Mode:     synthusers.ModeBoth,
	}
	persona := synthusers.Persona{Name: "test"}

	inner := &captureRunner{}
	runner := New(Options{Enabled: true, MaxFlows: 10, MaxPages: 5, MaxDepth: 2}, inner)

	req := &synthusers.RunRequest{
		Target:  target,
		Persona: persona,
		Fetch:   &testFetcher{base: mustParse(srv.URL)},
	}

	flows, err := runner.discover(context.Background(), req)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(flows) == 0 {
		t.Fatal("discover found no flows")
	}
	for _, fl := range flows {
		t.Logf("flow: %s (kind=%s, form=%s)", fl.Name, fl.Kind, fl.Forms[0].Action)
	}
	foundLogin := false
	for _, fl := range flows {
		if fl.Kind == "login" {
			foundLogin = true
		}
	}
	if !foundLogin {
		t.Error("expected to discover a login flow")
	}
}

func mustParse(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}
