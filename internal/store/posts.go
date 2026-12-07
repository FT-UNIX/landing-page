package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Post is a blog post as stored (its live version).
type Post struct {
	ID        int64
	Slug      string
	Title     string
	Summary   string
	Body      string
	CoverID   int64 // 0: none
	AuthorID  int64
	Author    string // login
	PublishAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time
	DeletedBy string
	Tags      []string
	HasDraft  bool // a draft copy with pending edits exists
}

// Status is "draft", "scheduled" or "published" at time now.
func (p *Post) Status(now time.Time) string {
	switch {
	case p.PublishAt == nil:
		return "draft"
	case p.PublishAt.After(now):
		return "scheduled"
	default:
		return "published"
	}
}

// Content is what an editor changes: the fields of a post or of its draft copy.
type Content struct {
	Slug    string
	Title   string
	Summary string
	Body    string
	CoverID int64
	Tags    []string
}

// Errors the editor shows to the person.
var (
	ErrSlugTaken   = errors.New("that slug is already used by another post")
	ErrSlugInvalid = errors.New("a slug uses only a to z, 0 to 9 and hyphens, at most 80 characters")
	ErrNoTitle     = errors.New("a post needs a title")
	ErrNotDraft    = errors.New("only drafts can be changed this way")
)

var slugRE = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// ValidSlug reports whether s can be a slug.
func ValidSlug(s string) bool { return len(s) <= 80 && slugRE.MatchString(s) }

// Slugify turns a title into a slug: lower case ASCII letters and digits joined by hyphens.
// Accents are dropped ("Introdução" becomes "introducao").
func Slugify(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range norm.NFD.String(strings.ToLower(title)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue // a combining accent
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		default:
			dash = true
		}
		if b.Len() >= 80 {
			break
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 80 {
		s = strings.Trim(s[:80], "-")
	}
	if s == "" {
		s = "post"
	}
	return s
}

var tagRE = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// CleanTags normalises a tag list: each tag is slugified, duplicates and empties dropped,
// at most 10 tags, sorted.
func CleanTags(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range in {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		t = Slugify(t)
		if len(t) > 32 || !tagRE.MatchString(t) || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

// ParseTags splits a comma-separated list.
func ParseTags(s string) []string { return CleanTags(strings.Split(s, ",")) }

func (c *Content) clean() error {
	c.Title = strings.TrimSpace(strings.Join(strings.Fields(c.Title), " ")) // one line, even from a textarea
	c.Summary = strings.TrimSpace(c.Summary)
	c.Slug = strings.TrimSpace(c.Slug)
	if c.Title == "" {
		return ErrNoTitle
	}
	if len(c.Title) > 200 || len(c.Summary) > 500 || len(c.Body) > 200_000 {
		return errors.New("title, summary or body is too long")
	}
	if c.Slug == "" {
		c.Slug = Slugify(c.Title)
	}
	if !ValidSlug(c.Slug) {
		return ErrSlugInvalid
	}
	c.Tags = CleanTags(c.Tags)
	return nil
}

const postCols = `p.id, p.slug, p.title, p.summary, p.body, COALESCE(p.cover_media_id, 0), p.author_id, u.login,
	p.publish_at, p.created_at, p.updated_at, p.deleted_at, COALESCE(d.login, ''),
	EXISTS (SELECT 1 FROM post_drafts pd WHERE pd.post_id = p.id)`
const postFrom = ` FROM posts p JOIN users u ON u.id = p.author_id LEFT JOIN users d ON d.id = p.deleted_by `

type scanner interface{ Scan(...any) error }

func scanPost(r scanner) (*Post, error) {
	var p Post
	var pub, del sql.NullInt64
	var created, updated int64
	if err := r.Scan(&p.ID, &p.Slug, &p.Title, &p.Summary, &p.Body, &p.CoverID, &p.AuthorID, &p.Author,
		&pub, &created, &updated, &del, &p.DeletedBy, &p.HasDraft); err != nil {
		return nil, err
	}
	p.CreatedAt, p.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	if pub.Valid {
		t := time.Unix(pub.Int64, 0)
		p.PublishAt = &t
	}
	if del.Valid {
		t := time.Unix(del.Int64, 0)
		p.DeletedAt = &t
	}
	return &p, nil
}

func (s *Store) queryPosts(ctx context.Context, q string, args ...any) ([]*Post, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Post
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, s.loadTags(ctx, out)
}

func (s *Store) loadTags(ctx context.Context, posts []*Post) error {
	for _, p := range posts {
		rows, err := s.db.QueryContext(ctx, `SELECT tag FROM post_tags WHERE post_id = ? ORDER BY tag`, p.ID)
		if err != nil {
			return err
		}
		p.Tags = nil
		for rows.Next() {
			var t string
			if err := rows.Scan(&t); err != nil {
				rows.Close()
				return err
			}
			p.Tags = append(p.Tags, t)
		}
		rows.Close()
	}
	return nil
}

// slugTaken reports whether another post uses slug, live or in its draft copy.
func slugTaken(ctx context.Context, tx *sql.Tx, slug string, except int64) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM posts WHERE slug = ? AND id != ?) +
		(SELECT COUNT(*) FROM post_drafts WHERE slug = ? AND post_id != ?)`, slug, except, slug, except).Scan(&n)
	return n > 0, err
}

// SlugTaken reports whether another post (not except) uses slug.
func (s *Store) SlugTaken(ctx context.Context, slug string, except int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	return slugTaken(ctx, tx, slug, except)
}

func setTags(ctx context.Context, tx *sql.Tx, id int64, tags []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM post_tags WHERE post_id = ?`, id); err != nil {
		return err
	}
	for _, t := range tags {
		if _, err := tx.ExecContext(ctx, `INSERT INTO post_tags (post_id, tag) VALUES (?, ?)`, id, t); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) inTx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// CreatePost makes a new draft. A slug that is taken gets a number added (-2, -3...).
func (s *Store) CreatePost(ctx context.Context, author int64, c Content) (int64, error) {
	if err := c.clean(); err != nil {
		return 0, err
	}
	var id int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		base := c.Slug
		for i := 2; ; i++ {
			taken, err := slugTaken(ctx, tx, c.Slug, 0)
			if err != nil {
				return err
			}
			if !taken {
				break
			}
			if i > 100 {
				return ErrSlugTaken
			}
			c.Slug = fmt.Sprintf("%s-%d", strings.TrimRight(base[:min(len(base), 76)], "-"), i)
		}
		now := s.now()
		res, err := tx.ExecContext(ctx, `INSERT INTO posts (slug, title, summary, body, cover_media_id, author_id,
			created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			c.Slug, c.Title, c.Summary, c.Body, nullID(c.CoverID), author, now, now)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM slug_redirects WHERE old_slug = ?`, c.Slug); err != nil {
			return err
		}
		return setTags(ctx, tx, id, c.Tags)
	})
	return id, err
}

// GetPost returns a post by id, trashed ones included.
func (s *Store) GetPost(ctx context.Context, id int64) (*Post, error) {
	ps, err := s.queryPosts(ctx, `SELECT `+postCols+postFrom+`WHERE p.id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(ps) == 0 {
		return nil, ErrNotFound
	}
	return ps[0], nil
}

// EditorContent returns what the editor should show: the draft copy if one exists, otherwise
// the post itself.
func (s *Store) EditorContent(ctx context.Context, p *Post) (Content, error) {
	c := Content{Slug: p.Slug, Title: p.Title, Summary: p.Summary, Body: p.Body, CoverID: p.CoverID, Tags: p.Tags}
	if !p.HasDraft {
		return c, nil
	}
	var tags string
	var cover sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT slug, title, summary, body, cover_media_id, tags FROM post_drafts
		WHERE post_id = ?`, p.ID).Scan(&c.Slug, &c.Title, &c.Summary, &c.Body, &cover, &tags)
	if err != nil {
		return c, err
	}
	c.CoverID = cover.Int64
	c.Tags = ParseTags(tags)
	return c, nil
}

// SavePost stores edits. A draft without a draft copy is changed in place. A scheduled or
// published post (or any post that already has a draft copy) gets its edits in the draft
// copy, so nothing reaches the public site before "Update".
func (s *Store) SavePost(ctx context.Context, id, by int64, c Content) error {
	if err := c.clean(); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var pub sql.NullInt64
		var del sql.NullInt64
		var hasDraft bool
		err := tx.QueryRowContext(ctx, `SELECT publish_at, deleted_at,
			EXISTS (SELECT 1 FROM post_drafts WHERE post_id = posts.id) FROM posts WHERE id = ?`, id).Scan(&pub, &del, &hasDraft)
		if errors.Is(err, sql.ErrNoRows) || del.Valid {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		taken, err := slugTaken(ctx, tx, c.Slug, id)
		if err != nil {
			return err
		}
		if taken {
			return ErrSlugTaken
		}
		now := s.now()
		if !pub.Valid && !hasDraft {
			if _, err := tx.ExecContext(ctx, `UPDATE posts SET slug = ?, title = ?, summary = ?, body = ?,
				cover_media_id = ?, updated_at = ? WHERE id = ?`,
				c.Slug, c.Title, c.Summary, c.Body, nullID(c.CoverID), now, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM slug_redirects WHERE old_slug = ?`, c.Slug); err != nil {
				return err
			}
			return setTags(ctx, tx, id, c.Tags)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO post_drafts (post_id, slug, title, summary, body, cover_media_id,
			tags, updated_at, updated_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(post_id) DO UPDATE SET slug = excluded.slug, title = excluded.title,
			summary = excluded.summary, body = excluded.body, cover_media_id = excluded.cover_media_id,
			tags = excluded.tags, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			id, c.Slug, c.Title, c.Summary, c.Body, nullID(c.CoverID), strings.Join(c.Tags, ","), now, by)
		return err
	})
}

// applyDraft copies the draft copy (if any) onto the post. When the post was public and the
// slug changes, the old slug keeps redirecting.
func (s *Store) applyDraft(ctx context.Context, tx *sql.Tx, id int64) error {
	var c Content
	var tags string
	var cover sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT slug, title, summary, body, cover_media_id, tags FROM post_drafts
		WHERE post_id = ?`, id).Scan(&c.Slug, &c.Title, &c.Summary, &c.Body, &cover, &tags)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var oldSlug string
	var pub sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT slug, publish_at FROM posts WHERE id = ?`, id).Scan(&oldSlug, &pub); err != nil {
		return err
	}
	taken, err := slugTaken(ctx, tx, c.Slug, id)
	if err != nil {
		return err
	}
	if taken {
		return ErrSlugTaken
	}
	if oldSlug != c.Slug && pub.Valid && pub.Int64 <= s.now() {
		if _, err := tx.ExecContext(ctx, `INSERT INTO slug_redirects (old_slug, post_id) VALUES (?, ?)
			ON CONFLICT(old_slug) DO UPDATE SET post_id = excluded.post_id`, oldSlug, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM slug_redirects WHERE old_slug = ?`, c.Slug); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE posts SET slug = ?, title = ?, summary = ?, body = ?,
		cover_media_id = ?, updated_at = ? WHERE id = ?`,
		c.Slug, c.Title, c.Summary, c.Body, cover, s.now(), id); err != nil {
		return err
	}
	if err := setTags(ctx, tx, id, ParseTags(tags)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM post_drafts WHERE post_id = ?`, id)
	return err
}

// ApplyDraft is "Update": the draft copy goes live.
func (s *Store) ApplyDraft(ctx context.Context, id int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.mustLive(ctx, tx, id); err != nil {
			return err
		}
		return s.applyDraft(ctx, tx, id)
	})
}

// DiscardDraft drops the draft copy.
func (s *Store) DiscardDraft(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM post_drafts WHERE post_id = ?`, id)
	return err
}

func (s *Store) mustLive(ctx context.Context, tx *sql.Tx, id int64) error {
	var del sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT deleted_at FROM posts WHERE id = ?`, id).Scan(&del)
	if errors.Is(err, sql.ErrNoRows) || del.Valid {
		return ErrNotFound
	}
	return err
}

// Publish sets when the post becomes public (now plus a delay, or a scheduled time). Pending
// edits in the draft copy are applied first.
func (s *Store) Publish(ctx context.Context, id int64, at time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.mustLive(ctx, tx, id); err != nil {
			return err
		}
		if err := s.applyDraft(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE posts SET publish_at = ?, updated_at = ? WHERE id = ?`, at.Unix(), s.now(), id)
		return err
	})
}

// Unpublish takes a post back to draft. It also serves as "undo" during the publish delay and
// as "unschedule".
func (s *Store) Unpublish(ctx context.Context, id int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.mustLive(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE posts SET publish_at = NULL, updated_at = ? WHERE id = ?`, s.now(), id)
		return err
	})
}

// Trash moves a post to the trash. It leaves the public site at once.
func (s *Store) Trash(ctx context.Context, id, by int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE posts SET deleted_at = ?, deleted_by = ? WHERE id = ? AND deleted_at IS NULL`,
		s.now(), by, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Restore takes a post out of the trash, as it was.
func (s *Store) Restore(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE posts SET deleted_at = NULL, deleted_by = NULL WHERE id = ? AND deleted_at IS NOT NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Counts per status for the dashboard filter.
type Counts struct{ All, Draft, Scheduled, Published, Trash int }

// AdminList returns posts not in the trash, newest change first, filtered by status ("" for
// all) and by a title search.
func (s *Store) AdminList(ctx context.Context, status, q string) ([]*Post, Counts, error) {
	now := s.now()
	var cnt Counts
	err := s.db.QueryRowContext(ctx, `SELECT
		COUNT(*) FILTER (WHERE deleted_at IS NULL),
		COUNT(*) FILTER (WHERE deleted_at IS NULL AND publish_at IS NULL),
		COUNT(*) FILTER (WHERE deleted_at IS NULL AND publish_at > ?),
		COUNT(*) FILTER (WHERE deleted_at IS NULL AND publish_at <= ?),
		COUNT(*) FILTER (WHERE deleted_at IS NOT NULL) FROM posts`, now, now).
		Scan(&cnt.All, &cnt.Draft, &cnt.Scheduled, &cnt.Published, &cnt.Trash)
	if err != nil {
		return nil, cnt, err
	}
	where := `WHERE p.deleted_at IS NULL`
	var args []any
	switch status {
	case "draft":
		where += ` AND p.publish_at IS NULL`
	case "scheduled":
		where += ` AND p.publish_at > ?`
		args = append(args, now)
	case "published":
		where += ` AND p.publish_at <= ?`
		args = append(args, now)
	}
	if q = strings.TrimSpace(q); q != "" {
		where += ` AND p.title LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeEscape(q)+"%")
	}
	ps, err := s.queryPosts(ctx, `SELECT `+postCols+postFrom+where+` ORDER BY p.updated_at DESC, p.id DESC`, args...)
	return ps, cnt, err
}

// Trashed returns the posts in the trash, most recently deleted first.
func (s *Store) Trashed(ctx context.Context) ([]*Post, error) {
	return s.queryPosts(ctx, `SELECT `+postCols+postFrom+`WHERE p.deleted_at IS NOT NULL ORDER BY p.deleted_at DESC`)
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

const publicWhere = ` p.deleted_at IS NULL AND p.publish_at IS NOT NULL AND p.publish_at <= ? `

// PublicList returns one page of public posts, newest first, optionally with a tag, and the
// total count.
func (s *Store) PublicList(ctx context.Context, tag string, offset, limit int) ([]*Post, int, error) {
	now := s.now()
	where := `WHERE` + publicWhere
	args := []any{now}
	if tag != "" {
		where += ` AND EXISTS (SELECT 1 FROM post_tags t WHERE t.post_id = p.id AND t.tag = ?)`
		args = append(args, tag)
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM posts p `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	ps, err := s.queryPosts(ctx, `SELECT `+postCols+postFrom+where+` ORDER BY p.publish_at DESC, p.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...)
	return ps, total, err
}

// PublicBySlug returns a public post. If slug is an old slug of a public post, it returns
// ErrNotFound and the current slug to redirect to.
func (s *Store) PublicBySlug(ctx context.Context, slug string) (*Post, string, error) {
	ps, err := s.queryPosts(ctx, `SELECT `+postCols+postFrom+`WHERE p.slug = ? AND`+publicWhere, slug, s.now())
	if err != nil {
		return nil, "", err
	}
	if len(ps) == 1 {
		return ps[0], "", nil
	}
	var to string
	err = s.db.QueryRowContext(ctx, `SELECT p.slug FROM slug_redirects r JOIN posts p ON p.id = r.post_id
		WHERE r.old_slug = ? AND`+publicWhere, slug, s.now()).Scan(&to)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, "", err
	}
	return nil, to, ErrNotFound
}

// Neighbours returns the public posts just older and just newer than p (nil when none).
func (s *Store) Neighbours(ctx context.Context, p *Post) (older, newer *Post, err error) {
	if p.PublishAt == nil {
		return nil, nil, nil
	}
	at, now := p.PublishAt.Unix(), s.now()
	o, err := s.queryPosts(ctx, `SELECT `+postCols+postFrom+`WHERE`+publicWhere+
		` AND (p.publish_at < ? OR (p.publish_at = ? AND p.id < ?)) ORDER BY p.publish_at DESC, p.id DESC LIMIT 1`, now, at, at, p.ID)
	if err != nil {
		return nil, nil, err
	}
	n, err := s.queryPosts(ctx, `SELECT `+postCols+postFrom+`WHERE`+publicWhere+
		` AND (p.publish_at > ? OR (p.publish_at = ? AND p.id > ?)) ORDER BY p.publish_at ASC, p.id ASC LIMIT 1`, now, at, at, p.ID)
	if err != nil {
		return nil, nil, err
	}
	if len(o) == 1 {
		older = o[0]
	}
	if len(n) == 1 {
		newer = n[0]
	}
	return older, newer, nil
}

// PublicTags returns the tags used by public posts.
func (s *Store) PublicTags(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.tag FROM post_tags t JOIN posts p ON p.id = t.post_id
		WHERE`+publicWhere+`ORDER BY t.tag`, s.now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
