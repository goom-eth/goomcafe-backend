#!/usr/bin/env bash
# The rush-hour test (GOO-27) against this test server, over HTTPS, through
# Caddy: a branch of its own, "Rush hour <time>", with 40 tables, 6 waiters
# and a manager, serves a rush, each table ordering once a minute (half from
# guests' phones, half by mouth), and paying by a checked receipt or in
# cash every ten orders. It passes without delays: 95% of the answers
# inside 300 ms, 99% inside 1 second, every event on the staff's lines
# within 1 second, and no unexpected answer (point 18).
#
# The first run fills the database with a year of two busy branches first
# (about a minute), as a cafe after a year; later runs find it there.
#
# Usage, from deploy/test with the server up and its goomverify key stored:
#
#   ./rushhour.sh PHONE PASSWORD                     5 minutes, 10 times the rush
#   RUSH_MINUTES=60 RUSH_SPEED=1 ./rushhour.sh ...   a whole rush hour, as it is
#
# The test is a Go test (server/internal/app/rushhour_test.go), run in the
# Go image inside Caddy's network.
set -euo pipefail
cd "$(dirname "$0")"

phone="${1:?usage: rushhour.sh PHONE PASSWORD}"
password="${2:?usage: rushhour.sh PHONE PASSWORD}"
host="${GOOMCAFE_TEST_HOST:-localhost}"
GO_IMAGE="golang:1.26-bookworm"

docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
winpath() { (cd "$1" && { pwd -W 2>/dev/null || pwd; }); }

root="$(winpath ../..)"
ca_dir="$(winpath "$(mktemp -d)")"
trap 'rm -rf "$ca_dir"' EXIT
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$ca_dir/root.crt" >/dev/null
caddy="$(docker compose ps -q caddy)"
[ -n "$caddy" ] || { echo "Caddy is not running: start the test server first." >&2; exit 1; }

# The secrets go in by the environment, never on a command line. The
# database is reached on the project's network, for the year of service.
db_password="$(docker compose exec -T db printenv POSTGRES_PASSWORD)"
export GOOMCAFE_TEST_SERVER_PHONE="$phone" GOOMCAFE_TEST_SERVER_PASSWORD="$password"
export GOOMCAFE_TEST_SERVER_DATABASE_URL="postgres://goomcafe:$db_password@db:5432/goomcafe?sslmode=disable"
docker run --rm --network "container:$caddy" \
  -v "$root:/src" -w /src/server -v "$ca_dir:/ca:ro" \
  -v goomcafe-ci-gomod:/go/pkg/mod -v goomcafe-ci-gocache:/root/.cache/go-build \
  -e GOFLAGS=-buildvcs=false \
  -e GOOMCAFE_TEST_SERVER_URL="https://$host" -e GOOMCAFE_TEST_SERVER_DIAL=127.0.0.1:443 \
  -e GOOMCAFE_TEST_SERVER_CA=/ca/root.crt \
  -e GOOMCAFE_TEST_SERVER_PHONE -e GOOMCAFE_TEST_SERVER_PASSWORD -e GOOMCAFE_TEST_SERVER_DATABASE_URL \
  -e GOOMCAFE_RUSH_MINUTES="${RUSH_MINUTES:-5}" -e GOOMCAFE_RUSH_SPEED="${RUSH_SPEED:-10}" \
  "$GO_IMAGE" go test -count=1 -v -timeout 90m -run '^TestTheRushHourOnATestServer$' ./internal/app/
