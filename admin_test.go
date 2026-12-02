package main

import (
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// mustContain checks the page text as a browser shows it, so escaped
// characters such as &#43; match their plain form.
func mustContain(t *testing.T, r result, parts ...string) {
	t.Helper()
	text := html.UnescapeString(r.body)
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Fatalf("status %d, page lacks %q", r.status, p)
		}
	}
}

func expectRedirect(t *testing.T, r result, loc string) {
	t.Helper()
	if r.status != http.StatusSeeOther || r.loc != loc {
		t.Fatalf("got %d %q, want 303 %q; body: %.300s", r.status, r.loc, loc, r.body)
	}
}

func TestFirstRunSetup(t *testing.T) {
	e := newEnv(t, false, nil)
	c := e.client()
	base := e.snap().adminPath
	if len(base) != 11 || !strings.HasPrefix(base, "/a-") {
		t.Fatalf("admin path %q", base)
	}
	for _, p := range []string{"", "/", "/sites", "/settings", "/login"} {
		expectRedirect(t, e.get(c, base+p, nil), base+"/setup")
	}
	r := e.get(c, base+"/setup", nil)
	mustContain(t, r, "初始化 WA Router", filepath.Join(e.a.dir, "setup.txt"))
	if csp := r.header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("admin pages need the Content-Security-Policy, got %q", csp)
	}

	token := readSetupFile(e.a.dir)
	form := func(tok, pw, repeat string) url.Values {
		return url.Values{"token": {tok}, "password": {pw}, "repeat": {repeat}}
	}
	r = e.post(c, base+"/setup", form("AAAA-BBBB-CCCC", adminPassword, adminPassword))
	if r.status != http.StatusUnprocessableEntity {
		t.Fatalf("wrong token: %d", r.status)
	}
	mustContain(t, r, "初始化口令不对")
	mustContain(t, e.post(c, base+"/setup", form(token, "short", "short")), "密码至少 12 位")
	mustContain(t, e.post(c, base+"/setup", form(token, adminPassword, adminPassword+"x")), "两次输入的密码不一样")

	// The token is accepted in lowercase and without dashes.
	typed := strings.ToLower(strings.ReplaceAll(token, "-", ""))
	r = e.post(c, base+"/setup", form(typed, adminPassword, adminPassword))
	expectRedirect(t, r, base+"/settings?ok=setup")
	var session, known string
	for _, v := range r.header.Values("Set-Cookie") {
		switch {
		case strings.HasPrefix(v, sessionCookie+"="):
			session = v
		case strings.HasPrefix(v, knownCookie+"="):
			known = v
		}
	}
	if !strings.Contains(session, "Path="+base) || !strings.Contains(session, "HttpOnly") || !strings.Contains(session, "SameSite=Strict") {
		t.Fatalf("session cookie %q", session)
	}
	if !strings.Contains(known, "Path=/;") && !strings.HasSuffix(known, "Path=/") {
		t.Fatalf("admin-browser cookie %q", known)
	}
	if _, err := os.Stat(filepath.Join(e.a.dir, "setup.txt")); !os.IsNotExist(err) {
		t.Fatal("setup.txt was not deleted")
	}
	mustContain(t, e.get(c, base+"/settings?ok=setup", nil), "密码已设置")
	expectRedirect(t, e.get(e.client(), base+"/setup", nil), base+"/login")
	if checkPassword(e.snap().passwordHash, "wrong") || !checkPassword(e.snap().passwordHash, adminPassword) {
		t.Fatal("stored password hash")
	}
	if !strings.HasPrefix(e.snap().passwordHash, "pbkdf2-sha256$600000$") {
		t.Fatalf("hash %q", e.snap().passwordHash)
	}
}

func TestAdminManagesSitesAndNumbers(t *testing.T) {
	e := newEnv(t, false, nil)
	c := e.client()
	base := e.signUp(c)
	tok := e.csrf(c, base+"/sites/new")
	post := func(path string, v url.Values) result {
		t.Helper()
		v.Set("csrf", tok)
		return e.post(c, base+path, v)
	}
	siteForm := func(name, slug, message, fallback string) url.Values {
		return url.Values{"name": {name}, "slug": {slug}, "message": {message}, "fallback": {fallback}}
	}

	expectRedirect(t, post("/sites/new", siteForm("主站", "Web1", "Hi there\r\n", "")), base+"/sites/1?ok=created")
	st := e.snap().siteBySlug["web1"]
	if st == nil || st.name != "主站" || st.message != "Hi there" || !st.enabled {
		t.Fatalf("created site %+v", st)
	}
	if r := e.post(c, base+"/sites/new", siteForm("x", "x1", "", "")); r.status != http.StatusForbidden {
		t.Fatalf("a form without the CSRF token: %d", r.status)
	}
	cross := url.Values{"csrf": {tok}, "name": {"x"}, "slug": {"x1"}}
	if r := e.do(c, http.MethodPost, base+"/sites/new", cross, map[string]string{"Sec-Fetch-Site": "cross-site"}); r.status != http.StatusForbidden {
		t.Fatalf("a cross-site form: %d", r.status)
	}
	for _, bad := range []struct {
		form url.Values
		msg  string
	}{
		{siteForm("Other", "web1", "", ""), "已被网站"},
		{siteForm("Other", "-x", "", ""), "链接路径只能用"},
		{siteForm("Other", "healthz", "", ""), "保留给系统使用"},
		{siteForm("Other", strings.TrimPrefix(base, "/"), "", ""), "保留给系统使用"},
		{siteForm("Other", "x2", "", "ftp://example.com"), "备用网址"},
		{siteForm("", "x3", "", ""), "请填写名称"},
		{siteForm("Other", "x4", strings.Repeat("长", 1001), ""), "最多 1,000 个字"},
	} {
		r := post("/sites/new", bad.form)
		if r.status != http.StatusUnprocessableEntity {
			t.Fatalf("%v: status %d", bad.form, r.status)
		}
		mustContain(t, r, bad.msg)
	}

	numberForm := func(phone, label, weight, from, to string) url.Values {
		return url.Values{"phone": {phone}, "label": {label}, "weight": {weight}, "from": {from}, "to": {to}}
	}
	expectRedirect(t, post("/sites/1/numbers", numberForm("+1 202 555 0101", "Amina", "2", "", "")), base+"/sites/1?ok=added")
	expectRedirect(t, post("/sites/1/numbers", numberForm("001 202 555 0104", "Kofi", "1", "21:00", "03:00")), base+"/sites/1?ok=added")
	nums := e.snap().siteByID[1].numbers
	if len(nums) != 2 || nums[0].phone != "12025550101" || nums[0].weight != 2 || nums[0].hoursStart != -1 ||
		nums[1].phone != "12025550104" || nums[1].hoursStart != 21*60 || nums[1].hoursEnd != 3*60 {
		t.Fatalf("numbers %+v %+v", nums[0], nums[1])
	}
	for _, bad := range []struct {
		form url.Values
		msg  string
	}{
		{numberForm("12345", "X", "1", "", ""), "号码要包含国家码"},
		{numberForm("+1 202 555 0101", "X", "1", "", ""), "已经在本网站里"},
		{numberForm("+1 202 555 0105", "X", "0", "", ""), "权重是 1 到 100"},
		{numberForm("+1 202 555 0105", "X", "1", "09:00", ""), "要么都填"},
		{numberForm("+1 202 555 0105", "X", "1", "09:00", "09:00"), "不能相同"},
		{numberForm("+1 202 555 0105", "", "1", "", ""), "请填写备注名"},
	} {
		r := post("/sites/1/numbers", bad.form)
		if r.status != http.StatusUnprocessableEntity {
			t.Fatalf("%v: status %d", bad.form, r.status)
		}
		mustContain(t, r, bad.msg)
	}

	// Until a link domain is set, links use this request's host over HTTPS,
	// the scheme visitors reach the site with through Cloudflare.
	host := strings.TrimPrefix(e.srv.URL, "http://")
	mustContain(t, e.get(c, base+"/sites/1", nil), "Amina", "Kofi", "+12025550101", "21:00 至 03:00", "全天",
		`data-base="https://`+host+`/web1"`, "生成带消息的链接", `data-preset="Hi there"`, "下一位")

	expectRedirect(t, post("/sites/1/numbers/1", numberForm("+1 202 555 0101", "Amina B", "3", "09:00", "17:00")), base+"/sites/1?ok=saved")
	if n := e.snap().siteByID[1].numbers[0]; n.label != "Amina B" || n.weight != 3 || n.hoursStart != 540 || n.hoursEnd != 1020 {
		t.Fatalf("edited number %+v", n)
	}
	mustContain(t, e.get(c, base+"/sites/1/numbers/1", nil), `value="Amina B"`, `value="09:00"`, "删除号码")
	expectRedirect(t, post("/sites/1/numbers/1/toggle", url.Values{}), base+"/sites/1?ok=paused")
	if e.snap().siteByID[1].numbers[0].enabled {
		t.Fatal("number not paused")
	}
	expectRedirect(t, post("/sites/1/numbers/1/toggle", url.Values{}), base+"/sites/1?ok=resumed")

	expectRedirect(t, post("/sites/1", siteForm("主站", "shop", "", "https://example.com/contact")), base+"/sites/1?ok=saved")
	if st = e.snap().siteBySlug["shop"]; st == nil || st.fallbackURL != "https://example.com/contact" || st.message != "" {
		t.Fatalf("site after edit %+v", st)
	}
	expectRedirect(t, post("/sites/1/toggle", url.Values{}), base+"/sites/1?ok=off")
	if e.snap().siteByID[1].enabled {
		t.Fatal("site still on")
	}
	expectRedirect(t, post("/sites/1/toggle", url.Values{}), base+"/sites/1?ok=on")
	epoch := e.snap().siteByID[1].epoch
	expectRedirect(t, post("/sites/1/reset", url.Values{}), base+"/sites/1?ok=reset")
	if e.snap().siteByID[1].epoch != epoch+1 {
		t.Fatal("memory reset did not raise the epoch")
	}
	expectRedirect(t, post("/sites/1/numbers/2/delete", url.Values{}), base+"/sites/1?ok=removed")
	if len(e.snap().siteByID[1].numbers) != 1 {
		t.Fatal("number not deleted")
	}
	if r := e.get(c, base+"/sites/99", nil); r.status != http.StatusNotFound {
		t.Fatalf("unknown site: %d", r.status)
	}
	if r := post("/sites/1/numbers/2/toggle", url.Values{}); r.status != http.StatusNotFound {
		t.Fatalf("deleted number: %d", r.status)
	}
	mustContain(t, e.get(c, base+"/sites", nil), "主站", host+"/shop", "复制链接")

	expectRedirect(t, post("/sites/1/delete", url.Values{}), base+"/sites?ok=deleted")
	if len(e.snap().sites) != 0 {
		t.Fatal("site not deleted")
	}
	if r := e.get(e.client(), "/shop", nil); r.status != http.StatusNotFound {
		t.Fatalf("link of a deleted site: %d", r.status)
	}
	mustContain(t, e.get(c, base+"/sites", nil), "还没有网站")
	// The slug is free again.
	expectRedirect(t, post("/sites/new", siteForm("主站", "shop", "", "")), base+"/sites/2?ok=created")
}

func TestAdminSettings(t *testing.T) {
	e := newEnv(t, false, nil)
	c := e.client()
	base := e.signUp(c)
	tok := e.csrf(c, base+"/settings")
	post := func(path string, v url.Values) result {
		t.Helper()
		v.Set("csrf", tok)
		return e.post(c, base+path, v)
	}

	expectRedirect(t, post("/settings/link", url.Values{"domain": {"https://Example.com/"}}), base+"/settings?ok=saved")
	if e.snap().linkDomain != "https://example.com" {
		t.Fatalf("link domain %q", e.snap().linkDomain)
	}
	for _, bad := range []string{"example.com", "https://example.com/path", "ftp://example.com"} {
		mustContain(t, post("/settings/link", url.Values{"domain": {bad}}), "链接域名的格式")
	}

	expectRedirect(t, post("/settings/time", url.Values{"tz": {"Africa/Lagos"}, "memory": {"45"}}), base+"/settings?ok=saved")
	if s := e.snap(); s.tzName != "Africa/Lagos" || s.memoryDays != 45 {
		t.Fatalf("timezone %q, memory %d", s.tzName, s.memoryDays)
	}
	mustContain(t, post("/settings/time", url.Values{"tz": {"Asia/Kolkata"}, "memory": {"30"}}), "请从列表里选择时区")
	mustContain(t, post("/settings/time", url.Values{"tz": {"UTC"}, "memory": {"401"}}), "1 到 400")
	page := e.get(c, base+"/settings", nil)
	mustContain(t, page, "Africa/Lagos（UTC+1）", "Asia/Shanghai（UTC+8）", "main.db", "剩余磁盘", "一切正常")
	if strings.Contains(page.body, "Asia/Kolkata") {
		t.Fatal("a half-hour timezone is offered")
	}

	mustContain(t, post("/settings/origin", url.Values{"on": {"1"}}), "没有带上密钥头")
	secret := e.snap().originSecret
	r := e.do(c, http.MethodPost, base+"/settings/origin", url.Values{"csrf": {tok}, "on": {"1"}}, map[string]string{"X-Origin-Auth": secret})
	expectRedirect(t, r, base+"/settings?ok=saved")
	if !e.snap().originRequired {
		t.Fatal("protection not switched on")
	}
	// A new secret is issued only while protection is off.
	mustContain(t, post("/settings/secret", url.Values{}), "请先关闭")
	if e.snap().originSecret != secret {
		t.Fatal("the secret changed while protection was on")
	}
	expectRedirect(t, post("/settings/origin", url.Values{"on": {"0"}}), base+"/settings?ok=saved")
	expectRedirect(t, post("/settings/secret", url.Values{}), base+"/settings?ok=secret")
	if s := e.snap().originSecret; s == secret || len(s) != 48 {
		t.Fatalf("new secret %q", s)
	}

	mustContain(t, post("/settings/path", url.Values{"path": {"/a"}}), "6 到 64 位")
	e.addSite("shop123", siteInput{})
	mustContain(t, post("/settings/path", url.Values{"path": {"/shop123"}}), "已被网站")
	r = post("/settings/path", url.Values{"path": {"/My-Panel_2"}})
	expectRedirect(t, r, "/my-panel_2/settings?ok=path")
	mustContain(t, e.get(c, "/my-panel_2/settings?ok=path", nil), "后台已换到这个新地址")
	if r := e.get(c, base+"/settings", nil); r.status != http.StatusNotFound {
		t.Fatalf("old admin path: %d", r.status)
	}
	if r := e.post(e.client(), "/my-panel_2/settings/link", url.Values{"csrf": {tok}}); r.status != http.StatusSeeOther || r.loc != "/my-panel_2/login" {
		t.Fatalf("another browser must sign in first: %d %q", r.status, r.loc)
	}
}

func TestSessionsAndPasswordChange(t *testing.T) {
	e := newEnv(t, false, nil)
	c1 := e.client()
	base := e.signUp(c1)
	login := func(c *http.Client, pw string) result {
		return e.post(c, base+"/login", url.Values{"password": {pw}})
	}
	c2 := e.client()
	expectRedirect(t, login(c2, adminPassword), base+"/")
	if r := e.get(c2, base+"/", nil); r.status != http.StatusOK {
		t.Fatalf("signed-in statistics page: %d", r.status)
	}

	tok := e.csrf(c1, base+"/settings")
	expectRedirect(t, e.post(c1, base+"/settings/sessions", url.Values{"csrf": {tok}}), base+"/settings?ok=sessions")
	if r := e.get(c1, base+"/settings", nil); r.status != http.StatusOK {
		t.Fatal("the browser that signed others out was signed out too")
	}
	expectRedirect(t, e.get(c2, base+"/", nil), base+"/login")

	const newPassword = "another long password"
	tok = e.csrf(c1, base+"/settings")
	r := e.post(c1, base+"/settings/password", url.Values{"csrf": {tok}, "current": {"wrong"}, "password": {newPassword}, "repeat": {newPassword}})
	mustContain(t, r, "当前密码不对")
	tok = e.csrf(c1, base+"/settings")
	r = e.post(c1, base+"/settings/password", url.Values{"csrf": {tok}, "current": {adminPassword}, "password": {newPassword}, "repeat": {newPassword}})
	expectRedirect(t, r, base+"/settings?ok=password")
	if r := e.get(c1, base+"/settings", nil); r.status != http.StatusOK {
		t.Fatal("password change signed this browser out")
	}
	c3 := e.client()
	if r := login(c3, adminPassword); r.status != http.StatusUnauthorized {
		t.Fatalf("old password: %d", r.status)
	}
	expectRedirect(t, login(c3, newPassword), base+"/")

	tok = e.csrf(c1, base+"/settings")
	expectRedirect(t, e.post(c1, base+"/logout", url.Values{"csrf": {tok}}), base+"/login")
	expectRedirect(t, e.get(c1, base+"/", nil), base+"/login")

	// Sessions end after 12 idle hours.
	e.setClock(e.now().Add(13 * time.Hour))
	expectRedirect(t, e.get(c3, base+"/", nil), base+"/login")
}

// cheapHash is a valid password hash with few iterations, so tests can try
// many passwords quickly; checkPassword reads the count from the hash.
func cheapHash(pw string) string {
	salt := []byte("0123456789abcdef")
	key, _ := pbkdf2.Key(sha256.New, pw, salt, 1000, 32)
	return fmt.Sprintf("pbkdf2-sha256$1000$%s$%s", base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

func TestSignInLockout(t *testing.T) {
	e := newEnv(t, false, nil)
	known := e.client()
	base := e.signUp(known)
	const pw = "the right password"
	e.setSetting("password_hash", cheapHash(pw))
	attempt := func(c *http.Client, password, ip string) result {
		return e.do(c, http.MethodPost, base+"/login", url.Values{"password": {password}}, map[string]string{"X-Real-IP": ip})
	}
	expectRedirect(t, attempt(known, pw, "192.0.2.50"), base+"/") // renews the admin-browser mark for the new password

	stranger := e.client()
	for i := 1; i <= 5; i++ {
		r := attempt(stranger, "nope", "203.0.113.5")
		if r.status != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, r.status)
		}
		if i < 5 {
			mustContain(t, r, fmt.Sprintf("再错 %d 次", 5-i))
		} else {
			mustContain(t, r, "分钟后再试")
		}
	}
	if r := attempt(stranger, pw, "203.0.113.5"); r.status != http.StatusTooManyRequests {
		t.Fatalf("locked IP with the right password: %d", r.status)
	}
	expectRedirect(t, attempt(e.client(), pw, "203.0.113.6"), base+"/")
	e.setClock(e.now().Add(15 * time.Minute))
	expectRedirect(t, attempt(e.client(), pw, "203.0.113.5"), base+"/")

	// Fifty failures across many addresses pause sign-in for browsers that
	// never signed in, but not for one that has.
	for i := 0; i < 50; i++ {
		attempt(e.client(), "nope", fmt.Sprintf("198.51.100.%d", i))
	}
	if r := attempt(e.client(), pw, "192.0.2.1"); r.status != http.StatusTooManyRequests {
		t.Fatalf("new browser during the pause: %d", r.status)
	}
	expectRedirect(t, attempt(known, pw, "192.0.2.2"), base+"/")
}

func TestAdminBrowserClicksAreTests(t *testing.T) {
	e := newEnv(t, false, nil)
	admin := e.client()
	base := e.signUp(admin)
	st := e.addSite("web1", siteInput{name: "主站"})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	if r := e.get(admin, "/web1", nil); r.status != http.StatusFound {
		t.Fatalf("admin click: %d", r.status)
	}
	e.get(e.client(), "/web1", nil)
	cs := e.waitClicks(2)
	if !cs[0].test || cs[1].test {
		t.Fatalf("test flags %v %v", cs[0].test, cs[1].test)
	}
	e.waitAgg(1)
	mustContain(t, e.get(admin, base+"/?p=today", nil), "今天分流了 1 次点击", "测试")
}

func TestStatisticsPage(t *testing.T) {
	e := newEnv(t, false, nil)
	admin := e.client()
	base := e.signUp(admin)
	st := e.addSite("web1", siteInput{name: "主站"})
	a := e.addNumber(st.id, phoneA, 2, -1, -1)
	e.addNumber(st.id, phoneB, 1, -1, -1)
	secret := e.snap().originSecret
	visits := []map[string]string{
		{"User-Agent": userAgents[3].ua, "X-Origin-Auth": secret, "CF-IPCountry": "NG"},
		{"User-Agent": userAgents[3].ua, "X-Origin-Auth": secret, "CF-IPCountry": "NG"},
		{"User-Agent": userAgents[5].ua, "X-Origin-Auth": secret, "CF-IPCountry": "GH"},
		{"User-Agent": userAgents[1].ua, "X-Origin-Auth": secret, "CF-IPCountry": "NG", "Referer": "https://m.facebook.com/"},
	}
	var first *http.Client
	for i, h := range visits {
		c := e.client()
		if i == 0 {
			first = c
		}
		e.get(c, "/web1/Hi?src=fb_ad1", h)
	}
	e.get(first, "/web1", visits[0])
	e.waitAgg(5)
	e.waitClicks(5)

	r := e.get(admin, base+"/?p=today", nil)
	mustContain(t, r, "今天分流了 5 次点击", "80% 的点击来自尼日利亚", "加纳", "Facebook", "Instagram",
		"fb_ad1", "m.facebook.com", "安卓", "下一位", "最近 100 次点击", "各号码", "Asia/Shanghai（UTC+8）")
	r = e.get(admin, base+fmt.Sprintf("/?p=7d&site=%d&number=%d", st.id, a), nil)
	if r.status != http.StatusOK {
		t.Fatalf("filtered: %d", r.status)
	}
	mustContain(t, e.get(admin, base+"/?p=custom&from=2026-06-01&to=2026-06-15", nil), "6月1日至6月15日分流了 5 次点击", "的新访客最多")
	mustContain(t, e.get(admin, base+"/?p=custom&from=bad", nil), "请选择开始和结束日期")
	mustContain(t, e.get(admin, base+"/?p=yesterday", nil), "昨天还没有点击")
	mustContain(t, e.get(admin, base+"/sites", nil), `今日点击 </span>5</span>`)
	mustContain(t, e.get(admin, base+"/sites/1", nil), "今日新访客")
}

func TestParallelSignInAttemptsAreLimited(t *testing.T) {
	e := newEnv(t, false, nil)
	base := e.signUp(e.client()) // the real 600,000-iteration hash
	statuses := make([]int, 12)
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, e.srv.URL+base+"/login", strings.NewReader("password=wrong+password+here"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-Real-IP", "203.0.113.9")
			if resp, err := e.client().Do(req); err == nil {
				statuses[i] = resp.StatusCode
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	counts := map[int]int{}
	for _, s := range statuses {
		counts[s]++
	}
	if counts[http.StatusUnauthorized] != loginPerIP || counts[http.StatusTooManyRequests] != len(statuses)-loginPerIP {
		t.Fatalf("statuses %v: want %d checked and the rest refused", counts, loginPerIP)
	}
}

func TestPasswordChangeReplacesTheSigningKey(t *testing.T) {
	e := newEnv(t, false, nil)
	c := e.client()
	base := e.signUp(c)
	oldKey := e.snap().sessionKey
	tok := e.csrf(c, base+"/settings")
	const newPassword = "another long password"
	r := e.post(c, base+"/settings/password", url.Values{"csrf": {tok}, "current": {adminPassword}, "password": {newPassword}, "repeat": {newPassword}})
	expectRedirect(t, r, base+"/settings?ok=password")
	if string(e.snap().sessionKey) == string(oldKey) || len(e.snap().sessionKey) != 32 {
		t.Fatal("the signing key did not change")
	}
	if r := e.get(c, base+"/settings", nil); r.status != http.StatusOK {
		t.Fatal("the browser that changed the password was signed out")
	}
	// A session forged with the old key, as from a leaked backup, is refused.
	now := e.now().Unix()
	forged := session{version: e.snap().sessionVersion, created: now, lastActive: now}
	thief := e.client()
	u, _ := url.Parse(e.srv.URL + base)
	thief.Jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: encodeSession(oldKey, forged), Path: base}})
	expectRedirect(t, e.get(thief, base+"/settings", nil), base+"/login")
}

func TestSetupIsNotPausedByFailuresElsewhere(t *testing.T) {
	e := newEnv(t, false, nil)
	base := e.snap().adminPath
	try := func(token, ip string) result {
		return e.do(e.client(), http.MethodPost, base+"/setup",
			url.Values{"token": {token}, "password": {adminPassword}, "repeat": {adminPassword}}, map[string]string{"X-Real-IP": ip})
	}
	for i := 0; i < 60; i++ {
		try("AAAA-BBBB-CCCC", fmt.Sprintf("198.51.100.%d", i))
	}
	// One address is still limited to five tries.
	for i := 0; i < 5; i++ {
		try("AAAA-BBBB-CCCC", "203.0.113.5")
	}
	if r := try(readSetupFile(e.a.dir), "203.0.113.5"); r.status != http.StatusTooManyRequests {
		t.Fatalf("sixth setup attempt from one address: %d", r.status)
	}
	// The owner, from another address, still gets in.
	expectRedirect(t, try(readSetupFile(e.a.dir), "192.0.2.1"), base+"/settings?ok=setup")
}

func TestSaveFollowsTheCommitWhenTheBrowserDisconnects(t *testing.T) {
	e := newEnv(t, false, nil)
	st := e.addSite("web1", siteInput{})
	a := e.addNumber(st.id, phoneA, 1, -1, -1)
	b := e.addNumber(st.id, phoneB, 1, -1, -1)
	ctx, cancel := context.WithCancel(context.Background())
	c := &adminCtx{a: e.a, r: httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx), s: e.snap(), now: e.now()}
	err := c.save(func(ctx context.Context) error {
		err := e.a.store.deleteNumber(ctx, st.id, a, e.now().Unix())
		cancel() // the browser goes away right after the commit
		return err
	})
	if err != nil || e.snap().siteByID[st.id].number(a) != nil {
		t.Fatalf("save: %v; the deleted number is live: %v", err, e.snap().siteByID[st.id].number(a) != nil)
	}
	// A change that fails after committing still reaches the snapshot.
	err = c.save(func(ctx context.Context) error {
		if err := e.a.store.deleteNumber(ctx, st.id, b, e.now().Unix()); err != nil {
			return err
		}
		return errors.New("a later step failed")
	})
	if err == nil || e.snap().siteByID[st.id].number(b) != nil {
		t.Fatalf("save: %v; the deleted number is live: %v", err, e.snap().siteByID[st.id].number(b) != nil)
	}
}
