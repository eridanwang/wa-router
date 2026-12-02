package main

import (
	_ "embed"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxMessageRunes = 1000

// unavailablePage is the English page a visitor sees when the site has no
// number available and no fallback URL.
//
//go:embed web/unavailable.html
var unavailablePage []byte

// serveLink answers https://<domain>/<slug>[/<message>][?src=<tag>]. It reads
// only memory (the snapshot, rotation scores and limit counters); the click
// goes to a queue and is written later, so a database problem never delays
// or breaks a redirect.
func (a *app) serveLink(w http.ResponseWriter, r *http.Request, s *snapshot, trusted bool) {
	slug, rawMessage, ok := splitLinkPath(r.URL.EscapedPath())
	st := s.siteBySlug[slug]
	if !ok || st == nil {
		notFound(w)
		return
	}
	now := a.now()
	avail := st.available(minuteOfDay(now.In(s.tz)))
	mem, remembered := readMemory(r, s, st, now)
	var kept *number // the remembered number, while it still takes visitors
	if remembered {
		kept = findNumber(avail, mem.numberID)
	}
	msg := decodeMessage(rawMessage)
	if msg == "" {
		msg = st.message
	}

	v := classifyRequest(r, trusted)
	if v.automated {
		// Redirect without assigning, remembering or counting anything.
		target := kept
		if target == nil {
			target = a.rot.peek(st.id, avail)
		}
		respondLink(w, r, st, target, msg)
		return
	}

	// A person over a counting limit is still assigned and remembered, so
	// the rotation stays fair during a flood; only the counting stops. The
	// limits apply to the admin's own test clicks too, so a browser that
	// once signed in cannot fill the click log.
	counted := a.limits.allow(v.ipKey, now)
	c := click{ts: now.Unix(), siteID: st.id, test: s.isAdminBrowser(r), country: v.country,
		device: v.device, app: v.app, channel: v.channel, referrer: v.referrer}
	target := kept
	if kept != nil {
		c.kind, c.visitor = kindReturning, mem.visitor
	} else {
		target = a.rot.next(st.id, avail)
		switch {
		case target == nil:
			c.kind = kindUnavailable
			if remembered {
				c.visitor = mem.visitor
			}
		case remembered:
			c.kind, c.visitor = kindReassigned, mem.visitor
		default:
			c.kind, c.visitor = kindNew, newVisitorID()
		}
	}
	if target != nil {
		c.numberID = target.id
		setMemory(w, s, st, memory{visitor: c.visitor, numberID: target.id, epoch: st.epoch, lastSeen: c.ts}, a.opts.dev)
	}
	if counted {
		a.writer.add(c)
	}
	respondLink(w, r, st, target, msg)
}

// splitLinkPath splits a raw request path into the lowercase slug and the
// still-encoded message after it.
func splitLinkPath(p string) (slug, rawMessage string, ok bool) {
	p, found := strings.CutPrefix(p, "/")
	if !found {
		return "", "", false
	}
	seg, rawMessage, _ := strings.Cut(p, "/")
	seg, err := url.PathUnescape(seg)
	if err != nil {
		return "", "", false
	}
	seg = strings.ToLower(seg)
	if !validSlug(seg) {
		return "", "", false
	}
	return seg, rawMessage, true
}

// validSlug accepts 1-32 characters from a-z 0-9 - _, starting with a letter
// or digit.
func validSlug(s string) bool {
	if len(s) < 1 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		alnum := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '-' && c != '_') {
			return false
		}
	}
	return true
}

// decodeMessage turns the raw path after /<slug>/ into the prefilled text.
// Literal slashes at the end are dropped, the rest is percent-decoded once
// ("+" stays a plus), invalid UTF-8 and every control character except the
// line break are removed, and the text is cut at 1,000 characters.
func decodeMessage(raw string) string {
	raw = strings.TrimRight(raw, "/")
	if raw == "" {
		return ""
	}
	s, err := url.PathUnescape(raw)
	if err != nil {
		s = raw
	}
	return sanitizeMessage(s)
}

// sanitizeMessage removes invalid UTF-8 and every control character except
// the line break, and cuts the text at 1,000 characters.
func sanitizeMessage(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(c rune) rune {
		if c != '\n' && unicode.IsControl(c) {
			return -1
		}
		return c
	}, s)
	if utf8.RuneCountInString(s) > maxMessageRunes {
		s = string([]rune(s)[:maxMessageRunes])
	}
	return s
}

// respondLink sends the visitor to WhatsApp or, with no number available, to
// the site's fallback URL or the built-in unavailable page.
func respondLink(w http.ResponseWriter, r *http.Request, st *site, n *number, msg string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex")
	switch {
	case n != nil:
		redirect(w, r, waURL(n.phone, msg))
	case st.fallbackURL != "":
		redirect(w, r, st.fallbackURL)
	default:
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		h.Set("Retry-After", "600")
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method != http.MethodHead {
			w.Write(unavailablePage)
		}
	}
}

// maxEncodedText keeps the redirect's Location header within the 4 KB a
// web server's proxy buffer holds by default; a header beyond it turns the
// redirect into a 502. Messages that would encode longer are shortened.
const maxEncodedText = 3000

// waURL is the wa.me link for a number and message, with spaces as %20.
func waURL(phone, msg string) string {
	if msg == "" {
		return "https://wa.me/" + phone
	}
	var b strings.Builder
	for _, c := range msg {
		e := strings.ReplaceAll(url.QueryEscape(string(c)), "+", "%20")
		if b.Len()+len(e) > maxEncodedText {
			break
		}
		b.WriteString(e)
	}
	return "https://wa.me/" + phone + "?text=" + b.String()
}

// redirect answers 302 with a one-line HTML link for clients that do not
// follow redirects.
func redirect(w http.ResponseWriter, r *http.Request, target string) {
	w.Header().Set("Location", target)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusFound)
	if r.Method != http.MethodHead {
		t := html.EscapeString(target)
		fmt.Fprintf(w, "<a href=\"%s\">%s</a>\n", t, t)
	}
}

func notFound(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	http.Error(w, "404 page not found", http.StatusNotFound)
}
