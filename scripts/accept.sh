#!/usr/bin/env bash
# The acceptance for this repo. Worker, reviewer and CI run this exact script.
# Bash 3.2 compatible (macOS). Goldens and live checks are added by the
# milestone that makes them true.
set -eu

cd "$(dirname "$0")/.."
scratch="$(mktemp -d)"
trap 'rm -r "$scratch"' EXIT
bin="$scratch/onq"

# staticcheck is installed with go install, which puts it in GOPATH/bin.
command -v staticcheck >/dev/null 2>&1 || PATH="$PATH:$(go env GOPATH)/bin"

echo "== gate"
go test -race ./...
test -z "$(gofmt -l .)"
go vet ./...
staticcheck ./...

echo "== build"
CGO_ENABLED=0 go build -trimpath -o "$bin" ./cmd/onq
ver="$("$bin" version)"
echo "$ver"
case "$ver" in "onq "?*) ;; *) echo "version output is not 'onq <version>'"; exit 1 ;; esac

echo "== fixture"
# Isolate everything that could touch real user data.
export HOME="$scratch/home" XDG_CACHE_HOME="$scratch/cache" XDG_CONFIG_HOME="$scratch/config"
export ONQ_DATA="$scratch/data"
mkdir -p "$HOME" "$XDG_CACHE_HOME" "$XDG_CONFIG_HOME"

echo "== goldens"
# M1 onward: one line per read command, diffed against testdata/golden/<name>.json.

echo "== live checks"
# An unknown command exits 2 (usage).
code=0
"$bin" nope >/dev/null 2>&1 || code=$?
test "$code" -eq 2
# Help lists a command that is not built yet and no escape character shows up
# when piped or under NO_COLOR.
esc="$(printf '\033')"
"$bin" help | grep -q 'serve'
if "$bin" help | grep -q "$esc"; then echo "escape code in piped help"; exit 1; fi
if NO_COLOR=1 "$bin" help | grep -q "$esc"; then echo "escape code under NO_COLOR"; exit 1; fi
# A command that is not built yet exits 1.
code=0
"$bin" serve >/dev/null 2>&1 || code=$?
test "$code" -eq 1
# M1 onward: invalid workflow exits 4. M2: retries then exit 5, secrets redacted.
# M3: a webhook posted to a running serve produces a run.

echo "accept: ok"
