package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/FT-UNIX/landing-page/internal/oidc"
	"github.com/FT-UNIX/landing-page/internal/store"
)

func (s *Server) cookieName(base string) string {
	if s.cfg.InsecureCookies {
		return "uc_" + base
	}
	return "__Host-uc_" + base // __Host-: Secure, Path=/, no Domain, so no subdomain can set it
}

func (s *Server) setCookie(w http.ResponseWriter, base, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(base), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: !s.cfg.InsecureCookies, SameSite: http.SameSiteLaxMode})
}

// session returns the signed-in session, or nil.
func (s *Server) session(r *http.Request) *store.Session {
	c, err := r.Cookie(s.cookieName("session"))
	if err != nil || c.Value == "" {
		return nil
	}
	sess, err := s.st.GetSession(r.Context(), c.Value)
	if err != nil {
		return nil
	}
	return sess
}

// admin wraps every dashboard route. No session: GET goes to the sign-in page, anything else
// gets 403. A session without the admin role: 403 everywhere. POST also needs the CSRF token
// and a same-origin request.
func (s *Server) admin(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := s.session(r)
		if sess == nil {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
				return
			}
			s.forbidden(w, r, nil)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), sessionKey, sess))
		if !sess.IsAdmin {
			s.forbidden(w, r, sess)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			tok := r.Header.Get("X-CSRF-Token")
			if tok == "" {
				r.Body = http.MaxBytesReader(w, r.Body, maxForm)
				tok = r.FormValue("csrf")
			}
			if !s.sameOrigin(r) || !constEq(tok, sess.CSRF) {
				s.forbidden(w, r, sess)
				return
			}
		}
		h(w, r)
	})
}

// maxForm bounds request bodies, uploads included (5 MB plus room for the form).
const maxForm = 6 << 20

func (s *Server) forbidden(w http.ResponseWriter, r *http.Request, sess *store.Session) {
	if wantsJSON(r) {
		apiError(w, http.StatusForbidden, "not allowed")
		return
	}
	data := map[string]any{"Title": "No admin access"}
	if sess != nil {
		data["Login"] = sess.User.Login
		data["CSRF"] = sess.CSRF
	}
	s.render(w, r, http.StatusForbidden, "admin-403.html", data)
}

func wantsJSON(r *http.Request) bool {
	return r.Header.Get("X-CSRF-Token") != "" || r.Header.Get("Accept") == "application/json"
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if sess := s.session(r); sess != nil && sess.IsAdmin {
		http.Redirect(w, r, "/admin/", http.StatusSeeOther)
		return
	}
	data := map[string]any{"Title": "Sign in", "Configured": s.cfg.OIDC != nil}
	code := http.StatusOK
	if e := r.URL.Query().Get("error"); e != "" {
		data["Title"] = "Sign-in failed"
		data["Error"] = safeCode(e)
	}
	s.render(w, r, code, "admin-login.html", data)
}

// safeCode keeps an error code to letters, digits and underscores, for display.
func safeCode(e string) string {
	b := []byte(e)
	out := b[:0]
	for _, c := range b {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' {
			out = append(out, c)
		}
	}
	if len(out) > 40 {
		out = out[:40]
	}
	if len(out) == 0 {
		return "unknown"
	}
	return string(out)
}

func (s *Server) authStart(w http.ResponseWriter, r *http.Request) {
	if s.cfg.OIDC == nil {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	if !s.signLimit.allow(s.clientIP(r)) {
		http.Error(w, "Too many sign-in attempts. Wait a minute and try again.", http.StatusTooManyRequests)
		return
	}
	authURL, pd := s.cfg.OIDC.Start()
	browser := oidc.Random(32)
	if err := s.st.SavePending(r.Context(), pd.State, pd.Nonce, pd.Verifier, browser); err != nil {
		s.fail(w, r, err)
		return
	}
	s.setCookie(w, "login", browser, 600)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, authURL, http.StatusSeeOther)
}

func (s *Server) authCallback(w http.ResponseWriter, r *http.Request) {
	if s.cfg.OIDC == nil {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	if !s.signLimit.allow(s.clientIP(r)) {
		http.Error(w, "Too many sign-in attempts. Wait a minute and try again.", http.StatusTooManyRequests)
		return
	}
	q := r.URL.Query()
	failed := func(code string, err error) {
		if err != nil {
			s.cfg.Log.Warn("sign-in failed", "code", code, "err", err)
		}
		http.Redirect(w, r, "/admin/login?error="+code, http.StatusSeeOther)
	}
	if e := q.Get("error"); e != "" {
		failed(safeCode(e), nil)
		return
	}
	c, err := r.Cookie(s.cookieName("login"))
	if err != nil {
		failed("no_login_cookie", err)
		return
	}
	s.setCookie(w, "login", "", -1)
	nonce, verifier, created, err := s.st.TakePending(r.Context(), q.Get("state"), c.Value)
	if err != nil {
		failed("expired", err)
		return
	}
	id, err := s.cfg.OIDC.Finish(r.Context(), oidc.Pending{State: q.Get("state"), Nonce: nonce, Verifier: verifier, Created: created},
		q.Get("state"), q.Get("code"))
	if err != nil {
		failed("token", err)
		return
	}
	if st, _ := id.Claims["status"].(string); st != "" && st != "active" {
		failed("account_disabled", nil)
		return
	}
	if id.Subject == "" {
		failed("no_subject", nil)
		return
	}
	isAdmin := s.isAdmin(id.Claims)
	u, err := s.st.UpsertUser(r.Context(), id.Subject, displayLogin(id.Claims), isAdmin)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sid, csrf := oidc.Random(32), oidc.Random(32)
	if err := s.st.CreateSession(r.Context(), sid, u.ID, csrf, isAdmin, s.cfg.SessionTTL); err != nil {
		s.fail(w, r, err)
		return
	}
	s.st.Audit(r.Context(), store.Actor{UserID: u.ID}, "sign-in", u.Login, fmt.Sprintf("admin=%t", isAdmin))
	s.setCookie(w, "session", sid, int(s.cfg.SessionTTL/time.Second))
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

// isAdmin applies the owner's rule (DECISIONS.md D-05): the person's membership of the club
// lists the admin permission. Ownership alone does not count.
func (s *Server) isAdmin(claims map[string]any) bool {
	clubs, _ := claims[s.cfg.ClubsClaim].([]any)
	for _, c := range clubs {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if slug, _ := m["slug"].(string); slug != s.cfg.ClubSlug {
			continue
		}
		perms, _ := m["permissions"].([]any)
		for _, p := range perms {
			if p == s.cfg.AdminPermission {
				return true
			}
		}
	}
	return false
}

// displayLogin is the 42 login when the account is linked to 42, else the Clubroom username.
func displayLogin(c map[string]any) string {
	if linked, _ := c["ft_linked"].(bool); linked {
		if l, _ := c["login"].(string); l != "" {
			return l
		}
	}
	if l, _ := c["preferred_username"].(string); l != "" {
		return l
	}
	if l, _ := c["login"].(string); l != "" {
		return l
	}
	return "member"
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	sess := s.session(r)
	if sess == nil {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if !s.sameOrigin(r) || !constEq(r.FormValue("csrf"), sess.CSRF) {
		s.forbidden(w, r, sess)
		return
	}
	c, _ := r.Cookie(s.cookieName("session"))
	s.st.DeleteSession(r.Context(), c.Value)
	s.st.Audit(r.Context(), store.Actor{UserID: sess.User.ID}, "sign-out", sess.User.Login, "")
	s.setCookie(w, "session", "", -1)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// ---- a small fixed-window rate limiter ----

type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	seen   map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func newLimiter(max int, per time.Duration) *limiter {
	return &limiter{max: max, window: per, seen: map[string]*window{}}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.seen) > 10000 { // forget old windows so the map stays small
		for k, v := range l.seen {
			if now.Sub(v.start) > l.window {
				delete(l.seen, k)
			}
		}
	}
	w := l.seen[key]
	if w == nil || now.Sub(w.start) > l.window {
		l.seen[key] = &window{start: now, n: 1}
		return true
	}
	if w.n >= l.max {
		return false
	}
	w.n++
	return true
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("bad id")
	}
	return id, nil
}

func fmtInt(n int) string       { return strconv.Itoa(n) }
func fmtFloat(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }
