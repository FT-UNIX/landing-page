# Decisions

Each decision the owner made, with the date and the reason. Newest last. To change one, add a new entry that
replaces it; don't edit old entries.

| # | Date | Decision | Notes |
|---|---|---|---|
| D-01 | 2026-12-02 | Name: **UNIX Club**, "a student club at 42 Lisboa". Not "42 UNIX Club" or "42 UNIX". FT_UNIX is a logo wordmark only, never a name in text, titles or metadata. Logos with the 42 glyphs are parked; the site uses the prompt-cursor avatar. | Relayed by the brand session. |
| D-02 | 2026-12-02 | Footer: "Brand guidelines" `/brand/`, "PDF" `/brand/unixclub-brand-guidelines.pdf`, "Logo and assets" `/brand/assets/`. | Brand files copied in at build time. |
| D-03 | 2026-12-02 | Stack: **one Go server rendering HTML, with SQLite**. Standard library first. | Matches `ucdotweb`; smallest to maintain. |
| D-04 | 2026-12-02 | Admin sign-in: **Sign in with Virtual Clubroom** (OpenID Connect). Roles come from the Clubroom, not a list of logins in config. | No local passwords. |
| D-05 | 2026-12-02 | Who is an admin: a person whose `unix-club` membership holds the **CONTENT_MODERATE** permission. The permission name is a config value. | Owners are not admins by that fact alone. |
| D-06 | 2026-12-02 | Until the Clubroom ships club roles in sign-in: **wait**. Build and test against a stand-in provider. No temporary sign-in route. | Claim names follow the Clubroom when final. |
| D-07 | 2026-12-02 | Domain **unix.ensui.dev**, on the same server as the Clubroom, behind Cloudflare Tunnel. | Replaced by D-16. |
| D-08 | 2026-12-02 | Repository: new public repo **`FT-UNIX/landing-page` (the org was renamed from 42-UNIX-CLUB)**. Code under **AGPL-3.0**, post content under **CC BY-SA 4.0**. | Created 2026-12-02 on the owner's go. |
| D-09 | 2026-12-02 | Language: **English** only. UI strings kept in one place. | |
| D-10 | 2026-12-02 | Posts: **trash with 30-day restore**; **scheduled posts**; edits to a published post go to a **draft copy** until "Update"; **10 s undo** after publishing (publish is scheduled 10 s ahead); **Markdown** editor with preview. | |
| D-11 | 2026-12-02 | **API with tokens that can only create and edit drafts.** Each admin creates and revokes tokens in the dashboard. Every action is in the audit log. | For the club's social media workflow. |
| D-12 | 2026-12-02 | Landing page: a **"next meetup"** line, edited in the dashboard, hidden once the date has passed. Community link: **Discord only**, `https://discord.gg/7EAY2dJEwp`. UC.OS is public, the site may describe it freely. The landing page's Virtual Clubroom description is approved. | |
| D-13 | 2026-12-02 | Admin menu has an **audit log** page (`/admin/audit`): every change, who made it (an admin or an API token), filter by who, read only. | |
| D-14 | 2026-12-02 | **Alt text is required** for every image in a post before it can be published. No "decorative image" option. | |
| D-15 | 2026-12-02 | UC.OS card links to a **live demo** once UC.OS is deployed, to its **source code** until then. Contact persons link to their **GitHub** profiles; the label stays the intra username. Feed: **Atom** only. An unknown link is **hidden**, never shown broken. | Links are settings (`UNIXCLUB_UCOS_DEMO`, `UNIXCLUB_UCOS_REPO`, `UNIXCLUB_CONTACT_GITHUB`), empty until known. |
| D-16 | 2026-12-03 | Domain **ft-unix.club** (the club's own domain), still on the same server as the Clubroom behind Cloudflare Tunnel. Virtual Clubroom moves to **clubroom.ft-unix.club**; 42clubroom.ensui.dev stays as a forward. | Replaces D-07. Clubroom links switch when the Clubroom moves. |
| D-17 | 2026-12-03 | The blog lives at **blog.ft-unix.club**. `ft-unix.club/blog/...` redirects there (301), and the landing page links there. The dashboard stays at `ft-unix.club/admin`. | One container serves both addresses (`UNIXCLUB_BLOG_ORIGIN`). |
| D-18 | 2026-12-03 | **www.ft-unix.club redirects to ft-unix.club** (301). Namecheap's parking records for ft-unix.club and www were replaced by the tunnel. | |
| D-19 | 2026-12-07 | **Club owners are blog admins.** Virtual Clubroom 1.3.0 gives owners every permission in the sign-in data, CONTENT_MODERATE included; the owner accepted this. The site's rule is unchanged (the `ft-unix` membership must list CONTENT_MODERATE). | Replaces the "owners not admins by ownership alone" part of D-05. The club's slug is now `ft-unix`. |
