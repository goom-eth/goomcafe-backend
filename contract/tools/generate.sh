#!/usr/bin/env bash
# Generates the clients from contract/openapi.yaml:
#
#   <out>/dart/goomcafe_api/          the waiter app's Dart package (OpenAPI Generator, "dart")
#   <out>/typescript/goomcafe-api.d.ts the web pages' TypeScript types (openapi-typescript)
#
# Usage: contract/tools/generate.sh [out]   (out defaults to contract/build/clients)
#
# It needs Docker and Node. CI runs it on every change to the contract
# (.github/workflows/contract.yml), so nobody has to: the clients of any run
# are its "goomcafe-api-clients" artifact. The versions are pinned, so the
# same contract always gives the same code. The Dart generator's version is
# the one the waiter app uses (its openapitools.json).
set -euo pipefail

GENERATOR_IMAGE="openapitools/openapi-generator-cli:v7.28.0"
OPENAPI_TYPESCRIPT="openapi-typescript@7.13.0"

contract="$(cd "$(dirname "$0")/.." && pwd)"
out="${1:-$contract/build/clients}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"

# The package's version follows the contract's info.version.
version="$(awk '/^info:/ { f = 1 } f && /^  version:/ { print $2; exit }' "$contract/openapi.yaml")"
if [ -z "$version" ]; then
  echo "generate.sh: no info.version in openapi.yaml" >&2
  exit 1
fi

rm -rf "$out/dart" "$out/typescript"
mkdir -p "$out/dart" "$out/typescript"

docker run --rm --user "$(id -u):$(id -g)" \
  -v "$contract:/contract:ro" -v "$out/dart:/out" \
  "$GENERATOR_IMAGE" generate \
  --input-spec /contract/openapi.yaml \
  --generator-name dart \
  --output /out/goomcafe_api \
  --additional-properties "pubName=goomcafe_api,pubVersion=$version,pubDescription=The Goom Cafe API client generated from contract/openapi.yaml. Do not edit by hand." \
  --global-property apiTests=false,modelTests=false

npx --yes "$OPENAPI_TYPESCRIPT" "$contract/openapi.yaml" --output "$out/typescript/goomcafe-api.d.ts"

echo "Clients for contract version $version are in $out"
