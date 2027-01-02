// Package siteheaders adds a target's custom headers to what Chrome sends.
package siteheaders

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"golang.org/x/net/http/httpguts"

	"github.com/s-Himansh/synthusers"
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
	patterns, err := sitePatterns(t.StartURL)
	if err != nil {
		return err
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

// sitePatterns matches the start URL's host, with and without "www." because
// sites redirect between the two. An http site may move to https, never back:
// that would send the headers unencrypted.
func sitePatterns(startURL string) ([]*fetch.RequestPattern, error) {
	u, err := url.Parse(synthusers.NormalizeURLKey(startURL))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid start_url %q", startURL)
	}
	host, err := httpguts.PunycodeHostPort(u.Host)
	if err != nil {
		return nil, fmt.Errorf("invalid start_url %q: %w", startURL, err)
	}
	host = strings.TrimPrefix(host, "www.")
	schemes := []string{"https"}
	if u.Scheme == "http" {
		schemes = append(schemes, "http")
	}
	var out []*fetch.RequestPattern
	for _, scheme := range schemes {
		for _, h := range []string{host, "www." + host} {
			out = append(out, &fetch.RequestPattern{URLPattern: scheme + "://" + h + "/*"})
		}
	}
	return out, nil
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
