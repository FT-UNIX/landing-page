// Command landing-page serves the UNIX Club website: the landing page, the blog with its
// feed, and the admin dashboard. Configuration comes from the environment (see README.md);
// secrets come from files, never from flags or the repository.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // Lisbon time without depending on the host's zone files

	"github.com/FT-UNIX/landing-page/internal/oidc"
	"github.com/FT-UNIX/landing-page/internal/store"
	"github.com/FT-UNIX/landing-page/internal/web"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// githubName matches a GitHub username: letters, digits and single hyphens, up to 39 characters.
var githubName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9]|-[A-Za-z0-9]){0,38}$`)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	listen := env("UNIXCLUB_LISTEN", "127.0.0.1:8080")
	origin := env("UNIXCLUB_ORIGIN", "http://"+listen)
	data := env("UNIXCLUB_DATA", "data")
	if err := os.MkdirAll(filepath.Join(data, "media"), 0o750); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(data, "site.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	cfg := web.Config{
		Origin:          origin,
		Store:           st,
		MediaDir:        filepath.Join(data, "media"),
		BrandDir:        env("UNIXCLUB_BRAND_DIR", "brand"),
		BlogOrigin:      os.Getenv("UNIXCLUB_BLOG_ORIGIN"),
		UCOSRepo:        os.Getenv("UNIXCLUB_UCOS_REPO"),
		UCOSDemo:        os.Getenv("UNIXCLUB_UCOS_DEMO"),
		ClubSlug:        env("UNIXCLUB_CLUB_SLUG", "unix-club"),
		AdminPermission: env("UNIXCLUB_ADMIN_PERMISSION", "CONTENT_MODERATE"),
		ClubsClaim:      env("UNIXCLUB_CLUBS_CLAIM", "clubs"),
		InsecureCookies: os.Getenv("UNIXCLUB_INSECURE_COOKIES") == "1",
		ClientIPHeader:  os.Getenv("UNIXCLUB_CLIENT_IP_HEADER"),
		Log:             log,
	}
	if !strings.HasPrefix(origin, "https://") && !cfg.InsecureCookies {
		return errors.New("UNIXCLUB_ORIGIN is not https: set UNIXCLUB_INSECURE_COOKIES=1 for local http")
	}

	if b := cfg.BlogOrigin; b != "" {
		if p, err := url.Parse(b); err != nil || p.Host == "" || p.Path != "" && p.Path != "/" || (p.Scheme != "https" && !cfg.InsecureCookies) {
			return fmt.Errorf("UNIXCLUB_BLOG_ORIGIN must be an https URL with no path, e.g. https://blog.ft-unix.club")
		}
	}
	for name, u := range map[string]string{"UNIXCLUB_UCOS_REPO": cfg.UCOSRepo, "UNIXCLUB_UCOS_DEMO": cfg.UCOSDemo} {
		if p, err := url.Parse(u); u != "" && (err != nil || p.Scheme != "https" || p.Host == "") {
			return fmt.Errorf("%s must be an https URL", name)
		}
	}
	// "rucosta=ghuser,mju-ferr=ghuser": intra login to GitHub username, for the join steps.
	cfg.ContactGitHub = map[string]string{}
	for _, pair := range strings.FieldsFunc(os.Getenv("UNIXCLUB_CONTACT_GITHUB"), func(r rune) bool { return r == ',' || r == ' ' }) {
		login, gh, ok := strings.Cut(pair, "=")
		if !ok || !githubName.MatchString(gh) {
			return fmt.Errorf("UNIXCLUB_CONTACT_GITHUB: %q is not login=github-username", pair)
		}
		cfg.ContactGitHub[login] = gh
	}
	if issuer := os.Getenv("UNIXCLUB_ISSUER"); issuer != "" {
		secretFile := os.Getenv("UNIXCLUB_SECRET_FILE")
		if secretFile == "" {
			return errors.New("UNIXCLUB_SECRET_FILE is required with UNIXCLUB_ISSUER")
		}
		secret, err := os.ReadFile(secretFile)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		cfg.OIDC, err = oidc.Discover(ctx, oidc.Config{
			Issuer:       issuer,
			ClientID:     env("UNIXCLUB_CLIENT_ID", "unix-club-website"),
			ClientSecret: strings.TrimSpace(string(secret)),
			RedirectURL:  origin + "/auth/callback",
			Scopes:       strings.Fields(env("UNIXCLUB_SCOPES", "clubs:roles")),
		}, nil)
		cancel()
		if err != nil {
			return err
		}
		log.Info("sign-in enabled", "issuer", issuer)
	} else {
		log.Warn("UNIXCLUB_ISSUER not set: admin sign-in is off")
	}

	site, err := web.New(cfg)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              listen,
		Handler:           site,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { // expired sessions, stale sign-ins, and posts more than 30 days in the trash
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			if n, err := st.Cleanup(ctx); err != nil {
				log.Error("cleanup", "err", err)
			} else if n > 0 {
				log.Info("trash emptied", "posts", n)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Info("listening", "addr", listen, "origin", origin)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
