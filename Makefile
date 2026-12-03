# UNIX Club website. Plain targets; see README.md.
BRAND_DIST ?= ../unix-club-brand/dist
UX_SPEC    ?= ../unix-club-ux/spec

.PHONY: build brand test sync dev clean release image-context image

build: brand
	go build -o bin/landing-page ./cmd/landing-page
	go build -o bin/oidc-standin ./cmd/oidc-standin

brand:
	BRAND_DIST=$(BRAND_DIST) UX_SPEC=$(UX_SPEC) ./scripts/sync-design.sh

sync: brand

test:
	go vet ./...
	go test -race ./...

# Local run against the test provider (two processes, loopback only, test values).
dev: build
	@echo local-test-secret > bin/dev-secret.txt
	./bin/oidc-standin -listen 127.0.0.1:8191 -redirect http://127.0.0.1:8080/auth/callback \
		-login mju-ferr -permissions CONTENT_MODERATE & \
	sleep 1; UNIXCLUB_LISTEN=127.0.0.1:8080 UNIXCLUB_ORIGIN=http://127.0.0.1:8080 UNIXCLUB_INSECURE_COOKIES=1 \
		UNIXCLUB_ISSUER=http://127.0.0.1:8191 UNIXCLUB_SECRET_FILE=bin/dev-secret.txt \
		UNIXCLUB_UCOS_REPO=https://github.com/FT-UNIX/ucdotos \
		UNIXCLUB_CONTACT_GITHUB=rucosta=RuiSlayer,mju-ferr=ensui-dev ./bin/landing-page

clean:
	rm -f bin/landing-page bin/oidc-standin bin/dev-secret.txt

# A fully static Linux binary for the server (docs/DEPLOY.md): no Go or C library needed there.
release: brand
	CGO_ENABLED=1 go build -trimpath -tags 'netgo osusergo sqlite_omit_load_extension' \
		-ldflags '-s -w -extldflags "-static"' -o bin/release/landing-page ./cmd/landing-page

# The folder the server builds the container from: program, brand files, Dockerfile, compose file.
image-context: release
	mkdir -p bin/image/data bin/image/brand
	cp bin/release/landing-page deploy/Dockerfile deploy/compose.yaml deploy/env.example bin/image/
	rsync -a --delete brand/ bin/image/brand/
	touch bin/image/data/.keep

# Build the container locally (to test it).
image: image-context
	docker build -t landing-page:latest bin/image
