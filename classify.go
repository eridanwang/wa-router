package main

import (
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// Click kinds, stored in clicks.kind and agg_hourly.kind.
const (
	kindNew         = 1 // no valid memory for this site
	kindReturning   = 2 // went back to the remembered number
	kindReassigned  = 3 // remembered number unavailable; another one assigned and remembered
	kindUnavailable = 4 // no number available
)

// Device codes stored in clicks.device; agg_dim stores their names.
const (
	deviceAndroid = 1
	deviceIOS     = 2
	deviceDesktop = 3
	deviceOther   = 4
)

var deviceNames = [...]string{deviceAndroid: "android", deviceIOS: "ios", deviceDesktop: "desktop", deviceOther: "other"}

// Opening-app codes stored in clicks.app; agg_dim stores their names.
const (
	appBrowser   = 1
	appFacebook  = 2
	appInstagram = 3
	appMessenger = 4
	appTikTok    = 5
	appSnapchat  = 6
	appOther     = 7 // the built-in browser of another app
)

var appNames = [...]string{
	appBrowser: "browser", appFacebook: "facebook", appInstagram: "instagram", appMessenger: "messenger",
	appTikTok: "tiktok", appSnapchat: "snapchat", appOther: "other_app",
}

// visit is what the link handler learns about one request.
type visit struct {
	automated bool
	ipKey     string // client address; IPv6 grouped per /64
	country   string // ISO code from Cloudflare; empty when unknown
	device    int
	app       int
	channel   string // ?src= tag in lowercase; empty when none
	referrer  string // referring host without www.; empty for direct visits
}

func classifyRequest(r *http.Request, trusted bool) visit {
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	return visit{
		automated: isAutomated(r, ua),
		ipKey:     ipKey(clientIP(r, trusted)),
		country:   countryOf(r, trusted),
		device:    deviceOf(ua),
		app:       appOf(ua),
		channel:   channelTag(r.URL.RawQuery),
		referrer:  referrerHost(r.Header.Get("Referer")),
	}
}

// isAutomated reports requests that are redirected but never counted:
// anything but GET, prefetches and previews, Cloudflare Workers, and
// crawlers, link-preview fetchers, HTTP libraries and headless browsers.
// ua must be lowercase.
func isAutomated(r *http.Request, ua string) bool {
	if r.Method != http.MethodGet || ua == "" || ua == "node" || r.Header.Get("CF-Worker") != "" {
		return true
	}
	for _, h := range [...]string{"Sec-Purpose", "Purpose", "X-Purpose", "X-Moz"} {
		v := strings.ToLower(r.Header.Get(h))
		if strings.Contains(v, "prefetch") || strings.Contains(v, "prerender") || strings.Contains(v, "preview") {
			return true
		}
	}
	ua = strings.ReplaceAll(ua, "cubot", "") // a phone brand, not a crawler
	for _, t := range automatedUA {
		if strings.Contains(ua, t) {
			return true
		}
	}
	return false
}

// automatedUA holds lowercase User-Agent fragments. In-app browsers of
// Facebook, Instagram, TikTok and similar apps match none of them: they
// count as people.
var automatedUA = []string{
	// Crawlers in general: "Googlebot/2.1", "AdsBot-Google", "(compatible; SemrushBot; +http://...)".
	"bot/", "bot-", "bot;", "bot)", "bot ", "crawl", "spider", "slurp", "+http", "preview",
	// Link-preview fetchers of chat and social apps.
	"facebookexternalhit", "facebookcatalog", "facebot", "meta-externalagent", "meta-externalfetcher",
	"whatsapp/", "twitterbot", "slackbot", "telegrambot", "discordbot", "linkedinbot", "skypeuripreview",
	"embedly", "iframely", "vkshare", "redditbot", "pinterest/0.", "snap url preview", "mastodon/",
	// Other Google and AI fetchers, uptime checks and scanners.
	"google-inspectiontool", "googleother", "google-read-aloud", "feedfetcher", "mediapartners-google",
	"apis-google", "perplexity", "pingdom", "statuscake", "gtmetrix", "zgrab", "masscan", "nmap", "nuclei", "censys",
	// Headless and automated browsers.
	"headlesschrome", "phantomjs", "lighthouse", "pagespeed", "puppeteer", "playwright", "selenium",
	// HTTP libraries and command-line tools.
	"curl/", "wget/", "python-", "python/", "aiohttp", "httpx", "go-http-client", "okhttp", "java/",
	"apache-httpclient", "libwww-perl", "lwp::", "node-fetch", "axios/", "undici", "postmanruntime",
	"insomnia", "httpie", "scrapy", "dart/", "guzzlehttp", "php/", "ruby", "faraday", "deno/", "bun/",
	"reqwest", "http.rb", "winhttp", "powershell", "wordpress/", "dalvik/",
}

// deviceOf classifies a lowercase User-Agent as Android, iOS, Desktop or Other.
func deviceOf(ua string) int {
	switch {
	case strings.Contains(ua, "iphone"), strings.Contains(ua, "ipad"), strings.Contains(ua, "ipod"):
		return deviceIOS
	case strings.Contains(ua, "android"):
		return deviceAndroid
	case strings.Contains(ua, "windows nt"), strings.Contains(ua, "macintosh"), strings.Contains(ua, "x11"):
		return deviceDesktop
	}
	return deviceOther
}

// appOf tells which app's built-in browser opened the link, from a lowercase
// User-Agent; ordinary browsers give appBrowser.
func appOf(ua string) int {
	switch {
	case strings.Contains(ua, "instagram"):
		return appInstagram
	case strings.Contains(ua, "fban/messenger"), strings.Contains(ua, "orca-android"), strings.Contains(ua, "messengerlite"):
		return appMessenger
	case strings.Contains(ua, "fban/"), strings.Contains(ua, "fbav/"), strings.Contains(ua, "fb_iab/"), strings.Contains(ua, "fbios"):
		return appFacebook
	case strings.Contains(ua, "tiktok"), strings.Contains(ua, "musical_ly"), strings.Contains(ua, "bytedancewebview"), strings.Contains(ua, "trill_"):
		return appTikTok
	case strings.Contains(ua, "snapchat"):
		return appSnapchat
	case strings.Contains(ua, "; wv)"), // Android WebView
		deviceOf(ua) == deviceIOS && !strings.Contains(ua, "safari/"), // iOS WebView
		strings.Contains(ua, "line/"), strings.Contains(ua, "micromessenger"),
		strings.Contains(ua, "twitter for"), strings.Contains(ua, "twitterandroid"),
		strings.Contains(ua, "linkedinapp"), strings.Contains(ua, "pinterest"), strings.Contains(ua, "kakaotalk"),
		strings.Contains(ua, "zalo"):
		return appOther
	}
	return appBrowser
}

// countryOf returns Cloudflare's country code, trusted only on requests that
// carry the origin secret. XX (unknown) becomes empty; T1 marks Tor.
func countryOf(r *http.Request, trusted bool) string {
	if !trusted {
		return ""
	}
	c := strings.ToUpper(strings.TrimSpace(r.Header.Get("CF-IPCountry")))
	if len(c) != 2 || c == "XX" {
		return ""
	}
	for i := 0; i < 2; i++ {
		if ch := c[i]; (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') {
			return ""
		}
	}
	return c
}

// channelTag returns the ?src= tag: up to 32 characters from A-Z a-z 0-9 _ . -
// in lowercase, with every other character removed.
func channelTag(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	q, _ := url.ParseQuery(rawQuery)
	var b strings.Builder
	for _, c := range q.Get("src") {
		if b.Len() == 32 {
			break
		}
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '.', c == '-':
			b.WriteRune(c)
		case c >= 'A' && c <= 'Z':
			b.WriteRune(c + 'a' - 'A')
		}
	}
	return b.String()
}

// referrerHost returns the lowercase host of the Referer header without a
// leading "www.", or empty for direct visits and unusable values.
func referrerHost(ref string) string {
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	h := strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
	if h == "" || len(h) > 253 {
		return ""
	}
	for i := 0; i < len(h); i++ {
		if c := h[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '-' && c != '_' && c != ':' {
			return ""
		}
	}
	return h
}

// clientIP is the visitor's address: Cloudflare's CF-Connecting-IP on
// requests that carry the origin secret, otherwise the address the local web
// server forwards, otherwise the peer address.
func clientIP(r *http.Request, trusted bool) netip.Addr {
	if trusted {
		if a, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); err == nil {
			return a.Unmap()
		}
	}
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	if peer.Addr().IsLoopback() {
		if a, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
			return a.Unmap()
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			last := xff[strings.LastIndexByte(xff, ',')+1:]
			if a, err := netip.ParseAddr(strings.TrimSpace(last)); err == nil {
				return a.Unmap()
			}
		}
	}
	return peer.Addr().Unmap()
}

// ipKey is the key the limits count by. IPv6 addresses are grouped per /64,
// the block one subscriber usually gets.
func ipKey(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	if a.Is6() {
		p, _ := a.WithZone("").Prefix(64)
		return p.String()
	}
	return a.String()
}
