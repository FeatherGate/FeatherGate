#!/usr/bin/env bash
# Compile a checkout or an exported source directory. The caller supplies the C compiler.
set -euo pipefail
src=$(realpath -- "${1:-.}")
# Keep the original default for existing callers. The new install guide specifies build/feathergate.
out=$(realpath -m -- "${2:-build/gateway}")
mkdir -p -- "$(dirname -- "$out")"
cd "$src"
read -r version label < <(python3 -c 'import json; x=json.load(open("release.json")); print(x["version"],x["label"])')
[[ "$version" =~ ^[0-9.]+$ && "$label" =~ ^[a-zA-Z0-9.+_-]+$ ]]
link="-s -w"
if [[ "${STATIC:-0}" == 1 ]]; then
  link="$link -linkmode external -extldflags -static"
fi
# Checkouts and custom exports made before the rename only have cmd/gateway.
entry=./cmd/feathergate
if [[ ! -f "$entry/main.go" && -f ./cmd/gateway/main.go ]]; then
  entry=./cmd/gateway
fi
CGO_ENABLED=1 go build -buildvcs=false -trimpath -ldflags "$link -X main.version=$version -X main.commit=$label" -o "$out" "$entry"
"$out" version
