package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

//go:embed web/*.html web/static
var webFS embed.FS

const (
	sessionCookie    = "wr_admin" // admin session, limited to the admin path
	knownCookie      = "wr_known" // marks a browser that has signed in: its link clicks are Test
	sessionIdle      = 12 * time.Hour
	sessionMax       = 7 * 24 * time.Hour
	sessionRefresh   = 5 * time.Minute
	knownMaxAge      = 400 * 24 * time.Hour
	pbkdf2Iterations = 600000
	minPassword      = 12
	tokenAlphabet    = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // no 0/O or 1/I/L
)

// adminCtx carries one admin request.
type adminCtx struct {
	a       *app
	w       http.ResponseWriter
	r       *http.Request
	s       *snapshot
	trusted bool // the request carries the origin secret
	now     time.Time
	sess    session
	signed  bool // sess holds a valid session
}

// view is the data every admin template receives.
type view struct {
	Title  string
	Nav    string // highlighted navigation item; empty hides the navigation
	Base   string // admin path
	CSRF   string
	V      string // version, appended to static URLs
	Notice string
	Error  string
	Data   any
}

var notices = map[string]string{
	"setup":    "密码已设置。请先填写链接域名和时区。",
	"created":  "网站已创建，下面添加号码。",
	"saved":    "已保存。",
	"on":       "网站已开启。",
	"off":      "网站已关闭。访客会被送到备用网址，没有备用网址时显示提示页。",
	"reset":    "访客记忆已重置，每位访客下次点击都会重新分配。",
	"deleted":  "网站已删除，统计数据保留。",
	"added":    "号码已添加。",
	"paused":   "号码已暂停。",
	"resumed":  "号码已恢复接待。",
	"removed":  "号码已删除，统计数据保留。",
	"password": "密码已修改，其他设备上的登录已退出。",
	"sessions": "其他设备上的登录已退出。",
	"path":     "后台已换到这个新地址，请重新收藏。",
	"secret":   "已生成新密钥。请在 Cloudflare 规则里换成新值，刷新本页确认已带上密钥头后，再打开保护。",
}

func (a *app) serveAdmin(w http.ResponseWriter, r *http.Request, s *snapshot, trusted bool) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Robots-Tag", "noindex")
	rest := strings.TrimPrefix(r.URL.Path, s.adminPath)
	if name, ok := strings.CutPrefix(rest, "/static/"); ok {
		serveStatic(w, name)
		return
	}
	h.Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		// Browsers label cross-site requests; a form posted from another
		// site is refused before anything else.
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			http.Error(w, "这个表单来自其他网站，已拒绝。", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "表单内容无法读取。", http.StatusBadRequest)
			return
		}
	default:
		h.Set("Allow", "GET, HEAD, POST")
		http.Error(w, "不支持这种请求方式。", http.StatusMethodNotAllowed)
		return
	}

	c := &adminCtx{a: a, w: w, r: r, s: s, trusted: trusted, now: a.now()}
	c.authenticate()
	switch rest {
	case "/setup":
		c.setup()
		return
	case "/login":
		c.login()
		return
	}
	if s.passwordHash == "" {
		c.redirect("/setup")
		return
	}
	if !c.signed {
		c.redirect("/login")
		return
	}
	post := r.Method == http.MethodPost
	if post && !c.validCSRF() {
		http.Error(w, "表单已过期，请返回并刷新页面后再提交。", http.StatusForbidden)
		return
	}
	seg := strings.Split(strings.Trim(rest, "/"), "/")
	switch {
	case rest == "" || rest == "/":
		c.stats()
	case rest == "/logout" && post:
		c.logout()
	case rest == "/sites":
		c.sitesPage()
	case rest == "/sites/new":
		c.siteNew()
	case seg[0] == "sites" && len(seg) >= 2:
		c.siteRoutes(seg[1:], post)
	case rest == "/settings":
		c.settingsPage("", http.StatusOK)
	case seg[0] == "settings" && len(seg) == 2 && post:
		c.settingsPost(seg[1])
	default:
		c.notFound()
	}
}

func (c *adminCtx) siteRoutes(seg []string, post bool) {
	st := c.s.siteByID[parseID(seg[0])]
	if st == nil {
		c.notFound()
		return
	}
	switch {
	case len(seg) == 1:
		if post {
			c.siteSave(st)
		} else {
			c.sitePage(st, nil, "", nil, "", http.StatusOK)
		}
	case len(seg) == 2 && post && seg[1] == "toggle":
		c.siteToggle(st)
	case len(seg) == 2 && post && seg[1] == "reset":
		c.siteReset(st)
	case len(seg) == 2 && post && seg[1] == "delete":
		c.siteDelete(st)
	case len(seg) == 2 && post && seg[1] == "numbers":
		c.numberAdd(st)
	case len(seg) >= 3 && seg[1] == "numbers":
		n := st.number(parseID(seg[2]))
		switch {
		case n == nil:
			c.notFound()
		case len(seg) == 3 && post:
			c.numberSave(st, n)
		case len(seg) == 3:
			c.numberPage(st, n, nil, "", http.StatusOK)
		case len(seg) == 4 && post && seg[3] == "toggle":
			c.numberToggle(st, n)
		case len(seg) == 4 && post && seg[3] == "delete":
			c.numberDelete(st, n)
		default:
			c.notFound()
		}
	default:
		c.notFound()
	}
}

func parseID(s string) int64 {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id < 1 {
		return 0
	}
	return id
}

// ---- rendering ----

var templateFuncs = template.FuncMap{
	"num": formatCount,
}

var pages = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, name := range []string{"setup", "login", "stats", "sites", "site_new", "site", "number", "settings"} {
		m[name] = template.Must(template.New("layout.html").Funcs(templateFuncs).
			ParseFS(webFS, "web/layout.html", "web/"+name+".html"))
	}
	return m
}()

func (c *adminCtx) render(status int, name string, v *view) {
	v.Base = c.s.adminPath
	v.V = version
	if c.signed {
		v.CSRF = c.csrfToken()
	}
	if v.Notice == "" && v.Error == "" {
		v.Notice = notices[c.r.URL.Query().Get("ok")]
	}
	var buf bytes.Buffer
	if err := pages[name].Execute(&buf, v); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(c.w, "页面生成出错，详情见程序日志。", http.StatusInternalServerError)
		return
	}
	c.w.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.w.WriteHeader(status)
	c.w.Write(buf.Bytes())
}

// redirect answers 303 See Other to a path inside the admin panel.
func (c *adminCtx) redirect(rel string) {
	http.Redirect(c.w, c.r, c.s.adminPath+rel, http.StatusSeeOther)
}

func (c *adminCtx) notFound() {
	http.Error(c.w, "页面不存在。", http.StatusNotFound)
}

func (c *adminCtx) fail(err error) {
	log.Printf("admin %s %s: %v", c.r.Method, c.r.URL.Path, err)
	http.Error(c.w, "服务器出错，详情见程序日志。", http.StatusInternalServerError)
}

var staticTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".woff2": "font/woff2",
}

func serveStatic(w http.ResponseWriter, name string) {
	ctype, ok := staticTypes[path.Ext(name)]
	b, err := webFS.ReadFile("web/static/" + name)
	if !ok || strings.Contains(name, "..") || err != nil {
		http.Error(w, "页面不存在。", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "private, max-age=604800") // URLs carry ?v=<version>
	w.Write(b)
}

// linkBase is the prefix of every displayed link: the configured link domain,
// or the domain of this request until one is set.
func (c *adminCtx) linkBase() string {
	if c.s.linkDomain != "" {
		return c.s.linkDomain
	}
	return "https://" + c.r.Host
}

// ---- passwords, tokens and sessions ----

func hashPassword(pw string) string {
	salt := randomBytes(16)
	key, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iterations, 32)
	if err != nil {
		panic(err) // only possible with invalid parameters
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

func checkPassword(hash, pw string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 || iter > 10_000_000 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[2])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

func newSetupToken() string {
	t := randomString(12, tokenAlphabet)
	return t[:4] + "-" + t[4:8] + "-" + t[8:]
}

// hashToken hashes a setup token as typed, ignoring case, spaces and dashes.
func hashToken(t string) string {
	t = strings.NewReplacer(" ", "", "-", "").Replace(strings.ToUpper(strings.TrimSpace(t)))
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func setupText(adminPath, token, dir string) string {
	return fmt.Sprintf("Admin path: %s\nSetup token: %s\nOpen https://<your domain>%s/setup, enter the setup token and choose the admin password. The same details are in %s.\n",
		adminPath, token, adminPath, filepath.Join(dir, "setup.txt"))
}

func writeSetupFile(dir, adminPath, token string) error {
	body := fmt.Sprintf("WA Router first-run details. This file is deleted once the admin password is set.\n\nAdmin path: %s\nSetup token: %s\n\nOpen https://<your domain>%s/setup and enter the setup token.\n",
		adminPath, token, adminPath)
	return os.WriteFile(filepath.Join(dir, "setup.txt"), []byte(body), 0o600)
}

func readSetupFile(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "setup.txt"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if t, ok := strings.CutPrefix(line, "Setup token: "); ok {
			return strings.TrimSpace(t)
		}
	}
	return ""
}

// ensureSetupToken returns the pending setup token. The token in
// data/setup.txt is kept while it matches the stored hash, so a restart or
// reset-admin does not invalidate the one already shown.
func (a *app) ensureSetupToken(ctx context.Context) (string, error) {
	s := a.snap.Load()
	if t := readSetupFile(a.dir); t != "" && s.setupTokenHash != "" && hashToken(t) == s.setupTokenHash {
		return t, nil
	}
	t := newSetupToken()
	if err := a.store.saveSettings(ctx, map[string]string{"setup_token_hash": hashToken(t)}); err != nil {
		return "", err
	}
	if err := writeSetupFile(a.dir, s.adminPath, t); err != nil {
		return "", err
	}
	return t, a.reload(ctx)
}

// resetAdmin clears the password, signs every session out, replaces the key
// that signs admin cookies and stores a new setup token, returning the admin
// path and the token.
func resetAdmin(ctx context.Context, st *store, dir string) (string, string, error) {
	if err := initSettings(ctx, st); err != nil {
		return "", "", err
	}
	cur, err := st.loadSettings(ctx)
	if err != nil {
		return "", "", err
	}
	ver, _ := strconv.ParseInt(cur["session_version"], 10, 64)
	token := newSetupToken()
	if err := st.saveSettings(ctx, map[string]string{
		"password_hash":    "",
		"setup_token_hash": hashToken(token),
		"session_version":  strconv.FormatInt(ver+1, 10),
		"session_key":      randomHex(32),
	}); err != nil {
		return "", "", err
	}
	if err := writeSetupFile(dir, cur["admin_path"], token); err != nil {
		return "", "", err
	}
	return cur["admin_path"], token, nil
}

// session is the content of the signed admin session cookie.
type session struct {
	version    int64
	created    int64
	lastActive int64
	id         [16]byte // random; the CSRF token is derived from it
}

func encodeSession(key []byte, s session) string {
	p := make([]byte, 1+3*8+16)
	p[0] = 1
	binary.BigEndian.PutUint64(p[1:], uint64(s.version))
	binary.BigEndian.PutUint64(p[9:], uint64(s.created))
	binary.BigEndian.PutUint64(p[17:], uint64(s.lastActive))
	copy(p[25:], s.id[:])
	return signValue(key, "session", p)
}

func decodeSession(key []byte, v string) (session, bool) {
	p, ok := verifyValue(key, "session", v)
	if !ok || len(p) != 41 || p[0] != 1 {
		return session{}, false
	}
	s := session{
		version:    int64(binary.BigEndian.Uint64(p[1:])),
		created:    int64(binary.BigEndian.Uint64(p[9:])),
		lastActive: int64(binary.BigEndian.Uint64(p[17:])),
	}
	copy(s.id[:], p[25:])
	return s, true
}

// authenticate loads a valid session: signed, of the current session
// version, active within 12 hours and younger than 7 days.
func (c *adminCtx) authenticate() {
	ck, err := c.r.Cookie(sessionCookie)
	if err != nil || c.s.passwordHash == "" {
		return
	}
	sess, ok := decodeSession(c.s.sessionKey, ck.Value)
	now := c.now.Unix()
	if !ok || sess.version != c.s.sessionVersion ||
		now-sess.created > int64(sessionMax/time.Second) || now-sess.lastActive > int64(sessionIdle/time.Second) {
		return
	}
	c.sess, c.signed = sess, true
	if now-sess.lastActive > int64(sessionRefresh/time.Second) {
		c.sess.lastActive = now
		c.setSessionCookie(c.s.adminPath)
	}
}

// startSession signs this browser in under the current snapshot.
func (c *adminCtx) startSession() {
	now := c.now.Unix()
	c.sess = session{version: c.s.sessionVersion, created: now, lastActive: now}
	copy(c.sess.id[:], randomBytes(16))
	c.signed = true
	c.setSessionCookie(c.s.adminPath)
	c.setKnownBrowser()
}

func (c *adminCtx) setSessionCookie(adminPath string) {
	http.SetCookie(c.w, &http.Cookie{
		Name:     sessionCookie,
		Value:    encodeSession(c.s.sessionKey, c.sess),
		Path:     adminPath,
		MaxAge:   int(sessionMax / time.Second),
		HttpOnly: true,
		Secure:   !c.a.opts.dev,
		SameSite: http.SameSiteStrictMode,
	})
}

func (c *adminCtx) clearSessionCookie(adminPath string) {
	http.SetCookie(c.w, &http.Cookie{Name: sessionCookie, Value: "", Path: adminPath, MaxAge: -1,
		HttpOnly: true, Secure: !c.a.opts.dev, SameSite: http.SameSiteStrictMode})
}

func (c *adminCtx) csrfToken() string {
	m := hmac.New(sha256.New, c.s.sessionKey)
	m.Write([]byte("csrf\x00"))
	m.Write(c.sess.id[:])
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (c *adminCtx) validCSRF() bool {
	return subtle.ConstantTimeCompare([]byte(c.r.PostFormValue("csrf")), []byte(c.csrfToken())) == 1
}

// setKnownBrowser marks this browser as one that signed in: its clicks on
// the sites' links are logged as Test and not counted, and sign-in stays
// open to it when failures elsewhere pause sign-in. A password change voids
// the mark.
func (c *adminCtx) setKnownBrowser() {
	p := make([]byte, 16)
	copy(p, c.s.adminGen)
	binary.BigEndian.PutUint64(p[8:], uint64(c.now.Unix()))
	http.SetCookie(c.w, &http.Cookie{
		Name:     knownCookie,
		Value:    signValue(c.s.sessionKey, "known", p),
		Path:     "/",
		MaxAge:   int(knownMaxAge / time.Second),
		HttpOnly: true,
		Secure:   !c.a.opts.dev,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *snapshot) isAdminBrowser(r *http.Request) bool {
	if s.passwordHash == "" {
		return false
	}
	ck, err := r.Cookie(knownCookie)
	if err != nil {
		return false
	}
	p, ok := verifyValue(s.sessionKey, "known", ck.Value)
	return ok && len(p) == 16 && subtle.ConstantTimeCompare(p[:8], s.adminGen) == 1
}

// save runs one admin change and rebuilds the snapshot; saves never overlap.
// Neither step stops when the browser disconnects, and the snapshot is
// rebuilt even after an error, so the links always follow what main.db holds.
func (c *adminCtx) save(fn func(ctx context.Context) error) error {
	c.a.saveMu.Lock()
	defer c.a.saveMu.Unlock()
	ctx := context.WithoutCancel(c.r.Context())
	err := fn(ctx)
	if rerr := c.a.reload(ctx); rerr != nil && err == nil {
		err = rerr
	}
	c.s = c.a.snap.Load()
	return err
}

func (c *adminCtx) saveSettings(kv map[string]string) error {
	return c.save(func(ctx context.Context) error { return c.a.store.saveSettings(ctx, kv) })
}

// ---- setup, sign-in, sign-out ----

type setupData struct {
	SetupFile string
	Host      string
}

func (c *adminCtx) setup() {
	if c.s.passwordHash != "" {
		c.redirect("/login")
		return
	}
	data := setupData{SetupFile: filepath.Join(c.a.dir, "setup.txt")}
	if c.r.Method != http.MethodPost {
		c.render(http.StatusOK, "setup", &view{Title: "初始化", Data: data})
		return
	}
	// Setup is limited per IP only: the fifty-failure pause would let anyone
	// who knows the admin path keep the owner out of setup.
	ip := ipKey(clientIP(c.r, c.trusted))
	if wait, _ := c.a.logins.begin(ip, false, c.now); wait > 0 {
		c.render(http.StatusTooManyRequests, "setup", &view{Title: "初始化", Data: data, Error: waitMessage(wait)})
		return
	}
	if subtle.ConstantTimeCompare([]byte(hashToken(c.r.PostFormValue("token"))), []byte(c.s.setupTokenHash)) != 1 {
		c.render(http.StatusUnprocessableEntity, "setup", &view{Title: "初始化", Data: data,
			Error: "初始化口令不对。请从项目日志或 setup.txt 里复制完整的口令。"})
		return
	}
	c.a.logins.succeed(ip, c.now)
	pw := c.r.PostFormValue("password")
	if msg := passwordProblem(pw, c.r.PostFormValue("repeat")); msg != "" {
		c.render(http.StatusUnprocessableEntity, "setup", &view{Title: "初始化", Data: data, Error: msg})
		return
	}
	if err := c.saveSettings(map[string]string{"password_hash": hashPassword(pw), "setup_token_hash": ""}); err != nil {
		c.fail(err)
		return
	}
	os.Remove(filepath.Join(c.a.dir, "setup.txt"))
	log.Print("admin password set; setup.txt deleted")
	c.startSession()
	c.redirect("/settings?ok=setup")
}

type loginData struct {
	Host string
}

func (c *adminCtx) login() {
	if c.s.passwordHash == "" {
		c.redirect("/setup")
		return
	}
	data := loginData{Host: hostOf(c.linkBase())}
	if c.r.Method != http.MethodPost {
		if c.signed {
			c.redirect("/")
			return
		}
		c.render(http.StatusOK, "login", &view{Title: "登录", Data: data})
		return
	}
	ip := ipKey(clientIP(c.r, c.trusted))
	wait, left := c.a.logins.begin(ip, !c.s.isAdminBrowser(c.r), c.now)
	if wait > 0 {
		c.render(http.StatusTooManyRequests, "login", &view{Title: "登录", Data: data, Error: waitMessage(wait)})
		return
	}
	if !checkPassword(c.s.passwordHash, c.r.PostFormValue("password")) {
		msg := "密码错误。"
		if left > 0 {
			msg += fmt.Sprintf("再错 %d 次，这个地址需要等待最多 15 分钟才能再试。", left)
		} else {
			msg += waitMessage(loginWindowLeft(c.now))
		}
		c.render(http.StatusUnauthorized, "login", &view{Title: "登录", Data: data, Error: msg})
		return
	}
	c.a.logins.succeed(ip, c.now)
	c.startSession()
	c.redirect("/")
}

func waitMessage(wait time.Duration) string {
	return fmt.Sprintf("尝试次数过多，请 %d 分钟后再试。", int((wait+time.Minute-1)/time.Minute))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (c *adminCtx) logout() {
	c.clearSessionCookie(c.s.adminPath)
	c.redirect("/login")
}

func passwordProblem(pw, repeat string) string {
	switch n := utf8.RuneCountInString(pw); {
	case n < minPassword:
		return fmt.Sprintf("密码至少 %d 位。", minPassword)
	case n > 256:
		return "密码最多 256 位。"
	case pw != repeat:
		return "两次输入的密码不一样。"
	}
	return ""
}

// ---- sites ----

// numberView is one number as the admin pages show it.
type numberView struct {
	ID      int64
	Label   string
	Phone   string // +digits
	Weight  int
	Hours   string
	Enabled bool
	Status  string
	State   string // next, on or off: the cord and chip style
	Today   int64  // visitors assigned today
}

// siteView is one site with its numbers and today's clicks.
type siteView struct {
	ID        int64
	Name      string
	Slug      string
	Link      string // full link, for copying
	LinkText  string // link without the scheme
	Enabled   bool
	Status    string
	Attention bool // no number takes visitors: the chip is highlighted
	Today     int64
	Numbers   []numberView
	Cords     template.HTML
}

func (c *adminCtx) describeSite(st *site, today todayCounts) siteView {
	local := c.now.In(c.s.tz)
	minute := minuteOfDay(local)
	avail := st.available(minute)
	next := c.a.rot.peek(st.id, avail)
	link := c.linkBase() + "/" + st.slug
	v := siteView{ID: st.id, Name: st.name, Slug: st.slug, Link: link, LinkText: stripScheme(link),
		Enabled: st.enabled, Today: today.site[st.id]}
	switch {
	case !st.enabled:
		v.Status = "已关闭"
	case len(avail) == 0:
		v.Status, v.Attention = "没有在班号码", true
	default:
		v.Status = "接待中"
	}
	for _, n := range st.numbers {
		nv := numberView{ID: n.id, Label: n.label, Phone: "+" + n.phone, Weight: n.weight, Hours: hoursText(n),
			Enabled: n.enabled, Today: today.assigned[n.id]}
		switch {
		case !n.enabled:
			nv.Status, nv.State = "已暂停", "off"
		case !n.onDuty(minute):
			nv.Status, nv.State = formatClock(n.hoursStart)+" 回来", "off"
		case !st.enabled:
			nv.Status, nv.State = "网站已关闭", "off"
		case next != nil && next.id == n.id:
			nv.Status, nv.State = "下一位", "next"
		default:
			nv.Status, nv.State = "在班", "on"
		}
		v.Numbers = append(v.Numbers, nv)
	}
	return v
}

type sitesData struct {
	Headline string
	Summary  string
	Sites    []siteView
}

func (c *adminCtx) sitesPage() {
	today, err := c.a.today(c.r.Context(), c.s, c.now)
	if err != nil {
		c.fail(err)
		return
	}
	d := sitesData{}
	var idle []siteView
	enabled := 0
	for _, st := range c.s.sites {
		v := c.describeSite(st, today)
		v.Cords = smallCords(v.Name, v.Numbers)
		d.Sites = append(d.Sites, v)
		if v.Attention {
			idle = append(idle, v)
		}
		if v.Enabled {
			enabled++
		}
	}
	switch {
	case len(d.Sites) == 0:
		d.Headline = "还没有网站"
		d.Summary = "新建一个网站，给它一个链接路径和几个 WhatsApp 号码，就可以发布链接了。"
	case len(idle) == 1:
		d.Headline = idle[0].Name + "没有在班的号码"
		d.Summary = "访问 " + idle[0].LinkText + " 的访客会被送到备用网址，没有备用网址时显示提示页，直到有号码恢复接待。"
	case len(idle) > 1:
		d.Headline = fmt.Sprintf("%d 个网站没有在班的号码", len(idle))
		d.Summary = "这些网站的访客会被送到备用网址，没有备用网址时显示提示页，直到有号码恢复接待。"
	case enabled == 0:
		d.Headline = "所有网站都已关闭"
		d.Summary = "关闭的网站把访客送到备用网址，没有备用网址时显示提示页。"
	case len(d.Sites) == 1:
		d.Headline = d.Sites[0].Name + "正在接待"
		d.Summary = "新访客按权重轮流分给在班的号码，老访客回到上次接待他的号码。"
	default:
		d.Headline = fmt.Sprintf("%d 个网站都在接待", enabled)
		if enabled < len(d.Sites) {
			d.Headline = fmt.Sprintf("开启的 %d 个网站都在接待", enabled)
		}
		d.Summary = "每个网站把新访客按权重轮流分给在班的号码，老访客回到上次接待他的号码。"
	}
	c.render(http.StatusOK, "sites", &view{Title: "网站", Nav: "sites", Data: d})
}

// siteForm holds the site settings as typed, for showing them again.
type siteForm struct {
	Name, Slug, Message, FallbackURL string
}

type siteNewData struct {
	Form     siteForm
	LinkHost string
}

func (c *adminCtx) siteNew() {
	d := siteNewData{LinkHost: stripScheme(c.linkBase()) + "/"}
	if c.r.Method != http.MethodPost {
		c.render(http.StatusOK, "site_new", &view{Title: "新建网站", Nav: "sites", Data: d})
		return
	}
	in, form, msg := c.parseSiteForm(0)
	d.Form = form
	if msg == "" {
		in.enabled = true
		var id int64
		err := c.save(func(ctx context.Context) (err error) {
			id, err = c.a.store.createSite(ctx, in, c.now.Unix())
			return err
		})
		if err == nil {
			c.redirect(fmt.Sprintf("/sites/%d?ok=created", id))
			return
		}
		if msg = storeMessage(err); msg == "" {
			c.fail(err)
			return
		}
	}
	c.render(http.StatusUnprocessableEntity, "site_new", &view{Title: "新建网站", Nav: "sites", Data: d, Error: msg})
}

// parseSiteForm validates the site settings form; msg is empty when valid.
func (c *adminCtx) parseSiteForm(siteID int64) (in siteInput, form siteForm, msg string) {
	f := c.r.PostForm
	form = siteForm{
		Name:        strings.TrimSpace(f.Get("name")),
		Slug:        strings.ToLower(strings.TrimSpace(f.Get("slug"))),
		Message:     f.Get("message"),
		FallbackURL: strings.TrimSpace(f.Get("fallback")),
	}
	// A preset follows the same rules as a message written in a link.
	preset := strings.TrimSpace(strings.ReplaceAll(form.Message, "\r\n", "\n"))
	in = siteInput{name: form.Name, slug: strings.TrimPrefix(form.Slug, "/"), message: sanitizeMessage(preset)}
	switch {
	case in.name == "":
		return in, form, "请填写名称。"
	case utf8.RuneCountInString(in.name) > 60:
		return in, form, "名称最多 60 个字。"
	case !validSlug(in.slug):
		return in, form, "链接路径只能用小写字母、数字、- 和 _，以字母或数字开头，最多 32 位。"
	case in.slug == "healthz" || "/"+in.slug == c.s.adminPath:
		return in, form, "这个链接路径保留给系统使用，请换一个。"
	case utf8.RuneCountInString(preset) > maxMessageRunes:
		return in, form, "预设消息最多 1,000 个字。"
	}
	if other := c.s.siteBySlug[in.slug]; other != nil && other.id != siteID {
		return in, form, "链接路径 " + in.slug + " 已被网站“" + other.name + "”使用。"
	}
	var ok bool
	if in.fallbackURL, ok = validWebURL(form.FallbackURL, true); !ok {
		return in, form, "备用网址要以 http:// 或 https:// 开头，例如 https://example.com/contact。"
	}
	return in, form, ""
}

// validWebURL accepts an absolute http or https URL with a host; empty is
// accepted when allowEmpty is set.
func validWebURL(s string, allowEmpty bool) (string, bool) {
	if s == "" {
		return "", allowEmpty
	}
	if len(s) > 2000 || strings.ContainsAny(s, " \t\r\n") {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", false
	}
	return u.String(), true
}

func storeMessage(err error) string {
	switch {
	case errors.Is(err, errSlugTaken):
		return "这个链接路径已被其他网站使用。"
	case errors.Is(err, errPhoneTaken):
		return "这个号码已经在本网站里了。"
	case errors.Is(err, errNotFound):
		return "要修改的内容已经不存在，请刷新页面。"
	}
	return ""
}

// numberForm holds the number fields as typed, for showing them again.
type numberForm struct {
	Phone, Label, Weight, From, To string
}

type sitePageData struct {
	Site       siteView
	Form       siteForm
	FormError  string
	Add        numberForm
	AddError   string
	LinkHost   string // shown before the slug field
	Preset     string // the saved preset, previewed by the link generator
	MemoryDays int
}

// sitePage shows a site. form and add, when given, are fields typed into the
// settings form and the add-number form, shown again with their error.
func (c *adminCtx) sitePage(st *site, form *siteForm, formErr string, add *numberForm, addErr string, status int) {
	today, err := c.a.today(c.r.Context(), c.s, c.now)
	if err != nil {
		c.fail(err)
		return
	}
	d := sitePageData{
		Site:       c.describeSite(st, today),
		Form:       siteForm{Name: st.name, Slug: st.slug, Message: st.message, FallbackURL: st.fallbackURL},
		FormError:  formErr,
		Add:        numberForm{Weight: "1"},
		AddError:   addErr,
		LinkHost:   stripScheme(c.linkBase()) + "/",
		Preset:     st.message,
		MemoryDays: c.s.memoryDays,
	}
	d.Site.Cords = wideCords(d.Site.Name, d.Site.Numbers)
	if form != nil {
		d.Form = *form
	}
	if add != nil {
		d.Add = *add
	}
	c.render(status, "site", &view{Title: st.name, Nav: "sites", Data: &d})
}

func (c *adminCtx) siteSave(st *site) {
	in, form, msg := c.parseSiteForm(st.id)
	if msg == "" {
		in.enabled = st.enabled
		err := c.save(func(ctx context.Context) error { return c.a.store.updateSite(ctx, st.id, in) })
		if err == nil {
			c.redirect(fmt.Sprintf("/sites/%d?ok=saved", st.id))
			return
		}
		if msg = storeMessage(err); msg == "" {
			c.fail(err)
			return
		}
	}
	c.sitePage(st, &form, msg, nil, "", http.StatusUnprocessableEntity)
}

func (c *adminCtx) siteToggle(st *site) {
	in := siteInput{name: st.name, slug: st.slug, message: st.message, fallbackURL: st.fallbackURL, enabled: !st.enabled}
	if err := c.save(func(ctx context.Context) error { return c.a.store.updateSite(ctx, st.id, in) }); err != nil {
		c.fail(err)
		return
	}
	ok := "off"
	if in.enabled {
		ok = "on"
	}
	c.redirect(fmt.Sprintf("/sites/%d?ok=%s", st.id, ok))
}

func (c *adminCtx) siteReset(st *site) {
	if err := c.save(func(ctx context.Context) error { return c.a.store.resetSiteMemory(ctx, st.id) }); err != nil {
		c.fail(err)
		return
	}
	c.redirect(fmt.Sprintf("/sites/%d?ok=reset", st.id))
}

func (c *adminCtx) siteDelete(st *site) {
	if err := c.save(func(ctx context.Context) error { return c.a.store.deleteSite(ctx, st.id, c.now.Unix()) }); err != nil {
		c.fail(err)
		return
	}
	c.redirect("/sites?ok=deleted")
}

// ---- numbers ----

// parseNumberForm validates the number fields; msg is empty when valid.
func parseNumberForm(f url.Values) (in numberInput, form numberForm, msg string) {
	form = numberForm{
		Phone:  strings.TrimSpace(f.Get("phone")),
		Label:  strings.TrimSpace(f.Get("label")),
		Weight: strings.TrimSpace(f.Get("weight")),
		From:   strings.TrimSpace(f.Get("from")),
		To:     strings.TrimSpace(f.Get("to")),
	}
	var ok bool
	if in.phone, ok = normalizePhone(form.Phone); !ok {
		return in, form, "号码要包含国家码，共 8 到 15 位数字，例如 +1 202 555 0143。"
	}
	in.label = form.Label
	switch {
	case in.label == "":
		return in, form, "请填写备注名。"
	case utf8.RuneCountInString(in.label) > 40:
		return in, form, "备注名最多 40 个字。"
	}
	w, err := strconv.Atoi(form.Weight)
	if err != nil || w < 1 || w > 100 {
		return in, form, "权重是 1 到 100 的整数。"
	}
	in.weight = w
	in.hoursStart, in.hoursEnd = -1, -1
	switch {
	case form.From == "" && form.To == "":
	case form.From == "" || form.To == "":
		return in, form, "接待开始和结束要么都填，要么都留空（全天接待）。"
	default:
		from, ok1 := parseClock(form.From)
		to, ok2 := parseClock(form.To)
		switch {
		case !ok1 || !ok2:
			return in, form, "时间格式是 时:分，例如 08:00。"
		case from == to:
			return in, form, "接待开始和结束不能相同；全天接待请两个都留空。"
		}
		in.hoursStart, in.hoursEnd = from, to
	}
	return in, form, ""
}

// normalizePhone keeps the digits of a number written with a country code,
// such as "+1 202 555 0143" or "001-202-555-0143".
func normalizePhone(s string) (string, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "+")
	var b strings.Builder
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			b.WriteRune(c)
		case c == ' ' || c == '-' || c == '.' || c == '(' || c == ')':
		default:
			return "", false
		}
	}
	d := strings.TrimPrefix(b.String(), "00")
	if len(d) < 8 || len(d) > 15 || d[0] == '0' {
		return "", false
	}
	return d, true
}

func parseClock(s string) (int, bool) {
	h, m, ok := strings.Cut(s, ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 || len(m) != 2 {
		return 0, false
	}
	return hh*60 + mm, true
}

func formatClock(minutes int) string {
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

func hoursText(n *number) string {
	if n.hoursStart < 0 {
		return "全天"
	}
	return formatClock(n.hoursStart) + " 至 " + formatClock(n.hoursEnd)
}

func (c *adminCtx) numberAdd(st *site) {
	in, form, msg := parseNumberForm(c.r.PostForm)
	if msg == "" {
		err := c.save(func(ctx context.Context) error {
			_, err := c.a.store.createNumber(ctx, st.id, in, c.now.Unix())
			return err
		})
		if err == nil {
			c.redirect(fmt.Sprintf("/sites/%d?ok=added", st.id))
			return
		}
		if msg = storeMessage(err); msg == "" {
			c.fail(err)
			return
		}
	}
	c.sitePage(st, nil, "", &form, msg, http.StatusUnprocessableEntity)
}

type numberPageData struct {
	SiteID   int64
	SiteName string
	ID       int64
	Form     numberForm
}

func (c *adminCtx) numberPage(st *site, n *number, form *numberForm, msg string, status int) {
	d := numberPageData{SiteID: st.id, SiteName: st.name, ID: n.id,
		Form: numberForm{Phone: "+" + n.phone, Label: n.label, Weight: strconv.Itoa(n.weight)}}
	if n.hoursStart >= 0 {
		d.Form.From, d.Form.To = formatClock(n.hoursStart), formatClock(n.hoursEnd)
	}
	if form != nil {
		d.Form = *form
	}
	c.render(status, "number", &view{Title: n.label, Nav: "sites", Data: d, Error: msg})
}

func (c *adminCtx) numberSave(st *site, n *number) {
	in, form, msg := parseNumberForm(c.r.PostForm)
	if msg == "" {
		err := c.save(func(ctx context.Context) error { return c.a.store.updateNumber(ctx, st.id, n.id, in) })
		if err == nil {
			c.redirect(fmt.Sprintf("/sites/%d?ok=saved", st.id))
			return
		}
		if msg = storeMessage(err); msg == "" {
			c.fail(err)
			return
		}
	}
	c.numberPage(st, n, &form, msg, http.StatusUnprocessableEntity)
}

func (c *adminCtx) numberToggle(st *site, n *number) {
	if err := c.save(func(ctx context.Context) error {
		return c.a.store.setNumberEnabled(ctx, st.id, n.id, !n.enabled)
	}); err != nil {
		c.fail(err)
		return
	}
	ok := "paused"
	if !n.enabled {
		ok = "resumed"
	}
	c.redirect(fmt.Sprintf("/sites/%d?ok=%s", st.id, ok))
}

func (c *adminCtx) numberDelete(st *site, n *number) {
	if err := c.save(func(ctx context.Context) error {
		return c.a.store.deleteNumber(ctx, st.id, n.id, c.now.Unix())
	}); err != nil {
		c.fail(err)
		return
	}
	c.redirect(fmt.Sprintf("/sites/%d?ok=removed", st.id))
}

// ---- settings ----

// timezoneNames are the zones Settings offers. Statistics are stored per
// UTC hour, so only zones whose offset is always a whole number of hours
// can be offered; timezoneOptions drops any that are not.
var timezoneNames = []string{
	"Pacific/Honolulu", "America/Anchorage", "America/Los_Angeles", "America/Phoenix", "America/Denver",
	"America/Chicago", "America/Mexico_City", "America/New_York", "America/Bogota", "America/Lima",
	"America/Caracas", "America/Santiago", "America/Sao_Paulo", "America/Argentina/Buenos_Aires",
	"Atlantic/Azores", "UTC", "Europe/London", "Africa/Abidjan", "Africa/Accra", "Africa/Dakar",
	"Africa/Casablanca", "Africa/Lagos", "Africa/Algiers", "Africa/Kinshasa", "Africa/Douala",
	"Europe/Paris", "Europe/Berlin", "Africa/Johannesburg", "Africa/Cairo", "Africa/Maputo",
	"Africa/Lusaka", "Europe/Kyiv", "Europe/Istanbul", "Europe/Moscow", "Africa/Nairobi",
	"Africa/Addis_Ababa", "Asia/Riyadh", "Asia/Dubai", "Asia/Karachi", "Asia/Tashkent", "Asia/Dhaka",
	"Asia/Bangkok", "Asia/Jakarta", "Asia/Ho_Chi_Minh", "Asia/Shanghai", "Asia/Hong_Kong",
	"Asia/Taipei", "Asia/Singapore", "Asia/Kuala_Lumpur", "Asia/Manila", "Australia/Perth",
	"Asia/Tokyo", "Asia/Seoul", "Australia/Brisbane", "Australia/Sydney", "Pacific/Guam",
	"Pacific/Noumea", "Pacific/Auckland", "Pacific/Fiji", "Pacific/Tongatapu",
}

type tzOption struct {
	Name     string
	Label    string
	Selected bool
	offset   int
}

// timezoneOptions lists the offered zones with their current UTC offset,
// keeping only zones whose offset is a whole number of hours all year.
func timezoneOptions(now time.Time, selected string) []tzOption {
	var out []tzOption
	for _, name := range timezoneNames {
		loc, err := time.LoadLocation(name)
		if err != nil || !wholeHourZone(loc, now.Year()) {
			continue
		}
		_, off := now.In(loc).Zone()
		out = append(out, tzOption{Name: name, Label: name + "（" + utcOffset(off) + "）", Selected: name == selected, offset: off})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].offset < out[j].offset })
	return out
}

func wholeHourZone(loc *time.Location, year int) bool {
	for m := time.January; m <= time.December; m++ {
		if _, off := time.Date(year, m, 1, 12, 0, 0, 0, loc).Zone(); off%3600 != 0 {
			return false
		}
	}
	return true
}

func offeredTimezone(name string) bool {
	for _, n := range timezoneNames {
		if n == name {
			return true
		}
	}
	return false
}

func utcOffset(seconds int) string {
	if seconds == 0 {
		return "UTC"
	}
	return fmt.Sprintf("UTC%+d", seconds/3600)
}

type statusItem struct {
	Label, Value string
}

type settingsData struct {
	LinkDomain     string
	Host           string
	Timezones      []tzOption
	MemoryDays     int
	AdminPath      string
	Trusted        bool
	OriginRequired bool
	Unprotected    bool // -allow-unprotected or -dev is in effect
	Secret         string
	Problems       []string
	Status         []statusItem
}

func (c *adminCtx) settingsPage(msg string, status int) {
	d := settingsData{
		LinkDomain:     c.s.linkDomain,
		Host:           stripScheme(c.linkBase()),
		Timezones:      timezoneOptions(c.now, c.s.tzName),
		MemoryDays:     c.s.memoryDays,
		AdminPath:      c.s.adminPath,
		Trusted:        c.trusted,
		OriginRequired: c.s.originRequired,
		Unprotected:    c.a.opts.allowUnprotected || c.a.opts.dev,
		Secret:         c.s.originSecret,
	}
	d.Status, d.Problems = c.a.systemStatus(c.s, c.now)
	c.render(status, "settings", &view{Title: "设置", Nav: "settings", Data: d, Error: msg})
}

func (c *adminCtx) settingsPost(section string) {
	f := c.r.PostForm
	switch section {
	case "link":
		domain, ok := linkDomain(f.Get("domain"))
		if !ok {
			c.settingsPage("链接域名的格式是 https://example.com，不带路径。", http.StatusUnprocessableEntity)
			return
		}
		c.settingsSaved(map[string]string{"link_domain": domain}, "saved")
	case "time":
		tz := f.Get("tz")
		days, err := strconv.Atoi(strings.TrimSpace(f.Get("memory")))
		switch {
		case !offeredTimezone(tz):
			c.settingsPage("请从列表里选择时区。", http.StatusUnprocessableEntity)
		case err != nil || days < 1 || days > 400:
			c.settingsPage("访客记忆天数是 1 到 400 的整数。", http.StatusUnprocessableEntity)
		default:
			c.settingsSaved(map[string]string{"timezone": tz, "memory_days": strconv.Itoa(days)}, "saved")
		}
	case "path":
		p, msg := c.checkAdminPath(f.Get("path"))
		if msg != "" {
			c.settingsPage(msg, http.StatusUnprocessableEntity)
			return
		}
		old := c.s.adminPath
		if err := c.saveSettings(map[string]string{"admin_path": p}); err != nil {
			c.fail(err)
			return
		}
		// Move the session cookie to the new path so this browser stays
		// signed in.
		c.clearSessionCookie(old)
		c.setSessionCookie(p)
		c.redirect("/settings?ok=path")
	case "origin":
		on := f.Get("on") == "1"
		if on && !c.trusted {
			c.settingsPage("这次请求没有带上密钥头，还不能开启保护。请先完成 Cloudflare 规则，刷新本页确认已收到密钥头。", http.StatusUnprocessableEntity)
			return
		}
		c.settingsSaved(map[string]string{"origin_required": strconv.Itoa(boolInt(on))}, "saved")
	case "secret":
		// Only while protection is off: with it on, every request would be
		// refused until the Cloudflare rule carries the new value.
		if c.s.originRequired {
			c.settingsPage("请先关闭“必须带密钥头”，再重新生成密钥。", http.StatusUnprocessableEntity)
			return
		}
		c.settingsSaved(map[string]string{"origin_secret": randomHex(24)}, "secret")
	case "password":
		ip := ipKey(clientIP(c.r, c.trusted))
		if wait, _ := c.a.logins.begin(ip, false, c.now); wait > 0 {
			c.settingsPage(waitMessage(wait), http.StatusTooManyRequests)
			return
		}
		if !checkPassword(c.s.passwordHash, f.Get("current")) {
			c.settingsPage("当前密码不对。", http.StatusUnprocessableEntity)
			return
		}
		c.a.logins.succeed(ip, c.now)
		pw := f.Get("password")
		if msg := passwordProblem(pw, f.Get("repeat")); msg != "" {
			c.settingsPage(msg, http.StatusUnprocessableEntity)
			return
		}
		// A new signing key voids every session and admin-browser mark, as
		// well as any forged from a leaked copy of main.db or a backup.
		if err := c.saveSettings(map[string]string{
			"password_hash":   hashPassword(pw),
			"session_version": strconv.FormatInt(c.s.sessionVersion+1, 10),
			"session_key":     randomHex(32),
		}); err != nil {
			c.fail(err)
			return
		}
		c.startSession()
		c.redirect("/settings?ok=password")
	case "sessions":
		if err := c.saveSettings(map[string]string{"session_version": strconv.FormatInt(c.s.sessionVersion+1, 10)}); err != nil {
			c.fail(err)
			return
		}
		c.startSession()
		c.redirect("/settings?ok=sessions")
	default:
		c.notFound()
	}
}

// linkDomain accepts a scheme and host such as https://example.com, without
// a path, or empty.
func linkDomain(v string) (string, bool) {
	v = strings.TrimRight(strings.TrimSpace(v), "/")
	if v == "" {
		return "", true
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || strings.ContainsAny(v, " \t") {
		return "", false
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), true
}

func (c *adminCtx) settingsSaved(kv map[string]string, ok string) {
	if err := c.saveSettings(kv); err != nil {
		c.fail(err)
		return
	}
	c.redirect("/settings?ok=" + ok)
}

// checkAdminPath validates a new admin path typed in Settings and returns it
// with its leading slash, or a message for the admin.
func (c *adminCtx) checkAdminPath(v string) (string, string) {
	seg := strings.Trim(strings.ToLower(strings.TrimSpace(v)), "/")
	if !validAdminSegment(seg) {
		return "", "后台路径是 6 到 64 位小写字母、数字、- 和 _，以字母或数字开头，例如 /a-7k2m9q4x。"
	}
	if st := c.s.siteBySlug[seg]; st != nil {
		return "", "这个路径已被网站“" + st.name + "”使用。"
	}
	return "/" + seg, ""
}

// validAdminSegment accepts the admin path without its slash: 6-64
// characters from a-z 0-9 - _, starting with a letter or digit, and not
// healthz.
func validAdminSegment(seg string) bool {
	valid := len(seg) >= 6 && len(seg) <= 64 && seg != "healthz"
	for i := 0; valid && i < len(seg); i++ {
		ch := seg[i]
		alnum := ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9'
		valid = alnum || i > 0 && (ch == '-' || ch == '_')
	}
	return valid
}

// systemStatus lists the figures under System status and any problem that
// needs attention.
func (a *app) systemStatus(s *snapshot, now time.Time) ([]statusItem, []string) {
	var problems []string
	items := []statusItem{
		{"main.db", formatBytes(fileSize(a.store.mainPath) + fileSize(a.store.mainPath+"-wal"))},
		{"clicks.db", formatBytes(fileSize(a.store.clicksPath) + fileSize(a.store.clicksPath+"-wal"))},
		{"剩余磁盘", formatBytes(freeDisk(a.dir))},
	}
	if fi, ok := a.latestBackup(); ok {
		items = append(items, statusItem{"最近备份", relativeTime(fi.ModTime(), now, s.tz)})
	} else {
		items = append(items, statusItem{"最近备份", "还没有"})
	}
	items = append(items,
		statusItem{"启动以来写入错误", formatCount(a.writer.failures.Load())},
		statusItem{"启动以来丢弃的点击", formatCount(a.writer.dropped.Load())},
		statusItem{"运行开始于", relativeTime(a.started, now, s.tz)},
		statusItem{"版本", version},
	)
	if a.store.clicksErr != nil {
		problems = append(problems, "点击明细库无法打开："+a.store.clicksErr.Error()+"。链接和统计不受影响；删除 data/clicks.db 后重启即可重建。")
	}
	if e := a.writer.lastErr.Load(); e != nil {
		problems = append(problems, "最近一次写入失败（"+relativeTime(e.at, now, s.tz)+"）："+e.msg)
	}
	a.jobs.mu.Lock()
	if a.jobs.lastErr != "" {
		problems = append(problems, "每日任务出错（"+relativeTime(a.jobs.lastRun, now, s.tz)+"）："+a.jobs.lastErr)
	}
	a.jobs.mu.Unlock()
	if n := a.writer.dropped.Load(); n > 0 {
		problems = append(problems, fmt.Sprintf("有 %s 次点击因写入排队已满而没有记录。", formatCount(n)))
	}
	return items, problems
}

func fileSize(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// freeDisk is the space available to this user on the data directory's disk.
func freeDisk(dir string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// ---- formatting ----

// formatCount writes an integer with thousands separators: 12,486.
func formatCount(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, ch := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(ch)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// relativeTime writes a moment as 今天 04:00, 昨天 21:15 or 11月28日 09:12.
func relativeTime(t, now time.Time, loc *time.Location) string {
	lt, ln := t.In(loc), now.In(loc)
	switch {
	case sameDay(lt, ln):
		return "今天 " + lt.Format("15:04")
	case sameDay(lt, ln.AddDate(0, 0, -1)):
		return "昨天 " + lt.Format("15:04")
	case lt.Year() == ln.Year():
		return fmt.Sprintf("%d月%d日 %s", lt.Month(), lt.Day(), lt.Format("15:04"))
	}
	return fmt.Sprintf("%d年%d月%d日 %s", lt.Year(), lt.Month(), lt.Day(), lt.Format("15:04"))
}

func sameDay(a, b time.Time) bool {
	return a.Year() == b.Year() && a.YearDay() == b.YearDay()
}

func stripScheme(u string) string {
	if _, rest, ok := strings.Cut(u, "://"); ok {
		return rest
	}
	return u
}

func hostOf(u string) string {
	h, _, _ := strings.Cut(stripScheme(u), "/")
	return h
}
