#!/usr/bin/env bash
# package.sh: makes the package of one version, which goomcafe-install and
# goomcafe-update take to a cafe's server.
#
#   deploy/cafe/package.sh VERSION                  from server/ as it is here
#   deploy/cafe/package.sh VERSION --server DIR     from another copy of server/
#
# It writes dist/goomcafe-VERSION.tar.gz, which holds:
#
#   VERSION            the version
#   images.tar         the images: the core and the database (built here), and Caddy
#   compose.yaml       what runs (from this folder)
#   Caddyfile
#   goomcafe-install   a new server becomes a running cafe
#   goomcafe-update    a cafe's server moves to this version
#   lib.sh             what the two share
#   goomcafe-compose   docker compose, on the cafe's server
#   goomcafe           the program's own commands, on the cafe's server
#   goomcafe-backup    the nightly backup, on the cafe's server, with its
#   goomcafe-backup.service and .timer
#   goomcafe-app       gives the waiters' phones a new waiter app, on the cafe's server
#   README.md          how to install, update and look after it
#
# On the cafe's server:  tar xzf goomcafe-VERSION.tar.gz && cd goomcafe-VERSION
#
# The waiter app is built per cafe, so it is not in the package: goomcafe-app
# puts it on the cafe's server. Signing the package, and the pages in it,
# come with the signed package (GOO-43). It needs Docker, GNU tar and gzip; it runs
# in Git Bash on Windows as on Linux.
set -euo pipefail

docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"

version="${1:?usage: package.sh VERSION [--server DIR]}"
shift
server="$repo/server"
while [ $# -gt 0 ]; do
  case "$1" in
    --server) server="$(cd "${2:?}" && pwd)"; shift 2 ;;
    *) echo "package.sh: no option \"$1\"" >&2; exit 2 ;;
  esac
done
case "$version" in
  '' | *[!A-Za-z0-9._-]*) echo "package.sh: \"$version\" is not a version: letters, digits, '.', '_' and '-' only" >&2; exit 2 ;;
esac
winpath() { (cd "$1" && { pwd -W 2> /dev/null || pwd; }); }

# The cafe's servers are x86-64, whatever builds the package.
platform=linux/amd64
commit="$(git -C "$server" rev-parse --short=12 HEAD 2> /dev/null || true)"
if [ -n "$commit" ] && [ -n "$(git -C "$server" status --porcelain -- . 2> /dev/null)" ]; then
  commit="$commit-changed"
fi

echo "Building goomcafe-server:$version from $server ..."
docker build --quiet --platform "$platform" --tag "goomcafe-server:$version" \
  --build-arg "VERSION=$version" --build-arg "COMMIT=$commit" \
  --build-arg "DATE=$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$(winpath "$server")" > /dev/null

echo "Building goomcafe-db:$version ..."
docker build --quiet --platform "$platform" --tag "goomcafe-db:$version" "$(winpath "$here/db")" > /dev/null

# The other images, as compose.yaml names them.
others="$(sed -n 's/^ *image: *\([^$ ]*\) *$/\1/p' "$here/compose.yaml" | sort -u)"
for image in $others; do
  docker pull --quiet --platform "$platform" "$image" > /dev/null
done

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
dir="$stage/goomcafe-$version"
mkdir "$dir"
echo "Saving the images ..."
# shellcheck disable=SC2086
docker save --platform "$platform" --output "$(winpath "$dir")/images.tar" \
  "goomcafe-server:$version" "goomcafe-db:$version" $others
printf '%s\n' "$version" > "$dir/VERSION"
data=(compose.yaml Caddyfile lib.sh README.md goomcafe-backup.service goomcafe-backup.timer)
scripts=(goomcafe-install goomcafe-update goomcafe-compose goomcafe goomcafe-backup goomcafe-app)
for f in "${data[@]}" "${scripts[@]}"; do cp "$here/$f" "$dir/"; done

# The modes are set here, not read from the disk: on Windows the disk
# does not keep them.
mkdir -p "$repo/dist"
tarball="$repo/dist/goomcafe-$version.tar"
common=(--owner=0 --group=0 --numeric-owner -C "$stage")
tar -cf "$tarball" "${common[@]}" --mode=755 --no-recursion "goomcafe-$version"
tar -rf "$tarball" "${common[@]}" --mode=644 "goomcafe-$version/VERSION" "goomcafe-$version/images.tar" \
  "${data[@]/#/goomcafe-$version/}"
tar -rf "$tarball" "${common[@]}" --mode=755 "${scripts[@]/#/goomcafe-$version/}"
gzip -f "$tarball"
echo "dist/goomcafe-$version.tar.gz ($(du -h "$tarball.gz" | cut -f1))"
