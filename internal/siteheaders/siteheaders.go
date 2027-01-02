// Package siteheaders adds a target's custom headers to what Chrome sends.
package siteheaders

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/s-Himansh/synthusers"
	"github.com/s-Himansh/synthusers/internal/site"
)

// Send makes the tab send t.Headers to t's own site until tab is cancelled.
// The headers often hold access tokens, so Chrome's simpler
// setExtraHTTPHeaders, which sends them to every site a page uses, won't do.
func Send(tab context.Context, t *synthusers.Target) error {
	headers := http.Header{}
	for name, value := range t.Headers {
		headers.Set(name, value)
	}
	// Go leaves these out of plain HTTP visits too; Chrome refuses them.
	for _, name := range []string{"Host", "Content-Length", "Transfer-Encoding", "Trailer"} {
		headers.Del(name)
	}
	if len(headers) == 0 {
		return nil
	}
	// As a header it would replace the cookies the site sets, such as a login.
	var cookies []*network.CookieParam
	if line := headers.Get("Cookie"); line != "" {
		parsed, err := http.ParseCookie(line)
		if err != nil {
			return fmt.Errorf("the site's custom Cookie header: %w", err)
		}
		for _, c := range parsed {
			cookies = append(cookies, &network.CookieParam{Name: c.Name, Value: c.Value, URL: t.StartURL, Path: "/"})
		}
		headers.Del("Cookie")
	}
	origins, err := site.Origins(t.StartURL)
	if err != nil {
		return err
	}
	var patterns []*fetch.RequestPattern
	for _, origin := range origins {
		patterns = append(patterns, &fetch.RequestPattern{URLPattern: origin + "/*"})
	}

	err = chromedp.Listen(tab, func(ev any) {
		if e, ok := ev.(*fetch.EventRequestPaused); ok {
			go resume(tab, e, headers) // the listener itself may not send commands
		}
	})
	if err != nil {
		return err
	}
	return chromedp.Do(tab, chromedp.Func(func(ctx context.Context, tab *chromedp.Target) error {
		if len(cookies) > 0 {
			if _, err := cdp.Call(ctx, tab, network.SetCookies, network.SetCookiesParams{Cookies: cookies}); err != nil {
				return err
			}
		}
		_, err := cdp.Call(ctx, tab, fetch.Enable, fetch.EnableParams{Patterns: patterns})
		return err
	}))
}

// resume lets a paused request continue with the headers added.
func resume(tab context.Context, e *fetch.EventRequestPaused, headers http.Header) {
	var entries []*fetch.HeaderEntry
	for name, value := range e.Request.Headers {
		if _, replaced := headers[http.CanonicalHeaderKey(name)]; !replaced {
			entries = append(entries, &fetch.HeaderEntry{Name: name, Value: fmt.Sprint(value)})
		}
	}
	for name := range headers {
		entries = append(entries, &fetch.HeaderEntry{Name: name, Value: headers.Get(name)})
	}
	_ = chromedp.Do(tab, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, fetch.ContinueRequest,
			fetch.ContinueRequestParams{RequestID: e.RequestID, Headers: entries})
		if err == nil || ctx.Err() != nil {
			return err
		}
		// Left paused, the page would hang with nothing saying why.
		slog.Warn("Chrome refused a request with the site's custom headers", "url", e.Request.URL, "err", err)
		_, err = cdp.Call(ctx, t, fetch.FailRequest,
			fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
		return err
	}))
}
