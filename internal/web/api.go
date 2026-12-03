package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FT-UNIX/landing-page/internal/store"
)

// The drafts API (DECISIONS.md D-11). A token acts for the admin who made it and can only
// create, read and edit drafts that were never published or scheduled, and upload images.
// It cannot publish, schedule, unpublish, delete, or change a published post.

type apiActor struct {
	User    store.User
	TokenID int64
}

func (a apiActor) actor() store.Actor { return store.Actor{UserID: a.User.ID, TokenID: a.TokenID} }

func (s *Server) api(h func(http.ResponseWriter, *http.Request, apiActor)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		auth := r.Header.Get("Authorization")
		secret, ok := strings.CutPrefix(auth, "Bearer ")
		if !ok || secret == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="drafts"`)
			apiError(w, http.StatusUnauthorized, "send a token in the Authorization: Bearer header")
			return
		}
		if !s.apiLimit.allow("ip:" + s.clientIP(r)) {
			apiError(w, http.StatusTooManyRequests, "too many requests, wait a minute")
			return
		}
		u, tid, err := s.st.UseToken(r.Context(), strings.TrimSpace(secret))
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="drafts", error="invalid_token"`)
			apiError(w, http.StatusUnauthorized, "this token is unknown, revoked, or its owner is no longer an admin")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		h(w, r, apiActor{User: u, TokenID: tid})
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

func apiError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

type apiDraft struct {
	ID      int64     `json:"id"`
	Slug    string    `json:"slug"`
	Title   string    `json:"title"`
	Summary string    `json:"summary"`
	Body    string    `json:"body"`
	Tags    []string  `json:"tags"`
	CoverID int64     `json:"cover_media_id,omitempty"`
	Author  string    `json:"author"`
	Status  string    `json:"status"`
	Created time.Time `json:"created_at"`
	Updated time.Time `json:"updated_at"`
	EditURL string    `json:"edit_url"`
}

func (s *Server) toAPI(p *store.Post) apiDraft {
	tags := p.Tags
	if tags == nil {
		tags = []string{}
	}
	return apiDraft{ID: p.ID, Slug: p.Slug, Title: p.Title, Summary: p.Summary, Body: p.Body, Tags: tags, CoverID: p.CoverID,
		Author: p.Author, Status: p.Status(s.st.Now()), Created: p.CreatedAt.UTC(), Updated: p.UpdatedAt.UTC(),
		EditURL: s.cfg.Origin + "/admin/posts/" + strconv.FormatInt(p.ID, 10)}
}

type apiInput struct {
	Title   *string  `json:"title"`
	Slug    *string  `json:"slug"`
	Summary *string  `json:"summary"`
	Body    *string  `json:"body"`
	Tags    []string `json:"tags"`
	CoverID *int64   `json:"cover_media_id"`
}

func (in apiInput) apply(c *store.Content) {
	if in.Title != nil {
		c.Title = *in.Title
	}
	if in.Slug != nil {
		c.Slug = *in.Slug
	}
	if in.Summary != nil {
		c.Summary = *in.Summary
	}
	if in.Body != nil {
		c.Body = *in.Body
	}
	if in.Tags != nil {
		c.Tags = in.Tags
	}
	if in.CoverID != nil {
		c.CoverID = *in.CoverID
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		apiError(w, http.StatusBadRequest, "the body must be JSON with the fields title, slug, summary, body, tags, cover_media_id")
		return false
	}
	return true
}

func storeErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrNotFound):
		apiError(w, http.StatusNotFound, "no such draft")
	case errors.Is(err, store.ErrSlugTaken):
		apiError(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrNoTitle), errors.Is(err, store.ErrSlugInvalid), strings.Contains(err.Error(), "too long"):
		apiError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		apiError(w, http.StatusInternalServerError, "something went wrong on our side, nothing was changed")
	}
	return true
}

func (s *Server) coverOK(r *http.Request, id int64) bool {
	if id == 0 {
		return true
	}
	_, err := s.st.GetMedia(r.Context(), id)
	return err == nil
}

func (s *Server) apiCreateDraft(w http.ResponseWriter, r *http.Request, a apiActor) {
	var in apiInput
	if !decode(w, r, &in) {
		return
	}
	var c store.Content
	in.apply(&c)
	if !s.coverOK(r, c.CoverID) {
		apiError(w, http.StatusUnprocessableEntity, "cover_media_id does not exist")
		return
	}
	id, err := s.st.CreatePost(r.Context(), a.User.ID, c)
	if storeErr(w, err) {
		return
	}
	s.st.Audit(r.Context(), a.actor(), "post.create", postTarget(id), c.Title)
	p, err := s.st.GetPost(r.Context(), id)
	if storeErr(w, err) {
		return
	}
	w.Header().Set("Location", "/api/v1/drafts/"+strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusCreated, s.toAPI(p))
}

// draft loads a post the API may touch: a draft that is not in the trash, was never made
// public, and has no draft copy (so it is not a published post's pending edit).
func (s *Server) draft(w http.ResponseWriter, r *http.Request) *store.Post {
	id, err := pathID(r)
	if err != nil {
		apiError(w, http.StatusNotFound, "no such draft")
		return nil
	}
	p, err := s.st.GetPost(r.Context(), id)
	if err != nil || p.DeletedAt != nil {
		apiError(w, http.StatusNotFound, "no such draft")
		return nil
	}
	if p.PublishAt != nil || p.HasDraft {
		apiError(w, http.StatusForbidden, "this post is scheduled or published; tokens can only change drafts")
		return nil
	}
	return p
}

func (s *Server) apiGetDraft(w http.ResponseWriter, r *http.Request, a apiActor) {
	if p := s.draft(w, r); p != nil {
		writeJSON(w, http.StatusOK, s.toAPI(p))
	}
}

func (s *Server) apiUpdateDraft(w http.ResponseWriter, r *http.Request, a apiActor) {
	p := s.draft(w, r)
	if p == nil {
		return
	}
	var in apiInput
	if !decode(w, r, &in) {
		return
	}
	c := store.Content{Slug: p.Slug, Title: p.Title, Summary: p.Summary, Body: p.Body, CoverID: p.CoverID, Tags: p.Tags}
	in.apply(&c)
	if !s.coverOK(r, c.CoverID) {
		apiError(w, http.StatusUnprocessableEntity, "cover_media_id does not exist")
		return
	}
	if storeErr(w, s.st.SavePost(r.Context(), p.ID, a.User.ID, c)) {
		return
	}
	s.st.Audit(r.Context(), a.actor(), "post.save", postTarget(p.ID), c.Title)
	p, err := s.st.GetPost(r.Context(), p.ID)
	if storeErr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, s.toAPI(p))
}

func (s *Server) apiListDrafts(w http.ResponseWriter, r *http.Request, a apiActor) {
	ps, _, err := s.st.AdminList(r.Context(), "draft", r.URL.Query().Get("q"))
	if storeErr(w, err) {
		return
	}
	out := []apiDraft{}
	for _, p := range ps {
		if !p.HasDraft {
			out = append(out, s.toAPI(p))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"drafts": out})
}

func (s *Server) apiUpload(w http.ResponseWriter, r *http.Request, a apiActor) {
	if !s.upLimit.allow("user:" + strconv.FormatInt(a.User.ID, 10)) {
		apiError(w, http.StatusTooManyRequests, "too many uploads in a short time, wait a minute")
		return
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		apiError(w, http.StatusRequestEntityTooLarge, "send one image as multipart field \"file\", at most 5 MB")
		return
	}
	fh := r.MultipartForm.File["file"]
	if len(fh) != 1 {
		apiError(w, http.StatusBadRequest, "send one image as multipart field \"file\"")
		return
	}
	m, err := s.saveUpload(r, fh[0].Filename, fh[0].Size, func() (io.ReadCloser, error) { return fh[0].Open() }, r.FormValue("alt"), a.actor())
	if err != nil {
		apiError(w, http.StatusUnprocessableEntity, fh[0].Filename+" "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": m.ID, "url": "/media/" + m.Name, "width": m.Width, "height": m.Height, "alt": m.Alt,
		"markdown": "![" + m.Alt + "](/media/" + m.Name + ")",
	})
}
