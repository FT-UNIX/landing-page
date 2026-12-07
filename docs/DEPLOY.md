# Deploying the website

The site runs as a container on the server that runs Virtual Clubroom, in the same Docker
network as the Clubroom's Cloudflare Tunnel connector (`cloudflared`). It publishes no ports:
the tunnel reaches it at `http://landing-page:8080` and serves it as `https://ft-unix.club`,
with the blog at `https://blog.ft-unix.club` (`/blog/` links on the main address redirect there).

The image is small: one static program and the brand files on a distroless base (about 40 MB,
no shell). It uses about 10 MB of memory at rest and is capped at 128 MB.

Commands marked **laptop** run where the code is; **server** ones run over SSH. Replace
`SERVER` with the server's SSH address.

## 1. Build the image folder (laptop)

```sh
make image-context      # bin/image/: the program, brand/, Dockerfile, compose.yaml, env.example
```

## 2. First install

Copy the folder (laptop):

```sh
rsync -a bin/image/ SERVER:landing-page/
```

On the server, find the network the tunnel connector is on, and check the name in
`compose.yaml` matches it:

```sh
docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}' \
  $(docker ps -q --filter name=cloudflared)
docker network ls | grep vclubroom                 # expected: vclubroom-demo_default
grep 'name:' ~/landing-page/compose.yaml          # must be the same name
```

On that network the site could reach the Clubroom's internal services (database, cache) by
name. It never does: its only outgoing connections are to the Clubroom's public sign-in address.
A tighter setup would give `cloudflared` a second, separate network shared only with this
site; that means changing the Clubroom's compose file, so it is the owner's call.

Then build and start it (server):

```sh
cd ~/landing-page
install -m 600 env.example env                    # check the values in it
install -m 644 /dev/null client.secret            # empty until sign-in is turned on (section 4)
docker build -t landing-page:latest .
docker compose up -d
docker compose logs --tail 5                      # expect: msg=listening addr=0.0.0.0:8080
docker run --rm --network vclubroom-demo_default curlimages/curl -sI http://landing-page:8080/ | head -1
                                                  # HTTP/1.1 200 OK
```

## 3. Publish through the tunnel

In the Cloudflare dashboard: Zero Trust, Networks, Tunnels, the server's tunnel, Public
hostnames, Add a public hostname:

- Subdomain: empty. Domain: `ft-unix.club`. Service URL `http://landing-page:8080`.
- A second one: subdomain `blog`, domain `ft-unix.club`, the same service URL.
- A third one: subdomain `www`, the same service URL. The site redirects it to `https://ft-unix.club`.

Then from anywhere: `curl -sI https://ft-unix.club/ https://blog.ft-unix.club/ | grep HTTP`.

## 4. Turn on admin sign-in (after Virtual Clubroom releases sign-in for apps)

1. A club owner registers the site in Virtual Clubroom (`https://clubroom.ft-unix.club`),
   Settings, Developer, Your apps (`/settings/developer#apps`): a confidential app with the redirect URIs
   `https://ft-unix.club/auth/callback` and `http://127.0.0.1:8080/auth/callback`.
2. On the server, put the client secret in `~/landing-page/client.secret`
   (`cat > client.secret`, paste, Enter, Ctrl-D, then `chmod 644 client.secret`; the container's
   user must be able to read it, and the home folder (mode 700) keeps everyone else out).
   In `env`, set `UNIXCLUB_CLIENT_ID` to the client id the Clubroom shows.
3. In `env`, uncomment `UNIXCLUB_ISSUER` and `UNIXCLUB_SECRET_FILE`. Then `docker compose up -d`. The site checks the
   Clubroom at start and stops if it cannot reach it, so `docker compose logs` shows any problem.

## 5. Updating

```sh
make image-context && rsync -a --exclude env --exclude client.secret bin/image/ SERVER:landing-page/   # laptop
ssh SERVER 'cd ~/landing-page && docker build -t landing-page:latest . && docker compose up -d'
```

Posts, images and settings live in the `data` volume and survive updates.

## 6. Backups

```sh
docker compose stop && docker run --rm -v landing-page_data:/d -v "$PWD":/b alpine \
  tar czf /b/landing-page-backup.tgz -C /d . && docker compose start
```

Copy `landing-page-backup.tgz` off the server: it is the whole site's content (the database
and the uploaded images). The site is down for a few seconds while it is copied.
