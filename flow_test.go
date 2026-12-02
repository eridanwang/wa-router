package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	phoneA = "12025550101"
	phoneB = "12025550102"
)

func wa(phone, text string) string {
	if text == "" {
		return "https://wa.me/" + phone
	}
	return "https://wa.me/" + phone + "?text=" + text
}

func kinds(cs []click) []int {
	out := make([]int, len(cs))
	for i, c := range cs {
		out[i] = c.kind
	}
	return out
}

func TestVisitorFlows(t *testing.T) {
	e := newEnv(t, false, nil)
	ctx := context.Background()
	st := e.addSite("web1", siteInput{message: "Hello there"})
	a := e.addNumber(st.id, phoneA, 2, -1, -1)
	b := e.addNumber(st.id, phoneB, 1, -1, -1)

	// New visitors follow the weights: A, B, A, A, B, A; the preset fills
	// the chat when the link has no message.
	visitors := make([]*http.Client, 6)
	want := []string{phoneA, phoneB, phoneA, phoneA, phoneB, phoneA}
	for i := range visitors {
		visitors[i] = e.client()
		r := e.get(visitors[i], "/web1", nil)
		if r.status != http.StatusFound || r.loc != wa(want[i], "Hello%20there") {
			t.Fatalf("visitor %d: %d %q", i, r.status, r.loc)
		}
		if r.header.Get("Cache-Control") != "no-store" || r.header.Get("X-Robots-Tag") != "noindex" {
			t.Fatal("link responses must not be cached or indexed")
		}
		if !strings.Contains(r.body, "<a href=") {
			t.Fatal("redirect without a link in the body")
		}
	}

	// A returning visitor goes back to the remembered number, and the text
	// in the link wins over the preset.
	r := e.get(visitors[1], "/web1/Hi", nil)
	if r.loc != wa(phoneB, "Hi") {
		t.Fatalf("returning visitor went to %q", r.loc)
	}

	// The remembered number is paused: reassigned to A and remembered there.
	if err := e.a.store.setNumberEnabled(ctx, st.id, b, false); err != nil {
		t.Fatal(err)
	}
	e.reload()
	if r = e.get(visitors[1], "/web1", nil); r.loc != wa(phoneA, "Hello%20there") {
		t.Fatalf("reassigned visitor went to %q", r.loc)
	}
	if r = e.get(visitors[1], "/web1", nil); r.loc != wa(phoneA, "Hello%20there") {
		t.Fatalf("visitor did not stay on the new number: %q", r.loc)
	}

	// B returns but works 09:00-17:00 Shanghai time, and it is 20:00.
	if err := e.a.store.setNumberEnabled(ctx, st.id, b, true); err != nil {
		t.Fatal(err)
	}
	if err := e.a.store.updateNumber(ctx, st.id, b, numberInput{phone: phoneB, label: "B", weight: 1, hoursStart: 9 * 60, hoursEnd: 17 * 60}); err != nil {
		t.Fatal(err)
	}
	e.reload()
	if r = e.get(visitors[4], "/web1", nil); r.loc != wa(phoneA, "Hello%20there") {
		t.Fatalf("visitor of an off-duty number went to %q", r.loc)
	}
	// At 10:00 Shanghai time B is on duty again and new visitors reach it.
	e.setClock(time.Date(2026, 6, 15, 2, 0, 0, 0, time.UTC))
	sawB := false
	for i := 0; i < 3; i++ {
		if e.get(e.client(), "/web1", nil).loc == wa(phoneB, "Hello%20there") {
			sawB = true
		}
	}
	if !sawB {
		t.Fatal("a number inside its working hours got no visitor")
	}

	// No number available: the built-in page, then the fallback URL.
	for _, id := range []int64{a, b} {
		if err := e.a.store.setNumberEnabled(ctx, st.id, id, false); err != nil {
			t.Fatal(err)
		}
	}
	e.reload()
	r = e.get(e.client(), "/web1", nil)
	if r.status != http.StatusServiceUnavailable || r.header.Get("Retry-After") != "600" ||
		!strings.Contains(r.body, "No one is available right now") || r.header.Get("Set-Cookie") != "" {
		t.Fatalf("unavailable: %d %q", r.status, r.header)
	}
	in := siteInput{name: st.name, slug: "web1", message: st.message, fallbackURL: "https://example.com/contact", enabled: true}
	if err := e.a.store.updateSite(ctx, st.id, in); err != nil {
		t.Fatal(err)
	}
	e.reload()
	if r = e.get(e.client(), "/web1", nil); r.status != http.StatusFound || r.loc != "https://example.com/contact" {
		t.Fatalf("fallback: %d %q", r.status, r.loc)
	}

	// A site that is off sends visitors to its fallback too.
	if err := e.a.store.setNumberEnabled(ctx, st.id, a, true); err != nil {
		t.Fatal(err)
	}
	in.enabled = false
	if err := e.a.store.updateSite(ctx, st.id, in); err != nil {
		t.Fatal(err)
	}
	e.reload()
	if r = e.get(e.client(), "/web1", nil); r.loc != "https://example.com/contact" {
		t.Fatalf("site off: %q", r.loc)
	}

	got := kinds(e.waitClicks(16))
	wantKinds := []int{1, 1, 1, 1, 1, 1, 2, 3, 2, 3, 1, 1, 1, 4, 4, 4}
	for i := range wantKinds {
		if got[i] != wantKinds[i] {
			t.Fatalf("click kinds %v, want %v", got, wantKinds)
		}
	}
	e.waitAgg(16)
}

func TestLinkMessagesAndTags(t *testing.T) {
	e := newEnv(t, false, nil)
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	tests := []struct{ path, loc string }{
		{"/web1", wa(phoneA, "")},
		{"/web1/Hi%20there", wa(phoneA, "Hi%20there")},
		{"/web1/How%20much%3F", wa(phoneA, "How%20much%3F")},
		{"/web1/How%20much?", wa(phoneA, "How%20much")},
		{"/web1/1+1%3D2", wa(phoneA, "1%2B1%3D2")},
		{"/web1/50%25%20off", wa(phoneA, "50%25%20off")},
		{"/web1/Bonjour%20%C3%A0%20vous", wa(phoneA, "Bonjour%20%C3%A0%20vous")},
		{"/web1/Hi?src=fb_ad1", wa(phoneA, "Hi")},
		{"/WEB1/Hi%0Athere?fbclid=x", wa(phoneA, "Hi%0Athere")},
	}
	c := e.client()
	for _, tt := range tests {
		if r := e.get(c, tt.path, nil); r.loc != tt.loc {
			t.Errorf("%s -> %q, want %q", tt.path, r.loc, tt.loc)
		}
	}
	cs := e.waitClicks(len(tests))
	if cs[7].channel != "fb_ad1" || cs[8].channel != "" {
		t.Errorf("channel tags %q %q", cs[7].channel, cs[8].channel)
	}
	for _, p := range []string{"/", "/nope", "/web1.html", "/favicon.ico", "/healthz/x"} {
		if r := e.get(c, p, nil); r.status != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, r.status)
		}
	}
	if r := e.get(c, "/healthz", nil); r.status != http.StatusOK || r.body != "ok\n" {
		t.Errorf("health check: %d %q", r.status, r.body)
	}
}

func TestReferrerCountryAndDevice(t *testing.T) {
	e := newEnv(t, false, nil)
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	secret := e.snap().originSecret
	e.get(e.client(), "/web1", map[string]string{
		"User-Agent": userAgents[3].ua, "Referer": "https://www.Facebook.com/ads", "X-Origin-Auth": secret, "CF-IPCountry": "GH",
	})
	e.get(e.client(), "/web1", map[string]string{"CF-IPCountry": "GH"}) // no secret: country not trusted
	cs := e.waitClicks(2)
	if c := cs[0]; c.referrer != "facebook.com" || c.country != "GH" || c.device != deviceAndroid || c.app != appFacebook {
		t.Errorf("first click %+v", c)
	}
	if cs[1].country != "" || cs[1].referrer != "" {
		t.Errorf("second click %+v", cs[1])
	}
}

func TestMemoryResetAndExpiry(t *testing.T) {
	e := newEnv(t, false, nil)
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	c := e.client()
	e.get(c, "/web1", nil)
	e.get(c, "/web1", nil)
	if err := e.a.store.resetSiteMemory(context.Background(), st.id); err != nil {
		t.Fatal(err)
	}
	e.reload()
	e.get(c, "/web1", nil) // new after the reset
	e.get(c, "/web1", nil)
	e.setSetting("memory_days", "1")
	e.setClock(e.now().Add(25 * time.Hour))
	e.get(c, "/web1", nil) // new after the memory days
	got := kinds(e.waitClicks(5))
	if want := []int{1, 2, 1, 2, 1}; !equalInts(got, want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
	cs := e.clicks()
	if cs[0].visitor == 0 || cs[1].visitor != cs[0].visitor || cs[2].visitor == cs[0].visitor {
		t.Error("visitor ids must persist with the memory and change after a reset")
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAutomatedRequestsAreRedirectedNotCounted(t *testing.T) {
	e := newEnv(t, false, nil)
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 2, -1, -1)
	e.addNumber(st.id, phoneB, 1, -1, -1)
	automated := []map[string]string{
		{"User-Agent": "facebookexternalhit/1.1 (+http://www.facebook.com/externalhit_uatext.php)"},
		{"User-Agent": "WhatsApp/2.24.21.80 A"},
		{"User-Agent": ""},
		{"Sec-Purpose": "prefetch"},
		{"CF-Worker": "example.com"},
	}
	for _, h := range automated {
		r := e.get(e.client(), "/web1", h)
		if r.status != http.StatusFound || r.loc != wa(phoneA, "") || r.header.Get("Set-Cookie") != "" {
			t.Fatalf("%v: %d %q cookie %q", h, r.status, r.loc, r.header.Get("Set-Cookie"))
		}
	}
	if r := e.do(e.client(), http.MethodHead, "/web1", nil, nil); r.status != http.StatusFound || r.loc != wa(phoneA, "") {
		t.Fatalf("HEAD: %d %q", r.status, r.loc)
	}
	// The rotation did not move: the first person still gets A, the next B.
	first, second := e.client(), e.client()
	if r := e.get(first, "/web1", nil); r.loc != wa(phoneA, "") {
		t.Fatalf("first visitor: %q", r.loc)
	}
	if r := e.get(second, "/web1", nil); r.loc != wa(phoneB, "") {
		t.Fatalf("second visitor: %q", r.loc)
	}
	// A preview fetched with the visitor's cookie goes to the remembered number.
	if r := e.get(second, "/web1", automated[0]); r.loc != wa(phoneB, "") {
		t.Fatalf("automated request with memory: %q", r.loc)
	}
	e.get(first, "/web1", nil) // sentinel: everything queued before it is written
	if got := kinds(e.waitClicks(3)); !equalInts(got, []int{1, 1, 2}) {
		t.Fatalf("kinds %v", got)
	}
}

func TestCountingLimits(t *testing.T) {
	e := newEnv(t, false, func(o *options) { o.limitIP = 2; o.limitTotal = 6 })
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	// Each request comes from a new browser. Every one is assigned and
	// remembered; only the counted ones reach the click log.
	want := map[int64]bool{} // visitor id -> counted
	send := func(ip string, counted bool) {
		t.Helper()
		r := e.get(e.client(), "/web1", map[string]string{"X-Real-IP": ip})
		if r.status != http.StatusFound || r.loc != wa(phoneA, "") {
			t.Fatalf("%s: %d %q", ip, r.status, r.loc)
		}
		want[rememberedVisitor(t, e, st.id, r)] = counted
	}
	send("203.0.113.1", true)
	send("203.0.113.1", true)
	send("203.0.113.1", false) // over the per-IP limit
	// IPv6 addresses in one /64 share a limit.
	send("2001:db8:1:2::1", true)
	send("2001:db8:1:2::2", true)
	send("2001:db8:1:2::3", false)
	send("2001:db8:1:3::1", true) // another /64
	send("198.51.100.1", true)
	send("198.51.100.2", false) // over the system-wide limit
	e.waitClicks(6)
	time.Sleep(100 * time.Millisecond)
	logged := map[int64]bool{}
	for _, c := range e.waitClicks(6) {
		logged[c.visitor] = true
	}
	for v, counted := range want {
		if logged[v] != counted {
			t.Errorf("visitor %d: counted %v, want %v", v, logged[v], counted)
		}
	}
	// A new 10-minute window starts from zero.
	e.setClock(e.now().Add(10 * time.Minute))
	send("203.0.113.1", true)
	e.waitClicks(7)
}

func TestVisitorsOverTheLimitAreStillAssigned(t *testing.T) {
	e := newEnv(t, false, func(o *options) { o.limitTotal = 2 })
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	e.addNumber(st.id, phoneB, 1, -1, -1)
	var visitors []*http.Client
	for i := 0; i < 6; i++ {
		c := e.client()
		visitors = append(visitors, c)
		r := e.get(c, "/web1", map[string]string{"X-Real-IP": fmt.Sprintf("198.51.100.%d", i)})
		want := wa(phoneA, "")
		if i%2 == 1 {
			want = wa(phoneB, "")
		}
		if r.loc != want {
			t.Fatalf("visitor %d went to %q, want %q: the rotation must keep turning over the limit", i+1, r.loc, want)
		}
	}
	if r := e.get(visitors[3], "/web1", map[string]string{"X-Real-IP": "198.51.100.3"}); r.loc != wa(phoneB, "") {
		t.Fatalf("a visitor remembered over the limit went to %q", r.loc)
	}
	e.waitClicks(2)
	time.Sleep(100 * time.Millisecond)
	e.waitClicks(2)
}

// rememberedVisitor returns the visitor id in the memory cookie a link
// response set, failing the test when there is none.
func rememberedVisitor(t *testing.T, e *testEnv, siteID int64, r result) int64 {
	t.Helper()
	for _, ck := range (&http.Response{Header: r.header}).Cookies() {
		if ck.Name == memoryCookieName(siteID) {
			if m, ok := decodeMemory(e.snap().cookieKey, siteID, ck.Value); ok {
				return m.visitor
			}
		}
	}
	t.Fatalf("no memory cookie in %q", r.header.Values("Set-Cookie"))
	return 0
}

func TestOriginProtection(t *testing.T) {
	e := newEnv(t, true, nil)
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	secret := e.snap().originSecret
	e.setSetting("origin_required", "1")
	c := e.client()
	if r := e.get(c, "/web1", nil); r.status != http.StatusForbidden {
		t.Fatalf("without the header: %d", r.status)
	}
	if r := e.get(c, "/web1", map[string]string{"X-Origin-Auth": "wrong"}); r.status != http.StatusForbidden {
		t.Fatalf("wrong secret: %d", r.status)
	}
	r := e.get(c, "/web1", map[string]string{"X-Origin-Auth": secret, "CF-IPCountry": "KE", "CF-Connecting-IP": "198.51.100.7"})
	if r.status != http.StatusFound {
		t.Fatalf("with the header: %d", r.status)
	}
	if ck := r.header.Get("Set-Cookie"); !strings.Contains(ck, "Secure") || !strings.Contains(ck, "HttpOnly") || !strings.Contains(ck, "SameSite=Lax") {
		t.Fatalf("memory cookie %q", ck)
	}
	if r := e.get(c, "/healthz", nil); r.status != http.StatusOK {
		t.Fatalf("local health check: %d", r.status)
	}
	if r := e.get(c, e.snap().adminPath+"/login", nil); r.status != http.StatusForbidden {
		t.Fatalf("admin without the header: %d", r.status)
	}
	if cs := e.waitClicks(1); cs[0].country != "KE" {
		t.Fatalf("country %q", cs[0].country)
	}
}

func TestAllowUnprotectedIgnoresProtection(t *testing.T) {
	e := newEnv(t, true, func(o *options) { o.allowUnprotected = true })
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	e.setSetting("origin_required", "1")
	if r := e.get(e.client(), "/web1", nil); r.status != http.StatusFound {
		t.Fatalf("-allow-unprotected: %d", r.status)
	}
}

func TestAdminTestClicksRespectTheLimits(t *testing.T) {
	e := newEnv(t, false, func(o *options) { o.limitIP = 2 })
	admin := e.client()
	e.signUp(admin)
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	for i := 0; i < 5; i++ {
		if r := e.get(admin, "/web1", nil); r.status != http.StatusFound {
			t.Fatalf("admin click %d: %d", i+1, r.status)
		}
	}
	e.get(e.client(), "/web1", map[string]string{"X-Real-IP": "198.51.100.9"}) // sentinel from another address
	cs := e.waitClicks(3)
	if !cs[0].test || !cs[1].test || cs[2].test {
		t.Fatalf("test flags %v %v %v: want two test clicks, then the visitor", cs[0].test, cs[1].test, cs[2].test)
	}
}

func TestHealthCheckThroughTheProxyNeedsTheSecret(t *testing.T) {
	e := newEnv(t, true, nil)
	e.setSetting("origin_required", "1")
	c := e.client()
	secret := e.snap().originSecret
	for _, tt := range []struct {
		header map[string]string
		want   int
	}{
		{nil, http.StatusOK}, // a local check straight to the program
		{map[string]string{"X-Real-IP": "203.0.113.7"}, http.StatusForbidden},
		{map[string]string{"X-Forwarded-For": "203.0.113.7"}, http.StatusForbidden},
		{map[string]string{"X-Real-IP": "203.0.113.7", "X-Origin-Auth": secret}, http.StatusOK},
	} {
		if r := e.get(c, "/healthz", tt.header); r.status != tt.want {
			t.Errorf("/healthz with %v: %d, want %d", tt.header, r.status, tt.want)
		}
	}
}
