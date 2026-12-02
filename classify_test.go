package main

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// Real User-Agent strings of the kinds of clients the link sees.
var userAgents = []struct {
	name      string
	ua        string
	automated bool
	device    int
	app       int
}{
	{"Chrome on Android", "Mozilla/5.0 (Linux; Android 14; SM-A546E) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.6723.103 Mobile Safari/537.36", false, deviceAndroid, appBrowser},
	{"Safari on iPhone", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.6 Mobile/15E148 Safari/604.1", false, deviceIOS, appBrowser},
	{"Chrome on iPhone", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/130.0.6723.90 Mobile/15E148 Safari/604.1", false, deviceIOS, appBrowser},
	{"Facebook on Android", "Mozilla/5.0 (Linux; Android 13; TECNO KJ5 Build/TP1A.220624.014; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/129.0.6668.100 Mobile Safari/537.36 [FB_IAB/FB4A;FBAV/485.0.0.70.77;]", false, deviceAndroid, appFacebook},
	{"Facebook on iPhone", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 [FBAN/FBIOS;FBAV/482.0.0.47.103;FBBV/652371337;FBDV/iPhone14,7;FBMD/iPhone;FBSN/iOS;FBSV/17.5;FBSS/3;FBID/phone;FBLC/en_US;FBOP/5;FBRV/0]", false, deviceIOS, appFacebook},
	{"Instagram on Android", "Mozilla/5.0 (Linux; Android 12; Infinix X6816 Build/SP1A.210812.016; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/130.0.6723.86 Mobile Safari/537.36 Instagram 353.0.0.34.92 Android (31/12; 320dpi; 720x1612; INFINIX; Infinix X6816; Infinix-X6816; mt6765; en_US; 650784560)", false, deviceAndroid, appInstagram},
	{"Instagram on iPhone", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 Instagram 352.0.0.25.86 (iPhone15,2; iOS 18_0; en_US; en; scale=3.00; 1179x2556; 646468416; IABMV/1)", false, deviceIOS, appInstagram},
	{"Messenger on Android", "Mozilla/5.0 (Linux; Android 11; itel A571W Build/RP1A.201005.001; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/129.0.6668.81 Mobile Safari/537.36 [FB_IAB/Orca-Android;FBAV/478.0.0.38.109;]", false, deviceAndroid, appMessenger},
	{"Messenger on iPhone", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 LightSpeed [FBAN/MessengerLiteForiOS;FBAV/482.0.0.42.110;FBBV/651034617;FBDV/iPhone13,2;FBMD/iPhone;FBSN/iOS;FBSV/17.6]", false, deviceIOS, appMessenger},
	{"TikTok on Android", "Mozilla/5.0 (Linux; Android 13; 23028RNCAG Build/TKQ1.221114.001; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/128.0.6613.146 Mobile Safari/537.36 trill_370300 JsSdk/1.0 NetType/WIFI Channel/googleplay AppName/musical_ly app_version/37.3.0 ByteLocale/en ByteFullLocale/en Region/NG BytedanceWebview/d8a21c6", false, deviceAndroid, appTikTok},
	{"Snapchat on iPhone", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 Snapchat/13.12.0.39 (like Safari/8618.3.11.10.5, panda)", false, deviceIOS, appSnapchat},
	{"LINE on Android", "Mozilla/5.0 (Linux; Android 14; Pixel 8 Build/AP2A.240905.003; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/129.0.6668.81 Mobile Safari/537.36 Line/14.15.1/IAB", false, deviceAndroid, appOther},
	{"WeChat on iPhone", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.50(0x1800323c) NetType/WIFI Language/zh_CN", false, deviceIOS, appOther},
	{"X on Android", "Mozilla/5.0 (Linux; Android 13; SM-S911B Build/TP1A.220624.014) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/129.0.6668.100 Mobile Safari/537.36 TwitterAndroid", false, deviceAndroid, appOther},
	{"An Android app's WebView", "Mozilla/5.0 (Linux; Android 12; SM-A125F Build/SP1A.210812.016; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/127.0.6533.103 Mobile Safari/537.36", false, deviceAndroid, appOther},
	{"Cubot phone", "Mozilla/5.0 (Linux; Android 11; CUBOT X50) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.6422.165 Mobile Safari/537.36", false, deviceAndroid, appBrowser},
	{"Chrome on Windows", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36", false, deviceDesktop, appBrowser},
	{"Safari on a Mac", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15", false, deviceDesktop, appBrowser},
	{"Firefox on Linux", "Mozilla/5.0 (X11; Linux x86_64; rv:131.0) Gecko/20100101 Firefox/131.0", false, deviceDesktop, appBrowser},
	{"Xbox Edge", "Mozilla/5.0 (Windows NT 10.0; Win64; x64; Xbox; Xbox One) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 Edge/44.18363.8131", false, deviceDesktop, appBrowser},

	{"Googlebot", "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.6723.69 Mobile Safari/537.36 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", true, deviceAndroid, appBrowser},
	{"Bingbot", "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm) Chrome/116.0.1938.76 Safari/537.36", true, deviceOther, appBrowser},
	{"Facebook preview", "facebookexternalhit/1.1 (+http://www.facebook.com/externalhit_uatext.php)", true, deviceOther, appBrowser},
	{"Meta agent", "meta-externalagent/1.1 (+https://developers.facebook.com/docs/sharing/webmasters/crawler)", true, deviceOther, appBrowser},
	{"WhatsApp preview", "WhatsApp/2.24.21.80 A", true, deviceOther, appBrowser},
	{"Telegram preview", "TelegramBot (like TwitterBot)", true, deviceOther, appBrowser},
	{"Twitter preview", "Twitterbot/1.0", true, deviceOther, appBrowser},
	{"Slack preview", "Slackbot-LinkExpanding 1.0 (+https://api.slack.com/robots)", true, deviceOther, appBrowser},
	{"Discord preview", "Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)", true, deviceOther, appBrowser},
	{"LinkedIn preview", "LinkedInBot/1.0 (compatible; Mozilla/5.0; Apache-HttpClient +http://www.linkedin.com)", true, deviceOther, appBrowser},
	{"Snapchat preview", "Mozilla/5.0 (compatible; Snap URL Preview Service; bot; snapchat; https://developers.snap.com/robots)", true, deviceOther, appSnapchat},
	{"Skype preview", "Mozilla/5.0 (Windows NT 6.1; WOW64) SkypeUriPreview Preview/0.5", true, deviceDesktop, appBrowser},
	{"GPTBot", "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)", true, deviceOther, appBrowser},
	{"Bytespider", "Mozilla/5.0 (Linux; Android 5.0) AppleWebKit/537.36 (KHTML, like Gecko) Mobile Safari/537.36 (compatible; Bytespider; spider-feedback@bytedance.com)", true, deviceAndroid, appBrowser},
	{"AhrefsBot", "Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)", true, deviceOther, appBrowser},
	{"curl", "curl/8.5.0", true, deviceOther, appBrowser},
	{"python-requests", "python-requests/2.32.3", true, deviceOther, appBrowser},
	{"Go", "Go-http-client/1.1", true, deviceOther, appBrowser},
	{"okhttp", "okhttp/4.12.0", true, deviceOther, appBrowser},
	{"Android HTTP client", "Dalvik/2.1.0 (Linux; U; Android 13; SM-A135F Build/TP1A.220624.014)", true, deviceAndroid, appBrowser},
	{"Headless Chrome", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/130.0.0.0 Safari/537.36", true, deviceDesktop, appBrowser},
	{"Lighthouse", "Mozilla/5.0 (Linux; Android 11; moto g power (2022)) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Mobile Safari/537.36 Chrome-Lighthouse", true, deviceAndroid, appBrowser},
	{"empty", "", true, deviceOther, appBrowser},
}

func TestClassifyUserAgents(t *testing.T) {
	for _, tt := range userAgents {
		r := httptest.NewRequest(http.MethodGet, "/web1", nil)
		r.Header.Set("User-Agent", tt.ua)
		ua := strings.ToLower(tt.ua)
		if got := isAutomated(r, ua); got != tt.automated {
			t.Errorf("%s: automated = %v, want %v", tt.name, got, tt.automated)
		}
		if got := deviceOf(ua); got != tt.device {
			t.Errorf("%s: device = %s, want %s", tt.name, deviceNames[got], deviceNames[tt.device])
		}
		if got := appOf(ua); got != tt.app {
			t.Errorf("%s: app = %s, want %s", tt.name, appNames[got], appNames[tt.app])
		}
	}
}

func TestPrefetchAndWorkerRequestsAreAutomated(t *testing.T) {
	human := userAgents[0].ua
	headers := map[string]string{
		"Sec-Purpose": "prefetch;prerender",
		"Purpose":     "prefetch",
		"X-Purpose":   "preview",
		"X-Moz":       "prefetch",
		"CF-Worker":   "example.com",
	}
	for h, v := range headers {
		r := httptest.NewRequest(http.MethodGet, "/web1", nil)
		r.Header.Set("User-Agent", human)
		r.Header.Set(h, v)
		if !isAutomated(r, strings.ToLower(human)) {
			t.Errorf("%s: %s was counted", h, v)
		}
	}
	for _, m := range []string{http.MethodHead, http.MethodPost, http.MethodOptions} {
		r := httptest.NewRequest(m, "/web1", nil)
		if !isAutomated(r, strings.ToLower(human)) {
			t.Errorf("%s was counted", m)
		}
	}
}

func TestChannelTag(t *testing.T) {
	tests := map[string]string{
		"":                               "",
		"src=fb_ad1":                     "fb_ad1",
		"src=FB_Ad1":                     "fb_ad1",
		"src=fb ad%21%3Cx%3E":            "fbadx",
		"fbclid=abc&src=tt.spark-2":      "tt.spark-2",
		"src=" + strings.Repeat("a", 40): strings.Repeat("a", 32),
		"src=a&src=b":                    "a",
		"other=1":                        "",
		"src=%E4%BD%A0":                  "",
	}
	for q, want := range tests {
		if got := channelTag(q); got != want {
			t.Errorf("channelTag(%q) = %q, want %q", q, got, want)
		}
	}
}

func TestReferrerHost(t *testing.T) {
	tests := map[string]string{
		"":                                     "",
		"https://www.Facebook.com/some/page":   "facebook.com",
		"https://l.facebook.com/":              "l.facebook.com",
		"http://example.com:8080/x":            "example.com",
		"android-app://com.google.android.gm/": "com.google.android.gm",
		"not a url":                            "",
		"https://exa mple.com/":                "",
		"https://xn--fsqu00a.xn--0zwm56d/":     "xn--fsqu00a.xn--0zwm56d",
	}
	for ref, want := range tests {
		if got := referrerHost(ref); got != want {
			t.Errorf("referrerHost(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestClientIPAndCountry(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/web1", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("X-Real-IP", "198.51.100.7")
	r.Header.Set("CF-Connecting-IP", "203.0.113.9")
	r.Header.Set("CF-IPCountry", "ng")
	if got := clientIP(r, false).String(); got != "198.51.100.7" {
		t.Errorf("untrusted: %s, want the address the local web server forwards", got)
	}
	if got := clientIP(r, true).String(); got != "203.0.113.9" {
		t.Errorf("trusted: %s, want Cloudflare's", got)
	}
	if countryOf(r, false) != "" || countryOf(r, true) != "NG" {
		t.Errorf("country: untrusted %q, trusted %q", countryOf(r, false), countryOf(r, true))
	}
	r.Header.Set("CF-IPCountry", "XX")
	if countryOf(r, true) != "" {
		t.Error("XX is unknown")
	}
	r.Header.Del("X-Real-IP")
	r.Header.Set("X-Forwarded-For", "10.0.0.1, 198.51.100.8")
	if got := clientIP(r, false).String(); got != "198.51.100.8" {
		t.Errorf("X-Forwarded-For: %s", got)
	}
	r.RemoteAddr = "192.0.2.10:5000" // not the local web server: headers are ignored
	if got := clientIP(r, false).String(); got != "192.0.2.10" {
		t.Errorf("direct peer: %s", got)
	}
	a := ipKey(netip.MustParseAddr("2001:db8:1:2:aaaa::1"))
	b := ipKey(netip.MustParseAddr("2001:db8:1:2:bbbb::9"))
	c := ipKey(netip.MustParseAddr("2001:db8:1:3::1"))
	if a != b || a == c {
		t.Errorf("IPv6 keys %s %s %s: want one key per /64", a, b, c)
	}
	if ipKey(netip.MustParseAddr("::ffff:198.51.100.7").Unmap()) != "198.51.100.7" {
		t.Error("IPv4-mapped addresses count as IPv4")
	}
}
