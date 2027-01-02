// Package site decides which addresses belong to a target's own site, and so
// may receive its custom headers, which often hold access tokens.
package site

import (
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// Origins lists the site's origins: the start URL's host, with and without
// "www." because sites redirect between the two. An http site may move to
// https, never back: that would send the headers unencrypted.
func Origins(startURL string) ([]string, error) {
	u, err := url.Parse(startURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid start_url %q", startURL)
	}
	host := strings.TrimPrefix(hostOf(u), "www.")
	origins := []string{"https://" + host, "https://www." + host}
	if strings.EqualFold(u.Scheme, "http") {
		origins = append(origins, "http://"+host, "http://www."+host)
	}
	return origins, nil
}

// OriginOf gives a URL's origin the way a browser writes it.
func OriginOf(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + hostOf(u)
}

func hostOf(u *url.URL) string {
	host := strings.ToLower(u.Host)
	switch strings.ToLower(u.Scheme) {
	case "http":
		host = strings.TrimSuffix(host, ":80")
	case "https":
		host = strings.TrimSuffix(host, ":443")
	}
	if ascii, err := httpguts.PunycodeHostPort(host); err == nil {
		return ascii
	}
	return host
}
