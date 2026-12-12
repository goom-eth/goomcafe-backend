#!/usr/bin/env bash
# Runs the stock examples of phase B5 against this test server, over HTTPS,
# as the owner, through the API alone: a recipe entered and used, 2 tibs
# confirmed then one cancelled, a count that shows what is missing, and an
# order confirmed at zero stock with its warning. Each run makes a branch of
# its own, "Stock examples <time>", and leaves it to look at.
#
# The examples are a Go test (server/internal/app/examples_test.go), run in
# the Go image inside Caddy's network, so that it reaches the server as a
# phone would, with Caddy's certificate checked.
#
# Usage, from deploy/test with the server up:  ./examples.sh PHONE PASSWORD
set -euo pipefail
cd "$(dirname "$0")"

phone="${1:?usage: examples.sh PHONE PASSWORD}"
password="${2:?usage: examples.sh PHONE PASSWORD}"
host="${GOOMCAFE_TEST_HOST:-localhost}"
GO_IMAGE="golang:1.26-bookworm"

# Git Bash on Windows rewrites paths that look like /src for programs it
# starts; Docker must get them as they are.
docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
winpath() { (cd "$1" && { pwd -W 2>/dev/null || pwd; }); }

root="$(winpath ../..)"
ca_dir="$(winpath "$(mktemp -d)")"
trap 'rm -rf "$ca_dir"' EXIT
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$ca_dir/root.crt" >/dev/null
caddy="$(docker compose ps -q caddy)"
[ -n "$caddy" ] || { echo "Caddy is not running: start the test server first." >&2; exit 1; }

# The password goes in by the environment, never on a command line.
export GOOMCAFE_TEST_SERVER_PHONE="$phone" GOOMCAFE_TEST_SERVER_PASSWORD="$password"
docker run --rm --network "container:$caddy" \
  -v "$root:/src" -w /src/server -v "$ca_dir:/ca:ro" \
  -v goomcafe-ci-gomod:/go/pkg/mod -v goomcafe-ci-gocache:/root/.cache/go-build \
  -e GOFLAGS=-buildvcs=false \
  -e GOOMCAFE_TEST_SERVER_URL="https://$host" -e GOOMCAFE_TEST_SERVER_DIAL=127.0.0.1:443 \
  -e GOOMCAFE_TEST_SERVER_CA=/ca/root.crt \
  -e GOOMCAFE_TEST_SERVER_PHONE -e GOOMCAFE_TEST_SERVER_PASSWORD \
  "$GO_IMAGE" go test -count=1 -v -run '^TestTheStockExamplesOnATestServer$' ./internal/app/
