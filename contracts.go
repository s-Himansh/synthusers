package synthusers

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
)

// Checker inspects one fetched page and reports findings (problems or
// all-clear signals). Implementations live in the checks subpackage; wire
// them with Engine.Use.
type Checker interface {
	Name() string
	Check(c *CheckContext) []Finding
}

// CheckContext carries everything a checker needs: the page just fetched,
// its target, a context for probes, and a Fetcher for subresource checks
// (broken assets, link checks). ProbeCache deduplicates subresource probes
// across one run so a URL linked from many pages is fetched only once.
type CheckContext struct {
	Ctx        context.Context
	Target     *Target
	Page       *FetchedPage
	Fetch      Fetcher
	ProbeCache *ProbeCache
}

// ProbeCache caches subresource probe results for one run.
type ProbeCache struct {
	mu     sync.Mutex
	status map[string]int
	errs   map[string]string
}

func NewProbeCache() *ProbeCache {
	return &ProbeCache{status: map[string]int{}, errs: map[string]string{}}
}

// Get returns the cached result of a prior probe of urlKey.
func (pc *ProbeCache) Get(urlKey string) (status int, errText string, ok bool) {
	if pc == nil {
		return 0, "", false
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	st, ok := pc.status[urlKey]
	if !ok {
		return 0, "", false
	}
	return st, pc.errs[urlKey], true
}

// Put records a probe result.
func (pc *ProbeCache) Put(urlKey string, status int, errText string) {
	if pc == nil {
		return
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	pc.status[urlKey] = status
	pc.errs[urlKey] = errText
}

// Fetcher fetches a URL under the engine's rate limits and returns a
// (possibly truncated) response. Used by checkers to probe subresources.
type Fetcher interface {
	Fetch(ctx context.Context, rawURL string) (*FetchedPage, error)
}

// Runner executes one scheduled visit of a target: the explorer crawler
// (explorer package) and the journey player (journey package) implement it.
// The engine does not import them; wiring is done by the caller (daemon,
// tests) so the core stays dependency-free.
type Runner interface {
	Run(ctx context.Context, r *RunRequest) ([]Finding, RunSummary, error)
}

// RunRequest is what a runner gets for one visit.
type RunRequest struct {
	Target   *Target
	Persona  Persona
	Fetch    PageFetcher // rate-limited fetcher sharing the persona's cookies
	NoDelays bool        // true in tests: skip human think-time pauses
	Logger   *slog.Logger
	// CheckPage runs the registered checkers over a fetched page. Runners
	// call it after every page load; its findings join the run's findings.
	CheckPage func(ctx context.Context, target *Target, page *FetchedPage, fetch Fetcher) []Finding
	// OnStep is set when a single journey is being tried. Journey runners
	// call it after each step, with "" when the step passed.
	OnStep func(step int, problem string)
}

// RunSummary describes what a visit did.
type RunSummary struct {
	Pages    int // HTML pages loaded
	Requests int // total HTTP requests made (pages + assets + links)
	Persona  string
	Visited  []string // every page URL reached (HTML only), for JS sampling
	Error    string   // fatal run error, "" on success
}

// PageFetcher is the page-level fetch surface runners use: full bodies,
// per-run cookie jar, persona headers.
type PageFetcher interface {
	FetchPage(ctx context.Context, rawURL string) (*FetchedPage, error)
	Fetch(ctx context.Context, rawURL string) (*FetchedPage, error) // probes: small bodies
	Client() *http.Client
	// SubmitForm sends a form the way a browser does: GET moves the values
	// into the query string, POST sends an urlencoded body. Redirect
	// chains are followed and cookies (logins) are kept.
	SubmitForm(ctx context.Context, action, method string, values url.Values) (*FetchedPage, error)
}

// JSRunner loads pages in a real browser to catch client-side errors
// (implemented by the jserror package via chromedp). Optional.
type JSRunner interface {
	Healthy() bool
	CheckURL(ctx context.Context, t *Target, pageURL string, persona Persona) ([]Finding, error)
}
