package site

import (
	"net/url"
	"slices"
	"testing"
)

func TestOrigins(t *testing.T) {
	for _, tc := range []struct {
		start, url string
		want       bool
	}{
		{"https://Shop.test:443/a?b", "https://shop.test/c", true},
		{"https://shop.test", "https://SHOP.test:443", true},
		{"https://shop.test", "https://www.shop.test/", true},
		{"https://www.shop.test", "https://shop.test/", true},
		{"http://shop.test", "https://shop.test/", true},
		{"https://shop.test", "http://shop.test/", false}, // unencrypted
		{"https://shop.test", "https://cdn.shop.test/", false},
		{"https://shop.test", "https://shop.test.evil.test/", false},
		{"https://shop.test", "https://shop.test@evil.test/", false},
		{"https://shop.test", "https://shop.test:8443/", false},
		{"https://shop.test:8443", "https://shop.test:8443/", true},
		{"http://[::1]:80", "http://[::1]/", true},
		{"https://bücher.test", "https://xn--bcher-kva.test/", true},
	} {
		origins, err := Origins(tc.start)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(tc.url)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(origins, OriginOf(u)); got != tc.want {
			t.Errorf("site %s, url %s: got %v, want %v", tc.start, tc.url, got, tc.want)
		}
	}
	if _, err := Origins("/no-host"); err == nil {
		t.Error("a start URL without a host must be refused")
	}
}
