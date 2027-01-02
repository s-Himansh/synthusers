package siteheaders

import (
	"strings"
	"testing"
)

func TestSitePatterns(t *testing.T) {
	for _, tc := range []struct{ start, want string }{
		{"https://Shop.test:443/a?b", "https://shop.test/* https://www.shop.test/*"}, // never plain http
		{"http://www.shop.test", "https://shop.test/* https://www.shop.test/* http://shop.test/* http://www.shop.test/*"},
		{"https://shop.test:8443", "https://shop.test:8443/* https://www.shop.test:8443/*"},
		{"https://bücher.test", "https://xn--bcher-kva.test/* https://www.xn--bcher-kva.test/*"},
	} {
		patterns, err := sitePatterns(tc.start)
		if err != nil {
			t.Errorf("%s: %v", tc.start, err)
		}
		var got []string
		for _, p := range patterns {
			got = append(got, p.URLPattern)
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.start, strings.Join(got, " "), tc.want)
		}
	}
	if _, err := sitePatterns("/no-host"); err == nil {
		t.Error("a start URL without a host must be refused")
	}
}
