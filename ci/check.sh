#!/usr/bin/env bash
# The repository's checks, run on this machine: what GitHub Actions ran
# before (until 2026-12, in .github/workflows/; see git history).
#
#   ci/check.sh                      every part
#   ci/check.sh server contract      only those parts
#
# The parts: server, contract, fake, relay, deploy, install. Run every part before
# pushing to main. It ends with "All checks pass", or stops at the first
# check that fails.
#
# It needs Docker, Node (npx), curl, openssl, git and GNU tar, and works in Git Bash on
# Windows as on Linux and macOS. Go itself runs in Docker, on Linux, as on
# GitHub's runner: the race detector needs a C compiler, which the Go image
# has. Every container, network and volume it starts is its own
# (goomcafe-ci-...), and is removed at the end: it never touches the
# development database or a test server already running here.
set -euo pipefail

GO_IMAGE="golang:1.26-bookworm"
PG_IMAGE="postgres:16-alpine"
DART_IMAGE="dart:stable"
REDOCLY="@redocly/cli@2.89.0"
TYPESCRIPT="typescript@5.9.3"

# Docker on Windows takes C:/... paths, and Git Bash must not rewrite the
# paths given to it (only to it: curl's /dev/null is rewritten as it must).
docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
root="$(cd "$(dirname "$0")/.." && { pwd -W 2>/dev/null || pwd; })"
cd "$root"

parts="${*:-server contract fake relay deploy install}"
run_id="goomcafe-ci-$$"
work="$(mktemp -d)"
cleanup_cmds=()

cleanup() {
  status=$?
  for ((i = ${#cleanup_cmds[@]} - 1; i >= 0; i--)); do
    eval "${cleanup_cmds[$i]}" > /dev/null 2>&1 || true
  done
  rm -rf "$work"
  if [ "$status" -ne 0 ]; then echo; echo "FAILED (exit $status)"; fi
}
trap cleanup EXIT

step() { printf '\n== %s\n' "$*"; }

# wait_for URL [CURL ARGS...]: until it answers, at most 30 seconds.
wait_for() {
  url="$1"; shift
  for _ in $(seq 1 60); do
    if curl --silent --fail --output /dev/null "$@" "$url"; then return 0; fi
    sleep 0.5
  done
  echo "$url never answered" >&2
  return 1
}

# expect NAME BODY TEXT: BODY must contain TEXT.
expect() {
  case "$2" in
    *"$3"*) ;;
    *) echo "$1 answered: $2" >&2; return 1 ;;
  esac
}

# in_go DIR SCRIPT: runs SCRIPT with bash in DIR of the repository, in the
# Go image, on the run's network. The module and build caches are kept in
# volumes between runs.
network_ready=false
in_go() {
  dir="$1"; shift
  if ! $network_ready; then
    docker network create "$run_id" > /dev/null
    cleanup_cmds+=("docker network rm $run_id")
    network_ready=true
  fi
  docker run --rm --network "$run_id" \
    -v "$root:/src" -w "/src/$dir" \
    -v goomcafe-ci-gomod:/go/pkg/mod -v goomcafe-ci-gocache:/root/.cache/go-build \
    -e GOFLAGS=-buildvcs=false -e CI=true "${go_env[@]}" \
    "$GO_IMAGE" bash -euo pipefail -c "$1"
}
go_env=()

# The checks every Go module has: formatted, tidy, vetted, tested with the
# race detector.
GO_COMMON='
echo "-- gofmt";  unformatted="$(gofmt -l .)"; if [ -n "$unformatted" ]; then echo "Run gofmt on:"; echo "$unformatted"; exit 1; fi
echo "-- go mod tidy -diff"; go mod tidy -diff
echo "-- go vet"; go vet ./...
'

part_server() {
  step "server: PostgreSQL 16 for the tests"
  if ! $network_ready; then
    docker network create "$run_id" > /dev/null
    cleanup_cmds+=("docker network rm $run_id")
    network_ready=true
  fi
  docker run -d --name "$run_id-pg" --network "$run_id" \
    -e POSTGRES_USER=goomcafe -e POSTGRES_PASSWORD=goomcafe -e POSTGRES_DB=goomcafe \
    "$PG_IMAGE" > /dev/null
  cleanup_cmds+=("docker rm -f $run_id-pg")
  # Over TCP: on its first start the image runs a server for its set-up
  # on the socket only, stops it and starts the real one. Asked on the
  # socket, the check could catch the first and then fall in the gap.
  for _ in $(seq 1 120); do
    if docker exec "$run_id-pg" pg_isready -h 127.0.0.1 -U goomcafe -d goomcafe > /dev/null 2>&1; then break; fi
    sleep 0.5
  done
  docker exec "$run_id-pg" pg_isready -h 127.0.0.1 -U goomcafe -d goomcafe

  step "server: format, tidy, vet, generated queries, tests (-race), build, and the program on a new database"
  go_env=(-e "GOOMCAFE_TEST_DATABASE_URL=postgres://goomcafe:goomcafe@$run_id-pg:5432/goomcafe?sslmode=disable"
          -e "GOOMCAFE_TEST_GOOMVERIFY_URL=http://127.0.0.1:8090")
  in_go server '
# The fake Goom Verify, from this commit, for the client and payment tests.
(cd ../fake-goomverify && go build -o /tmp/fake-goomverify ./cmd/fake-goomverify)
FAKEGV_ADDR=127.0.0.1:8090 /tmp/fake-goomverify > /tmp/fake-goomverify.log 2>&1 &
for _ in $(seq 1 60); do curl --silent --fail -o /dev/null http://127.0.0.1:8090/healthz && break; sleep 0.5; done
curl --silent --fail -o /dev/null http://127.0.0.1:8090/healthz || { cat /tmp/fake-goomverify.log; exit 1; }
'"$GO_COMMON"'
echo "-- sqlc diff"; CGO_ENABLED=0 go tool -modfile=tools/go.mod sqlc diff
echo "-- go test -race"; go test -race -count=1 ./...
echo "-- go build"; go build -o /tmp/goomcafe ./cmd/goomcafe

echo "-- the program sets up a new database, starts on it, and its owner logs in"
export GOOMCAFE_DATABASE_URL="$GOOMCAFE_TEST_DATABASE_URL" GOOMCAFE_HTTP_ADDR=127.0.0.1:8080
/tmp/goomcafe migrate up
password="$(/tmp/goomcafe setup -cafe "CI Cafe" -calendar ethiopian -vat 15 -owner "CI Owner" -phone 0911234567 | awk '\''$1 == "password" { print $2 }'\'')"
/tmp/goomcafe serve > /tmp/serve.log 2>&1 &
server=$!
for _ in $(seq 1 40); do /tmp/goomcafe healthcheck 2>/dev/null && break; sleep 0.5; done
curl --fail --silent --show-error http://127.0.0.1:8080/readyz; echo
token="$(curl --fail --silent --show-error --header "Content-Type: application/json" \
  --data "{\"phone\":\"0911234567\",\"password\":\"$password\"}" \
  http://127.0.0.1:8080/api/v1/auth/login/owner | sed -n "s/.*\"token\":\"\([^\"]*\)\".*/\1/p")"
[ -n "$token" ] || { echo "no token"; cat /tmp/serve.log; exit 1; }
me="$(curl --fail --silent --show-error --header "Authorization: Bearer $token" http://127.0.0.1:8080/api/v1/me)"
case "$me" in *"\"role\":\"owner\""*) ;; *) echo "/me: $me"; exit 1;; esac
branches="$(curl --fail --silent --show-error --header "Authorization: Bearer $token" http://127.0.0.1:8080/api/v1/branches)"
case "$branches" in *"\"branches\":[]"*) ;; *) echo "/branches: $branches"; exit 1;; esac
# Asked to stop, it must finish cleanly: exit code 0.
kill "$server"; wait "$server"
echo "the program answered and stopped cleanly"
'
  go_env=()

  step "server: the Docker image builds and runs"
  docker build -q --build-arg VERSION=ci --build-arg COMMIT="$(git rev-parse HEAD)" -t "$run_id-server" server > /dev/null
  cleanup_cmds+=("docker rmi $run_id-server")
  docker run --rm "$run_id-server" version
}

part_contract() {
  step "contract: it is valid"
  npx --yes "$REDOCLY" lint --config contract/redocly.yaml contract/openapi.yaml contract/partner-v1.yaml

  step "contract: the clients generate and compile"
  clients="$work/clients"
  mkdir -p "$clients"
  clients="$(cd "$clients" && { pwd -W 2>/dev/null || pwd; })"
  contract/tools/generate.sh "$clients"
  docker run --rm -v "$clients/dart/goomcafe_api:/pkg" -w /pkg "$DART_IMAGE" \
    bash -euo pipefail -c 'dart pub get > /dev/null && dart analyze --no-fatal-warnings lib'
  (cd "$work/clients/typescript" && npx --yes --package "$TYPESCRIPT" tsc --noEmit --strict goomcafe-api.d.ts)
  echo "the Dart package and the TypeScript types compile"

  step "contract: the mock answers"
  export GOOMCAFE_MOCK_PORT=14010
  docker compose -p "$run_id-mock" -f contract/compose.yaml up -d --quiet-pull
  cleanup_cmds+=("docker compose -p $run_id-mock -f '$root/contract/compose.yaml' down")
  base="http://127.0.0.1:$GOOMCAFE_MOCK_PORT"
  for _ in $(seq 1 60); do curl --silent --output /dev/null "$base/meta" && break; sleep 0.5; done
  expect /meta "$(curl --fail --silent --show-error "$base/meta")" '"service"'
  login="$(curl --fail --silent --show-error --header 'Content-Type: application/json' \
    --data '{"phone":"0911234567","password":"a password of the owner"}' "$base/auth/login/owner")"
  token="$(printf '%s' "$login" | sed -n 's/.*"token": *"\([^"]*\)".*/\1/p')"
  [ -n "$token" ] || { echo "the mock's login: $login" >&2; return 1; }
  expect /me "$(curl --fail --silent --show-error --header "Authorization: Bearer $token" "$base/me")" '"role"'
  status="$(curl --silent --output /dev/null --write-out '%{http_code}' \
    --header 'Content-Type: application/json' --data '{}' "$base/auth/login/owner")"
  [ "$status" = 422 ] || [ "$status" = 400 ] || { echo "an empty login: $status" >&2; return 1; }
  echo "the mock answers as the contract says"
}

part_fake() {
  step "fake-goomverify: format, tidy, vet, tests (-race)"
  in_go fake-goomverify "$GO_COMMON"'
echo "-- go test -race"; go test -race -count=1 ./...
'
  step "fake-goomverify: the image builds and answers"
  docker build -q -t "$run_id-fake" fake-goomverify > /dev/null
  cleanup_cmds+=("docker rmi $run_id-fake")
  docker run -d --name "$run_id-fake" -p 127.0.0.1:18090:8090 "$run_id-fake" > /dev/null
  cleanup_cmds+=("docker rm -f $run_id-fake")
  base=http://127.0.0.1:18090
  wait_for "$base/healthz"
  key=(--header "Authorization: Bearer fake-partner-key")
  expect banks "$(curl --fail --silent --show-error "${key[@]}" "$base/partner/v1/banks")" '"banks":[{'
  expect check "$(curl --fail --silent --show-error "${key[@]}" --header "Content-Type: application/json" \
    --data '{"branch_id":"3f8e2c1a-6b7d-4e9f-a0b1-c2d3e4f5a6b7","from_bank":"telebirr","channel":"typed","query_ref":"NF24ABC123"}' \
    "$base/partner/v1/check")" '"result":"not_found"'
  docker exec "$run_id-fake" /fake-goomverify healthcheck
  echo "the fake answers"
}

part_relay() {
  step "relay: format, tidy, vet, tests (-race)"
  in_go relay "$GO_COMMON"'
echo "-- go test -race"; go test -race -count=1 ./...
'
  step "relay: the image builds and answers"
  docker build -q -t "$run_id-relay" relay > /dev/null
  cleanup_cmds+=("docker rmi $run_id-relay")
  docker run -d --name "$run_id-relay" -p 127.0.0.1:18091:8091 "$run_id-relay" > /dev/null
  cleanup_cmds+=("docker rm -f $run_id-relay")
  base=http://127.0.0.1:18091
  wait_for "$base/healthz"
  buzz='{"token":"tok-ci","text":"Table 7: new order"}'
  code() {
    curl --silent --output /dev/null --write-out '%{http_code}' --header "Authorization: Bearer $1" \
      --header "Content-Type: application/json" --data "$buzz" "$base/v1/buzzes"
  }
  [ "$(code dev-buzz-key-for-this-machine-only)" = 202 ] || { echo "a buzz with the key was refused" >&2; return 1; }
  [ "$(code not-a-key-the-relay-knows-at-all)" = 401 ] || { echo "a buzz with a wrong key was taken" >&2; return 1; }
  docker exec "$run_id-relay" /relay healthcheck
  if docker logs "$run_id-relay" 2>&1 | grep -q tok-ci; then echo "the relay logged a token" >&2; return 1; fi
  echo "the relay answers, and logs no token"
}

part_deploy() {
  step "deploy: the test server, built from here, answers over HTTPS"
  # Its own project, ports and secrets: a test server already running on
  # this machine is not touched. The secrets are made for this run and
  # never written to a file.
  export COMPOSE_PROJECT_NAME="$run_id-deploy"
  export GOOMCAFE_TEST_HTTPS_PORT=18443 GOOMCAFE_TEST_FAKEGV_PORT=18190
  export GOOMCAFE_TEST_SUBNET=10.213.68.0/24 GOOMCAFE_TEST_CADDY_IP=10.213.68.10
  GOOMCAFE_TEST_DB_PASSWORD="$(openssl rand -hex 24)"
  GOOMCAFE_TEST_AUTH_KEY="$(openssl rand -base64 48)"
  GOOMCAFE_TEST_SECRET_KEY="$(openssl rand -base64 48)"
  export GOOMCAFE_TEST_DB_PASSWORD GOOMCAFE_TEST_AUTH_KEY GOOMCAFE_TEST_SECRET_KEY
  cd deploy/test
  cleanup_cmds+=("(cd '$root/deploy/test' && COMPOSE_PROJECT_NAME=$COMPOSE_PROJECT_NAME docker compose down -v)")
  docker compose up -d --build --quiet-pull --wait --wait-timeout 300
  password="$(docker compose run --rm --no-deps server setup -cafe "CI Cafe" -calendar ethiopian -vat 15 -owner "CI Owner" -phone 0911234567 | awk '$1 == "password" { print $2 }')"
  ./smoke.sh 0911234567 "$password"

  step "deploy: the stock examples of phase B5, through the API over HTTPS"
  ./examples.sh 0911234567 "$password"

  step "deploy: its two keys, stored sealed"
  echo dev-buzz-key-for-this-machine-only | docker compose exec -T server /goomcafe keys set buzz
  echo fake-partner-key | docker compose exec -T server /goomcafe keys set goomverify
  status="$(docker compose exec -T server /goomcafe keys status)"
  echo "$status"
  echo "$status" | grep -q "^buzz  *stored" || { echo "the buzz key is not stored" >&2; return 1; }
  echo "$status" | grep -q "^goomverify  *stored" || { echo "the Goom Verify key is not stored" >&2; return 1; }
  if docker compose exec -T db psql -U goomcafe -d goomcafe -tAc "SELECT encode(buzz_key, 'escape') FROM cafe_keys" | grep -q dev-buzz-key; then
    echo "the buzz key is in the database in plain text" >&2; return 1
  fi

  step "deploy: the rush hour (GOO-27): 40 tables and 6 waiters, at 10 times the rush, for 5 minutes"
  # After the keys: its receipts are checked with the fake Goom Verify.
  ./rushhour.sh 0911234567 "$password"
  cd "$root"
}

part_install() {
  step "install: goomcafe-install and goomcafe-update, on a new Ubuntu 24.04 server"
  # Its own stand-in server, packages and images, removed at its end.
  deploy/cafe/test/run.sh
}

for part in $parts; do
  case "$part" in
    server | contract | fake | relay | deploy | install) "part_$part" ;;
    *) echo "ci/check.sh: no part \"$part\": server, contract, fake, relay, deploy or install" >&2; exit 2 ;;
  esac
done

printf '\nAll checks pass: %s\n' "$parts"
