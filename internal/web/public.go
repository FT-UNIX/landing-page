package web

import (
	"bytes"
	"encoding/xml"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FT-UNIX/landing-page/internal/markdown"
	"github.com/FT-UNIX/landing-page/internal/store"
)

const perPage = 10

// Item is a post ready for a template.
type Item struct {
	*store.Post
	HTML     template.HTML // sanitised by internal/markdown
	Minutes  int
	Date     time.Time
	Excerpt  string
	CoverURL string
	CoverAlt string
	CoverW   int
	CoverH   int
}

var renderCache sync.Map // "id:updated" -> markdown.Result

func (s *Server) item(r *http.Request, p *store.Post) Item {
	key := strconv.FormatInt(p.ID, 10) + ":" + strconv.FormatInt(p.UpdatedAt.UnixNano(), 10) + ":" + strconv.Itoa(len(p.Body))
	var res markdown.Result
	if v, ok := renderCache.Load(key); ok {
		res = v.(markdown.Result)
	} else {
		res = markdown.RenderWith(p.Body, s.mediaSize(r))
		renderCache.Store(key, res)
	}
	it := Item{Post: p, HTML: template.HTML(res.HTML), Minutes: res.ReadingMinutes(), Date: p.CreatedAt, Excerpt: p.Summary}
	if p.PublishAt != nil {
		it.Date = *p.PublishAt
	}
	if it.Excerpt == "" {
		it.Excerpt = markdown.Excerpt(stripMarkdown(p.Body), 180)
	}
	if p.CoverID != 0 {
		if m, err := s.st.GetMedia(r.Context(), p.CoverID); err == nil {
			it.CoverURL, it.CoverAlt, it.CoverW, it.CoverH = "/media/"+m.Name, m.Alt, m.Width, m.Height
		}
	}
	return it
}

// mediaSize looks up an uploaded image's size for the Markdown renderer.
func (s *Server) mediaSize(r *http.Request) markdown.SizeFunc {
	return func(name string) (int, int, bool) {
		m, err := s.st.MediaByName(r.Context(), name)
		if err != nil {
			return 0, 0, false
		}
		return m.Width, m.Height, true
	}
}

func (s *Server) items(r *http.Request, ps []*store.Post) []Item {
	out := make([]Item, len(ps))
	for i, p := range ps {
		out[i] = s.item(r, p)
	}
	return out
}

// Contact is a contact person in the landing page's join steps. People appear by intra
// login; the link goes to their GitHub profile and is left out until it is known.
type Contact struct {
	Login  string
	GitHub string // full profile URL, or empty
}

// contactLogins are the contact persons, in the order the landing page shows them.
var contactLogins = []string{"rucosta", "mju-ferr"}

func (s *Server) contacts() []Contact {
	out := make([]Contact, len(contactLogins))
	for i, l := range contactLogins {
		out[i] = Contact{Login: l}
		if gh := s.cfg.ContactGitHub[l]; gh != "" {
			out[i].GitHub = "https://github.com/" + gh
		}
	}
	return out
}

// Meetup is the landing page's "next meetup" line.
type Meetup struct {
	At   time.Time
	Text string
}

// Label is the date as people read it, e.g. "Thu 18 Dec, 18:00".
func (m Meetup) Label() string { return m.At.In(Lisbon).Format("Mon 2 Jan, 15:04") }

// Attr is the machine-readable date for <time datetime>.
func (m Meetup) Attr() string { return m.At.In(Lisbon).Format("2006-01-02T15:04") }

// meetup returns the next meetup, or nil when none is set or it has passed.
func (s *Server) meetup(r *http.Request) *Meetup {
	at, _ := s.st.Setting(r.Context(), "meetup_at")
	text, _ := s.st.Setting(r.Context(), "meetup_text")
	t, err := time.Parse(time.RFC3339, at)
	if err != nil || !t.After(s.st.Now()) {
		return nil
	}
	return &Meetup{At: t, Text: text}
}

func (s *Server) landing(w http.ResponseWriter, r *http.Request) {
	ps, _, err := s.st.PublicList(r.Context(), "", 0, 3)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "index.html", map[string]any{
		"Nav": "home", "Posts": s.items(r, ps), "Meetup": s.meetup(r),
		"Contacts": s.contacts(), "UCOSRepo": s.cfg.UCOSRepo, "UCOSDemo": s.cfg.UCOSDemo,
	})
}

// Page is one link of the pager.
type Page struct {
	N       int
	URL     string
	Current bool
}

func (s *Server) blogList(w http.ResponseWriter, r *http.Request) {
	tag := r.PathValue("tag")
	n := 1
	if v := r.PathValue("n"); v != "" {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < 2 {
			s.notFound(w, r) // page 1 lives at the list's own URL
			return
		}
	}
	if tag != "" && !store.ValidSlug(tag) {
		s.notFound(w, r)
		return
	}
	ps, total, err := s.st.PublicList(r.Context(), tag, (n-1)*perPage, perPage)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	pages := (total + perPage - 1) / perPage
	if n > 1 && n > pages {
		s.notFound(w, r)
		return
	}
	tags, err := s.st.PublicTags(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	base := s.blogURL("/")
	if tag != "" {
		base = s.blogURL("/tags/" + url.PathEscape(tag) + "/")
	}
	pageURL := func(i int) string {
		if i == 1 {
			return base
		}
		return base + "page/" + strconv.Itoa(i) + "/"
	}
	var pl []Page
	for i := 1; i <= pages; i++ {
		pl = append(pl, Page{N: i, URL: pageURL(i), Current: i == n})
	}
	data := map[string]any{
		"Nav": "blog", "Title": "Blog", "Posts": s.items(r, ps), "Tags": tags, "Tag": tag, "Total": total,
		"Pages": pl, "Page": n,
	}
	if tag != "" {
		data["Title"] = "Posts tagged " + tag
	}
	if n > 1 {
		data["Newer"] = pageURL(n - 1)
	}
	if n < pages {
		data["Older"] = pageURL(n + 1)
	}
	s.render(w, r, http.StatusOK, "blog.html", data)
}

func (s *Server) post(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	p, to, err := s.st.PublicBySlug(r.Context(), slug)
	if errors.Is(err, store.ErrNotFound) {
		if to != "" {
			http.Redirect(w, r, s.blogURL("/"+to+"/"), http.StatusMovedPermanently)
			return
		}
		s.notFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	older, newer, err := s.st.Neighbours(r.Context(), p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := map[string]any{"Nav": "blog", "Title": p.Title, "P": s.item(r, p)}
	if older != nil {
		data["Older"] = older
	}
	if newer != nil {
		data["Newer"] = newer
	}
	s.render(w, r, http.StatusOK, "post.html", data)
}

// ---- media ----

func (s *Server) serveMedia(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	m, err := s.st.MediaByName(r.Context(), name)
	if err != nil {
		s.notFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(s.cfg.MediaDir, m.Name))
	if err != nil {
		s.notFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", m.MIME) // from the check at upload, never from the file name
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Disposition", "inline")
	h.Set("Cache-Control", "public, max-age=31536000, immutable") // names are random and never reused
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// ---- Atom feed ----

type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	Base    string      `xml:"xml:base,attr"`
	Title   string      `xml:"title"`
	Sub     string      `xml:"subtitle"`
	ID      string      `xml:"id"`
	Updated string      `xml:"updated"`
	Links   []atomLink  `xml:"link"`
	Icon    string      `xml:"icon,omitempty"`
	Rights  string      `xml:"rights"`
	Entries []atomEntry `xml:"entry"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
	Href string `xml:"href,attr"`
}

type atomEntry struct {
	Title     string     `xml:"title"`
	ID        string     `xml:"id"`
	Link      atomLink   `xml:"link"`
	Published string     `xml:"published"`
	Updated   string     `xml:"updated"`
	Author    atomAuthor `xml:"author"`
	Summary   string     `xml:"summary,omitempty"`
	Content   atomText   `xml:"content"`
	Category  []atomCat  `xml:"category"`
}

type atomAuthor struct {
	Name string `xml:"name"`
}

type atomText struct {
	Type string `xml:"type,attr"`
	Body string `xml:",chardata"`
}

type atomCat struct {
	Term string `xml:"term,attr"`
}

func (s *Server) feed(w http.ResponseWriter, r *http.Request) {
	ps, _, err := s.st.PublicList(r.Context(), "", 0, 20)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	o := s.blogAbs("")
	f := atomFeed{
		Base:  o + "/",
		Title: "FT_UNIX blog",
		Sub:   "FT_UNIX, the UNIX club at 42 Lisboa: the UNIX philosophy, customization, and ricing.",
		ID:    o + "/",
		Links: []atomLink{
			{Rel: "self", Type: "application/atom+xml", Href: o + "/feed.xml"},
			{Rel: "alternate", Type: "text/html", Href: o + "/"},
		},
		Icon:    o + "/brand/assets/favicon/favicon.svg",
		Rights:  "Posts CC BY-SA 4.0",
		Updated: time.Unix(0, 0).UTC().Format(time.RFC3339),
	}
	var newest time.Time
	for _, p := range ps {
		it := s.item(r, p)
		url := o + "/" + p.Slug + "/"
		e := atomEntry{
			Title: p.Title, ID: url, Link: atomLink{Rel: "alternate", Type: "text/html", Href: url},
			Published: it.Date.UTC().Format(time.RFC3339), Updated: maxTime(it.Date, p.UpdatedAt).UTC().Format(time.RFC3339),
			Author: atomAuthor{Name: p.Author}, Summary: it.Excerpt,
			Content: atomText{Type: "html", Body: string(it.HTML)},
		}
		for _, t := range p.Tags {
			e.Category = append(e.Category, atomCat{Term: t})
		}
		if u := maxTime(it.Date, p.UpdatedAt); u.After(newest) {
			newest = u
		}
		f.Entries = append(f.Entries, e)
	}
	if !newest.IsZero() {
		f.Updated = newest.UTC().Format(time.RFC3339)
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(f); err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Write(buf.Bytes())
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// stripMarkdown is a rough plain-text version of a body, for excerpts.
func stripMarkdown(s string) string {
	var out []byte
	inCode := false
	for _, line := range bytes.Split([]byte(s), []byte("\n")) {
		t := bytes.TrimSpace(line)
		if bytes.HasPrefix(t, []byte("```")) {
			inCode = !inCode
			continue
		}
		if inCode || bytes.HasPrefix(t, []byte("![")) {
			continue
		}
		t = bytes.TrimLeft(t, "#>-*+ ")
		out = append(out, t...)
		out = append(out, ' ')
	}
	r := strings.NewReplacer("*", "", "_", "", "`", "")
	return r.Replace(string(out))
}
