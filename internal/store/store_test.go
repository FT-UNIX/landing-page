package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	return s, &now
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"What is ricing, anyway?":  "what-is-ricing-anyway",
		"  Introdução ao Shell  ":  "introducao-ao-shell",
		"!!!":                      "post",
		"Dotfiles 101: git & stow": "dotfiles-101-git-stow",
	} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
	long := Slugify("a very long title that keeps going and going and going and going and going on and on forever")
	if len(long) > 80 || !ValidSlug(long) {
		t.Errorf("long slug %q (%d)", long, len(long))
	}
}

func TestSlugUniqueness(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	u, _ := s.UpsertUser(ctx, "1", "mju-ferr", true)
	a, err := s.CreatePost(ctx, u.ID, Content{Title: "Hello"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreatePost(ctx, u.ID, Content{Title: "Hello"})
	if err != nil {
		t.Fatal(err)
	}
	pb, _ := s.GetPost(ctx, b)
	if pb.Slug != "hello-2" {
		t.Fatalf("second slug = %q, want hello-2", pb.Slug)
	}
	if err := s.SavePost(ctx, b, u.ID, Content{Title: "x", Slug: "hello"}); !errors.Is(err, ErrSlugTaken) {
		t.Fatalf("taking a used slug: %v", err)
	}
	if err := s.SavePost(ctx, a, u.ID, Content{Title: "x", Slug: "Bad Slug"}); !errors.Is(err, ErrSlugInvalid) {
		t.Fatalf("invalid slug: %v", err)
	}
}

func TestLifecycle(t *testing.T) {
	s, now := open(t)
	ctx := context.Background()
	u, _ := s.UpsertUser(ctx, "1", "mju-ferr", true)
	id, err := s.CreatePost(ctx, u.ID, Content{Title: "First", Body: "v1", Tags: []string{"Ricing", "ricing", "meetup"}})
	if err != nil {
		t.Fatal(err)
	}
	public := func() int { _, n, _ := s.PublicList(ctx, "", 0, 10); return n }
	if public() != 0 {
		t.Fatal("draft is public")
	}
	// Publish 10 s ahead: not public until then.
	if err := s.Publish(ctx, id, now.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if public() != 0 {
		t.Fatal("public during the undo window")
	}
	*now = now.Add(11 * time.Second)
	if public() != 1 {
		t.Fatal("not public after the window")
	}
	p, _ := s.GetPost(ctx, id)
	if got := p.Tags; len(got) != 2 || got[0] != "meetup" || got[1] != "ricing" {
		t.Fatalf("tags = %v", got)
	}
	// Editing a published post goes to the draft copy.
	if err := s.SavePost(ctx, id, u.ID, Content{Title: "First", Slug: "renamed", Body: "v2"}); err != nil {
		t.Fatal(err)
	}
	live, _, err := s.PublicBySlug(ctx, "first")
	if err != nil || live.Body != "v1" {
		t.Fatalf("live changed before Update: %v %+v", err, live)
	}
	p, _ = s.GetPost(ctx, id)
	c, _ := s.EditorContent(ctx, p)
	if !p.HasDraft || c.Body != "v2" {
		t.Fatal("editor does not show the draft copy")
	}
	if err := s.ApplyDraft(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, to, err := s.PublicBySlug(ctx, "first"); !errors.Is(err, ErrNotFound) || to != "renamed" {
		t.Fatalf("old slug should redirect to renamed, got %q %v", to, err)
	}
	// Trash and restore.
	if err := s.Trash(ctx, id, u.ID); err != nil {
		t.Fatal(err)
	}
	if public() != 0 {
		t.Fatal("trashed post is public")
	}
	if err := s.SavePost(ctx, id, u.ID, Content{Title: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatal("trashed post editable")
	}
	if err := s.Restore(ctx, id); err != nil || public() != 1 {
		t.Fatal("restore failed")
	}
	// Purge after 30 days in the trash.
	s.Trash(ctx, id, u.ID)
	*now = now.Add(31 * 24 * time.Hour)
	if n, err := s.Cleanup(ctx); err != nil || n != 1 {
		t.Fatalf("cleanup purged %d, %v", n, err)
	}
}

func TestTokens(t *testing.T) {
	s, now := open(t)
	ctx := context.Background()
	u, _ := s.UpsertUser(ctx, "1", "mju-ferr", true)
	id, err := s.AddToken(ctx, u.ID, "socials", "secret-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.UseToken(ctx, "secret-1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.UseToken(ctx, "wrong"); err == nil {
		t.Fatal("wrong token accepted")
	}
	*now = now.Add(TokenAdminWindow + time.Hour)
	if _, _, err := s.UseToken(ctx, "secret-1"); err == nil {
		t.Fatal("token works long after the owner's last admin sign-in")
	}
	s.UpsertUser(ctx, "1", "mju-ferr", true) // signs in again
	if _, _, err := s.UseToken(ctx, "secret-1"); err != nil {
		t.Fatal("token should work again after an admin sign-in")
	}
	s.UpsertUser(ctx, "1", "mju-ferr", false) // lost the role
	if _, _, err := s.UseToken(ctx, "secret-1"); err == nil {
		t.Fatal("token works for a non-admin")
	}
	s.UpsertUser(ctx, "1", "mju-ferr", true)
	s.RevokeToken(ctx, id)
	if _, _, err := s.UseToken(ctx, "secret-1"); err == nil {
		t.Fatal("revoked token works")
	}
}

func TestTitleIsOneLine(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	u, _ := s.UpsertUser(ctx, "1", "mju-ferr", true)
	id, err := s.CreatePost(ctx, u.ID, Content{Title: "  Virtual Clubroom 1.3:\r\na new look\n"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.GetPost(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Virtual Clubroom 1.3: a new look" {
		t.Errorf("title %q", p.Title)
	}
}
