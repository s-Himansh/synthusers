package synthusers

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/s-Himansh/synthusers/internal/site"
)

// fetcherFor builds the per-run fetch surface: the shared rate-limited
// transport, the persona's cookie jar and headers, and the target's TLS
// policy.
func (e *Engine) fetcherFor(t *Target, persona Persona) *runFetcher {
	return &runFetcher{engine: e, target: t, persona: persona}
}

// NewFetcher returns a fetch surface for custom runners: rate-limited by
// the engine, keyed to the persona's cookie jar (so sessions persist) and
// honoring the target's TLS policy. Useful when embedding the library with
// your own Runner implementations.
func (e *Engine) NewFetcher(t *Target, persona Persona) PageFetcher {
	return e.fetcherFor(t, persona)
}

type runFetcher struct {
	engine     *Engine
	target     *Target
	persona    Persona
	once       sync.Once
	client     *http.Client
	requests   atomic.Int64 // every outbound request, pages and probes alike
	probeCache *ProbeCache  // per-run subresource probe results
	runID      string       // live-event run id; "" outside engine runs
}

// RequestCount reports how many HTTP requests this run's fetcher made.
func (rf *runFetcher) RequestCount() int64 { return rf.requests.Load() }

func (rf *runFetcher) Client() *http.Client {
	rf.init()
	return rf.client
}

func (rf *runFetcher) init() {
	rf.once.Do(func() {
		if rf.probeCache == nil {
			rf.probeCache = NewProbeCache()
		}
		jar := rf.engine.personas.jar(rf.persona.Name, rf.target.ID)
		c := *rf.engine.client // shallow copy: shares the safe transport
		c.Jar = jar
		if rf.target.InsecureSkipVerify {
			tr := rf.engine.baseRT.Clone()
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
			c.Transport = &limitingTransport{base: tr, limiter: rf.engine.limiter}
		}
		rf.client = &c
	})
}

func (rf *runFetcher) do(ctx context.Context, kind, rawURL string, maxBytes int64) (*FetchedPage, error) {
	rf.init()
	rf.requests.Add(1)
	page, err := rf.engine.doFetch(ctx, rf.client, rf.target, rf.persona, http.MethodGet, rawURL, nil, "", maxBytes)
	if err == nil {
		rf.emitFetch(kind, http.MethodGet, rawURL, page)
	}
	return page, err
}

// SubmitForm implements PageFetcher.SubmitForm.
func (rf *runFetcher) SubmitForm(ctx context.Context, action, method string, values url.Values) (*FetchedPage, error) {
	rf.init()
	method = strings.ToUpper(method)
	if method == "" {
		method = http.MethodGet
	}
	rf.requests.Add(1)
	switch method {
	case http.MethodGet:
		u, err := url.Parse(action)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		for k, vs := range values {
			for _, v := range vs {
				q.Add(k, v) // Add keeps multi-value fields (multi-select, repeated inputs)
			}
		}
		u.RawQuery = q.Encode()
		return rf.formDone(method, action)(rf.engine.doFetch(ctx, rf.client, rf.target, rf.persona, http.MethodGet, u.String(), nil, "", rf.engine.cfg.MaxBodyBytes))
	default:
		body := strings.NewReader(values.Encode())
		return rf.formDone(method, action)(rf.engine.doFetch(ctx, rf.client, rf.target, rf.persona, method, action, body, "application/x-www-form-urlencoded", rf.engine.cfg.MaxBodyBytes))
	}
}

// formDone reports a finished form submission as a live event.
func (rf *runFetcher) formDone(method, action string) func(*FetchedPage, error) (*FetchedPage, error) {
	return func(page *FetchedPage, err error) (*FetchedPage, error) {
		if err == nil {
			rf.emitFetch(LiveForm, method, action, page)
		}
		return page, err
	}
}

func (rf *runFetcher) FetchPage(ctx context.Context, rawURL string) (*FetchedPage, error) {
	return rf.do(ctx, LivePage, rawURL, rf.engine.cfg.MaxBodyBytes)
}

func (rf *runFetcher) Fetch(ctx context.Context, rawURL string) (*FetchedPage, error) {
	const probeBytes = 512 << 10
	return rf.do(ctx, LiveProbe, rawURL, probeBytes)
}

type urlFilterKey struct{}

// ErrURLFiltered distinguishes a deliberately skipped URL from an outage.
var ErrURLFiltered = errors.New("URL excluded by visit policy")

// WithURLFilter restricts the engine's HTTP fetches, including redirect hops,
// for the lifetime of this context. It does not control browser networking.
func WithURLFilter(ctx context.Context, allow func(*url.URL) bool) context.Context {
	return context.WithValue(ctx, urlFilterKey{}, allow)
}

// doFetch executes one request with timing, redirect tracking and body
// limits. Transport errors are returned as data (page.Err), not Go errors.
func (e *Engine) doFetch(ctx context.Context, client *http.Client, t *Target, persona Persona, method, rawURL string, body io.Reader, contentType string, maxBytes int64) (*FetchedPage, error) {
	reqCtx, cancel := context.WithTimeout(ctx, e.cfg.Timeout)
	defer cancel()
	// Per-target rate-limit override: the limiting transport reads it from
	// the request context. (First target to touch a host's bucket sets the
	// bucket's pace.)
	if t.RateLimit > 0 {
		reqCtx = WithRPS(reqCtx, t.RateLimit)
	}

	req, err := http.NewRequestWithContext(reqCtx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	allow, _ := ctx.Value(urlFilterKey{}).(func(*url.URL) bool)
	if allow != nil && !allow(req.URL) {
		return nil, ErrURLFiltered
	}
	origins, _ := site.Origins(t.StartURL) // without a start URL, no site gets the headers
	onSite := func(u *url.URL) bool { return slices.Contains(origins, site.OriginOf(u)) }
	setPersonaHeaders(req, persona)
	if onSite(req.URL) {
		for k, v := range t.Headers {
			req.Header.Set(k, v)
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	// Track redirect hops for checker diagnostics.
	var hops []string
	c := *client
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if allow != nil && !allow(r.URL) {
			return ErrURLFiltered
		}
		hops = append(hops, via[len(via)-1].URL.String())
		if len(via) > 10 {
			return errors.New("stopped after 10 redirects")
		}
		// Go copies the first request's headers to every hop, and drops only
		// some of them, such as Authorization, when the host changes.
		if onSite(r.URL) {
			for k, v := range t.Headers {
				if r.Header.Get(k) == "" || !onSite(via[len(via)-1].URL) {
					r.Header.Set(k, v)
				}
			}
			return nil
		}
		for k := range t.Headers {
			r.Header.Del(k)
		}
		setPersonaHeaders(r, persona)
		return nil
	}

	start := e.cfg.Now()
	resp, err := c.Do(req)
	latency := e.cfg.Now().Sub(start)
	page := &FetchedPage{URL: rawURL, Latency: latency, Persona: persona.Name}
	if err != nil {
		// Transport errors are data for checkers, not runner errors.
		page.Err = err
		page.Redirects = hops
		return page, nil
	}
	defer resp.Body.Close()
	page.Status = resp.StatusCode
	page.Proto = resp.Proto
	page.Header = resp.Header
	page.TLS = resp.TLS
	page.FinalURL = resp.Request.URL.String()
	page.Redirects = hops
	pageBody, readErr := ioLimit(resp.Body, maxBytes)
	page.Body = pageBody
	if readErr != nil && page.Err == nil {
		page.Err = readErr
	}
	return page, nil
}

func setPersonaHeaders(req *http.Request, persona Persona) {
	if persona.UserAgent != "" {
		req.Header.Set("User-Agent", persona.UserAgent)
	}
	if persona.AcceptLanguage != "" {
		req.Header.Set("Accept-Language", persona.AcceptLanguage)
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	for k, v := range persona.Headers {
		req.Header.Set(k, v)
	}
}

// ioLimit reads up to max bytes from r.
func ioLimit(r io.Reader, max int64) ([]byte, error) {
	if max <= 0 {
		max = 4 << 20
	}
	buf, err := io.ReadAll(io.LimitReader(r, max))
	if err != nil && len(buf) > 0 {
		return buf, nil // partial body is still useful
	}
	return buf, err
}
