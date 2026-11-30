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

# The secrets the valid fixtures use; the same values as internal/cli tests.
export ONQ_SECRET_CHAT_WEBHOOK="https://chat.example.com/hook"
export ONQ_SECRET_API_TOKEN="token-for-tests-7f3a"
export ONQ_SECRET_HOOK_TOKEN="hook-token-for-tests"
mkdir -p "$ONQ_DATA/workflows"
cp testdata/workflows/valid/*.yaml "$ONQ_DATA/workflows/"

echo "== goldens"
# validate --json for every invalid fixture, list --json for the valid set.
n=0
for f in testdata/workflows/invalid/*.yaml; do
  name="$(basename "$f" .yaml)"
  code=0
  "$bin" validate --json "$f" >"$scratch/got.json" || code=$?
  if [ "$code" -ne 4 ]; then echo "validate $f exited $code, want 4"; exit 1; fi
  diff -u "testdata/golden/validate/$name.json" "$scratch/got.json"
  n=$((n + 1))
done
if [ "$n" -lt 15 ]; then echo "want at least 15 invalid fixtures, have $n"; exit 1; fi
"$bin" list --json >"$scratch/got.json"
diff -u testdata/golden/list.json "$scratch/got.json"
"$bin" validate >/dev/null

echo "== FORMAT.md examples"
# Every yaml block in the doc follows a fixture marker, matches that file
# byte for byte and validates, so the doc cannot drift from the format.
mkdir "$scratch/doc"
awk -v dir="$scratch/doc" '
  /^<!-- fixture: .* -->$/ { fixture = $3; next }
  /^```yaml$/ {
    if (fixture == "") { print "FORMAT.md line " NR ": a yaml block without a fixture marker"; exit 1 }
    i++; out = dir "/" i ".yaml"; print fixture > (dir "/" i ".path"); inblock = 1; next
  }
  /^```$/ && inblock { inblock = 0; close(out); fixture = ""; next }
  inblock { print > out }
' docs/FORMAT.md
n=0
for f in "$scratch"/doc/*.yaml; do
  fixture="$(cat "${f%.yaml}.path")"
  cmp "$f" "$fixture" || { echo "FORMAT.md example differs from $fixture"; exit 1; }
  "$bin" validate "$f" >/dev/null
  n=$((n + 1))
done
if [ "$n" -lt 4 ]; then echo "want at least 4 examples in FORMAT.md, have $n"; exit 1; fi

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
# An invalid workflow exits 4 and names the step.
code=0
"$bin" validate testdata/workflows/invalid/undefined-secret.yaml >"$scratch/out.txt" || code=$?
test "$code" -eq 4
grep -q 'step "post": http.url: secret "chat" is not defined' "$scratch/out.txt"
# The sample from init validates and its command steps run: exit 0.
"$bin" init "$scratch/init" >/dev/null
"$bin" --data "$scratch/init" validate >/dev/null
"$bin" --data "$scratch/init" run hello >"$scratch/out.txt"
grep -q 'run hello: ok in ' "$scratch/out.txt"
# A workflow whose command fails exits 5 and does not run the steps after it.
code=0
"$bin" run command-fails >"$scratch/out.txt" || code=$?
test "$code" -eq 5
grep -q 'exit code 3: going wrong' "$scratch/out.txt"
if grep -q 'never' "$scratch/out.txt"; then echo "a step after the failure ran"; exit 1; fi
# A secret set in the environment never appears in run output.
"$bin" run secret-echo >"$scratch/out.txt"
"$bin" run secret-echo --json >>"$scratch/out.txt"
if grep -qF "$ONQ_SECRET_API_TOKEN" "$scratch/out.txt"; then echo "a secret appears in run output"; exit 1; fi
grep -qF '•••• ${secrets.api_token}' "$scratch/out.txt"
# M2: retries then exit 5, secrets redacted in history.
# M3: a webhook posted to a running serve produces a run.

echo "accept: ok"
