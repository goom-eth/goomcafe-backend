#!/usr/bin/env bash
# Generates the clients from contract/openapi.yaml:
#
#   <out>/dart/goomcafe_api/          the waiter app's Dart package (OpenAPI Generator, "dart")
#   <out>/typescript/goomcafe-api.d.ts the web pages' TypeScript types (openapi-typescript)
#
# Usage: contract/tools/generate.sh [out]   (out defaults to contract/build/clients)
#
# It needs Docker and Node. ci/check.sh contract runs it, and checks that
# both clients compile, before every push that changes the contract. The
# versions are pinned, so the
# same contract always gives the same code. The Dart generator's version is
# the one the waiter app uses (its openapitools.json).
set -euo pipefail

GENERATOR_IMAGE="openapitools/openapi-generator-cli:v7.28.0"
OPENAPI_TYPESCRIPT="openapi-typescript@7.13.0"

# pwd -W: the C:/... path, which Docker and Node take, in Git Bash on Windows.
contract="$(cd "$(dirname "$0")/.." && { pwd -W 2>/dev/null || pwd; })"
out="${1:-$contract/build/clients}"
mkdir -p "$out"
out="$(cd "$out" && { pwd -W 2>/dev/null || pwd; })"

# The package's version follows the contract's info.version.
version="$(awk '/^info:/ { f = 1 } f && /^  version:/ { print $2; exit }' "$contract/openapi.yaml")"
if [ -z "$version" ]; then
  echo "generate.sh: no info.version in openapi.yaml" >&2
  exit 1
fi

rm -rf "$out/dart" "$out/typescript"
mkdir -p "$out/dart" "$out/typescript"

# The generated files belong to the user, not to root. Docker Desktop on
# Windows gives them to the user anyway, and its folders refuse a container
# that runs as Git Bash's user ID.
user=(--user "$(id -u):$(id -g)")
case "$(uname -s)" in MINGW* | MSYS* | CYGWIN*) user=() ;; esac

# Git Bash must not rewrite the container's paths (/contract, /out).
MSYS_NO_PATHCONV=1 docker run --rm "${user[@]}" \
  -v "$contract:/contract:ro" -v "$out/dart:/out" \
  "$GENERATOR_IMAGE" generate \
  --input-spec /contract/openapi.yaml \
  --generator-name dart \
  --output /out/goomcafe_api \
  --additional-properties "pubName=goomcafe_api,pubVersion=$version,pubDescription=The Goom Cafe API client generated from contract/openapi.yaml. Do not edit by hand." \
  --global-property apiTests=false,modelTests=false

npx --yes "$OPENAPI_TYPESCRIPT" "$contract/openapi.yaml" --output "$out/typescript/goomcafe-api.d.ts"

echo "Clients for contract version $version are in $out"
