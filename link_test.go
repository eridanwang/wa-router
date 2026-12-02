package main

import (
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSplitAndDecodeLinkPath(t *testing.T) {
	tests := []struct {
		path, slug, message string
	}{
		// The examples table of the plan; browsers encode spaces and stop
		// the path at an unencoded "?".
		{"/web1", "web1", ""},
		{"/web1/Hi%20there", "web1", "Hi there"},
		{"/web1/How%20much%3F", "web1", "How much?"},
		{"/web1/How%20much", "web1", "How much"},
		{"/web1/1+1%3D2", "web1", "1+1=2"},
		{"/web1/50%25%20off", "web1", "50% off"},
		{"/web1/Bonjour%20%C3%A0%20vous", "web1", "Bonjour à vous"},
		{"/web1/Hi", "web1", "Hi"},
		// Slugs are matched case-insensitively.
		{"/Web1", "web1", ""},
		{"/WEB1/Hi", "web1", "Hi"},
		// Slashes: kept inside, dropped at the end unless encoded.
		{"/web1/", "web1", ""},
		{"/web1/Hi/there", "web1", "Hi/there"},
		{"/web1/Hi/", "web1", "Hi"},
		{"/web1/Hi//", "web1", "Hi"},
		{"/web1/Hi%2F", "web1", "Hi/"},
		// Line breaks stay; other control characters and invalid UTF-8 go.
		{"/web1/Hi%0AIs%20the%20blue%20dress%20available%3F", "web1", "Hi\nIs the blue dress available?"},
		{"/web1/a%00b%0Dc%09d%7Fe", "web1", "abcde"},
		{"/web1/%FF%FEok", "web1", "ok"},
		{"/web1/%E4%BD%A0%E5%A5%BD%F0%9F%91%8B", "web1", "你好👋"},
		{"/a_b-1/x", "a_b-1", "x"},
	}
	for _, tt := range tests {
		slug, raw, ok := splitLinkPath(tt.path)
		if !ok || slug != tt.slug {
			t.Errorf("splitLinkPath(%q) = %q, %v; want %q", tt.path, slug, ok, tt.slug)
			continue
		}
		if got := decodeMessage(raw); got != tt.message {
			t.Errorf("message of %q = %q; want %q", tt.path, got, tt.message)
		}
	}
}

func TestSplitLinkPathRejects(t *testing.T) {
	for _, p := range []string{"", "/", "//web1", "/-web1", "/_web1", "/web.1", "/favicon.ico", "/we b",
		"/" + strings.Repeat("a", 33), "/%2e%2e"} {
		if slug, _, ok := splitLinkPath(p); ok {
			t.Errorf("splitLinkPath(%q) accepted slug %q", p, slug)
		}
	}
	if !validSlug(strings.Repeat("a", 32)) || !validSlug("0") {
		t.Error("valid slugs rejected")
	}
}

func TestMessageIsCutAt1000Characters(t *testing.T) {
	long := strings.Repeat("é", 1200)
	got := decodeMessage(url.PathEscape(long))
	if n := utf8.RuneCountInString(got); n != 1000 {
		t.Fatalf("got %d characters, want 1000", n)
	}
}

func TestWaURL(t *testing.T) {
	tests := []struct{ phone, msg, want string }{
		{"12025550101", "", "https://wa.me/12025550101"},
		{"12025550101", "Hi there", "https://wa.me/12025550101?text=Hi%20there"},
		{"1", "1+1=2 & more?#%", "https://wa.me/1?text=1%2B1%3D2%20%26%20more%3F%23%25"},
		{"1", "Hi\nthere", "https://wa.me/1?text=Hi%0Athere"},
		{"1", "你好", "https://wa.me/1?text=%E4%BD%A0%E5%A5%BD"},
	}
	for _, tt := range tests {
		if got := waURL(tt.phone, tt.msg); got != tt.want {
			t.Errorf("waURL(%q, %q) = %q; want %q", tt.phone, tt.msg, got, tt.want)
		}
	}
}

func TestLongMessagesKeepTheRedirectSmall(t *testing.T) {
	msg := strings.Repeat("你好", 500) // 1,000 characters, 9,000 when encoded
	u := waURL("1", msg)
	text := strings.TrimPrefix(u, "https://wa.me/1?text=")
	if len(text) > maxEncodedText {
		t.Fatalf("encoded text is %d characters", len(text))
	}
	got, err := url.QueryUnescape(text)
	if err != nil || !strings.HasPrefix(msg, got) || utf8.RuneCountInString(got) != 333 {
		t.Fatalf("shortened message %q (%v)", got, err)
	}
	if short := waURL("1", "Hi there"); short != "https://wa.me/1?text=Hi%20there" {
		t.Fatalf("short messages are unchanged, got %q", short)
	}
}
