#!/usr/bin/env bash
# Checks that the test server answers over HTTPS, with Caddy's certificate
# trusted (not skipped): /readyz with the database ready, the owner's login,
# and who the login is.
#
# Usage, from deploy/test with the server up:  ./smoke.sh PHONE PASSWORD
set -euo pipefail
cd "$(dirname "$0")"

phone="${1:?usage: smoke.sh PHONE PASSWORD}"
password="${2:?usage: smoke.sh PHONE PASSWORD}"
host="${GOOMCAFE_TEST_HOST:-localhost}"
port="${GOOMCAFE_TEST_HTTPS_PORT:-8443}"
base="https://$host:$port"

ca="$(mktemp)"
trap 'rm -f "$ca"' EXIT
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$ca" >/dev/null

# --ssl-no-revoke: Windows' curl otherwise asks for a revocation list that a
# private certificate authority does not publish. Elsewhere it does nothing.
# The certificate itself is checked, against Caddy's root.
https() { curl --fail --silent --show-error --ssl-no-revoke --cacert "$ca" "$@"; }

# Only curl, sed and the shell: no jq, so it runs on any developer's machine.
json_string() { printf '"%s"' "$(printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g')"; }
expect() { # expect NAME BODY TEXT: BODY must contain TEXT
  case "$2" in
    *"$3"*) ;;
    *) echo "$1 answered: $2" >&2; exit 1 ;;
  esac
}

echo "GET $base/readyz"
expect /readyz "$(https "$base/readyz")" '"db":"ok"'

echo "POST $base/api/v1/auth/login/owner"
# The answer holds the token, so it is not printed.
login="$(https --header 'Content-Type: application/json' \
  --data "{\"phone\":$(json_string "$phone"),\"password\":$(json_string "$password")}" \
  "$base/api/v1/auth/login/owner")"
token="$(printf '%s' "$login" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')"
if [ -z "$token" ]; then
  echo "The login's answer holds no token." >&2
  exit 1
fi
if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::add-mask::$token"; fi

echo "GET $base/api/v1/me"
expect /me "$(https --header "Authorization: Bearer $token" "$base/api/v1/me")" '"role":"owner"'

echo "The test server answers over HTTPS at $base."
