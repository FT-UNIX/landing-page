# UNIX Club website

The website of the UNIX Club, a student club at 42 Lisboa: the landing page, the blog with an
Atom feed, and an admin dashboard where the club's admins write and publish posts.

One Go program renders every page on the server and keeps its data in SQLite. Readers get plain
HTML and CSS; JavaScript is optional (theme switch, copy buttons, editor autosave). No trackers,
no third-party requests, self-hosted fonts.

Status: works locally against a test sign-in provider. Not deployed yet. Admin sign-in with
Virtual Clubroom works once the Clubroom deploys its club-role sign-in (see "Sign-in" below).

## Run it locally

Needs Go 1.26 and a C compiler (for SQLite).

```sh
make dev        # copies the brand files, builds, starts the test provider and the site
# open http://127.0.0.1:8080 and http://127.0.0.1:8080/admin/
```

`make dev` signs everyone in as `mju-ferr` with the `CONTENT_MODERATE` permission. To see the
"no admin access" screen, run `bin/oidc-standin -permissions ""` instead. The test provider
listens on loopback only and must never be exposed.

## Test

```sh
make test       # go vet and go test -race ./...
```

What the tests cover: posts create, edit, publish with the 10 s undo window, schedule,
unpublish, the draft copy of published posts, slug uniqueness and old-slug redirects, trash and
restore, the 30-day purge; every admin route returning 403 to signed-in people without the
admin permission (and to a club owner without it, and to an admin of another club), redirects
for signed-out visitors, CSRF and cross-origin refusals; Markdown sanitising (scripts, event
handlers, `javascript:` links, raw HTML, external images); uploads checked by content, SVG and
oversized files refused, metadata stripped from JPEG and WebP; the Atom feed; the drafts API
and its limits; security headers and the absence of inline scripts and styles.

## Configure

Environment variables. Secrets come from files.

| Variable | Default | What |
|---|---|---|
| `UNIXCLUB_LISTEN` | `127.0.0.1:8080` | address to listen on |
| `UNIXCLUB_ORIGIN` | `http://` + listen | public URL, e.g. `https://ft-unix.club` |
| `UNIXCLUB_DATA` | `data` | folder for `site.db` and `media/` (outside the code) |
| `UNIXCLUB_BRAND_DIR` | `brand` | the brand files, served at `/brand/` |
| `UNIXCLUB_UCOS_REPO` | (hidden) | UC.OS source code link on the landing page |
| `UNIXCLUB_UCOS_DEMO` | (hidden) | UC.OS live demo link ("Try it live") |
| `UNIXCLUB_CONTACT_GITHUB` | (no links) | contact persons' GitHub names: `rucosta=name,mju-ferr=name` |
| `UNIXCLUB_ISSUER` | (off) | Virtual Clubroom's OpenID Connect issuer URL |
| `UNIXCLUB_CLIENT_ID` | `unix-club-website` | this app's client id in the Clubroom |
| `UNIXCLUB_SECRET_FILE` | | file holding the client secret |
| `UNIXCLUB_SCOPES` | `clubs:roles` | extra scopes |
| `UNIXCLUB_CLUBS_CLAIM` | `clubs` | ID token claim listing club memberships |
| `UNIXCLUB_CLUB_SLUG` | `unix-club` | the club whose roles count |
| `UNIXCLUB_ADMIN_PERMISSION` | `CONTENT_MODERATE` | the permission that makes someone an admin |
| `UNIXCLUB_CLIENT_IP_HEADER` | (TCP peer) | e.g. `CF-Connecting-IP` behind Cloudflare Tunnel, for rate limits |
| `UNIXCLUB_INSECURE_COOKIES` | | `1` for local http only |

## Sign-in

Admins sign in with Virtual Clubroom (OpenID Connect, code flow with PKCE). The site stores no
passwords. Someone is an admin when their UNIX Club membership in the Clubroom lists the
`CONTENT_MODERATE` permission (`docs/DECISIONS.md` D-05). Roles are read at each sign-in;
sessions last 12 hours.

To set it up, a club owner registers the site in Virtual Clubroom under Settings › Your apps, as
a confidential app with the redirect URI `https://ft-unix.club/auth/callback`, then puts the
client secret in a file on the server. The site asks for the scope `clubs:roles`. Someone
who unticks it on the Clubroom's consent page signs in without admin access.

## The drafts API

For tools that write drafts (the club's socials workflow, scripts). An admin creates a token in
the dashboard under "api tokens"; it is shown once. Tokens can create, read and edit drafts and
upload images. They cannot publish, schedule, unpublish, delete, or change a scheduled or
published post. A token stops working when revoked, or when its owner has not signed in as an
admin for 30 days.

```sh
curl -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"title":"Meetup recap","summary":"What we did.","body":"Markdown here","tags":["meetup"]}' \
  https://ft-unix.club/api/v1/drafts
```

| Endpoint | What |
|---|---|
| `GET /api/v1/drafts` | list drafts (`?q=` searches titles) |
| `POST /api/v1/drafts` | create: `title`, `slug`, `summary`, `body`, `tags`, `cover_media_id` |
| `GET /api/v1/drafts/{id}` | read one draft |
| `PATCH /api/v1/drafts/{id}` | change any of the fields above |
| `POST /api/v1/media` | upload one image: multipart field `file`, optional `alt` |

## Deploy

Not deployed yet; nothing goes public without the owner's go. The plan (`docs/DECISIONS.md`
D-07): the binary and a data folder on the server that runs Virtual Clubroom, behind
Cloudflare Tunnel at `ft-unix.club`.

1. `make build` on a machine with Go, copy `bin/landing-page` and `brand/` to the server.
2. Create a data folder owned by a dedicated user, readable by nobody else.
3. Run it with a process manager (for example a systemd unit) with `UNIXCLUB_ORIGIN`,
   `UNIXCLUB_DATA`, `UNIXCLUB_ISSUER`, `UNIXCLUB_SECRET_FILE`,
   `UNIXCLUB_CLIENT_IP_HEADER=CF-Connecting-IP`,
   `UNIXCLUB_UCOS_REPO=https://github.com/FT-UNIX/ucdotos` and
   `UNIXCLUB_CONTACT_GITHUB=rucosta=RuiSlayer,mju-ferr=ensui-dev`, listening on loopback.
4. Point the tunnel at the loopback address.
5. Back up `site.db` (with `sqlite3 site.db ".backup backup.db"`) and `media/`.

## Updating the design or brand files

The design (`internal/web/static/design.css`, `theme.js`) comes from the club's UX spec, the
brand files from its brand kit. `make sync` copies both in. Templates are in
`internal/web/templates/` and follow the spec's class names.

## Layout

| Path | What |
|---|---|
| `cmd/landing-page` | the server |
| `cmd/oidc-standin` | the test sign-in provider (loopback only) |
| `internal/web` | routes, templates, static files, sign-in, security |
| `internal/store` | the SQLite database |
| `internal/markdown` | Markdown to safe HTML |
| `internal/media` | upload checks and metadata stripping |
| `internal/oidc`, `internal/jose` | the OpenID Connect client and token checks |
| `docs/DECISIONS.md` | the owner's decisions |

## Licence

Code: AGPL-3.0. Posts: CC BY-SA 4.0. The UNIX Club is a student club at 42 Lisboa, not an
official 42 product.
