package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/FT-UNIX/landing-page/internal/markdown"
	"github.com/FT-UNIX/landing-page/internal/media"
	"github.com/FT-UNIX/landing-page/internal/oidc"
	"github.com/FT-UNIX/landing-page/internal/store"
)

func actor(r *http.Request) store.Actor { return store.Actor{UserID: sessionFrom(r.Context()).User.ID} }

// adminData is what every dashboard page needs: the rail's counts and the CSRF token.
func (s *Server) adminData(r *http.Request, nav, title string) map[string]any {
	sess := sessionFrom(r.Context())
	_, cnt, _ := s.st.AdminList(r.Context(), "", "")
	ms, _ := s.st.ListMedia(r.Context())
	toks, _ := s.st.ListTokens(r.Context())
	active := 0
	for _, t := range toks {
		if t.Revoked == nil {
			active++
		}
	}
	return map[string]any{
		"Nav": nav, "Title": title, "CSRF": sess.CSRF, "Login": sess.User.Login,
		"Counts": cnt, "MediaCount": len(ms), "TokenCount": active,
	}
}

// ---- posts list ----

func (s *Server) adminPosts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get("status")
	switch status {
	case "", "draft", "scheduled", "published":
	default:
		status = ""
	}
	ps, _, err := s.st.AdminList(r.Context(), status, q.Get("q"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := s.adminData(r, "posts", "Posts")
	data["Posts"] = ps
	data["Status"] = status
	data["Q"] = q.Get("q")
	data["Now"] = s.st.Now()
	s.addNotice(r, data)
	s.render(w, r, http.StatusOK, "admin-posts.html", data)
}

// Notice is the toast after an action, with an optional undo form.
type Notice struct {
	Label    string
	Text     string
	UndoURL  string // POST target for "Undo"
	UndoText string
	ViewURL  string
}

func (s *Server) addNotice(r *http.Request, data map[string]any) {
	q := r.URL.Query()
	id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
	if id == 0 {
		return
	}
	p, err := s.st.GetPost(r.Context(), id)
	if err != nil {
		return
	}
	now := s.st.Now()
	var n *Notice
	switch q.Get("notice") {
	case "publishing":
		if p.Status(now) == "scheduled" && p.DeletedAt == nil {
			n = &Notice{Label: "Publishing at " + p.PublishAt.In(Lisbon).Format("15:04:05"), Text: p.Title,
				UndoURL: fmt.Sprintf("/admin/posts/%d/unpublish", id), UndoText: "Undo"}
		} else if p.Status(now) == "published" {
			n = &Notice{Label: "Published.", Text: p.Title, ViewURL: s.blogURL("/" + p.Slug + "/")}
		}
	case "scheduled":
		if p.PublishAt != nil {
			n = &Notice{Label: "Scheduled for " + p.PublishAt.In(Lisbon).Format("2 Jan, 15:04") + ".", Text: p.Title,
				UndoURL: fmt.Sprintf("/admin/posts/%d/unpublish", id), UndoText: "Unschedule"}
		}
	case "unpublished":
		n = &Notice{Label: "Unpublished. Back to draft.", Text: p.Title}
	case "trashed":
		if p.DeletedAt != nil {
			n = &Notice{Label: "Moved to trash.", Text: p.Title,
				UndoURL: fmt.Sprintf("/admin/posts/%d/restore", id), UndoText: "Undo"}
		}
	case "saved":
		n = &Notice{Label: "Saved.", Text: p.Title}
	case "updated":
		n = &Notice{Label: "Updated.", Text: "Your changes are live.", ViewURL: s.blogURL("/" + p.Slug + "/")}
	case "discarded":
		n = &Notice{Label: "Changes discarded.", Text: "The editor shows the live version again."}
	case "restored":
		n = &Notice{Label: "Restored.", Text: p.Title}
	}
	if n != nil {
		data["Notice"] = n
	}
}

// ---- editor ----

// Check is one item of the "before publishing" list.
type Check struct {
	Text  string
	OK    bool
	Block bool // must be fixed before publishing
	Field string
}

func (s *Server) checks(r *http.Request, c store.Content) []Check {
	out := []Check{
		{Text: "title", OK: c.Title != "", Block: true, Field: "title"},
		{Text: "excerpt", OK: c.Summary != "", Field: "excerpt"},
	}
	res := markdown.Render(c.Body)
	missing := 0
	for _, im := range res.Images {
		if strings.TrimSpace(im.Alt) == "" {
			missing++
		}
	}
	if missing > 0 {
		out = append(out, Check{Text: fmt.Sprintf("alt text on %d image%s", missing, plural(missing)), Block: true, Field: "body"})
	} else if len(res.Images) > 0 {
		out = append(out, Check{Text: "alt text on every image", OK: true, Field: "body"})
	}
	if c.CoverID != 0 {
		m, err := s.st.GetMedia(r.Context(), c.CoverID)
		switch {
		case err != nil:
			out = append(out, Check{Text: "cover image is missing", Field: "cover"})
		case m.Alt == "":
			out = append(out, Check{Text: "alt text on the cover (edit it in media)", Field: "cover"})
		case m.Width < 1200 || m.Height < 630:
			out = append(out, Check{Text: fmt.Sprintf("cover is %dx%d, link previews want at least 1200x630", m.Width, m.Height), Field: "cover"})
		}
	}
	return out
}

func blocked(cs []Check) []Check {
	var out []Check
	for _, c := range cs {
		if c.Block && !c.OK {
			out = append(out, c)
		}
	}
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func contentFromForm(r *http.Request) store.Content {
	cover, _ := strconv.ParseInt(r.FormValue("cover"), 10, 64)
	return store.Content{
		Title: r.FormValue("title"), Slug: r.FormValue("slug"), Summary: r.FormValue("excerpt"),
		Body: strings.ReplaceAll(r.FormValue("body"), "\r\n", "\n"), CoverID: cover, Tags: store.ParseTags(r.FormValue("tags")),
	}
}

func (s *Server) editor(w http.ResponseWriter, r *http.Request, code int, p *store.Post, c store.Content, formErr string) {
	title := "New post"
	if p != nil {
		title = "Edit: " + c.Title
	}
	data := s.adminData(r, "posts", title)
	data["C"] = c
	data["TagText"] = strings.Join(c.Tags, ", ")
	res := markdown.RenderWith(c.Body, s.mediaSize(r))
	data["PreviewHTML"] = template.HTML(res.HTML)
	data["Words"] = res.Words
	data["Checks"] = s.checks(r, c)
	data["Error"] = formErr
	ms, _ := s.st.ListMedia(r.Context())
	data["Media"] = ms
	for _, m := range ms {
		if m.ID == c.CoverID {
			data["Cover"] = m
		}
	}
	if p != nil {
		data["P"] = p
		data["Status"] = p.Status(s.st.Now())
	} else {
		data["Status"] = "draft"
	}
	s.addNotice(r, data)
	s.render(w, r, code, "admin-editor.html", data)
}

func (s *Server) adminNew(w http.ResponseWriter, r *http.Request) {
	s.editor(w, r, http.StatusOK, nil, store.Content{}, "")
}

func (s *Server) adminCreate(w http.ResponseWriter, r *http.Request) {
	c := contentFromForm(r)
	id, err := s.st.CreatePost(r.Context(), actor(r).UserID, c)
	if err != nil {
		if errors.Is(err, store.ErrNoTitle) || errors.Is(err, store.ErrSlugInvalid) || errors.Is(err, store.ErrSlugTaken) || strings.Contains(err.Error(), "too long") {
			s.editor(w, r, http.StatusUnprocessableEntity, nil, c, err.Error())
			return
		}
		s.fail(w, r, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.create", postTarget(id), c.Title)
	s.afterSave(w, r, id)
}

// afterSave sends the browser where the button it pressed wanted to go, now that the edits
// are saved: on to publish, schedule, update or preview, or back to the editor.
func (s *Server) afterSave(w http.ResponseWriter, r *http.Request, id int64) {
	base := fmt.Sprintf("/admin/posts/%d", id)
	switch r.FormValue("do") {
	case "publish":
		http.Redirect(w, r, base+"/publish", http.StatusSeeOther)
	case "schedule":
		http.Redirect(w, r, base+"/schedule", http.StatusSeeOther)
	case "preview":
		http.Redirect(w, r, base+"/preview", http.StatusSeeOther)
	case "update":
		if err := s.st.ApplyDraft(r.Context(), id); err != nil {
			s.editPostErr(w, r, id, err)
			return
		}
		s.st.Audit(r.Context(), actor(r), "post.update", postTarget(id), "draft copy applied")
		http.Redirect(w, r, fmt.Sprintf("%s?notice=updated&id=%d", base, id), http.StatusSeeOther)
	default:
		http.Redirect(w, r, fmt.Sprintf("%s?notice=saved&id=%d", base, id), http.StatusSeeOther)
	}
}

func postTarget(id int64) string { return "post:" + strconv.FormatInt(id, 10) }

// livePost loads a post for the editor; trashed posts are not editable.
func (s *Server) livePost(w http.ResponseWriter, r *http.Request) *store.Post {
	id, err := pathID(r)
	if err != nil {
		s.notFound(w, r)
		return nil
	}
	p, err := s.st.GetPost(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return nil
	}
	if err != nil {
		s.fail(w, r, err)
		return nil
	}
	if p.DeletedAt != nil {
		http.Redirect(w, r, "/admin/trash", http.StatusSeeOther)
		return nil
	}
	return p
}

func (s *Server) adminEdit(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	c, err := s.st.EditorContent(r.Context(), p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.editor(w, r, http.StatusOK, p, c, "")
}

func (s *Server) editPostErr(w http.ResponseWriter, r *http.Request, id int64, err error) {
	p, gerr := s.st.GetPost(r.Context(), id)
	if gerr != nil || p.DeletedAt != nil {
		s.notFound(w, r)
		return
	}
	c, _ := s.st.EditorContent(r.Context(), p)
	s.editor(w, r, http.StatusUnprocessableEntity, p, c, err.Error())
}

func (s *Server) adminSave(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	c := contentFromForm(r)
	if err := s.st.SavePost(r.Context(), p.ID, actor(r).UserID, c); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r)
			return
		}
		s.editor(w, r, http.StatusUnprocessableEntity, p, c, err.Error())
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.save", postTarget(p.ID), c.Title)
	s.afterSave(w, r, p.ID)
}

func (s *Server) adminPreview(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	c, err := s.st.EditorContent(r.Context(), p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	shown := *p
	shown.Title, shown.Slug, shown.Summary, shown.Body, shown.CoverID, shown.Tags = c.Title, c.Slug, c.Summary, c.Body, c.CoverID, c.Tags
	it := s.item(r, &shown)
	if shown.PublishAt == nil {
		it.Date = s.st.Now()
	}
	s.render(w, r, http.StatusOK, "post.html", map[string]any{
		"Nav": "blog", "Title": "Preview: " + c.Title, "P": it, "Preview": true, "EditURL": fmt.Sprintf("/admin/posts/%d", p.ID),
	})
}

// ---- publishing ----

func (s *Server) adminPublishConfirm(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	c, _ := s.st.EditorContent(r.Context(), p)
	data := s.adminData(r, "posts", "Publish "+c.Title)
	data["P"], data["C"], data["Blocked"] = p, c, blocked(s.checks(r, c))
	data["Delay"] = int(s.cfg.PublishDelay / time.Second)
	s.render(w, r, http.StatusOK, "admin-publish.html", data)
}

func (s *Server) adminPublish(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	c, _ := s.st.EditorContent(r.Context(), p)
	if len(blocked(s.checks(r, c))) > 0 {
		http.Redirect(w, r, fmt.Sprintf("/admin/posts/%d/publish", p.ID), http.StatusSeeOther)
		return
	}
	at := s.st.Now().Add(s.cfg.PublishDelay)
	if err := s.st.Publish(r.Context(), p.ID, at); err != nil {
		s.editPostErr(w, r, p.ID, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.publish", postTarget(p.ID), "at "+at.UTC().Format(time.RFC3339))
	http.Redirect(w, r, fmt.Sprintf("/admin/?notice=publishing&id=%d", p.ID), http.StatusSeeOther)
}

func (s *Server) adminScheduleForm(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	s.scheduleForm(w, r, http.StatusOK, p, "")
}

func (s *Server) scheduleForm(w http.ResponseWriter, r *http.Request, code int, p *store.Post, msg string) {
	c, _ := s.st.EditorContent(r.Context(), p)
	data := s.adminData(r, "posts", "Schedule "+c.Title)
	when := s.st.Now().Add(24 * time.Hour).In(Lisbon)
	if p.PublishAt != nil && p.PublishAt.After(s.st.Now()) {
		when = p.PublishAt.In(Lisbon)
	}
	data["P"], data["C"], data["Error"] = p, c, msg
	data["Blocked"] = blocked(s.checks(r, c))
	data["Date"], data["Time"] = when.Format("2006-01-02"), when.Format("15:04")
	s.render(w, r, code, "admin-schedule.html", data)
}

func (s *Server) adminSchedule(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	c, _ := s.st.EditorContent(r.Context(), p)
	if len(blocked(s.checks(r, c))) > 0 {
		s.scheduleForm(w, r, http.StatusUnprocessableEntity, p, "Fix the items above first.")
		return
	}
	at, err := time.ParseInLocation("2006-01-02 15:04", r.FormValue("date")+" "+r.FormValue("time"), Lisbon)
	if err != nil {
		s.scheduleForm(w, r, http.StatusUnprocessableEntity, p, "Pick a date and a time.")
		return
	}
	if !at.After(s.st.Now().Add(time.Minute)) {
		s.scheduleForm(w, r, http.StatusUnprocessableEntity, p, "Pick a time in the future. To publish now, use Publish.")
		return
	}
	if err := s.st.Publish(r.Context(), p.ID, at); err != nil {
		s.editPostErr(w, r, p.ID, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.schedule", postTarget(p.ID), "at "+at.UTC().Format(time.RFC3339))
	http.Redirect(w, r, fmt.Sprintf("/admin/?notice=scheduled&id=%d", p.ID), http.StatusSeeOther)
}

func (s *Server) adminUnpublish(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	if err := s.st.Unpublish(r.Context(), p.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.unpublish", postTarget(p.ID), p.Status(s.st.Now()))
	http.Redirect(w, r, fmt.Sprintf("/admin/posts/%d?notice=unpublished&id=%d", p.ID, p.ID), http.StatusSeeOther)
}

func (s *Server) adminUpdate(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	if err := s.st.ApplyDraft(r.Context(), p.ID); err != nil {
		s.editPostErr(w, r, p.ID, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.update", postTarget(p.ID), "draft copy applied")
	http.Redirect(w, r, fmt.Sprintf("/admin/posts/%d?notice=updated&id=%d", p.ID, p.ID), http.StatusSeeOther)
}

// adminDiscard asks first (confirm=1 is set by the confirmation page's button).
func (s *Server) adminDiscard(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	if r.FormValue("confirm") != "1" {
		data := s.adminData(r, "posts", "Discard changes")
		data["P"] = p
		s.render(w, r, http.StatusOK, "admin-discard.html", data)
		return
	}
	if err := s.st.DiscardDraft(r.Context(), p.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.discard", postTarget(p.ID), "draft copy dropped")
	http.Redirect(w, r, fmt.Sprintf("/admin/posts/%d?notice=discarded&id=%d", p.ID, p.ID), http.StatusSeeOther)
}

// ---- trash ----

func (s *Server) adminDeleteConfirm(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	data := s.adminData(r, "posts", "Delete "+p.Title)
	data["P"] = p
	s.render(w, r, http.StatusOK, "admin-delete.html", data)
}

func (s *Server) adminDelete(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	if err := s.st.Trash(r.Context(), p.ID, actor(r).UserID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.trash", postTarget(p.ID), p.Title)
	http.Redirect(w, r, fmt.Sprintf("/admin/?notice=trashed&id=%d", p.ID), http.StatusSeeOther)
}

func (s *Server) adminRestore(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.notFound(w, r)
		return
	}
	if err := s.st.Restore(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Redirect(w, r, "/admin/trash", http.StatusSeeOther)
			return
		}
		s.fail(w, r, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "post.restore", postTarget(id), "")
	http.Redirect(w, r, fmt.Sprintf("/admin/posts/%d?notice=restored&id=%d", id, id), http.StatusSeeOther)
}

func (s *Server) adminTrash(w http.ResponseWriter, r *http.Request) {
	ps, err := s.st.Trashed(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := s.adminData(r, "trash", "Trash")
	data["Posts"] = ps
	s.render(w, r, http.StatusOK, "admin-trash.html", data)
}

// ---- JSON helpers for the editor script ----

func (s *Server) adminAutosave(w http.ResponseWriter, r *http.Request) {
	p := s.livePost(w, r)
	if p == nil {
		return
	}
	var in struct {
		Title, Slug, Excerpt, Body, Tags string
		Cover                            int64
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxForm)).Decode(&in); err != nil {
		apiError(w, http.StatusBadRequest, "bad request")
		return
	}
	c := store.Content{Title: in.Title, Slug: in.Slug, Summary: in.Excerpt, Body: in.Body, CoverID: in.Cover, Tags: store.ParseTags(in.Tags)}
	if err := s.st.SavePost(r.Context(), p.ID, actor(r).UserID, c); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			apiError(w, http.StatusNotFound, "this post is gone")
			return
		}
		apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": s.st.Now().In(Lisbon).Format("15:04")})
}

func (s *Server) adminRender(w http.ResponseWriter, r *http.Request) {
	var in struct{ Body string }
	if err := json.NewDecoder(io.LimitReader(r.Body, maxForm)).Decode(&in); err != nil {
		apiError(w, http.StatusBadRequest, "bad request")
		return
	}
	res := markdown.RenderWith(in.Body, s.mediaSize(r))
	writeJSON(w, http.StatusOK, map[string]any{"html": res.HTML, "words": res.Words})
}

// ---- media ----

// UploadResult is one file's outcome on the media page.
type UploadResult struct {
	Name string
	Err  string
}

func (s *Server) adminMedia(w http.ResponseWriter, r *http.Request) {
	s.mediaPage(w, r, http.StatusOK, nil)
}

func (s *Server) mediaPage(w http.ResponseWriter, r *http.Request, code int, results []UploadResult) {
	ms, err := s.st.ListMedia(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := s.adminData(r, "media", "Media")
	data["Items"], data["Results"] = ms, results
	s.render(w, r, code, "admin-media.html", data)
}

func (s *Server) adminUpload(w http.ResponseWriter, r *http.Request) {
	u := sessionFrom(r.Context()).User
	if !s.upLimit.allow("user:" + strconv.FormatInt(u.ID, 10)) {
		s.mediaPage(w, r, http.StatusTooManyRequests, []UploadResult{{Name: "upload", Err: "Too many uploads in a short time. Wait a minute and try again."}})
		return
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		s.mediaPage(w, r, http.StatusRequestEntityTooLarge, []UploadResult{{Name: "upload", Err: "The upload is too large. The limit is 5 MB per image."}})
		return
	}
	var results []UploadResult
	files := r.MultipartForm.File["files"]
	if len(files) > 1 {
		files = files[:1] // one image per upload, so each gets its own alt text
	}
	for _, fh := range files {
		res := UploadResult{Name: fh.Filename}
		if _, err := s.saveUpload(r, fh.Filename, fh.Size, func() (io.ReadCloser, error) { return fh.Open() }, r.FormValue("alt"), store.Actor{UserID: u.ID}); err != nil {
			res.Err = err.Error()
		}
		results = append(results, res)
	}
	if len(results) == 0 {
		results = []UploadResult{{Name: "upload", Err: "Choose an image"}}
	}
	s.mediaPage(w, r, http.StatusOK, results)
}

// saveUpload checks, cleans and stores one image. Its errors are written for people.
func (s *Server) saveUpload(r *http.Request, name string, size int64, open func() (io.ReadCloser, error), alt string, a store.Actor) (*store.Media, error) {
	if size > media.MaxBytes {
		return nil, fmt.Errorf("is %.1f MB. The limit is 5 MB. Try WebP or a smaller size", float64(size)/(1<<20))
	}
	f, err := open()
	if err != nil {
		return nil, errors.New("could not be read")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, media.MaxBytes+1))
	if err != nil {
		return nil, errors.New("could not be read")
	}
	if len(data) > media.MaxBytes {
		return nil, errors.New("is larger than 5 MB. Try WebP or a smaller size")
	}
	img, err := media.Process(data)
	if err != nil {
		return nil, err
	}
	stored := strings.ToLower(oidc.Random(12)) + img.Ext
	stored = strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' {
			return c
		}
		return 'x'
	}, stored)
	if err := os.MkdirAll(s.cfg.MediaDir, 0o750); err != nil {
		return nil, err
	}
	dst := filepath.Join(s.cfg.MediaDir, stored)
	if err := os.WriteFile(dst, img.Data, 0o640); err != nil {
		return nil, errors.New("could not be saved. Try again")
	}
	orig := filepath.Base(name)
	if len(orig) > 120 {
		orig = orig[:120]
	}
	m := store.Media{Name: stored, OrigName: orig, MIME: img.MIME, Size: int64(len(img.Data)), Width: img.Width, Height: img.Height, Alt: strings.TrimSpace(alt)}
	if len(m.Alt) > 300 {
		m.Alt = m.Alt[:300]
	}
	id, err := s.st.AddMedia(r.Context(), m, a.UserID)
	if err != nil {
		os.Remove(dst)
		return nil, errors.New("could not be saved. Try again")
	}
	m.ID = id
	s.st.Audit(r.Context(), a, "media.upload", "media:"+strconv.FormatInt(id, 10), orig)
	return &m, nil
}

func (s *Server) adminMediaAlt(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.notFound(w, r)
		return
	}
	if err := s.st.SetAlt(r.Context(), id, r.FormValue("alt")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r)
			return
		}
		s.mediaPage(w, r, http.StatusUnprocessableEntity, []UploadResult{{Name: "alt text", Err: err.Error()}})
		return
	}
	s.st.Audit(r.Context(), actor(r), "media.alt", "media:"+strconv.FormatInt(id, 10), "")
	http.Redirect(w, r, "/admin/media", http.StatusSeeOther)
}

func (s *Server) adminMediaDeleteConfirm(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.notFound(w, r)
		return
	}
	m, err := s.st.GetMedia(r.Context(), id)
	if err != nil {
		s.notFound(w, r)
		return
	}
	data := s.adminData(r, "media", "Delete image")
	data["M"] = m
	s.render(w, r, http.StatusOK, "admin-media-delete.html", data)
}

func (s *Server) adminMediaDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.notFound(w, r)
		return
	}
	m, err := s.st.GetMedia(r.Context(), id)
	if err != nil {
		s.notFound(w, r)
		return
	}
	if err := s.st.DeleteMedia(r.Context(), id); err != nil {
		s.fail(w, r, err)
		return
	}
	os.Remove(filepath.Join(s.cfg.MediaDir, m.Name))
	s.st.Audit(r.Context(), actor(r), "media.delete", "media:"+strconv.FormatInt(id, 10), m.OrigName)
	http.Redirect(w, r, "/admin/media", http.StatusSeeOther)
}

// ---- meetup ----

func (s *Server) adminMeetup(w http.ResponseWriter, r *http.Request) {
	s.meetupPage(w, r, http.StatusOK, "", false)
}

func (s *Server) meetupPage(w http.ResponseWriter, r *http.Request, code int, msg string, saved bool) {
	data := s.adminData(r, "meetup", "Next meetup")
	at, _ := s.st.Setting(r.Context(), "meetup_at")
	text, _ := s.st.Setting(r.Context(), "meetup_text")
	data["Text"] = text
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		data["Date"], data["Time"] = t.In(Lisbon).Format("2006-01-02"), t.In(Lisbon).Format("15:04")
		m := Meetup{At: t, Text: text}
		data["Sample"] = m
		data["Past"] = !t.After(s.st.Now())
	}
	data["Error"], data["Saved"] = msg, saved
	s.render(w, r, code, "admin-meetup.html", data)
}

func (s *Server) adminMeetupSave(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("clear") == "1" {
		s.st.SetSetting(r.Context(), "meetup_at", "")
		s.st.SetSetting(r.Context(), "meetup_text", "")
		s.st.Audit(r.Context(), actor(r), "meetup.clear", "", "")
		http.Redirect(w, r, "/admin/meetup", http.StatusSeeOther)
		return
	}
	t, err := time.ParseInLocation("2006-01-02 15:04", r.FormValue("date")+" "+r.FormValue("time"), Lisbon)
	if err != nil {
		s.meetupPage(w, r, http.StatusUnprocessableEntity, "Pick a date and a time.", false)
		return
	}
	text := strings.TrimSpace(r.FormValue("text"))
	if len([]rune(text)) > 80 {
		s.meetupPage(w, r, http.StatusUnprocessableEntity, "The text can be 80 characters at most.", false)
		return
	}
	if err := s.st.SetSetting(r.Context(), "meetup_at", t.UTC().Format(time.RFC3339)); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.st.SetSetting(r.Context(), "meetup_text", text); err != nil {
		s.fail(w, r, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "meetup.set", "", t.UTC().Format(time.RFC3339)+" "+text)
	s.meetupPage(w, r, http.StatusOK, "", true)
}

// ---- API tokens ----

func (s *Server) adminTokens(w http.ResponseWriter, r *http.Request) {
	s.tokensPage(w, r, http.StatusOK, "", "", 0)
}

func (s *Server) tokensPage(w http.ResponseWriter, r *http.Request, code int, msg, secret string, newID int64) {
	toks, err := s.st.ListTokens(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := s.adminData(r, "tokens", "API tokens")
	data["Tokens"], data["Error"], data["Secret"], data["NewID"] = toks, msg, secret, newID
	s.render(w, r, code, "admin-tokens.html", data)
}

func (s *Server) adminTokenCreate(w http.ResponseWriter, r *http.Request) {
	secret := "ft_unix_drafts_" + oidc.Random(32) // tokens made before the rename start uc_drafts_ and still work
	name := r.FormValue("name")
	id, err := s.st.AddToken(r.Context(), actor(r).UserID, name, secret)
	if err != nil {
		s.tokensPage(w, r, http.StatusUnprocessableEntity, err.Error(), "", 0)
		return
	}
	s.st.Audit(r.Context(), actor(r), "token.create", "token:"+strconv.FormatInt(id, 10), strings.TrimSpace(name))
	// Shown once, in this response only. It is never stored, only its hash.
	s.tokensPage(w, r, http.StatusOK, "", secret, id)
}

func (s *Server) adminTokenRevokeConfirm(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.notFound(w, r)
		return
	}
	toks, _ := s.st.ListTokens(r.Context())
	for _, t := range toks {
		if t.ID == id && t.Revoked == nil {
			data := s.adminData(r, "tokens", "Revoke token")
			data["T"] = t
			s.render(w, r, http.StatusOK, "admin-token-revoke.html", data)
			return
		}
	}
	s.notFound(w, r)
}

func (s *Server) adminTokenRevoke(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.notFound(w, r)
		return
	}
	if err := s.st.RevokeToken(r.Context(), id); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, err)
		return
	}
	s.st.Audit(r.Context(), actor(r), "token.revoke", "token:"+strconv.FormatInt(id, 10), "")
	http.Redirect(w, r, "/admin/tokens", http.StatusSeeOther)
}

// ---- audit log ----

// auditWords turns action codes into the words the audit page shows.
var auditWords = map[string]string{
	"sign-in": "signed in", "sign-out": "signed out",
	"post.create": "created post", "post.save": "edited", "post.publish": "published",
	"post.schedule": "scheduled", "post.unpublish": "unpublished", "post.update": "updated live post",
	"post.discard": "discarded changes", "post.trash": "moved to trash", "post.restore": "restored",
	"media.upload": "uploaded image", "media.alt": "changed alt text", "media.delete": "deleted image",
	"meetup.set": "set meetup", "meetup.clear": "removed meetup",
	"token.create": "created token", "token.revoke": "revoked token",
}

// AuditRow is one audit entry as shown.
type AuditRow struct {
	store.AuditEntry
	Who    string
	Words  string
	Target string
	When   *time.Time // a time inside the detail, shown in a <time> element
	Raw    string     // the detail as stored, for the title attribute
}

// describe writes an audit detail in words: "goes live 2 Dec, 03:56" instead of
// "at 2026-12-02T03:56:18Z", "admin access" instead of "admin=true".
func describe(row *AuditRow) {
	d := row.Detail
	row.Raw = d
	switch row.Action {
	case "sign-in":
		switch d {
		case "admin=true":
			row.Detail = "admin access"
		case "admin=false":
			row.Detail = "no admin access"
		}
	case "post.publish", "post.schedule":
		if t, err := time.Parse(time.RFC3339, strings.TrimPrefix(d, "at ")); err == nil {
			row.When = &t
			row.Detail = "set to go live" // an undo or unschedule shows as its own row

		}
	case "meetup.set":
		at, text, _ := strings.Cut(d, " ")
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			row.When = &t
			row.Detail = text
		}
	case "post.unpublish":
		row.Detail = map[string]string{"scheduled": "was scheduled", "published": "was published", "draft": ""}[d]
	case "post.update":
		row.Detail = "changes went live"
	case "post.discard":
		row.Detail = "changes dropped"
	}
}

const auditPage = 50

func (s *Server) adminAudit(w http.ResponseWriter, r *http.Request) {
	who := r.URL.Query().Get("who")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	es, err := s.st.AuditLog(r.Context(), who, (page-1)*auditPage, auditPage+1)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	more := len(es) > auditPage
	if more {
		es = es[:auditPage]
	}
	rows := make([]AuditRow, len(es))
	for i, e := range es {
		row := AuditRow{AuditEntry: e, Who: e.Login, Words: auditWords[e.Action], Target: e.Target}
		if e.Token != "" {
			row.Who = "token: " + e.Token
		}
		if row.Words == "" {
			row.Words = e.Action
		}
		if idStr, ok := strings.CutPrefix(e.Target, "post:"); ok {
			if id, err := strconv.ParseInt(idStr, 10, 64); err == nil {
				if p, err := s.st.GetPost(r.Context(), id); err == nil {
					row.Target = p.Title
				}
			}
		}
		if strings.HasPrefix(e.Action, "post.") && e.Detail == row.Target {
			row.Detail = "" // the title is already in the target column
		}
		describe(&row)
		rows[i] = row
	}
	people, _ := s.st.AuditPeople(r.Context())
	data := s.adminData(r, "audit", "Audit log")
	data["Rows"], data["People"], data["Who"] = rows, people, who
	q := url.Values{}
	if who != "" {
		q.Set("who", who)
	}
	pageURL := func(n int) string {
		v := url.Values{}
		for k, x := range q {
			v[k] = x
		}
		if n > 1 {
			v.Set("page", strconv.Itoa(n))
		}
		if len(v) == 0 {
			return "/admin/audit"
		}
		return "/admin/audit?" + v.Encode()
	}
	if page > 1 {
		data["Newer"] = pageURL(page - 1)
	}
	if more {
		data["Older"] = pageURL(page + 1)
	}
	s.render(w, r, http.StatusOK, "admin-audit.html", data)
}
