#!/bin/sh
# Copies the design files from the UX spec and the brand files into this repository.
# Run it when the UX spec or the brand kit ship a new version. Paths can be overridden.
set -eu
UX=${UX_SPEC:-../unix-club-ux/spec}
BRAND=${BRAND_DIST:-../unix-club-brand/dist}
cp "$UX/design.css" internal/web/static/design.css
cp "$UX/prototype/assets/theme.js" internal/web/static/theme.js
mkdir -p brand
# An exact mirror: files the brand kit drops are dropped here too.
rsync -a --delete "$BRAND"/ brand/
echo "design and brand files copied"
