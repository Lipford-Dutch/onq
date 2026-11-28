#!/usr/bin/env bash
# The acceptance for this repo. Worker, reviewer and CI run this exact script.
# Bash 3.2 compatible (macOS). Passes once M0 lands; goldens and live checks are
# added by the milestone that makes them true.
set -eu

cd "$(dirname "$0")/.."
scratch="$(mktemp -d)"
trap 'rm -r "$scratch"' EXIT
bin="$scratch/on-cue"

echo "== gate"
go test -race ./...
test -z "$(gofmt -l .)"
go vet ./...
staticcheck ./...

echo "== build"
go build -trimpath -o "$bin" ./cmd/on-cue
"$bin" version

echo "== fixture"
# Isolate everything that could touch real user data.
export HOME="$scratch/home" XDG_CACHE_HOME="$scratch/cache" XDG_CONFIG_HOME="$scratch/config"
export ON_CUE_DATA="$scratch/data"
mkdir -p "$HOME" "$XDG_CACHE_HOME" "$XDG_CONFIG_HOME"

echo "== goldens"
# M1 onward: one line per read command, diffed against testdata/golden/<name>.json.

echo "== live checks"
# M1 onward: invalid workflow exits 4. M2: retries then exit 5, secrets redacted.
# M3: a webhook posted to a running serve produces a run.

echo "accept: ok"
