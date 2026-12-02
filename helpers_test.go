package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

const (
	humanUA       = "Mozilla/5.0 (Linux; Android 14; SM-A546E) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.6723.103 Mobile Safari/537.36"
	adminPassword = "correct horse battery"
)

// testEnv is a running wa-router on a temporary data directory with a clock
// the test controls. The clock starts at 2026-06-15 12:00 UTC, which is
// 20:00 in the default timezone (Asia/Shanghai).
type testEnv struct {
	t     *testing.T
	a     *app
	srv   *httptest.Server
	mu    sync.Mutex
	clock time.Time
}

// newEnv starts a server; tls serves HTTPS without -dev, so Secure cookies
// and origin protection behave as in production.
func newEnv(t *testing.T, tls bool, mod func(*options)) *testEnv {
	t.Helper()
	o := options{dataDir: t.TempDir(), limitIP: 200, limitTotal: 30000, dev: !tls, flushEvery: 20 * time.Millisecond}
	if mod != nil {
		mod(&o)
	}
	a, err := openApp(o)
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{t: t, a: a, clock: time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)}
	a.now = e.now
	if tls {
		e.srv = httptest.NewTLSServer(a)
	} else {
		e.srv = httptest.NewServer(a)
	}
	t.Cleanup(func() {
		e.srv.Close()
		a.close()
	})
	return e
}

func (e *testEnv) now() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clock
}

func (e *testEnv) setClock(t time.Time) {
	e.mu.Lock()
	e.clock = t
	e.mu.Unlock()
}

// client is one browser: its own cookie jar, redirects not followed.
func (e *testEnv) client() *http.Client {
	jar, _ := cookiejar.New(nil)
	c := *e.srv.Client()
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

type result struct {
	status int
	loc    string
	body   string
	header http.Header
}

func (e *testEnv) do(c *http.Client, method, path string, form url.Values, header map[string]string) result {
	e.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, e.srv.URL+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("User-Agent", humanUA)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return result{status: resp.StatusCode, loc: resp.Header.Get("Location"), body: string(b), header: resp.Header}
}

func (e *testEnv) get(c *http.Client, path string, header map[string]string) result {
	e.t.Helper()
	return e.do(c, http.MethodGet, path, nil, header)
}

func (e *testEnv) post(c *http.Client, path string, form url.Values) result {
	e.t.Helper()
	return e.do(c, http.MethodPost, path, form, nil)
}

func (e *testEnv) reload() {
	e.t.Helper()
	e.a.saveMu.Lock()
	defer e.a.saveMu.Unlock()
	if err := e.a.reload(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) snap() *snapshot { return e.a.snap.Load() }

// addSite creates an enabled site straight in the store.
func (e *testEnv) addSite(slug string, in siteInput) *site {
	e.t.Helper()
	in.slug, in.enabled = slug, true
	if in.name == "" {
		in.name = slug
	}
	id, err := e.a.store.createSite(context.Background(), in, time.Now().Unix())
	if err != nil {
		e.t.Fatal(err)
	}
	e.reload()
	return e.snap().siteByID[id]
}

// addNumber adds a number to a site; start and end are minutes, -1 for all day.
func (e *testEnv) addNumber(siteID int64, phone string, weight, start, end int) int64 {
	e.t.Helper()
	id, err := e.a.store.createNumber(context.Background(), siteID,
		numberInput{phone: phone, label: "n" + phone[len(phone)-4:], weight: weight, hoursStart: start, hoursEnd: end}, time.Now().Unix())
	if err != nil {
		e.t.Fatal(err)
	}
	e.reload()
	return id
}

func (e *testEnv) setSetting(k, v string) {
	e.t.Helper()
	if err := e.a.store.saveSettings(context.Background(), map[string]string{k: v}); err != nil {
		e.t.Fatal(err)
	}
	e.reload()
}

// clicks returns the click log in order.
func (e *testEnv) clicks() []click {
	e.t.Helper()
	rows, err := e.a.store.clicksR.Query(`SELECT ts, site_id, COALESCE(number_id, 0), kind, test, visitor, country, device, app, channel, referrer FROM clicks ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []click
	for rows.Next() {
		var c click
		if err := rows.Scan(&c.ts, &c.siteID, &c.numberID, &c.kind, &c.test, &c.visitor, &c.country, &c.device, &c.app, &c.channel, &c.referrer); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// waitClicks waits until the click log holds exactly n rows.
func (e *testEnv) waitClicks(n int) []click {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := e.clicks()
		if len(got) >= n || time.Now().After(deadline) {
			if len(got) != n {
				e.t.Fatalf("click log has %d rows, want %d", len(got), n)
			}
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// aggTotal is the sum of every hourly aggregate.
func (e *testEnv) aggTotal() int64 {
	e.t.Helper()
	var n int64
	if err := e.a.store.mainR.QueryRow(`SELECT COALESCE(SUM(n), 0) FROM agg_hourly`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *testEnv) waitAgg(n int64) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for e.aggTotal() != n {
		if time.Now().After(deadline) {
			e.t.Fatalf("aggregates hold %d clicks, want %d", e.aggTotal(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// csrf reads the form token from an admin page.
func (e *testEnv) csrf(c *http.Client, path string) string {
	e.t.Helper()
	r := e.get(c, path, nil)
	m := csrfField.FindStringSubmatch(r.body)
	if m == nil {
		e.t.Fatalf("no CSRF token on %s (status %d)", path, r.status)
	}
	return m[1]
}

// signUp completes first-run setup with c and returns the admin path.
func (e *testEnv) signUp(c *http.Client) string {
	e.t.Helper()
	base := e.snap().adminPath
	token := readSetupFile(e.a.dir)
	if token == "" {
		e.t.Fatal("setup.txt has no token")
	}
	r := e.post(c, base+"/setup", url.Values{"token": {token}, "password": {adminPassword}, "repeat": {adminPassword}})
	if r.status != http.StatusSeeOther || r.loc != base+"/settings?ok=setup" {
		e.t.Fatalf("setup: %d %s %s", r.status, r.loc, r.body)
	}
	return base
}

func cookieNamed(c *http.Client, u, name string) *http.Cookie {
	pu, _ := url.Parse(u)
	for _, ck := range c.Jar.Cookies(pu) {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}
