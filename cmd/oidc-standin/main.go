// Command oidc-standin runs the test identity provider locally, standing in for Virtual
// Clubroom until its club-role sign-in ships. TESTS AND LOCAL DEVELOPMENT ONLY: it approves
// everyone as one fixed user. It refuses to listen on anything but a loopback address.
//
//	oidc-standin -login mju-ferr -permissions CONTENT_MODERATE
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/FT-UNIX/landing-page/internal/standin"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8191", "loopback address to listen on")
	redirect := flag.String("redirect", "http://127.0.0.1:8080/auth/callback", "the site's callback URL")
	clientID := flag.String("client-id", "unix-club-website", "client id")
	secret := flag.String("secret", "local-test-secret", "client secret (a test value)")
	login := flag.String("login", "testuser", "username of the test user")
	club := flag.String("club", "unix-club", "club slug in the clubs claim")
	owner := flag.Bool("owner", false, "the test user owns the club")
	perms := flag.String("permissions", "CONTENT_MODERATE", "comma-separated club permissions (empty: a plain member)")
	flag.Parse()

	host, _, err := net.SplitHostPort(*listen)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		log.Fatalf("refusing to listen on %q: loopback addresses only", *listen)
	}
	permList := []any{}
	for _, p := range strings.Split(*perms, ",") {
		if p = strings.TrimSpace(p); p != "" {
			permList = append(permList, p)
		}
	}
	p := standin.New("http://"+*listen, *clientID, *secret, *redirect, standin.User{
		Subject: "standin-" + *login,
		Claims: map[string]any{
			"preferred_username": *login, "name": *login, "amr": []string{"pwd"},
			// Provisional shape, until Virtual Clubroom fixes its names (NOTES.md).
			"clubs": []any{map[string]any{"slug": *club, "owner": *owner, "permissions": permList, "roles": []any{"Member"}}},
		},
	})
	log.Printf("test identity provider at http://%s (issuer), user %q, permissions %v", *listen, *login, permList)
	hs := &http.Server{Addr: *listen, Handler: p.Handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(hs.ListenAndServe())
}
