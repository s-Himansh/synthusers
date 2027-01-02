package browserjourney

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/security"
	"github.com/chromedp/chromedp"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/internal/siteheaders"
)

const (
	pollEvery   = 100 * time.Millisecond
	settleDelay = 300 * time.Millisecond // lets hydration run and navigations start
)

// session is one visitor's browser tab. It lives in its own browser context,
// so cookies and storage never leak between visits or concurrent visitors.
type session struct {
	run     context.Context // the visit; cancelling it aborts the current step
	tab     context.Context
	timeout time.Duration // bounds one step
	wait    time.Duration // how long a step waits for its element or expectation
	nav     navigation
}

// openSession opens the tab. The returned func closes it and drops its cookies.
func (r *Runner) openSession(run context.Context, target *synthusers.Target) (*session, context.CancelFunc, error) {
	tab, cancelTab := chromedp.NewContext(r.baseCtx, chromedp.WithNewBrowserContext())
	stop := context.AfterFunc(run, cancelTab)
	closeTab := func() { stop(); cancelTab() }

	// The first use of a tab binds its lifetime to the context passed, so
	// this must be the tab itself and not a context with a step timeout.
	guard := time.AfterFunc(r.opts.Timeout, cancelTab)
	defer guard.Stop()
	s := &session{run: run, tab: tab, timeout: r.opts.Timeout, wait: r.opts.Wait}
	err := chromedp.Do(tab, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		s.nav.frame = cdp.FrameID(t.TargetID) // a page's main frame shares its id
		return nil
	}))
	if err == nil {
		err = chromedp.Listen(tab, s.nav.observe)
	}
	if err == nil {
		err = chromedp.Do(tab, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			if _, err := cdp.Call(ctx, t, network.Enable, network.EnableParams{}); err != nil {
				return err
			}
			// Per tab, so other targets sharing this browser keep TLS verification.
			_, err := cdp.Call(ctx, t, security.SetIgnoreCertificateErrors,
				security.SetIgnoreCertificateErrorsParams{Ignore: target.InsecureSkipVerify})
			return err
		}))
	}
	if err == nil {
		err = siteheaders.Send(tab, target)
	}
	if err != nil {
		closeTab()
		return nil, nil, fmt.Errorf("open browser tab: %w", err)
	}
	return s, closeTab, nil
}

// step runs fn under the step timeout and aborts it when the visit ends.
func (s *session) step(fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(s.tab, s.timeout)
	defer cancel()
	defer context.AfterFunc(s.run, cancel)()
	err := fn(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("timed out after %s", s.timeout)
	}
	return err
}

// poll retries probe until it returns "" or the wait is over, then reports
// the last reason. Errors are retried too: reading a page that is being
// replaced by a navigation fails transiently. Probes must be repeatable.
func (s *session) poll(ctx context.Context, probe func(ctx context.Context) (string, error)) error {
	ctx, cancel := context.WithTimeout(ctx, s.wait)
	defer cancel()
	last := ""
	for {
		why, err := probe(ctx)
		if err == nil && why == "" {
			return nil
		}
		if err == nil {
			last = why
		} else if last == "" && ctx.Err() == nil {
			last = err.Error()
		}
		if sleepCtx(ctx, pollEvery) != nil {
			if last == "" {
				last = "page did not respond"
			}
			return fmt.Errorf("%s (waited %s)", last, s.wait)
		}
	}
}

// goTo opens abs and returns the final URL after redirects.
func (s *session) goTo(abs string) (final string, err error) {
	err = s.step(func(ctx context.Context) error {
		if err := chromedp.Do(ctx,
			chromedp.Navigate(abs),
			chromedp.WaitReady("html"),
			chromedp.Sleep(settleDelay),
		); err != nil {
			return err
		}
		final, err = chromedp.Run(ctx, chromedp.Location())
		return err
	})
	return final, err
}

//go:embed words.js
var wordsJS string

// finder is a JavaScript expression that gives {el, name} or {why}.
type finder string

func byCSS(selector string) finder {
	return finder(fmt.Sprintf(`(function(sel){
		var el = document.querySelector(sel);
		return el ? { el: el, name: sel } : { why: "element not found: " + sel };
	})(%s)`, jsString(cssSelector(selector))))
}

func byWords(kind, words string) finder {
	return finder(fmt.Sprintf("%s(%s, %s)", strings.TrimSpace(wordsJS[strings.Index(wordsJS, "(function"):]), jsString(kind), jsString(words)))
}

// fill sets a field the way typing does. The value goes through the
// element's native setter because React replaces `value` on the element and
// ignores input events for values assigned through its replacement.
func (s *session) fill(find finder, value string) error {
	js := fmt.Sprintf(`(function(found, value){
		var el = found.el;
		if (!el) return found.why;
		if (el.disabled) return "field is disabled: " + found.name;
		if (found.option && el.tagName === "SELECT") {
			var option = found.option(value);
			if (option.why) return option.why;
			value = option.value;
		}
		el.focus();
		var native = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value");
		if (native && native.set) native.set.call(el, value); else el.value = value;
		el.dispatchEvent(new Event("input", { bubbles: true }));
		el.dispatchEvent(new Event("change", { bubbles: true }));
		return "";
	})(%s, %s)`, find, jsString(value))
	return s.step(func(ctx context.Context) error {
		return s.poll(ctx, evalProbe(js))
	})
}

// click waits for the element to be visible and enabled, clicks it, and
// waits for the page it leads to, if any.
func (s *session) click(find finder) error {
	// Checked in the page: chromedp.WaitEnabled reads a cached copy of the
	// attributes and can miss a button that becomes enabled later.
	ready := fmt.Sprintf(`(function(found){
		var el = found.el;
		if (!el) return found.why;
		if (!el.getClientRects().length || getComputedStyle(el).visibility !== "visible") return "element is not visible: " + found.name;
		if (el.matches(":disabled")) return "element is disabled: " + found.name;
		return "";
	})(%s)`, find)
	return s.step(func(ctx context.Context) error {
		if err := s.poll(ctx, evalProbe(ready)); err != nil {
			return err
		}
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.JSPath(find+".el"))); err != nil {
			return err
		}
		return s.settle(ctx)
	})
}

// submit clicks the form's submit button, or submits it directly when it has
// none. With allow set (generated journeys) it rechecks the form's live
// destination first: a script may have changed the action since discovery.
func (s *session) submit(selector string, allow func(*url.URL) bool) error {
	sel := jsString(cssSelector(selector))
	const button = `el.querySelector('input[type=submit], button[type=submit], button:not([type])')`
	ready := fmt.Sprintf(`(function(sel){
		var el = document.querySelector(sel);
		if (!el) return "form not found: " + sel;
		var btn = %s;
		if (btn && btn.disabled) return "submit button is disabled: " + sel;
		return "";
	})(%s)`, button, sel)
	return s.step(func(ctx context.Context) error {
		if err := s.poll(ctx, evalProbe(ready)); err != nil {
			return err
		}
		expected := ""
		if allow != nil {
			action, err := chromedp.Run(ctx, chromedp.Evaluate[string](
				fmt.Sprintf(`document.querySelector(%s)?.action || ""`, sel)))
			if err != nil {
				return err
			}
			u, err := url.Parse(action)
			if err != nil || !allow(u) {
				return errors.New("form action outside the allowed site")
			}
			expected = action
		}
		// Runs once, never retried: a second submit could place a second order.
		fire := fmt.Sprintf(`(function(sel, expected){
			var el = document.querySelector(sel);
			if (!el) return "form not found: " + sel;
			if (expected && (el.action !== expected || el.querySelector('[formaction],[formmethod]'))) {
				return "form action changed";
			}
			var btn = %s;
			if (btn) btn.click(); else HTMLFormElement.prototype.requestSubmit.call(el);
			return "";
		})(%s, %s)`, button, sel, jsString(expected))
		why, err := chromedp.Run(ctx, chromedp.Evaluate[string](fire))
		if err != nil {
			return err
		}
		if why != "" {
			return errors.New(why)
		}
		return s.settle(ctx)
	})
}

// settle waits for the navigation an action started, if it started one, so
// later steps never read the page being left.
func (s *session) settle(ctx context.Context) error {
	if err := sleepCtx(ctx, settleDelay); err != nil {
		return err
	}
	for {
		d, loading := s.nav.state()
		if d.err != "" {
			return errors.New("navigation failed: " + d.err)
		}
		if !loading {
			parsing, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`document.readyState === "loading"`))
			if err == nil && !parsing {
				return nil
			}
		}
		if err := sleepCtx(ctx, pollEvery); err != nil {
			return err
		}
	}
}

// location returns the tab's current URL, or fallback when unreadable.
func (s *session) location(fallback string) string {
	_ = s.step(func(ctx context.Context) error {
		cur, err := chromedp.Run(ctx, chromedp.Location())
		if err == nil {
			fallback = cur
		}
		return err
	})
	return fallback
}

// html returns the rendered DOM.
func (s *session) html() (out string, err error) {
	err = s.step(func(ctx context.Context) error {
		out, err = chromedp.Run(ctx, chromedp.Evaluate[string](`document.documentElement.outerHTML`))
		return err
	})
	return out, err
}

// evalProbe wraps a script returning "" when done, or why it is not yet.
func evalProbe(js string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		return chromedp.Run(ctx, chromedp.Evaluate[string](js))
	}
}

func jsString(s string) string {
	b, _ := json.Marshal(s) // marshalling a string cannot fail
	return string(b)
}

// document describes the response behind the tab's current page.
type document struct {
	status  int
	header  http.Header
	latency time.Duration // request to response headers, redirects included
	err     string        // network error of the last navigation
}

// navigation follows the main frame's document requests. Chrome's events are
// the only source of a page's HTTP status.
type navigation struct {
	frame cdp.FrameID

	mu      sync.Mutex
	request network.RequestID
	started cdp.MonotonicTime
	loading bool
	doc     document
}

func (n *navigation) state() (document, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.doc, n.loading
}

// observe runs on chromedp's event loop: it must be quick and send no commands.
func (n *navigation) observe(ev any) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch e := ev.(type) {
	case *network.EventRequestWillBeSent:
		if e.Type != network.ResourceTypeDocument || e.FrameID != n.frame {
			return
		}
		if e.RedirectResponse == nil {
			n.started = e.Timestamp
		}
		n.request, n.loading, n.doc.err = e.RequestID, true, ""
	case *network.EventResponseReceived:
		if e.RequestID != n.request || e.Response == nil {
			return
		}
		h := http.Header{}
		for k, v := range e.Response.Headers {
			h.Set(k, fmt.Sprint(v))
		}
		n.doc = document{
			status:  int(e.Response.Status),
			header:  h,
			latency: time.Duration((e.Timestamp.Float64() - n.started.Float64()) * float64(time.Second)),
		}
	case *page.EventFrameNavigated: // the new document replaced the old one
		if e.Frame != nil && e.Frame.ID == n.frame {
			n.loading = false
		}
	case *network.EventLoadingFailed:
		if e.RequestID != n.request || !n.loading {
			return
		}
		n.loading = false
		// Downloads, 204s and superseded navigations abort; the page stays.
		if !e.Canceled && e.ErrorText != "net::ERR_ABORTED" {
			n.doc = document{err: e.ErrorText}
		}
	}
}
