#!/usr/bin/env bash
# The whole visit, end to end (GOO-50), against this test server over HTTPS:
# the one command to run before every demo.
#
#   1. The visit, through the API as each person would: the owner makes a
#      branch of its own, "E2E <time>", with a menu and a Telebirr account;
#      its manager adds a waiter, two tables and an open shift; the waiter
#      signs in on a phone, ready for the shift; a guest at table 1 orders
#      from the sticker; the waiter confirms, the guest asks for the bill;
#      a printed receipt; 200 birr by Telebirr, checked by the fake Goom
#      Verify, and 200 birr cash; the guest rates 5 stars; the day's report
#      adds it up. A Go test, server/internal/app/visit_test.go, run in the
#      Go image inside Caddy's network, as examples.sh does.
#   2. The buzz: the relay logged "Table 1: new order" for that waiter's
#      phone (its stand-in sender sends nothing). The bill's buzz is not
#      waited for: a phone gets one buzz a minute at most.
#   3. With --app: the waiter app's own connection (goomcafe-app's
#      HttpWaiterApi) serves table 2 of the same branch: its open line, the
#      order, the bill, paying, the waiter's day. A Flutter test, app-e2e/,
#      run with this machine's Flutter. DIR is the app's folder, by default
#      goomcafe-app next to this repository. Nothing is written in it.
#
# Usage, from deploy/test with the server up and its two keys stored:
#   ./e2e.sh PHONE PASSWORD [--app [DIR]]
set -euo pipefail
cd "$(dirname "$0")"

usage="usage: e2e.sh PHONE PASSWORD [--app [DIR]]"
phone="${1:?$usage}"
password="${2:?$usage}"
shift 2
app=""
case "${1:-}" in
  "") ;;
  --app) app="${2:-../../../goomcafe-app}" ;;
  *) echo "$usage" >&2; exit 2 ;;
esac
host="${GOOMCAFE_TEST_HOST:-localhost}"
port="${GOOMCAFE_TEST_HTTPS_PORT:-8443}"
GO_IMAGE="golang:1.26-bookworm"

# Git Bash on Windows rewrites paths that look like /src for programs it
# starts; Docker must get them as they are.
docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
winpath() { (cd "$1" && { pwd -W 2>/dev/null || pwd; }); }
sha256() { if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi; }

if [ -n "$app" ]; then
  [ -f "$app/pubspec.yaml" ] || { echo "no waiter app at $app (--app DIR)" >&2; exit 2; }
  command -v flutter >/dev/null || { echo "--app needs Flutter on the PATH" >&2; exit 2; }
  app="$(winpath "$app")"
fi

caddy="$(docker compose ps -q caddy)"
[ -n "$caddy" ] || { echo "Caddy is not running: start the test server first." >&2; exit 1; }
root="$(winpath ../..)"
work="$(winpath "$(mktemp -d)")"
trap 'rm -rf "$work"' EXIT
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$work/root.crt" >/dev/null

# The waiter's phone's token: new each run, so its buzzes are this run's.
token="e2e-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
phone_print="$(printf '%s' "$token" | sha256 | cut -c1-8)"

echo "== 1. The visit, through the API"
# The password goes in by the environment, never on a command line.
export GOOMCAFE_TEST_SERVER_PHONE="$phone" GOOMCAFE_TEST_SERVER_PASSWORD="$password"
export GOOMCAFE_E2E_PUSH_TOKEN="$token"
docker run --rm --network "container:$caddy" \
  -v "$root:/src" -w /src/server -v "$work:/e2e" \
  -v goomcafe-ci-gomod:/go/pkg/mod -v goomcafe-ci-gocache:/root/.cache/go-build \
  -e GOFLAGS=-buildvcs=false \
  -e GOOMCAFE_TEST_SERVER_URL="https://$host" -e GOOMCAFE_TEST_SERVER_DIAL=127.0.0.1:443 \
  -e GOOMCAFE_TEST_SERVER_CA=/e2e/root.crt \
  -e GOOMCAFE_TEST_SERVER_PHONE -e GOOMCAFE_TEST_SERVER_PASSWORD \
  -e GOOMCAFE_E2E_PUSH_TOKEN -e GOOMCAFE_E2E_OUT=/e2e \
  "$GO_IMAGE" go test -count=1 -v -run '^TestAWholeVisitOnATestServer$' ./internal/app/

echo "== 2. The buzz, in the relay's log (phone $phone_print)"
text="Table 1: new order"
buzzes="$(docker compose logs --no-log-prefix relay | grep -F "\"phone\":\"$phone_print\"" || true)"
case "$buzzes" in
  *"\"text\":\"$text\""*) ;;
  *) echo "the relay never logged \"$text\" for phone $phone_print; it logged: ${buzzes:-nothing}" >&2; exit 1 ;;
esac
echo "buzzed: $text"

if [ -z "$app" ]; then
  echo "== Passed. (./e2e.sh PHONE PASSWORD --app also runs the waiter app's part.)"
  exit 0
fi

echo "== 3. The waiter app's connection, at table 2"
# app-e2e/ uses the app by path; the path is this machine's, so it goes in
# pubspec_overrides.yaml, which git ignores.
printf 'dependency_overrides:\n  goomcafe_app:\n    path: %s\n' "$app" >app-e2e/pubspec_overrides.yaml
(
  cd app-e2e
  GOOMCAFE_E2E_SERVER="https://$host:$port" GOOMCAFE_E2E_CA="$work/root.crt" \
    GOOMCAFE_E2E_JSON="$work/e2e.json" flutter test --reporter expanded
)
echo "== Passed, the waiter app's part too."
