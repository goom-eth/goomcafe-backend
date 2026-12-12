#!/usr/bin/env bash
# deploy/cafe/test/run.sh: proves goomcafe-install and goomcafe-update, on a
# stand-in for a cafe's new server (Dockerfile here: Ubuntu 24.04 with
# systemd, and no Docker). ci/check.sh runs it, as the part "install".
#
#   1. Three packages are made with package.sh: "old", from the commit
#      before migration 00033; "new", from this server/; and "bad", this
#      server/ with two more migrations, the second of which fails.
#   2. goomcafe-install makes the stand-in a running cafe, from "old":
#      Docker installed, the cafe set up, HTTPS answering. The owner logs
#      in and makes a branch.
#   3. goomcafe-install refuses to run a second time.
#   4. goomcafe-update to "bad" fails, and leaves the cafe on "old": the
#      database as it was (the first extra migration undone too), the
#      branch there, the owner's login working.
#   5. goomcafe-update to "new" runs migrations 00033 and 00034: the
#      branch is still there, and the cafe works.
#
# It needs Docker (it runs a privileged container, which runs its own
# Docker), git and GNU tar. Everything it starts is removed at the end.
set -euo pipefail

docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
winpath() { (cd "$1" && { pwd -W 2> /dev/null || pwd; }); }
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"
cd "$repo"

run="goomcafe-cafetest-$$"
tag="ci$$"
old="$tag-old" new="$tag-new" bad="$tag-bad"
work="$(mktemp -d)"
cleanup() {
  docker rm --force --volumes "$run" > /dev/null 2>&1 || true
  docker volume rm "$run-docker" "$run-containerd" > /dev/null 2>&1 || true
  for v in "$old" "$new" "$bad"; do
    docker image rm "goomcafe-server:$v" > /dev/null 2>&1 || true
    rm -f "dist/goomcafe-$v.tar.gz"
  done
  rm -rf "$work"
}
trap cleanup EXIT

step() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAILED: %s\n' "$*" >&2; exit 1; }
# on COMMAND...: runs it on the stand-in server, as root.
on() { docker exec -i "$run" "$@"; }
sql() { on goomcafe-compose exec -T db psql --username goomcafe --dbname goomcafe -tAc "$1"; }

# api METHOD PATH [BODY]: the cafe's API at https://cafe.test, asked on the
# stand-in itself, with Caddy's certificate checked against its root.
token=''
api() {
  args=(curl --silent --show-error --fail-with-body --cacert /opt/goomcafe/caddy-root.crt
    --resolve cafe.test:443:127.0.0.1 --request "$1" --header 'Content-Type: application/json')
  [ -z "$token" ] || args+=(--header "Authorization: Bearer $token")
  [ $# -lt 3 ] || args+=(--data "$3")
  on "${args[@]}" "https://cafe.test/api/v1$2"
}
login() {
  token=''
  token="$(api POST /auth/login/owner "{\"phone\":\"0911234567\",\"password\":\"$password\"}" |
    sed -n 's/.*"token":"\([^"]*\)".*/\1/p')"
  [ -n "$token" ] || fail "the owner cannot log in"
}
expect_version() {
  got="$(on goomcafe version)"
  case "$got" in "goomcafe-server $1 "*) echo "$got" ;; *) fail "the cafe runs \"$got\", not $1" ;; esac
}
migration() { sql "SELECT max(version_id) FROM goose_db_version WHERE is_applied"; }

step "The three packages"
base="$(git log --diff-filter=A --format=%H -- server/migrations/00033_cash_hand_ins.sql)^"
mkdir "$work/old" "$work/bad"
git archive "$base" server | tar -x -C "$work/old"
deploy/cafe/package.sh "$old" --server "$work/old/server"
deploy/cafe/package.sh "$new"
cp -R server "$work/bad/"
cat > "$work/bad/server/migrations/99998_update_test_ok.sql" << 'EOF'
-- +goose Up
CREATE TABLE update_test_marker (id int);
-- +goose Down
DROP TABLE update_test_marker;
EOF
cat > "$work/bad/server/migrations/99999_update_test_fails.sql" << 'EOF'
-- +goose Up
SELECT 1 / 0;
-- +goose Down
SELECT 1;
EOF
deploy/cafe/package.sh "$bad" --server "$work/bad/server"

step "A new server: Ubuntu 24.04, no Docker"
docker build --quiet --tag goomcafe-fresh-server:test "$(winpath "$here")" > /dev/null
docker run --detach --name "$run" --hostname cafe-server --privileged --cgroupns=host \
  --volume /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock \
  --volume "$run-docker:/var/lib/docker" --volume "$run-containerd:/var/lib/containerd" \
  goomcafe-fresh-server:test > /dev/null
for _ in $(seq 1 60); do
  state="$(on systemctl is-system-running 2> /dev/null || true)"
  case "$state" in running | degraded) break ;; esac
  sleep 1
done
echo "$(on bash -c '. /etc/os-release && echo "$PRETTY_NAME"'), systemd $state"
if on bash -c 'command -v docker' > /dev/null; then fail "the stand-in has Docker already"; fi
for v in "$old" "$new" "$bad"; do
  docker cp "$(winpath "$repo/dist")/goomcafe-$v.tar.gz" "$run:/root/"
  on tar -xzf "/root/goomcafe-$v.tar.gz" -C /root
done

step "goomcafe-install, from $old"
out="$(on bash -c "cd /root/goomcafe-$old && ./goomcafe-install --cafe 'CI Cafe' --host cafe.test \
  --owner 'CI Owner' --phone 0911234567 --calendar ethiopian --vat 15 --test-certificates" 2>&1)" ||
  { printf '%s\n' "$out"; fail "goomcafe-install failed"; }
printf '%s\n' "$out" | grep -v '^ *password '
password="$(printf '%s\n' "$out" | awk '$1 == "password" { print $2 }')"
[ -n "$password" ] || fail "goomcafe-install showed no password"
# shellcheck disable=SC2016 # dpkg's own fields
on dpkg-query --show --showformat '${Package} ${Version}\n' docker-ce docker-compose-plugin
expect_version "$old"
[ "$(migration)" = 32 ] || fail "the database is at migration $(migration), not 32"
login
api POST /branches '{"name":"Before the updates"}' > /dev/null
echo "The owner logs in, and makes the branch \"Before the updates\"."

step "goomcafe-install, a second time"
if out="$(on bash -c "cd /root/goomcafe-$new && ./goomcafe-install --cafe 'CI Cafe' --host cafe.test \
  --owner 'CI Owner' --phone 0911234567 --calendar ethiopian --vat 15 --test-certificates" 2>&1)"; then
  fail "goomcafe-install ran over an installed cafe"
fi
case "$out" in *"already installed"*) echo "Refused: ${out##*: }" ;; *) printf '%s\n' "$out"; fail "refused for another reason" ;; esac

step "goomcafe-update to $bad, whose last migration fails"
if out="$(on bash -c "cd /root/goomcafe-$bad && ./goomcafe-update" 2>&1)"; then
  printf '%s\n' "$out"; fail "the update to $bad succeeded"
fi
printf '%s\n' "$out" | tail -n 4
case "$out" in *"The cafe runs $old again"*) ;; *) fail "it did not say that $old runs again" ;; esac
expect_version "$old"
[ "$(migration)" = 32 ] || fail "the database is at migration $(migration), not 32"
[ -z "$(sql "SELECT to_regclass('update_test_marker')")" ] || fail "the first extra migration was not undone"
login
grep -q '"Before the updates"' <<< "$(api GET /branches)" || fail "the branch is gone"
failed_log="$(on bash -c 'cat /opt/goomcafe/backups/failed-*.log')"
grep -q 'division by zero' <<< "$failed_log" || { printf '%s\n' "$failed_log"; fail "it did not fail on its migration"; }
echo "It failed on its migration 99999, as it should. The cafe runs $old, at migration 32, with its branch."


step "goomcafe-update to $new, with migrations 00033 and 00034"
on bash -c "cd /root/goomcafe-$new && ./goomcafe-update" 2>&1 | grep -v '^ Container ' || fail "the update to $new failed"
expect_version "$new"
[ "$(migration)" = 34 ] || fail "the database is at migration $(migration), not 34"
[ "$(sql "SELECT to_regclass('cash_hand_ins')")" = cash_hand_ins ] || fail "migration 00033 did not run"
login
grep -q '"Before the updates"' <<< "$(api GET /branches)" || fail "the branch is gone"
api POST /branches '{"name":"After the update"}' > /dev/null
[ "$(on bash -c 'ls /opt/goomcafe/backups/*.dump | wc -l')" = 1 ] || fail "more than one copy of the database is kept"
[ "$(on ls /opt/goomcafe/releases | tr '\n' ' ')" = "$new $old " ] || [ "$(on ls /opt/goomcafe/releases | tr '\n' ' ')" = "$old $new " ] ||
  fail "the releases kept are: $(on ls /opt/goomcafe/releases)"
echo "The cafe runs $new, at migration 34: the branch is there, the owner logs in, and makes another."

printf '\ngoomcafe-install and goomcafe-update work on a new Ubuntu 24.04 server.\n'
