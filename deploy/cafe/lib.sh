# shellcheck shell=bash
# What goomcafe-install and goomcafe-update share. Sourced, not run.
#
# A cafe's installation on its server:
#
#   /opt/goomcafe/cafe.env               the cafe's settings and secrets (root only)
#   /opt/goomcafe/releases/<version>/    each version's compose.yaml and Caddyfile
#   /opt/goomcafe/current                the version that runs (a link to one of them)
#   /opt/goomcafe/backups/               the copy of the database made before an update
#   /opt/goomcafe/backup/                the SSH key to the backup server, its host
#                                        key, and the time of the last backup
#   /opt/goomcafe/installed              written when goomcafe-install has finished
#   /usr/local/sbin/goomcafe-compose     docker compose, for this installation
#   /usr/local/sbin/goomcafe             the program's own commands (keys, setup, version)
#   /usr/local/sbin/goomcafe-app         gives the waiters' phones a new waiter app
#   /usr/local/sbin/goomcafe-backup      the backup, run every night by
#   /etc/systemd/system/goomcafe-backup.timer
#
# The data is in Docker volumes (goomcafe_db-data, goomcafe_server-data,
# goomcafe_caddy-data), which neither script ever removes.

GOOMCAFE_ROOT=/opt/goomcafe
env_file="$GOOMCAFE_ROOT/cafe.env"

# The package this script came in: its folder, and its version.
pkg="$(cd "$(dirname "$0")" && pwd)"
pkg_version="$(cat "$pkg/VERSION")"

say() { printf '%s\n' "$*"; }
step() { printf '\n== %s\n' "$*"; }
warn() { printf 'WARNING: %s\n' "$*" >&2; }
die() { printf '%s: %s\n' "$(basename "$0")" "$*" >&2; exit 1; }

need_root() {
  [ "$(id -u)" = 0 ] || die "run it as root (sudo $0 ...)"
}

# A version is part of an image's name and of a folder's.
check_version() {
  case "$1" in
    '' | *[!A-Za-z0-9._-]*) die "\"$1\" is not a version: letters, digits, '.', '_' and '-' only" ;;
  esac
}

# compose ARGS...: docker compose for the version in current.
compose() { /usr/local/sbin/goomcafe-compose "$@"; }

# The version that runs now, from the link current.
running_version() { basename "$(readlink -f "$GOOMCAFE_ROOT/current")"; }

# read_settings: the cafe's settings, as shell variables (CAFE_HOST, ...).
# They are not exported: Docker Compose would take a variable of the
# environment over cafe.env, and start the version read here even after
# cafe.env names another.
read_settings() {
  [ -f "$env_file" ] || die "$env_file is missing: is Goom Cafe installed here?"
  # shellcheck disable=SC1090
  . "$env_file"
}

# set_setting NAME VALUE: changes one line of cafe.env, keeping the rest.
set_setting() {
  tmp="$(mktemp "$GOOMCAFE_ROOT/.cafe.env.XXXXXX")"
  grep -v "^$1=" "$env_file" > "$tmp" || true
  printf '%s=%s\n' "$1" "$2" >> "$tmp"
  chmod 600 "$tmp"
  mv "$tmp" "$env_file"
}

# load_images: the images of this package, into Docker. Nothing is pulled.
load_images() {
  say "Loading the images of Goom Cafe $pkg_version ..."
  docker load --quiet --input "$pkg/images.tar"
}

# put_release: this package's files, as the version's folder. The link
# current is not moved.
put_release() {
  dir="$GOOMCAFE_ROOT/releases/$pkg_version"
  rm -rf "$dir"
  mkdir -p "$dir"
  cp "$pkg/compose.yaml" "$pkg/Caddyfile" "$pkg/VERSION" "$dir/"
  chmod 644 "$dir"/*
}

# use_release VERSION: moves the link current to that version's folder, in
# one step.
use_release() {
  ln -sfn "releases/$1" "$GOOMCAFE_ROOT/current.new"
  mv -T "$GOOMCAFE_ROOT/current.new" "$GOOMCAFE_ROOT/current"
}

# put_commands: the commands of this package, in /usr/local/sbin, and the
# backup's timer (switched on by goomcafe-install, when there are backups).
put_commands() {
  install -m 755 "$pkg/goomcafe-compose" /usr/local/sbin/goomcafe-compose
  install -m 755 "$pkg/goomcafe" /usr/local/sbin/goomcafe
  install -m 755 "$pkg/goomcafe-backup" /usr/local/sbin/goomcafe-backup
  install -m 755 "$pkg/goomcafe-app" /usr/local/sbin/goomcafe-app
  install -m 644 "$pkg/goomcafe-backup.service" "$pkg/goomcafe-backup.timer" /etc/systemd/system/
  systemctl daemon-reload
}

# pgbackrest ARGS...: pgBackRest, in the database's container.
pgbackrest() { compose exec -T --user postgres db pgbackrest "$@"; }

# backup_ssh ARGS...: SSH to the backup server, with the cafe's key, and its
# host key checked against the one goomcafe-install recorded.
backup_ssh() {
  ssh -i "$GOOMCAFE_ROOT/backup/id_ed25519" -p "$CAFE_BACKUP_PORT" -o BatchMode=yes \
    -o StrictHostKeyChecking=yes -o "UserKnownHostsFile=$GOOMCAFE_ROOT/backup/known_hosts" \
    "$CAFE_BACKUP_USER@$CAFE_BACKUP_HOST" "$@"
}

# start: every service of the version in current, until each is healthy.
start() {
  compose up --detach --wait --wait-timeout 300 --remove-orphans
}

# check_version_runs VERSION: the running program says it is that version.
check_version_runs() {
  got="$(compose exec -T server /goomcafe version)" || return 1
  case "$got" in
    "goomcafe-server $1 "*) say "$got" ;;
    *) warn "the server says \"$got\", not version $1"; return 1 ;;
  esac
}

# check_https: the cafe answers at its address, over HTTPS, with a
# certificate that is checked, and its database is ready. It asks this
# server itself (--resolve), so that it does not depend on the name's DNS.
# On a test server, Caddy's own root is trusted; on a cafe's, the public
# ones. TRIES seconds at most (default 60).
check_https() {
  tries="${1:-60}"
  ca=()
  if [ "${CAFE_CADDY_CERTS:-}" = local_certs ]; then
    root_crt="$GOOMCAFE_ROOT/caddy-root.crt"
    for _ in $(seq 1 30); do
      compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$root_crt" > /dev/null 2>&1 && break
      sleep 1
    done
    ca=(--cacert "$root_crt")
  fi
  for _ in $(seq 1 "$tries"); do
    if body="$(curl --silent --fail --max-time 5 "${ca[@]}" \
      --resolve "$CAFE_HOST:443:127.0.0.1" "https://$CAFE_HOST/readyz" 2> /dev/null)"; then
      case "$body" in
        *'"db":"ok"'*) say "https://$CAFE_HOST/readyz: $body"; return 0 ;;
      esac
    fi
    sleep 1
  done
  return 1
}
