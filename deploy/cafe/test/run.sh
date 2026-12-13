#!/usr/bin/env bash
# deploy/cafe/test/run.sh: proves goomcafe-install, goomcafe-update, the
# backups and the restore, on stand-ins for a cafe's new servers
# (Dockerfile here: Ubuntu 24.04 with systemd, and no Docker) and for our
# backup server (backup-server/).
#
#   1. Three packages are made with package.sh: "old", from the commit
#      before migration 00033; "new", from this server/; and "bad", this
#      server/ with two more migrations, the second of which fails.
#   2. goomcafe-install makes the first server a running cafe, from "old":
#      Docker installed, the cafe set up, HTTPS answering, the first backup
#      made, the nightly one switched on. The owner logs in and makes a
#      branch.
#   3. goomcafe-install refuses to run a second time.
#   4. goomcafe-update to "bad" fails, and leaves the cafe on "old": the
#      database as it was (the first extra migration undone too), the
#      branch there, the owner's login working.
#   5. goomcafe-update to "new" runs migrations 00033 and 00034: the
#      branch is still there, and the cafe works.
#   6. The waiter app is given to the phones with goomcafe-app.
#   7. A photo is added, the nightly backup runs, and the backup server
#      holds nothing it could read. A branch is made after it, which only
#      the write-ahead log holds. Then the first server is switched off,
#      as if lost.
#   8. goomcafe-install --restore makes a second new server the same cafe,
#      at another address: its three branches, the owner's password, the
#      photo. Its keys are stored again, and its own backups run.
#
# It needs Docker (it runs privileged containers, which run their own
# Docker), git and GNU tar. Everything it starts is removed at the end.
set -euo pipefail

docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
winpath() { (cd "$1" && { pwd -W 2> /dev/null || pwd; }); }
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"
cd "$repo"

run="goomcafe-cafetest-$$"
first="$run" second="$run-2" backup="$run-backup"
tag="ci$$"
old="$tag-old" new="$tag-new" bad="$tag-bad"
work="$(mktemp -d)"
cleanup() {
  docker rm --force --volumes "$first" "$second" "$backup" > /dev/null 2>&1 || true
  docker volume rm "$first-docker" "$first-containerd" "$second-docker" "$second-containerd" > /dev/null 2>&1 || true
  docker network rm "$run" > /dev/null 2>&1 || true
  for v in "$old" "$new" "$bad"; do
    docker image rm "goomcafe-server:$v" "goomcafe-db:$v" > /dev/null 2>&1 || true
    rm -f "dist/goomcafe-$v.tar.gz"
  done
  rm -rf "$work"
}
trap cleanup EXIT

step() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAILED: %s\n' "$*" >&2; exit 1; }
# Neither the owner's password nor the backups' passphrase is printed.
hide() { grep -vE '^ *(password|passphrase) '; }

# The server the commands below go to, and the cafe's address there.
server="$first" host=cafe.test
# on COMMAND...: runs it on that server, as root.
on() { docker exec -i "$server" "$@"; }
sql() { on goomcafe-compose exec -T db psql --username goomcafe --dbname goomcafe -tAc "$1"; }
pgbackrest() { on goomcafe-compose exec -T --user postgres db pgbackrest "$@"; }

# https PATH [CURL ARGS...]: the cafe at https://$host, asked on its server
# itself, with Caddy's certificate checked against its root.
https() {
  path="$1"; shift
  on curl --silent --show-error --fail-with-body --cacert /opt/goomcafe/caddy-root.crt \
    --resolve "$host:443:127.0.0.1" "$@" "https://$host$path"
}
# api METHOD PATH [BODY]: its API, as the owner once logged in.
token=''
api() {
  args=(--request "$1" --header 'Content-Type: application/json')
  [ -z "$token" ] || args+=(--header "Authorization: Bearer $token")
  [ $# -lt 3 ] || args+=(--data "$3")
  https "/api/v1$2" "${args[@]}"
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
expect_branches() {
  branches="$(api GET /branches)"
  for b in "$@"; do grep -q "\"$b\"" <<< "$branches" || fail "the branch \"$b\" is missing"; done
}

# new_server NAME: a stand-in for a new server, started, with the packages.
new_server() {
  docker run --detach --name "$1" --hostname cafe-server --network "$run" --privileged --cgroupns=host \
    --volume /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock \
    --volume "$1-docker:/var/lib/docker" --volume "$1-containerd:/var/lib/containerd" \
    goomcafe-fresh-server:test > /dev/null
  server="$1"
  for _ in $(seq 1 60); do
    state="$(on systemctl is-system-running 2> /dev/null || true)"
    case "$state" in running | degraded) break ;; esac
    sleep 1
  done
  echo "$(on bash -c '. /etc/os-release && echo "$PRETTY_NAME"'), systemd $state"
  if on bash -c 'command -v docker' > /dev/null; then fail "the stand-in has Docker already"; fi
  for f in "$work/backup.key" "$work/goomverify.key"; do docker cp "$(winpath "$(dirname "$f")")/$(basename "$f")" "$1:/root/"; done
}
send_package() {
  docker cp "$(winpath "$repo/dist")/goomcafe-$1.tar.gz" "$server:/root/"
  on tar -xzf "/root/goomcafe-$1.tar.gz" -C /root
}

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

step "Our backup server: SSH, with the cafe's key"
docker network create "$run" > /dev/null
docker build --quiet --tag goomcafe-backup-server:test "$(winpath "$here/backup-server")" > /dev/null
docker run --detach --name "$backup" --network "$run" goomcafe-backup-server:test > /dev/null
docker exec "$backup" sh -c 'ssh-keygen -q -t ed25519 -N "" -C cafe.test -f /tmp/cafe.key &&
  cp /tmp/cafe.key.pub /home/cafe/.ssh/authorized_keys && chown cafe:cafe /home/cafe/.ssh/authorized_keys'
docker cp "$backup:/tmp/cafe.key" "$(winpath "$work")/backup.key"
docker exec "$backup" rm /tmp/cafe.key
backup_ip="$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$backup")"
backup_args="--backup-server cafe@$backup_ip --backup-path /srv/backups/cafe.test --backup-key-file /root/backup.key"
echo "cafe@$backup_ip:/srv/backups/cafe.test"
# A key for Goom Verify, as the fake takes it: stored, then restored.
echo fake-partner-key > "$work/goomverify.key"

step "A new server: Ubuntu 24.04, no Docker"
docker build --quiet --tag goomcafe-fresh-server:test "$(winpath "$here")" > /dev/null
new_server "$first"
for v in "$old" "$new" "$bad"; do send_package "$v"; done

step "goomcafe-install, from $old"
out="$(on bash -c "cd /root/goomcafe-$old && ./goomcafe-install --cafe 'CI Cafe' --host cafe.test \
  --owner 'CI Owner' --phone 0911234567 --calendar ethiopian --vat 15 --test-certificates \
  --goomverify-key-file /root/goomverify.key $backup_args" 2>&1)" ||
  { printf '%s\n' "$out" | hide; fail "goomcafe-install failed"; }
printf '%s\n' "$out" | hide | grep -v '^ Container '
password="$(printf '%s\n' "$out" | awk '$1 == "password" { print $2 }')"
passphrase="$(printf '%s\n' "$out" | awk '$1 == "passphrase" { print $2 }')"
[ -n "$password" ] || fail "goomcafe-install showed no password"
[ -n "$passphrase" ] || fail "goomcafe-install showed no passphrase for the backups"
# shellcheck disable=SC2016 # dpkg's own fields
on dpkg-query --show --showformat '${Package} ${Version}\n' docker-ce docker-compose-plugin
expect_version "$old"
[ "$(migration)" = 32 ] || fail "the database is at migration $(migration), not 32"
[ "$(on systemctl is-enabled goomcafe-backup.timer)" = enabled ] || fail "the nightly backup is not switched on"
login
api POST /branches '{"name":"Before the updates"}' > /dev/null
echo "The owner logs in, and makes the branch \"Before the updates\"."

step "goomcafe-install, a second time"
if out="$(on bash -c "cd /root/goomcafe-$new && ./goomcafe-install --cafe 'CI Cafe' --host cafe.test \
  --owner 'CI Owner' --phone 0911234567 --calendar ethiopian --vat 15 --test-certificates $backup_args" 2>&1)"; then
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
expect_branches "Before the updates"
failed_log="$(on bash -c 'cat /opt/goomcafe/backups/failed-*.log')"
grep -q 'division by zero' <<< "$failed_log" || { printf '%s\n' "$failed_log"; fail "it did not fail on its migration"; }
echo "It failed on its migration 99999, as it should. The cafe runs $old, at migration 32, with its branch."

step "goomcafe-update to $new, with migrations 00033 and 00034"
on bash -c "cd /root/goomcafe-$new && ./goomcafe-update" 2>&1 | grep -v '^ Container ' || fail "the update to $new failed"
expect_version "$new"
[ "$(migration)" = 34 ] || fail "the database is at migration $(migration), not 34"
[ "$(sql "SELECT to_regclass('cash_hand_ins')")" = cash_hand_ins ] || fail "migration 00033 did not run"
login
expect_branches "Before the updates"
api POST /branches '{"name":"After the update"}' > /dev/null
[ "$(on bash -c 'ls /opt/goomcafe/backups/*.dump | wc -l')" = 1 ] || fail "more than one copy of the database is kept"
[ "$(on ls /opt/goomcafe/releases | tr '\n' ' ')" = "$new $old " ] || [ "$(on ls /opt/goomcafe/releases | tr '\n' ' ')" = "$old $new " ] ||
  fail "the releases kept are: $(on ls /opt/goomcafe/releases)"
echo "The cafe runs $new, at migration 34: the branch is there, the owner logs in, and makes another."

step "The waiter app, given to the phones with goomcafe-app"
# As the app's tool/build_cafe.ps1 writes it on Windows: PowerShell's JSON,
# CRLF, and SHA256.txt. The APK is a stand-in: the server only serves it.
apk="goomcafe-$host-1.0.0+3.apk"
app_dir() { # app_dir DIR BUILD URL: a build's folder, on the server
  on bash -c "mkdir -p $1 && head -c 300000 /dev/urandom > $1/$apk &&
    printf '%s  %s\r\n' \"\$(sha256sum $1/$apk | cut -d' ' -f1)\" $apk > $1/SHA256.txt &&
    printf '{\r\n    \"version\":  \"1.0.0\",\r\n    \"build\":  $2,\r\n    \"download_url\":  \"$3\",\r\n    \"notes\":  \"Steadier, with a comma\"\r\n}' > $1/latest.json"
}
grep -q 'no app' <<< "$(on goomcafe-app)" || fail "goomcafe-app does not say that no app is offered"
app_dir /root/other 3 "https://other.test/app/$apk"
if on goomcafe-app /root/other > /dev/null 2>&1; then fail "goomcafe-app took another cafe's app"; fi
app_dir /root/app 3 "https://$host/app/$apk"
on goomcafe-app /root/app || fail "goomcafe-app could not give the app"
grep -q '"build":3' <<< "$(https /api/v1/app/latest)" || fail "GET /api/v1/app/latest does not offer build 3"
[ "$(https "/app/$apk" | sha256sum | cut -d' ' -f1)" = "$(on sha256sum "/root/app/$apk" | cut -d' ' -f1)" ] ||
  fail "the APK downloaded is not the one given"
if on goomcafe-app /root/app > /dev/null 2>&1; then fail "goomcafe-app gave the same build twice"; fi
app_dir /root/bad 4 "https://$host/app/$apk"
on bash -c 'echo changed >> /root/bad/'"$apk"
if on goomcafe-app /root/bad > /dev/null 2>&1; then fail "goomcafe-app took an APK that does not match SHA256.txt"; fi
grep -q 'build 3' <<< "$(on goomcafe-app)" || fail "goomcafe-app does not say build 3 is offered"
echo "The phones are offered build 3, and download it; another cafe's app, the same build again and a damaged APK are refused."

step "The nightly backup, with a photo"
# A photo as the server keeps one: a PNG, under a name of its kind.
photo=backupphotoforthetestaaaaa.png
photo_b64='iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=='
on bash -c "base64 -d > \"\$(docker volume inspect --format '{{.Mountpoint}}' goomcafe_server-data)/photos/$photo\"" <<< "$photo_b64"
[ "$(https "/photos/$photo" | base64 -w0)" = "$photo_b64" ] || fail "the server does not serve the photo"
on systemctl start goomcafe-backup.service || { on journalctl -u goomcafe-backup --no-pager | tail -20; fail "the nightly backup failed"; }
on journalctl -u goomcafe-backup --no-pager --output cat | grep -E 'backup is done|Number of' | tail -3
info="$(pgbackrest info)"
grep -q 'cipher: aes-256-cbc' <<< "$info" || { printf '%s\n' "$info"; fail "the backups are not encrypted"; }
[ "$(grep -c 'full backup:' <<< "$info")" -ge 2 ] || { printf '%s\n' "$info"; fail "fewer than two full backups"; }
if docker exec "$backup" grep -rqa 'Before the updates' /srv/backups/cafe.test/db; then
  fail "the backup server can read a branch's name in the backups"
fi
docker exec "$backup" test -s "/srv/backups/cafe.test/photos/$photo" || fail "the photo is not on the backup server"
api POST /branches '{"name":"After the backup"}' > /dev/null
# The write-ahead log up to now, to the backup server (as within 15
# minutes by itself).
pgbackrest check > /dev/null
echo "Two full backups, encrypted; the photo; and the branch \"After the backup\", in the log only."

step "The first server is lost"
docker kill "$first" > /dev/null
echo "Switched off."

step "goomcafe-install --restore, on another new server, at another address"
new_server "$second"
host=restored.test
send_package "$new"
on bash -c 'cat > /root/backup.passphrase' <<< "$passphrase"
out="$(on bash -c "cd /root/goomcafe-$new && ./goomcafe-install --restore --host restored.test --test-certificates \
  $backup_args --backup-passphrase-file /root/backup.passphrase" 2>&1)" ||
  { printf '%s\n' "$out" | hide; fail "goomcafe-install --restore failed"; }
printf '%s\n' "$out" | hide | grep -v '^ Container '
grep -q "goomverify  *stored, but it does not open" <<< "$out" || fail "the restored key was not reported as not opening here"
expect_version "$new"
[ "$(migration)" = 34 ] || fail "the database is at migration $(migration), not 34"
login
expect_branches "Before the updates" "After the update" "After the backup"
[ "$(https "/photos/$photo" | base64 -w0)" = "$photo_b64" ] || fail "the photo was not restored"
on goomcafe keys set goomverify < "$work/goomverify.key"
grep -q '^goomverify  *stored$' <<< "$(on goomcafe keys status)" || fail "the Goom Verify key could not be stored again"
on systemctl start goomcafe-backup.service || { on journalctl -u goomcafe-backup --no-pager | tail -20; fail "the restored cafe's backup failed"; }
echo "The cafe runs at restored.test: its three branches, the owner's password, the photo; its key stored again; its backups go on."

printf '\ngoomcafe-install, goomcafe-update, the backups and the restore work on new Ubuntu 24.04 servers.\n'
