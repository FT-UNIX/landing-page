package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Media is an uploaded image.
type Media struct {
	ID         int64
	Name       string // stored file name, served at /media/<Name>
	OrigName   string
	MIME       string
	Size       int64
	Width      int
	Height     int
	Alt        string
	UploadedBy string
	CreatedAt  time.Time
	UsedIn     int // posts (live or draft copy, not trashed) that reference it
}

// AddMedia records an uploaded file.
func (s *Store) AddMedia(ctx context.Context, m Media, by int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO media (name, orig_name, mime, size, width, height, alt, uploaded_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, m.Name, m.OrigName, m.MIME, m.Size, m.Width, m.Height, m.Alt, by, s.now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

const mediaCols = `m.id, m.name, m.orig_name, m.mime, m.size, m.width, m.height, m.alt, u.login, m.created_at,
	(SELECT COUNT(*) FROM posts p LEFT JOIN post_drafts d ON d.post_id = p.id WHERE p.deleted_at IS NULL AND (
		p.cover_media_id = m.id OR d.cover_media_id = m.id OR
		instr(p.body, '/media/' || m.name) > 0 OR instr(COALESCE(d.body, ''), '/media/' || m.name) > 0))`

func scanMedia(r scanner) (*Media, error) {
	var m Media
	var at int64
	if err := r.Scan(&m.ID, &m.Name, &m.OrigName, &m.MIME, &m.Size, &m.Width, &m.Height, &m.Alt, &m.UploadedBy, &at, &m.UsedIn); err != nil {
		return nil, err
	}
	m.CreatedAt = time.Unix(at, 0)
	return &m, nil
}

// ListMedia returns all media, newest first.
func (s *Store) ListMedia(ctx context.Context) ([]*Media, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+mediaCols+` FROM media m JOIN users u ON u.id = m.uploaded_by ORDER BY m.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Media
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetMedia returns one media item by id.
func (s *Store) GetMedia(ctx context.Context, id int64) (*Media, error) {
	m, err := scanMedia(s.db.QueryRowContext(ctx, `SELECT `+mediaCols+` FROM media m JOIN users u ON u.id = m.uploaded_by WHERE m.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// MediaByName returns one media item by stored name.
func (s *Store) MediaByName(ctx context.Context, name string) (*Media, error) {
	m, err := scanMedia(s.db.QueryRowContext(ctx, `SELECT `+mediaCols+` FROM media m JOIN users u ON u.id = m.uploaded_by WHERE m.name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// SetAlt changes the alt text.
func (s *Store) SetAlt(ctx context.Context, id int64, alt string) error {
	alt = strings.TrimSpace(alt)
	if len(alt) > 300 {
		return errors.New("alt text is too long (300 characters at most)")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE media SET alt = ? WHERE id = ?`, alt, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteMedia removes the record. The caller removes the file. Covers that point at it are
// cleared.
func (s *Store) DeleteMedia(ctx context.Context, id int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE posts SET cover_media_id = NULL WHERE cover_media_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE post_drafts SET cover_media_id = NULL WHERE cover_media_id = ?`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM media WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ---- API tokens ----

// Token is an API token as listed (never its secret).
type Token struct {
	ID       int64
	Name     string
	Owner    string
	Created  time.Time
	LastUsed *time.Time
	Revoked  *time.Time
}

// AddToken stores the hash of a new token.
func (s *Store) AddToken(ctx context.Context, userID int64, name, secret string) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 60 {
		return 0, errors.New("give the token a name, at most 60 characters")
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (user_id, name, hash, created_at) VALUES (?, ?, ?, ?)`,
		userID, name, Hash(secret), s.now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListTokens returns every token, newest first.
func (s *Store) ListTokens(ctx context.Context) ([]*Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.name, u.login, t.created_at, t.last_used_at, t.revoked_at
		FROM api_tokens t JOIN users u ON u.id = t.user_id ORDER BY t.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Token
	for rows.Next() {
		var t Token
		var c int64
		var lu, rv sql.NullInt64
		if err := rows.Scan(&t.ID, &t.Name, &t.Owner, &c, &lu, &rv); err != nil {
			return nil, err
		}
		t.Created = time.Unix(c, 0)
		if lu.Valid {
			x := time.Unix(lu.Int64, 0)
			t.LastUsed = &x
		}
		if rv.Valid {
			x := time.Unix(rv.Int64, 0)
			t.Revoked = &x
		}
		out = append(out, &t)
	}
	return out, rows.Err()
}

// RevokeToken stops a token from working, for good.
func (s *Store) RevokeToken(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, s.now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TokenAdminWindow is how long after its owner's last admin sign-in a token keeps working.
// The site only learns about roles at sign-in, so a person who lost the role stops being able
// to use their tokens after this, even if nobody revokes them.
const TokenAdminWindow = 30 * 24 * time.Hour

// UseToken checks a token and returns who it acts for. It works only if it is not revoked and
// its owner signed in as an admin within TokenAdminWindow.
func (s *Store) UseToken(ctx context.Context, secret string) (User, int64, error) {
	var u User
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT t.id, u.id, u.sub, u.login FROM api_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.hash = ? AND t.revoked_at IS NULL AND u.is_admin = 1 AND u.admin_checked_at > ?`,
		Hash(secret), s.Now().Add(-TokenAdminWindow).Unix()).Scan(&id, &u.ID, &u.Sub, &u.Login)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, 0, ErrNotFound
	}
	if err != nil {
		return User{}, 0, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, s.now(), id)
	return u, id, err
}
