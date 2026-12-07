// Package web is the site's HTTP layer: the public pages, the feed, the admin dashboard, the
// drafts API, sign-in with Virtual Clubroom, and the security around all of it (headers,
// sessions, CSRF checks, rate limits).
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/FT-UNIX/landing-page/internal/oidc"
	"github.com/FT-UNIX/landing-page/internal/store"
)

//go:embed all:templates static
var files embed.FS

// Lisbon is the time zone dates are shown and scheduled in.
var Lisbon = mustZone("Europe/Lisbon")

func mustZone(name string) *time.Location {
	z, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return z
}

// Config is everything the server needs.
type Config struct {
	Origin          string // public URL without a trailing slash, e.g. https://ft-unix.club
	BlogOrigin      string // the blog's own address, e.g. https://blog.ft-unix.club; empty: the blog is at Origin/blog/
	Store           *store.Store
	MediaDir        string            // where uploads live, outside the code
	BrandDir        string            // the brand files, served at /brand/
	UCOSRepo        string            // UC.OS source code URL; empty hides the link
	UCOSDemo        string            // UC.OS live demo URL; empty hides the link
	ContactGitHub   map[string]string // intra login to GitHub username; a missing entry shows no link
	OIDC            *oidc.Provider
	ClubSlug        string // the club whose roles count, "ft-unix" (its slug in Virtual Clubroom)
	AdminPermission string // the permission that makes someone an admin, "CONTENT_MODERATE"
	ClubsClaim      string // the ID token claim with club memberships, "clubs"
	InsecureCookies bool   // local http only
	ClientIPHeader  string // e.g. CF-Connecting-IP behind Cloudflare Tunnel; empty: the TCP peer
	PublishDelay    time.Duration
	SessionTTL      time.Duration
	Log             *slog.Logger
}

// Server serves the site.
type Server struct {
	cfg       Config
	st        *store.Store
	mux       *http.ServeMux
	tpl       map[string]*template.Template
	signLimit *limiter
	upLimit   *limiter
	apiLimit  *limiter
	versions  versions
}

// New builds the server.
func New(cfg Config) (*Server, error) {
	if cfg.PublishDelay == 0 {
		cfg.PublishDelay = 10 * time.Second
	}
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 12 * time.Hour
	}
	if cfg.ClubSlug == "" {
		cfg.ClubSlug = "ft-unix"
	}
	if cfg.AdminPermission == "" {
		cfg.AdminPermission = "CONTENT_MODERATE"
	}
	if cfg.ClubsClaim == "" {
		cfg.ClubsClaim = "clubs"
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	cfg.Origin = strings.TrimRight(cfg.Origin, "/")
	cfg.BlogOrigin = strings.TrimRight(cfg.BlogOrigin, "/")
	s := &Server{cfg: cfg, st: cfg.Store, mux: http.NewServeMux(),
		signLimit: newLimiter(10, time.Minute),
		upLimit:   newLimiter(30, 10*time.Minute),
		apiLimit:  newLimiter(120, time.Minute),
	}
	if err := s.loadTemplates(); err != nil {
		return nil, err
	}
	s.routes()
	return s, nil
}

// ServeHTTP adds the security headers and serves.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; "+
		"font-src 'self'; connect-src 'self'; manifest-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), interest-cohort=()")
	if !s.cfg.InsecureCookies {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	defer func() {
		if v := recover(); v != nil {
			s.cfg.Log.Error("panic", "path", r.URL.Path, "err", v)
			http.Error(w, "Something went wrong on our side.", http.StatusInternalServerError)
		}
	}()
	if s.isWWWHost(r) {
		// www.<main address> is an alias: send it to the main address.
		http.Redirect(w, r, s.cfg.Origin+r.URL.RequestURI(), http.StatusMovedPermanently)
		return
	}
	if s.cfg.BlogOrigin != "" {
		if s.isBlogHost(r) {
			// The blog host serves the blog at its root; shared files keep their paths.
			if !sharedPath(r.URL.Path) {
				r = r.Clone(context.WithValue(r.Context(), blogHostKey{}, true))
				r.URL.Path = "/blog" + r.URL.Path
				r.URL.RawPath = ""
			}
		} else if r.URL.Path == "/blog" || strings.HasPrefix(r.URL.Path, "/blog/") {
			// Old blog links on the main address move to the blog's own address.
			to := s.blogURL(strings.TrimPrefix(r.URL.Path, "/blog"))
			if strings.HasSuffix(to, s.cfg.BlogOrigin) {
				to += "/"
			}
			if r.URL.RawQuery != "" {
				to += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, to, http.StatusMovedPermanently)
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

type blogHostKey struct{}

// onBlogHost reports whether the request came in on the blog's own address.
func onBlogHost(r *http.Request) bool { v, _ := r.Context().Value(blogHostKey{}).(bool); return v }

func (s *Server) isWWWHost(r *http.Request) bool {
	u, err := url.Parse(s.cfg.Origin)
	return err == nil && u.Host != "" && strings.EqualFold(r.Host, "www."+u.Host)
}

func (s *Server) isBlogHost(r *http.Request) bool {
	u, err := url.Parse(s.cfg.BlogOrigin)
	return err == nil && strings.EqualFold(r.Host, u.Host)
}

// sharedPath: files served the same on both addresses.
func sharedPath(p string) bool {
	for _, pre := range []string{"/static/", "/media/", "/brand/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return p == "/favicon.ico" || p == "/robots.txt"
}

// blogURL is the link to a blog page; p is relative to the blog's root ("/", "/slug/", "/feed.xml").
func (s *Server) blogURL(p string) string {
	if s.cfg.BlogOrigin != "" {
		return s.cfg.BlogOrigin + p
	}
	return "/blog" + p
}

// blogAbs is blogURL as a full URL, for feeds, canonical links and link previews.
func (s *Server) blogAbs(p string) string {
	if s.cfg.BlogOrigin != "" {
		return s.cfg.BlogOrigin + p
	}
	return s.cfg.Origin + "/blog" + p
}

// homeURL is the link to a page on the main address (the landing page and its sections).
func (s *Server) homeURL(p string) string {
	if s.cfg.BlogOrigin != "" {
		return s.cfg.Origin + p
	}
	return p
}

func (s *Server) routes() {
	m := s.mux
	// Public.
	m.HandleFunc("GET /{$}", s.landing)
	m.HandleFunc("GET /blog", redirectTo("/blog/"))
	m.HandleFunc("GET /blog/{$}", s.blogList)
	m.HandleFunc("GET /blog/page/{n}/{$}", s.blogList)
	m.HandleFunc("GET /blog/tags/{tag}/{$}", s.blogList)
	m.HandleFunc("GET /blog/tags/{tag}/page/{n}/{$}", s.blogList)
	m.HandleFunc("GET /blog/feed.xml", s.feed)
	m.HandleFunc("GET /blog/{slug}/{$}", s.post)
	m.HandleFunc("GET /blog/{slug}", s.slashRedirect)
	m.HandleFunc("GET /media/{name}", s.serveMedia)
	m.Handle("GET /static/", s.staticHandler())
	m.Handle("GET /brand/", s.brandHandler())
	// Brand files renamed with the club (UNIX Club to FT_UNIX); old links keep working.
	for from, to := range map[string]string{
		"/brand/unixclub-brand-guidelines.pdf":      "/brand/ft-unix-brand-guidelines.pdf",
		"/brand/unixclub-brand-guidelines-dark.pdf": "/brand/ft-unix-brand-guidelines-dark.pdf",
		"/brand/unixclub-brand-assets.zip":          "/brand/ft-unix-brand-assets.zip",
		"/brand/assets/social/uc-og-1200x630.png":   "/brand/assets/social/ft-unix-og-1200x630.png",
	} {
		m.HandleFunc("GET "+from, redirectTo(to))
	}
	m.HandleFunc("GET /favicon.ico", redirectTo("/brand/assets/favicon/favicon.ico"))
	m.HandleFunc("GET /robots.txt", s.robots)
	m.HandleFunc("/", s.notFound)

	// Sign-in.
	m.HandleFunc("GET /admin/login", s.loginPage)
	m.HandleFunc("GET /auth/login", s.authStart)
	m.HandleFunc("GET /auth/callback", s.authCallback)
	m.HandleFunc("POST /auth/logout", s.authLogout)

	// Admin dashboard: every route through s.admin, which checks the session, the admin role
	// and, for POST, the CSRF token.
	a := func(pattern string, h http.HandlerFunc) { m.Handle(pattern, s.admin(h)) }
	a("GET /admin", redirectTo("/admin/"))
	a("GET /admin/{$}", s.adminPosts)
	a("GET /admin/posts/new", s.adminNew)
	a("POST /admin/posts", s.adminCreate)
	a("GET /admin/posts/{id}", s.adminEdit)
	a("POST /admin/posts/{id}", s.adminSave)
	a("GET /admin/posts/{id}/preview", s.adminPreview)
	a("GET /admin/posts/{id}/publish", s.adminPublishConfirm)
	a("POST /admin/posts/{id}/publish", s.adminPublish)
	a("GET /admin/posts/{id}/schedule", s.adminScheduleForm)
	a("POST /admin/posts/{id}/schedule", s.adminSchedule)
	a("POST /admin/posts/{id}/unpublish", s.adminUnpublish)
	a("POST /admin/posts/{id}/update", s.adminUpdate)
	a("POST /admin/posts/{id}/discard", s.adminDiscard)
	a("GET /admin/posts/{id}/delete", s.adminDeleteConfirm)
	a("POST /admin/posts/{id}/delete", s.adminDelete)
	a("POST /admin/posts/{id}/restore", s.adminRestore)
	a("POST /admin/posts/{id}/autosave", s.adminAutosave)
	a("POST /admin/render", s.adminRender)
	a("GET /admin/trash", s.adminTrash)
	a("GET /admin/media", s.adminMedia)
	a("POST /admin/media", s.adminUpload)
	a("POST /admin/media/{id}/alt", s.adminMediaAlt)
	a("GET /admin/media/{id}/delete", s.adminMediaDeleteConfirm)
	a("POST /admin/media/{id}/delete", s.adminMediaDelete)
	a("GET /admin/meetup", s.adminMeetup)
	a("POST /admin/meetup", s.adminMeetupSave)
	a("GET /admin/tokens", s.adminTokens)
	a("POST /admin/tokens", s.adminTokenCreate)
	a("GET /admin/tokens/{id}/revoke", s.adminTokenRevokeConfirm)
	a("POST /admin/tokens/{id}/revoke", s.adminTokenRevoke)
	a("GET /admin/audit", s.adminAudit)

	// Drafts API, with tokens.
	m.Handle("GET /api/v1/drafts", s.api(s.apiListDrafts))
	m.Handle("POST /api/v1/drafts", s.api(s.apiCreateDraft))
	m.Handle("GET /api/v1/drafts/{id}", s.api(s.apiGetDraft))
	m.Handle("PATCH /api/v1/drafts/{id}", s.api(s.apiUpdateDraft))
	m.Handle("POST /api/v1/media", s.api(s.apiUpload))
	m.Handle("/api/", s.api(func(w http.ResponseWriter, r *http.Request, _ apiActor) {
		apiError(w, http.StatusNotFound, "no such endpoint")
	}))
}

// AdminPatterns lists every admin route, for the permission tests.
func AdminPatterns() []string {
	return []string{
		"GET /admin/", "GET /admin/posts/new", "POST /admin/posts", "GET /admin/posts/1", "POST /admin/posts/1",
		"GET /admin/posts/1/preview", "GET /admin/posts/1/publish", "POST /admin/posts/1/publish",
		"GET /admin/posts/1/schedule", "POST /admin/posts/1/schedule", "POST /admin/posts/1/unpublish",
		"POST /admin/posts/1/update", "POST /admin/posts/1/discard", "GET /admin/posts/1/delete",
		"POST /admin/posts/1/delete", "POST /admin/posts/1/restore", "POST /admin/posts/1/autosave",
		"POST /admin/render", "GET /admin/trash", "GET /admin/media", "POST /admin/media",
		"POST /admin/media/1/alt", "GET /admin/media/1/delete", "POST /admin/media/1/delete",
		"GET /admin/meetup", "POST /admin/meetup", "GET /admin/tokens", "POST /admin/tokens",
		"GET /admin/tokens/1/revoke", "POST /admin/tokens/1/revoke", "GET /admin/audit",
	}
}

func redirectTo(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusMovedPermanently) }
}

func (s *Server) slashRedirect(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if onBlogHost(r) {
		p = strings.TrimPrefix(p, "/blog")
	}
	http.Redirect(w, r, p+"/", http.StatusMovedPermanently)
}

func (s *Server) robots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("User-agent: *\nDisallow: /admin/\nDisallow: /api/\n"))
}

func (s *Server) staticHandler() http.Handler {
	sub, _ := fs.Sub(files, "static")
	fsrv := http.StripPrefix("/static/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			s.notFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/static/")
		setAssetCache(w, r, s.versions.get(name, func() ([]byte, error) { return fs.ReadFile(sub, name) }))
		fsrv.ServeHTTP(w, r)
	})
}

// setAssetCache: a URL carrying the file's current content hash (?v=, from the static and
// brandv template functions) never changes, so caches may keep it for a year. Anything else
// gets a short life, so a new deploy shows up within minutes even behind a CDN.
func setAssetCache(w http.ResponseWriter, r *http.Request, version string) {
	if v := r.URL.Query().Get("v"); v != "" && v == version {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
}

// versions caches content hashes of static and brand files, keyed by name.
type versions struct {
	mu sync.Mutex
	m  map[string]string
}

func (v *versions) get(key string, read func() ([]byte, error)) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if h, ok := v.m[key]; ok {
		return h
	}
	b, err := read()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:5])
	if v.m == nil {
		v.m = map[string]string{}
	}
	v.m[key] = h
	return h
}

// staticURL is a /static/ file's address with its content hash, for the templates.
func (s *Server) staticURL(name string) string {
	sub, _ := fs.Sub(files, "static")
	h := s.versions.get(name, func() ([]byte, error) { return fs.ReadFile(sub, name) })
	return "/static/" + name + "?v=" + h
}

// brandURL is a /brand/ file's address with its content hash, for the templates.
func (s *Server) brandURL(name string) string {
	h := s.versions.get("brand:"+name, func() ([]byte, error) {
		return os.ReadFile(filepath.Join(s.cfg.BrandDir, filepath.FromSlash(name)))
	})
	if h == "" {
		return "/brand/" + name
	}
	return "/brand/" + name + "?v=" + h
}

// brandHandler serves the brand files copied in at build time. Directory paths serve their
// index.html; there are no directory listings.
func (s *Server) brandHandler() http.Handler {
	root := http.Dir(s.cfg.BrandDir)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean(strings.TrimPrefix(r.URL.Path, "/brand"))
		if strings.HasSuffix(r.URL.Path, "/") {
			p = path.Join(p, "index.html")
		}
		f, err := root.Open(p)
		if err != nil {
			s.notFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			if err == nil && st.IsDir() && !strings.HasSuffix(r.URL.Path, "/") {
				http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)
				return
			}
			s.notFound(w, r)
			return
		}
		name := strings.TrimPrefix(p, "/")
		setAssetCache(w, r, s.versions.get("brand:"+name, func() ([]byte, error) {
			return os.ReadFile(filepath.Join(s.cfg.BrandDir, filepath.FromSlash(name)))
		}))
		if strings.HasSuffix(p, ".html") {
			// The brand pages use small data: images; scripts and styles stay as strict as the site's.
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; "+
				"img-src 'self' data:; font-src 'self'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
		}
		http.ServeContent(w, r, st.Name(), st.ModTime(), f)
	})
}

// ---- templates ----

var funcs = template.FuncMap{
	"date": func(t time.Time) string { return t.In(Lisbon).Format("2006-01-02") },
	"datetime": func(t time.Time) string {
		return t.In(Lisbon).Format("2006-01-02 15:04")
	},
	"iso":   func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"deref": func(t *time.Time) time.Time { return *t },
	"join":  strings.Join,
	"daysLeft": func(t *time.Time) int {
		if t == nil {
			return 0
		}
		d := int(time.Until(t.Add(store.TrashDays*24*time.Hour)).Hours()/24) + 1
		return max(d, 0)
	},
	"kb": func(n int64) string {
		if n >= 1<<20 {
			return strings.TrimSuffix(strings.TrimRight(fmtFloat(float64(n)/(1<<20)), "0"), ".") + " MB"
		}
		return fmtInt(int((n+1023)/1024)) + " KB"
	},
	"add": func(a, b int) int { return a + b },
}

func (s *Server) loadTemplates() error {
	s.tpl = map[string]*template.Template{}
	pages, err := fs.Glob(files, "templates/*.html")
	if err != nil {
		return err
	}
	for _, p := range pages {
		name := path.Base(p)
		if strings.HasPrefix(name, "_") {
			continue
		}
		t, err := template.New(name).Funcs(funcs).Funcs(template.FuncMap{
			"blog": s.blogURL, "blogAbs": s.blogAbs, "home": s.homeURL,
			"trimScheme": func(u string) string { return strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://") },
			"static":     s.staticURL, "brandv": s.brandURL,
		}).ParseFS(files, "templates/_*.html", p)
		if err != nil {
			return err
		}
		s.tpl[name] = t
	}
	return nil
}

// render writes a page. Templates render into a buffer first, so a template error never
// leaves half a page behind.
func (s *Server) render(w http.ResponseWriter, r *http.Request, code int, name string, data map[string]any) {
	t, ok := s.tpl[name]
	if !ok {
		s.fail(w, r, errors.New("no template "+name))
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	data["Origin"] = s.cfg.Origin
	data["SiteOrigin"] = s.cfg.Origin
	data["Path"] = r.URL.Path
	// The theme chosen on either address, from the shared uc-theme cookie (theme.js sets it), so
	// the page is drawn in that theme from the start.
	if c, err := r.Cookie("uc-theme"); err == nil && (c.Value == "dark" || c.Value == "light") {
		data["Theme"] = c.Value
	}
	if onBlogHost(r) {
		data["Origin"] = s.cfg.BlogOrigin
		data["Path"] = strings.TrimPrefix(r.URL.Path, "/blog")
	}
	if sess := sessionFrom(r.Context()); sess != nil {
		data["Session"] = sess
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		s.cfg.Log.Error("template", "name", name, "err", err)
		http.Error(w, "Something went wrong on our side.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if strings.HasPrefix(r.URL.Path, "/admin") || strings.HasPrefix(r.URL.Path, "/auth") {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex")
	}
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	name := strings.Trim(path.Base(r.URL.Path), "/")
	if name == "" || name == "." {
		name = "this-page"
	}
	s.render(w, r, http.StatusNotFound, "404.html", map[string]any{"Title": "Page not found", "Name": name})
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.cfg.Log.Error("request failed", "path", r.URL.Path, "err", err)
	http.Error(w, "Something went wrong on our side. Nothing was changed unless the page says so.", http.StatusInternalServerError)
}

// ---- client address and rate limits ----

func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.ClientIPHeader != "" {
		if v := strings.TrimSpace(r.Header.Get(s.cfg.ClientIPHeader)); v != "" {
			return v
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// sameOrigin checks the browser's Origin (or Referer) header on state-changing requests, as
// a second check next to the CSRF token. Browsers send Origin on every cross-site POST.
func (s *Server) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		ref := r.Header.Get("Referer")
		if ref == "" {
			return r.Header.Get("Sec-Fetch-Site") != "cross-site"
		}
		u, err := url.Parse(ref)
		if err != nil {
			return false
		}
		o = u.Scheme + "://" + u.Host
	}
	return o == s.cfg.Origin
}

func constEq(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

type ctxKey int

const sessionKey ctxKey = 1

func sessionFrom(ctx context.Context) *store.Session {
	s, _ := ctx.Value(sessionKey).(*store.Session)
	return s
}
