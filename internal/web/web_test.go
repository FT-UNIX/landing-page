package web

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FT-UNIX/landing-page/internal/oidc"
	"github.com/FT-UNIX/landing-page/internal/standin"
	"github.com/FT-UNIX/landing-page/internal/store"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type env struct {
	t     *testing.T
	site  *httptest.Server
	idp   *standin.Provider
	st    *store.Store
	clock *clock
	srv   *Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "site.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := &clock{t: time.Now()}
	st.Now = c.now

	var site *Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { site.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	idpMux := http.NewServeMux()
	idpTS := httptest.NewServer(idpMux)
	t.Cleanup(idpTS.Close)
	idp := standin.New(idpTS.URL, "ft-unix-website", "test-secret", ts.URL+"/auth/callback", standin.User{})
	idpMux.Handle("/", idp.Handler())

	prov, err := oidc.Discover(context.Background(), oidc.Config{Issuer: idpTS.URL, ClientID: "ft-unix-website",
		ClientSecret: "test-secret", RedirectURL: ts.URL + "/auth/callback", Scopes: []string{"clubs:roles"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	site, err = New(Config{Origin: ts.URL, Store: st, MediaDir: filepath.Join(dir, "media"), BrandDir: dir,
		OIDC: prov, InsecureCookies: true, PublishDelay: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, site: ts, idp: idp, st: st, clock: c, srv: site}
}

// user is a browser with its own cookies.
type user struct {
	e    *env
	c    *http.Client
	csrf string
}

func (e *env) browser() *user {
	jar, _ := cookiejar.New(nil)
	return &user{e: e, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func member(login string, owner bool, perms ...string) standin.User {
	p := []any{}
	for _, x := range perms {
		p = append(p, x)
	}
	return standin.User{Subject: "sub-" + login, Claims: map[string]any{
		"preferred_username": login, "name": login,
		"clubs": []any{map[string]any{"slug": "unix-club", "owner": owner, "permissions": p, "roles": []any{"Member"}}},
	}}
}

// signIn runs the whole sign-in flow against the stand-in provider and returns the last page.
func (u *user) signIn(who standin.User) *http.Response {
	u.e.idp.SetUser(who)
	next := u.e.site.URL + "/auth/login"
	for i := 0; i < 6; i++ {
		resp, err := u.c.Get(next)
		if err != nil {
			u.e.t.Fatal(err)
		}
		loc := resp.Header.Get("Location")
		if loc == "" {
			return resp
		}
		resp.Body.Close()
		l, _ := url.Parse(loc)
		next = resp.Request.URL.ResolveReference(l).String()
	}
	u.e.t.Fatal("too many redirects")
	return nil
}

var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (u *user) get(path string) (*http.Response, string) {
	resp, err := u.c.Get(u.e.site.URL + path)
	if err != nil {
		u.e.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if m := csrfRE.FindSubmatch(b); m != nil {
		u.csrf = string(m[1])
	}
	return resp, string(b)
}

func (u *user) post(path string, form url.Values) (*http.Response, string) {
	if form == nil {
		form = url.Values{}
	}
	if form.Get("csrf") == "" && u.csrf != "" {
		form.Set("csrf", u.csrf)
	}
	req, _ := http.NewRequest("POST", u.e.site.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", u.e.site.URL)
	resp, err := u.c.Do(req)
	if err != nil {
		u.e.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func (e *env) admin() *user {
	u := e.browser()
	resp := u.signIn(member("mju-ferr", true, "CONTENT_MODERATE"))
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/admin/" {
		e.t.Fatalf("admin sign-in ended at %s with %d", resp.Request.URL.Path, resp.StatusCode)
	}
	u.get("/admin/") // picks up the CSRF token
	return u
}

func TestPermissions(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	// Something to point the routes at: post 1, media 1, token 1.
	adm.post("/admin/posts", url.Values{"title": {"Hello"}, "body": {"hi"}})
	uploadPNG(t, adm, "a.png")
	adm.post("/admin/tokens", url.Values{"name": {"t"}})

	anon := e.browser()
	plain := e.browser()
	if resp := plain.signIn(member("plain", false)); resp.StatusCode != 403 {
		t.Fatalf("plain member sign-in: %d", resp.StatusCode)
	}
	plain.get("/admin/") // CSRF of their own session, to show it does not help
	owner := e.browser()
	// Someone who unticks clubs:roles on the consent page has no clubs claim at all.
	nc := e.browser()
	if resp := nc.signIn(standin.User{Subject: "sub-noclubs", Claims: map[string]any{"preferred_username": "noclubs"}}); resp.StatusCode != 403 {
		t.Fatalf("sign-in without a clubs claim: %d", resp.StatusCode)
	}
	if resp := owner.signIn(member("owner-only", true)); resp.StatusCode != 403 {
		t.Fatalf("owner without the permission was let in: %d", resp.StatusCode)
	}
	owner.get("/admin/")
	otherClub := e.browser()
	oc := member("elsewhere", false, "CONTENT_MODERATE")
	oc.Claims["clubs"] = []any{map[string]any{"slug": "chess-club", "owner": false, "permissions": []any{"CONTENT_MODERATE"}}}
	otherClub.signIn(oc)
	otherClub.get("/admin/")

	for _, pat := range AdminPatterns() {
		method, p, _ := strings.Cut(pat, " ")
		for name, u := range map[string]*user{"plain member": plain, "owner without permission": owner, "other club": otherClub} {
			var resp *http.Response
			if method == "GET" {
				resp, _ = u.get(p)
			} else {
				resp, _ = u.post(p, nil)
			}
			if resp.StatusCode != 403 {
				t.Errorf("%s: %s %s = %d, want 403", name, method, p, resp.StatusCode)
			}
		}
		var resp *http.Response
		if method == "GET" {
			resp, _ = anon.get(p)
			if resp.StatusCode != 303 || resp.Header.Get("Location") != "/admin/login" {
				t.Errorf("anonymous: %s %s = %d %s, want a redirect to sign-in", method, p, resp.StatusCode, resp.Header.Get("Location"))
			}
		} else {
			resp, _ = anon.post(p, nil)
			if resp.StatusCode != 403 {
				t.Errorf("anonymous: %s %s = %d, want 403", method, p, resp.StatusCode)
			}
			// The admin, without the CSRF token, or from another origin.
			resp, _ = adm.post(p, url.Values{"csrf": {"wrong"}})
			if resp.StatusCode != 403 {
				t.Errorf("admin with a wrong CSRF token: %s %s = %d, want 403", method, p, resp.StatusCode)
			}
		}
	}
	// Cross-origin POST with the right token is refused too.
	req, _ := http.NewRequest("POST", e.site.URL+"/admin/posts", strings.NewReader(url.Values{"csrf": {adm.csrf}, "title": {"x"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	resp, _ := adm.c.Do(req)
	if resp.StatusCode != 403 {
		t.Errorf("cross-origin POST = %d, want 403", resp.StatusCode)
	}
}

func TestSignInRefusals(t *testing.T) {
	e := newEnv(t)
	u := e.browser()
	dis := member("gone", false, "CONTENT_MODERATE")
	dis.Claims["status"] = "disabled"
	resp := u.signIn(dis)
	if resp.Request.URL.Path != "/admin/login" || !strings.Contains(resp.Request.URL.RawQuery, "account_disabled") {
		t.Fatalf("disabled account: ended at %s?%s", resp.Request.URL.Path, resp.Request.URL.RawQuery)
	}
	// A callback with a made-up state.
	r, _ := u.get("/auth/callback?state=forged&code=x")
	if r.StatusCode != 303 || !strings.Contains(r.Header.Get("Location"), "error=") {
		t.Fatalf("forged state: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	// Sign-out needs the CSRF token.
	adm := e.admin()
	if r, _ := adm.post("/auth/logout", url.Values{"csrf": {"wrong"}}); r.StatusCode != 403 {
		t.Fatalf("logout without token: %d", r.StatusCode)
	}
	if r, _ := adm.post("/auth/logout", nil); r.StatusCode != 303 {
		t.Fatalf("logout: %d", r.StatusCode)
	}
	if r, _ := adm.get("/admin/"); r.StatusCode != 303 {
		t.Fatalf("still signed in after logout: %d", r.StatusCode)
	}
}

var idRE = regexp.MustCompile(`/admin/posts/(\d+)`)

func TestPostLifecycle(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	resp, _ := adm.post("/admin/posts", url.Values{"title": {"What is ricing, anyway?"}, "excerpt": {"Make it yours."},
		"body": {"Ricing means **customising**.\n\n<script>alert(1)</script>"}, "tags": {"ricing, Beginners"}})
	if resp.StatusCode != 303 {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	id := idRE.FindStringSubmatch(resp.Header.Get("Location"))[1]
	anon := e.browser()

	if r, _ := anon.get("/blog/what-is-ricing-anyway/"); r.StatusCode != 404 {
		t.Fatalf("draft is public: %d", r.StatusCode)
	}
	if _, body := adm.get("/admin/posts/" + id + "/preview"); !strings.Contains(body, "Preview. Not published.") || strings.Contains(body, "<script>alert") {
		t.Fatal("preview missing or unsafe")
	}
	// Publish: public only after the 10 s window.
	if r, _ := adm.post("/admin/posts/"+id+"/publish", nil); r.StatusCode != 303 {
		t.Fatalf("publish: %d", r.StatusCode)
	}
	if _, body := adm.get("/admin/?notice=publishing&id=" + id); !strings.Contains(body, "Undo") {
		t.Fatal("no undo after publishing")
	}
	if r, _ := anon.get("/blog/what-is-ricing-anyway/"); r.StatusCode != 404 {
		t.Fatal("public during the undo window")
	}
	if _, feed := anon.get("/blog/feed.xml"); strings.Contains(feed, "What is ricing, anyway?") {
		t.Fatal("in the feed during the undo window")
	}
	e.clock.add(11 * time.Second)
	r, body := anon.get("/blog/what-is-ricing-anyway/")
	if r.StatusCode != 200 || !strings.Contains(body, "<strong>customising</strong>") || strings.Contains(body, "<script>alert") {
		t.Fatalf("post page: %d", r.StatusCode)
	}
	for _, want := range []string{`property="og:title" content="What is ricing, anyway?"`, `property="og:type" content="article"`, `by mju-ferr`} {
		if !strings.Contains(body, want) {
			t.Errorf("post page lacks %q", want)
		}
	}
	if _, body := anon.get("/blog/tags/beginners/"); !strings.Contains(body, "What is ricing, anyway?") {
		t.Fatal("tag page misses the post")
	}
	if _, body := anon.get("/"); !strings.Contains(body, "What is ricing, anyway?") {
		t.Fatal("landing page misses the post")
	}
	// The editor of a published post offers Update and "Save changes", never "Save draft".
	if _, body := adm.get("/admin/posts/" + id); !strings.Contains(body, `value="update">Update</button>`) ||
		!strings.Contains(body, "Save changes") || strings.Contains(body, ">Save draft<") {
		t.Fatal("published editor lacks Update / Save changes")
	}
	// Edit after publishing: draft copy, then Update with a new slug; the old slug redirects.
	adm.post("/admin/posts/"+id, url.Values{"title": {"Ricing, explained"}, "slug": {"ricing-explained"}, "body": {"v2"}, "do": {"save"}})
	if _, body := anon.get("/blog/what-is-ricing-anyway/"); !strings.Contains(body, "customising") {
		t.Fatal("edit went live before Update")
	}
	if r, _ := adm.post("/admin/posts/"+id+"/update", nil); r.StatusCode != 303 {
		t.Fatalf("update: %d", r.StatusCode)
	}
	if r, _ := anon.get("/blog/what-is-ricing-anyway/"); r.StatusCode != 301 || r.Header.Get("Location") != "/blog/ricing-explained/" {
		t.Fatalf("old slug: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	// Slug uniqueness through the form.
	adm.post("/admin/posts", url.Values{"title": {"Other"}})
	if r, body := adm.post("/admin/posts", url.Values{"title": {"Clash"}, "slug": {"ricing-explained"}}); r.StatusCode != 303 {
		// CreatePost numbers a taken slug instead of failing.
		t.Fatalf("create with a taken slug: %d %s", r.StatusCode, body)
	}
	// Delete, restore, delete.
	if r, _ := adm.post("/admin/posts/"+id+"/delete", nil); r.StatusCode != 303 {
		t.Fatal("delete failed")
	}
	if r, _ := anon.get("/blog/ricing-explained/"); r.StatusCode != 404 {
		t.Fatal("trashed post still public")
	}
	if _, body := adm.get("/admin/trash"); !strings.Contains(body, "Ricing, explained") {
		t.Fatal("not in the trash")
	}
	adm.post("/admin/posts/"+id+"/restore", nil)
	if r, _ := anon.get("/blog/ricing-explained/"); r.StatusCode != 200 {
		t.Fatal("restore did not bring it back")
	}
	// The audit log saw it all.
	_, audit := adm.get("/admin/audit")
	if strings.Contains(audit, ">at 20") || strings.Contains(audit, ">admin=true") {
		t.Error("audit shows raw details")
	}
	for _, a := range []string{"created post", "published", "edited", "updated live post", "moved to trash", "restored", "signed in", "Ricing, explained", "admin access", "set to go live"} {
		if !strings.Contains(audit, a) {
			t.Errorf("audit log lacks %s", a)
		}
	}
}

func TestScheduleAndMeetup(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	resp, _ := adm.post("/admin/posts", url.Values{"title": {"Later"}})
	id := idRE.FindStringSubmatch(resp.Header.Get("Location"))[1]
	when := e.clock.now().Add(48 * time.Hour).In(Lisbon)
	if r, b := adm.post("/admin/posts/"+id+"/schedule", url.Values{"date": {when.Format("2006-01-02")}, "time": {when.Format("15:04")}}); r.StatusCode != 303 {
		t.Fatalf("schedule: %d %s", r.StatusCode, b)
	}
	anon := e.browser()
	if r, _ := anon.get("/blog/later/"); r.StatusCode != 404 {
		t.Fatal("scheduled post is public")
	}
	e.clock.add(49 * time.Hour)
	if r, _ := anon.get("/blog/later/"); r.StatusCode != 200 {
		t.Fatal("scheduled post did not go live")
	}
	// The 12 h session has expired by now: sign in again.
	if r, _ := adm.get("/admin/"); r.StatusCode != 303 {
		t.Fatalf("session outlived its 12 hours: %d", r.StatusCode)
	}
	adm = e.admin()
	// Past times are refused.
	resp, _ = adm.post("/admin/posts", url.Values{"title": {"Past"}})
	id2 := idRE.FindStringSubmatch(resp.Header.Get("Location"))[1]
	if r, _ := adm.post("/admin/posts/"+id2+"/schedule", url.Values{"date": {"2020-01-01"}, "time": {"10:00"}}); r.StatusCode != 422 {
		t.Fatalf("past schedule: %d", r.StatusCode)
	}
	// Meetup line shows until its date.
	m := e.clock.now().Add(24 * time.Hour).In(Lisbon)
	adm.post("/admin/meetup", url.Values{"date": {m.Format("2006-01-02")}, "time": {m.Format("15:04")}, "text": {"Lounge, 42 Lisboa"}})
	if _, body := anon.get("/"); !strings.Contains(body, "Lounge, 42 Lisboa") {
		t.Fatal("meetup line missing")
	}
	e.clock.add(25 * time.Hour)
	if _, body := anon.get("/"); strings.Contains(body, "Lounge, 42 Lisboa") {
		t.Fatal("past meetup still shown")
	}
}

func TestFeed(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	resp, _ := adm.post("/admin/posts", url.Values{"title": {"Tom & Jerry <3"}, "body": {"Hello *feed* <b>raw</b>"}, "tags": {"meetup"}})
	id := idRE.FindStringSubmatch(resp.Header.Get("Location"))[1]
	adm.post("/admin/posts/"+id+"/publish", nil)
	e.clock.add(11 * time.Second)

	r, body := e.browser().get("/blog/feed.xml")
	if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/atom+xml") {
		t.Fatalf("feed: %d %s", r.StatusCode, r.Header.Get("Content-Type"))
	}
	var f struct {
		Title   string `xml:"title"`
		Entries []struct {
			Title   string `xml:"title"`
			ID      string `xml:"id"`
			Content string `xml:"content"`
			Cat     []struct {
				Term string `xml:"term,attr"`
			} `xml:"category"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal([]byte(body), &f); err != nil {
		t.Fatalf("feed is not valid XML: %v", err)
	}
	if f.Title != "FT_UNIX blog" || len(f.Entries) != 1 {
		t.Fatalf("feed: %+v", f)
	}
	en := f.Entries[0]
	if en.Title != "Tom & Jerry <3" || en.ID != e.site.URL+"/blog/tom-jerry-3/" || len(en.Cat) != 1 {
		t.Fatalf("entry: %+v", en)
	}
	if !strings.Contains(en.Content, "<em>feed</em>") || strings.Contains(en.Content, "<b>raw</b>") {
		t.Fatalf("entry content not rendered safely: %q", en.Content)
	}
}

func pngBytes() []byte {
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1200, 630)))
	return b.Bytes()
}

func uploadPNG(t *testing.T, u *user, name string) *http.Response {
	return upload(t, u, name, pngBytes())
}

func upload(t *testing.T, u *user, name string, data []byte) *http.Response {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("csrf", u.csrf)
	mw.WriteField("alt", "a test image")
	fw, _ := mw.CreateFormFile("files", name)
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequest("POST", u.e.site.URL+"/admin/media", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", u.e.site.URL)
	resp, err := u.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestUploads(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	resp := uploadPNG(t, adm, "setup.png")
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "uploaded") {
		t.Fatalf("upload: %d %s", resp.StatusCode, b)
	}
	resp = upload(t, adm, "evil.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`))
	b, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "is not a supported image") {
		t.Fatal("svg accepted")
	}
	resp = upload(t, adm, "big.png", make([]byte, 5<<20+10))
	b, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "The limit is 5 MB") && !strings.Contains(string(b), "too large") {
		t.Fatalf("oversized upload accepted: %s", b)
	}
	ms, _ := e.st.ListMedia(context.Background())
	if len(ms) != 1 {
		t.Fatalf("media count %d", len(ms))
	}
	r, _ := e.browser().get("/media/" + ms[0].Name)
	h := r.Header
	if r.StatusCode != 200 || h.Get("Content-Type") != "image/png" || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("media headers: %d %v", r.StatusCode, h)
	}
}

func TestAPI(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	_, page := adm.post("/admin/tokens", url.Values{"name": {"socials drafts"}})
	m := regexp.MustCompile(`id="secret" readonly value="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("token not shown")
	}
	tok := m[1]
	call := func(method, path, token string, body any) (int, map[string]any) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, e.site.URL+path, rd)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if code, _ := call("GET", "/api/v1/drafts", "", nil); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := call("GET", "/api/v1/drafts", "uc_drafts_nope", nil); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	code, d := call("POST", "/api/v1/drafts", tok, map[string]any{"title": "From socials", "body": "Hi", "tags": []string{"meetup"}})
	if code != 201 || d["status"] != "draft" || d["slug"] != "from-socials" {
		t.Fatalf("create: %d %v", code, d)
	}
	id := int64(d["id"].(float64))
	path := "/api/v1/drafts/" + strings.TrimSuffix(strings.TrimPrefix(d["edit_url"].(string), e.site.URL+"/admin/posts/"), "")
	if code, d := call("PATCH", path, tok, map[string]any{"summary": "Short"}); code != 200 || d["summary"] != "Short" || d["title"] != "From socials" {
		t.Fatalf("patch: %d %v", code, d)
	}
	if code, _ := call("PATCH", path, tok, map[string]any{"status": "published"}); code != 400 {
		t.Fatalf("unknown field accepted: %d", code)
	}
	// Once an admin publishes it, the token cannot touch it.
	adm.post("/admin/posts/"+itoa(id)+"/publish", nil)
	if code, _ := call("PATCH", path, tok, map[string]any{"title": "Hijack"}); code != 403 {
		t.Fatalf("token changed a published post: %d", code)
	}
	// No publish or delete endpoints exist for tokens.
	for _, p := range []string{path + "/publish", path} {
		if code, _ := call("DELETE", p, tok, nil); code != 404 && code != 405 {
			t.Fatalf("DELETE %s = %d", p, code)
		}
	}
	// A token cannot use the dashboard either.
	req, _ := http.NewRequest("GET", e.site.URL+"/admin/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	nc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, _ := nc.Do(req); resp.StatusCode != 303 {
		t.Fatalf("token on the dashboard: %d", resp.StatusCode)
	}
	// Revoked tokens stop working.
	toks, _ := e.st.ListTokens(context.Background())
	adm.get("/admin/tokens")
	adm.post("/admin/tokens/"+itoa(toks[0].ID)+"/revoke", nil)
	if code, _ := call("GET", "/api/v1/drafts", tok, nil); code != 401 {
		t.Fatalf("revoked token: %d", code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestLandingLinks(t *testing.T) {
	// Unknown links are hidden, never shown broken.
	e := newEnv(t)
	_, body := e.browser().get("/")
	if strings.Contains(body, "Source code") || strings.Contains(body, "Try it live") || strings.Contains(body, "c-card__link") || strings.Contains(body, "GitHub <span") {
		t.Fatal("unknown link shown")
	}
	if !strings.Contains(body, "<strong>rucosta</strong>") {
		t.Fatal("contact person missing")
	}
	e.srv.cfg.UCOSRepo = "https://github.com/FT-UNIX/ucdotos"
	e.srv.cfg.ContactGitHub = map[string]string{"rucosta": "example-user"}
	_, body = e.browser().get("/")
	for _, want := range []string{`<a href="https://github.com/FT-UNIX/ucdotos">Source code</a>`,
		`<a href="https://github.com/example-user"><span class="c-person">`, "<strong>mju-ferr</strong></span><small>contact person</small>"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	e.srv.cfg.UCOSDemo = "https://uc-os.example"
	if _, body = e.browser().get("/"); !strings.Contains(body, `>Try it live</a> · <a href="https://github.com/FT-UNIX/ucdotos">Source code</a>`) {
		t.Error("demo plus repo links missing")
	}
}

func TestBlogHost(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	resp, _ := adm.post("/admin/posts", url.Values{"title": {"Hello blog"}, "body": {"Text"}, "tags": {"meetup"}})
	id := idRE.FindStringSubmatch(resp.Header.Get("Location"))[1]
	adm.post("/admin/posts/"+id+"/publish", nil)
	e.clock.add(11 * time.Second)
	e.srv.cfg.BlogOrigin = "https://blog.example.test"

	get := func(host, path string) (*http.Response, string) {
		req, _ := http.NewRequest("GET", e.site.URL+path, nil)
		req.Host = host
		r, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r, string(b)
	}
	main := strings.TrimPrefix(e.site.URL, "http://")
	blog := "blog.example.test"

	// The blog host serves the blog at its root.
	for path, want := range map[string]string{"/": "Hello blog", "/hello-blog/": "Hello blog", "/tags/meetup/": "Hello blog", "/feed.xml": "<feed"} {
		if r, body := get(blog, path); r.StatusCode != 200 || !strings.Contains(body, want) {
			t.Errorf("blog host %s: %d", path, r.StatusCode)
		}
	}
	// Links on the blog host: posts on the blog address, home on the main address.
	_, body := get(blog, "/")
	for _, want := range []string{`href="https://blog.example.test/hello-blog/"`, `href="https://blog.example.test/tags/meetup/"`,
		`href="` + e.srv.cfg.Origin + `/#join"`, `href="https://blog.example.test/feed.xml"`} {
		if !strings.Contains(body, want) {
			t.Errorf("blog page lacks %s", want)
		}
	}
	_, body = get(blog, "/hello-blog/")
	if !strings.Contains(body, `<link rel="canonical" href="https://blog.example.test/hello-blog/">`) {
		t.Error("canonical link not on the blog address")
	}
	// Shared files keep their paths; dashboard and landing page are not on the blog host.
	if r, _ := get(blog, "/static/design.css"); r.StatusCode != 200 {
		t.Errorf("static on blog host: %d", r.StatusCode)
	}
	for _, path := range []string{"/admin/", "/admin/login", "/auth/login", "/api/v1/drafts"} {
		if r, _ := get(blog, path); r.StatusCode != 404 && r.StatusCode != 301 {
			t.Errorf("blog host %s: %d, want not served", path, r.StatusCode)
		} else if r.StatusCode == 301 && !strings.HasPrefix(r.Header.Get("Location"), "/") {
			t.Errorf("blog host %s redirects off-site: %s", path, r.Header.Get("Location"))
		}
	}
	if r, _ := get(blog, "/hello-blog"); r.StatusCode != 301 || r.Header.Get("Location") != "/hello-blog/" {
		t.Errorf("slash redirect on blog host: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	// Old links on the main address redirect.
	for path, want := range map[string]string{"/blog": "https://blog.example.test/", "/blog/": "https://blog.example.test/",
		"/blog/hello-blog/": "https://blog.example.test/hello-blog/", "/blog/feed.xml": "https://blog.example.test/feed.xml",
		"/blog/page/2/?x=1": "https://blog.example.test/page/2/?x=1"} {
		if r, _ := get(main, path); r.StatusCode != 301 || r.Header.Get("Location") != want {
			t.Errorf("main %s: %d %s, want 301 %s", path, r.StatusCode, r.Header.Get("Location"), want)
		}
	}
	// www.<main address> redirects to the main address, path and query kept.
	if r, _ := get("www."+main, "/blog/?x=1"); r.StatusCode != 301 || r.Header.Get("Location") != e.srv.cfg.Origin+"/blog/?x=1" {
		t.Errorf("www: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	// Brand links point to the one brand home on the main address; styles stay same-address.
	if _, body := get(blog, "/"); !strings.Contains(body, `href="`+e.srv.cfg.Origin+`/brand/"`) || !strings.Contains(body, `href="/brand/tokens/brand.css"`) {
		t.Error("blog footer brand links not absolute, or styles not same-address")
	}
	// The shared theme cookie sets the theme on the server.
	req, _ := http.NewRequest("GET", e.site.URL+"/", nil)
	req.Host = blog
	req.AddCookie(&http.Cookie{Name: "uc-theme", Value: "light"})
	if r, err := http.DefaultTransport.RoundTrip(req); err != nil {
		t.Fatal(err)
	} else {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if !strings.Contains(string(b), `<html lang="en" data-theme="light">`) {
			t.Error("theme cookie not applied")
		}
	}
	// The landing page links to the blog address; the dashboard stays on the main address.
	if _, body := get(main, "/"); !strings.Contains(body, `href="https://blog.example.test/"`) {
		t.Error("landing page blog tab not on the blog address")
	}
	if r, _ := adm.get("/admin/posts/" + id); r.StatusCode != 200 {
		t.Errorf("dashboard: %d", r.StatusCode)
	}
}

func TestAssetVersions(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	_, page := b.get("/")
	m := regexp.MustCompile(`src="(/static/theme\.js\?v=[0-9a-f]{10})"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("theme.js is not referenced with a content hash")
	}
	if r, _ := b.get(m[1]); r.StatusCode != 200 || r.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("versioned asset: %d %q", r.StatusCode, r.Header.Get("Cache-Control"))
	}
	for _, u := range []string{"/static/theme.js", "/static/theme.js?v=0000000000"} {
		if r, _ := b.get(u); r.StatusCode != 200 || r.Header.Get("Cache-Control") != "public, max-age=300" {
			t.Errorf("%s: %d %q, want a short cache", u, r.StatusCode, r.Header.Get("Cache-Control"))
		}
	}
}

func TestRenamedBrandFiles(t *testing.T) {
	e := newEnv(t)
	if r, _ := e.browser().get("/brand/unixclub-brand-guidelines.pdf"); r.StatusCode != 301 || r.Header.Get("Location") != "/brand/ft-unix-brand-guidelines.pdf" {
		t.Errorf("old PDF: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	_, page := e.browser().get("/")
	for _, want := range []string{"<title>FT_UNIX</title>", `alt="FT_UNIX"`, "FT_UNIX(7)", "man ft_unix", "~/ft_unix", "/brand/ft-unix-brand-guidelines.pdf"} {
		if !strings.Contains(page, want) {
			t.Errorf("landing page lacks %q", want)
		}
	}
	for _, old := range []string{"UNIX Club", "unix_club", "UNIX-CLUB", "uc-lockup", "uc-avatar", "unixclub-brand"} {
		if strings.Contains(page, old) {
			t.Errorf("landing page still has %q", old)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	u := e.browser()
	for _, p := range []string{"/", "/blog/", "/admin/login", "/nope"} {
		r, body := u.get(p)
		csp := r.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe") || r.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s headers: %v", p, r.Header)
		}
		if strings.Contains(body, "<script>") || strings.Contains(body, "style=\"") {
			t.Errorf("%s has inline script or style", p)
		}
	}
	if r, _ := u.get("/nope"); r.StatusCode != 404 {
		t.Errorf("unknown page: %d", r.StatusCode)
	}
}
