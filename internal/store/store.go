// Package store is the site's SQLite database: users, sessions, posts and their tags, draft
// copies of published posts, old slugs, media, API tokens, settings and the audit log.
// Times are Unix seconds (UTC).
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// ErrNotFound means the row does not exist (or is in the trash where that matters).
var ErrNotFound = errors.New("not found")

// Store wraps the database.
type Store struct {
	db  *sql.DB
	Now func() time.Time // replaceable in tests
}

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY,
	sub TEXT NOT NULL UNIQUE,          -- the Clubroom's account id
	login TEXT NOT NULL,               -- shown as the author
	is_admin INTEGER NOT NULL DEFAULT 0, -- as of admin_checked_at
	admin_checked_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	id_hash TEXT PRIMARY KEY,          -- SHA-256 of the cookie value
	user_id INTEGER NOT NULL REFERENCES users(id),
	csrf TEXT NOT NULL,
	is_admin INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS login_pending (
	state TEXT PRIMARY KEY,
	nonce TEXT NOT NULL,
	verifier TEXT NOT NULL,
	browser_hash TEXT NOT NULL,        -- SHA-256 of the pending cookie
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS posts (
	id INTEGER PRIMARY KEY,
	slug TEXT NOT NULL UNIQUE,
	title TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	cover_media_id INTEGER REFERENCES media(id),
	author_id INTEGER NOT NULL REFERENCES users(id),
	publish_at INTEGER,                -- NULL: draft. In the future: scheduled. Past: published.
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER,                -- in the trash since
	deleted_by INTEGER REFERENCES users(id)
);
CREATE INDEX IF NOT EXISTS posts_public ON posts(deleted_at, publish_at);
CREATE TABLE IF NOT EXISTS post_tags (
	post_id INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
	tag TEXT NOT NULL,
	PRIMARY KEY (post_id, tag)
);
CREATE INDEX IF NOT EXISTS post_tags_tag ON post_tags(tag);
-- Pending edits to a published or scheduled post. They go live with "Update".
CREATE TABLE IF NOT EXISTS post_drafts (
	post_id INTEGER PRIMARY KEY REFERENCES posts(id) ON DELETE CASCADE,
	slug TEXT NOT NULL,
	title TEXT NOT NULL,
	summary TEXT NOT NULL,
	body TEXT NOT NULL,
	cover_media_id INTEGER,
	tags TEXT NOT NULL,                -- comma separated
	updated_at INTEGER NOT NULL,
	updated_by INTEGER NOT NULL REFERENCES users(id)
);
-- Old slugs of posts that were public, so old links redirect.
CREATE TABLE IF NOT EXISTS slug_redirects (
	old_slug TEXT PRIMARY KEY,
	post_id INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS media (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,         -- the stored file name, random
	orig_name TEXT NOT NULL,
	mime TEXT NOT NULL,
	size INTEGER NOT NULL,
	width INTEGER NOT NULL,
	height INTEGER NOT NULL,
	alt TEXT NOT NULL DEFAULT '',
	uploaded_by INTEGER NOT NULL REFERENCES users(id),
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS api_tokens (
	id INTEGER PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id),
	name TEXT NOT NULL,
	hash TEXT NOT NULL UNIQUE,         -- SHA-256 of the token
	created_at INTEGER NOT NULL,
	last_used_at INTEGER,
	revoked_at INTEGER
);
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS audit (
	id INTEGER PRIMARY KEY,
	at INTEGER NOT NULL,
	user_id INTEGER REFERENCES users(id),
	token_id INTEGER REFERENCES api_tokens(id),
	action TEXT NOT NULL,
	target TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT ''
);
`

// Open opens (and creates or migrates) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite3", "file:"+path+"?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite writes one at a time; one connection keeps it simple
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &Store{db: db, Now: time.Now}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) now() int64 { return s.Now().Unix() }

// Hash is the hex SHA-256 used for every secret we store (session ids, tokens).
func Hash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// ---- users and sessions ----

// User is a person who signed in.
type User struct {
	ID    int64
	Sub   string
	Login string
}

// UpsertUser records a sign-in and the admin decision taken from its claims.
func (s *Store) UpsertUser(ctx context.Context, sub, login string, admin bool) (User, error) {
	now := s.now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO users (sub, login, is_admin, admin_checked_at, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(sub) DO UPDATE SET login = excluded.login, is_admin = excluded.is_admin,
		admin_checked_at = excluded.admin_checked_at`, sub, login, b2i(admin), now, now)
	if err != nil {
		return User{}, err
	}
	u := User{Sub: sub, Login: login}
	err = s.db.QueryRowContext(ctx, `SELECT id FROM users WHERE sub = ?`, sub).Scan(&u.ID)
	return u, err
}

// Session is a signed-in browser.
type Session struct {
	User    User
	CSRF    string
	IsAdmin bool
	Expires time.Time
}

// CreateSession stores a session for the cookie value id.
func (s *Store) CreateSession(ctx context.Context, id string, userID int64, csrf string, admin bool, ttl time.Duration) error {
	now := s.now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (id_hash, user_id, csrf, is_admin, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`, Hash(id), userID, csrf, b2i(admin), now, now+int64(ttl/time.Second))
	return err
}

// GetSession returns the live session for the cookie value id.
func (s *Store) GetSession(ctx context.Context, id string) (*Session, error) {
	var ss Session
	var admin int
	var exp int64
	err := s.db.QueryRowContext(ctx, `SELECT u.id, u.sub, u.login, s.csrf, s.is_admin, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.id_hash = ? AND s.expires_at > ?`,
		Hash(id), s.now()).Scan(&ss.User.ID, &ss.User.Sub, &ss.User.Login, &ss.CSRF, &admin, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	ss.IsAdmin, ss.Expires = admin == 1, time.Unix(exp, 0)
	return &ss, nil
}

// DeleteSession ends a session.
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id_hash = ?`, Hash(id))
	return err
}

// SavePending keeps a sign-in in progress.
func (s *Store) SavePending(ctx context.Context, state, nonce, verifier, browser string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO login_pending (state, nonce, verifier, browser_hash, created_at)
		VALUES (?, ?, ?, ?, ?)`, state, nonce, verifier, Hash(browser), s.now())
	return err
}

// TakePending returns and deletes a sign-in in progress. It must come from the same browser
// and be at most 10 minutes old.
func (s *Store) TakePending(ctx context.Context, state, browser string) (nonce, verifier string, created time.Time, err error) {
	var bh string
	var at int64
	err = s.db.QueryRowContext(ctx, `DELETE FROM login_pending WHERE state = ?
		RETURNING nonce, verifier, browser_hash, created_at`, state).Scan(&nonce, &verifier, &bh, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", time.Time{}, ErrNotFound
	}
	if err != nil {
		return "", "", time.Time{}, err
	}
	if bh != Hash(browser) || s.now()-at > 600 {
		return "", "", time.Time{}, ErrNotFound
	}
	return nonce, verifier, time.Unix(at, 0), nil
}

// Cleanup removes expired sessions, stale sign-ins and posts that have been in the trash for
// more than 30 days (with their media references kept). It returns how many posts were purged.
func (s *Store) Cleanup(ctx context.Context) (int64, error) {
	now := s.now()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now); err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM login_pending WHERE created_at < ?`, now-600); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM posts WHERE deleted_at IS NOT NULL AND deleted_at < ?`,
		now-TrashDays*86400)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// TrashDays is how long a deleted post can be restored.
const TrashDays = 30

// ---- settings ----

// Setting returns a setting, or "" when unset.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting stores a setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// ---- audit ----

// Actor is who did something: a signed-in user, or a user's API token.
type Actor struct {
	UserID  int64
	TokenID int64 // 0 when not through a token
}

// Audit records an action. Failures are returned so callers can refuse to report success.
func (s *Store) Audit(ctx context.Context, a Actor, action, target, detail string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit (at, user_id, token_id, action, target, detail)
		VALUES (?, ?, ?, ?, ?, ?)`, s.now(), nullID(a.UserID), nullID(a.TokenID), action, target, detail)
	return err
}

// AuditEntry is one line of the audit log.
type AuditEntry struct {
	At     time.Time
	Login  string
	Token  string
	Action string
	Target string
	Detail string
}

// AuditLog returns entries newest first, filtered by who: "" for everyone, "tokens" for
// anything done through an API token, or a login. It fetches one more than limit so the caller
// knows whether an older page exists.
func (s *Store) AuditLog(ctx context.Context, who string, offset, limit int) ([]AuditEntry, error) {
	where, args := "", []any{}
	switch who {
	case "":
	case "tokens":
		where = "WHERE a.token_id IS NOT NULL"
	default:
		where = "WHERE u.login = ? AND a.token_id IS NULL"
		args = append(args, who)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.at, COALESCE(u.login, ''), COALESCE(t.name, ''), a.action, a.target, a.detail
		FROM audit a LEFT JOIN users u ON u.id = a.user_id LEFT JOIN api_tokens t ON t.id = a.token_id `+where+`
		ORDER BY a.id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&at, &e.Login, &e.Token, &e.Action, &e.Target, &e.Detail); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0)
		out = append(out, e)
	}
	return out, rows.Err()
}

// AuditPeople returns the logins that appear in the audit log, for the filter.
func (s *Store) AuditPeople(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT u.login FROM audit a JOIN users u ON u.id = a.user_id ORDER BY u.login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}
