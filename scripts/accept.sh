#!/usr/bin/env bash
# The acceptance for this repo. Worker, reviewer and CI run this exact script.
# Bash 3.2 compatible (macOS).
set -eu

cd "$(dirname "$0")/.."
scratch="$(mktemp -d)"
serve_pid=""
# The bash of macOS ends with 0 when a variable is not set and there is a trap,
# so only a script that got to its last line has passed.
finished=""
# Stop a serve the live checks started, even when a check fails.
cleanup() {
  local status=$?
  if [ -n "$serve_pid" ]; then kill "$serve_pid" 2>/dev/null || true; wait "$serve_pid" 2>/dev/null || true; fi
  rm -r "$scratch"
  [ -n "$finished" ] || [ "$status" -ne 0 ] || status=1
  exit "$status"
}
trap cleanup EXIT
bin="$scratch/onq"

# staticcheck is installed with go install, which puts it in GOPATH/bin.
command -v staticcheck >/dev/null 2>&1 || PATH="$PATH:$(go env GOPATH)/bin"

# The Go caches stay where they are when HOME moves below, so a build later in
# the script does not download the modules again into the scratch folder.
GOMODCACHE="$(go env GOMODCACHE)"
GOCACHE="$(go env GOCACHE)"
export GOMODCACHE GOCACHE

echo "== gate"
go test -race ./...
test -z "$(gofmt -l .)"
go vet ./...
staticcheck ./...

echo "== build"
CGO_ENABLED=0 go build -trimpath -o "$bin" ./cmd/onq
# Only a binary built with the onq_test_clock tag honors ONQ_TEST_CLOCK; the
# history goldens below use it, and $bin, built as a release is, must not.
CGO_ENABLED=0 go build -trimpath -tags onq_test_clock -o "$scratch/onq-testclock" ./cmd/onq
# The fake MCP server the live checks call. Built here, before HOME moves.
CGO_ENABLED=0 go build -o "$scratch/fakemcp" ./internal/mcp/mcpfake/fakemcp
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
# The MCP servers and the agents the valid fixtures name.
cat testdata/config/mcp-servers.yaml testdata/config/agents.yaml >"$ONQ_DATA/config.yaml"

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
# A config marker is a config.yaml example: it must load.
mkdir "$scratch/doc"
awk -v dir="$scratch/doc" '
  /^<!-- (fixture|config): .* -->$/ { kind = $2; fixture = $3; next }
  /^```yaml$/ {
    if (fixture == "") { print "FORMAT.md line " NR ": a yaml block without a fixture marker"; exit 1 }
    i++; out = dir "/" i ".yaml"; print kind " " fixture > (dir "/" i ".path"); inblock = 1; next
  }
  /^```$/ && inblock { inblock = 0; close(out); fixture = ""; next }
  inblock { print > out }
' docs/FORMAT.md
n=0
for f in "$scratch"/doc/*.yaml; do
  read -r kind fixture <"${f%.yaml}.path"
  cmp "$f" "$fixture" || { echo "FORMAT.md example differs from $fixture"; exit 1; }
  if [ "$kind" = "config:" ]; then
    mkdir -p "$scratch/doc-config/workflows"
    cp "$f" "$scratch/doc-config/config.yaml"
    "$bin" --data "$scratch/doc-config" validate >/dev/null
  else
    "$bin" validate "$f" >/dev/null
    n=$((n + 1))
  fi
done
if [ "$n" -lt 4 ]; then echo "want at least 4 examples in FORMAT.md, have $n"; exit 1; fi

echo "== live checks"
# An unknown command exits 2 (usage).
code=0
"$bin" nope >/dev/null 2>&1 || code=$?
test "$code" -eq 2
# Help lists serve and no escape character shows up
# when piped or under NO_COLOR.
esc="$(printf '\033')"
"$bin" help | grep -q 'serve'
if "$bin" help | grep -q "$esc"; then echo "escape code in piped help"; exit 1; fi
if NO_COLOR=1 "$bin" help | grep -q "$esc"; then echo "escape code under NO_COLOR"; exit 1; fi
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
# Run history, retries and secrets.
# History goldens. ONQ_TEST_CLOCK, set only by the tests and this script and
# honored only by a binary built with -tags onq_test_clock,
# starts every run at a fixed time and moves 10ms per clock read, so times
# and durations are the same on every machine and a retry's wait takes no
# real time; TZ=UTC fixes the local time the text output shows.
hist="$scratch/hist"
mkdir -p "$hist/workflows"
cp testdata/workflows/valid/*.yaml "$hist/workflows/"
for run in command-fails:5 retry-fails:5 secret-echo:0 early-stop:0; do
  code=0
  ONQ_TEST_CLOCK=2026-11-30T09:00:00Z "$scratch/onq-testclock" --data "$hist" run "${run%%:*}" >/dev/null || code=$?
  if [ "$code" -ne "${run##*:}" ]; then echo "run ${run%%:*} exited $code, want ${run##*:}"; exit 1; fi
done
"$bin" --data "$hist" runs --json >"$scratch/got.json"
diff -u testdata/golden/runs.json "$scratch/got.json"
for id in 2 3; do
  "$bin" --data "$hist" show "$id" --json >"$scratch/got.json"
  diff -u "testdata/golden/show-$id.json" "$scratch/got.json"
done
TZ=UTC "$bin" --data "$hist" runs >"$scratch/got.txt"
diff -u testdata/golden/runs.txt "$scratch/got.txt"
TZ=UTC "$bin" --data "$hist" show 2 >"$scratch/got.txt"
diff -u testdata/golden/show-2.txt "$scratch/got.txt"
# An unknown run id exits 3.
code=0
"$bin" --data "$hist" show 99 >/dev/null 2>&1 || code=$?
test "$code" -eq 3
# The release-built binary ignores ONQ_TEST_CLOCK: its run starts now.
noclock="$scratch/noclock"
mkdir -p "$noclock/workflows"
cp testdata/workflows/valid/early-stop.yaml "$noclock/workflows/"
ONQ_TEST_CLOCK=2026-11-30T09:00:00Z "$bin" --data "$noclock" run early-stop >/dev/null
if "$bin" --data "$noclock" runs --json | grep -q '2026-11-30T09:00'; then echo "a release build honored ONQ_TEST_CLOCK"; exit 1; fi
# A step that always fails is tried the set number of times, on the real
# clock (2s, then 4s), and the run exits 5.
code=0
"$bin" run retry-fails >"$scratch/out.txt" || code=$?
test "$code" -eq 5
test "$(grep -c 'exit code 1: still down' "$scratch/out.txt")" -eq 3
grep -q 'attempt 3 of 3' "$scratch/out.txt"
if grep -q 'never' "$scratch/out.txt"; then echo "a step after the failure ran"; exit 1; fi
# A secret set with onq secrets set and echoed by a command step is absent
# from run and show output and from the database file.
sec="$scratch/sec"
mkdir -p "$sec/workflows"
cat >"$sec/workflows/leak.yaml" <<'YAML'
name: Echo a secret
on:
  webhook:
    path: /hooks/leak
steps:
  - name: echo
    command:
      shell: echo "out $V"; echo "err $V" >&2; exit 1
      env:
        V: ${secrets.planted}
YAML
planted="accept-planted-9f2c71"
printf '%s\n' "$planted" | "$bin" --data "$sec" secrets set planted >/dev/null
"$bin" --data "$sec" secrets list | grep -qx planted
"$bin" --data "$sec" run leak >"$scratch/out.txt" 2>&1 || true
"$bin" --data "$sec" --json run leak >>"$scratch/out.txt" 2>&1 || true
"$bin" --data "$sec" show 1 >>"$scratch/out.txt"
"$bin" --data "$sec" show 1 --json >>"$scratch/out.txt"
if grep -qF "$planted" "$scratch/out.txt"; then echo "a secret appears in run or show output"; exit 1; fi
grep -qF '•••• ${secrets.planted}' "$scratch/out.txt"
if command -v strings >/dev/null 2>&1; then
  if cat "$sec"/onq.db* | strings | grep -qF "$planted"; then echo "a secret is in the database"; exit 1; fi
fi
if grep -aqF "$planted" "$sec"/onq.db*; then echo "a secret is in the database"; exit 1; fi
# The secrets file is refused when other users can read it.
chmod 644 "$sec/secrets"
code=0
"$bin" --data "$sec" secrets list >/dev/null 2>"$scratch/err.txt" || code=$?
test "$code" -eq 1
grep -q 'chmod 600' "$scratch/err.txt"
# Four runs started at once are all stored.
par="$scratch/par"
mkdir -p "$par/workflows"
cp testdata/workflows/valid/early-stop.yaml "$par/workflows/"
for i in 1 2 3 4; do "$bin" --data "$par" run early-stop >/dev/null & done
wait
test "$("$bin" --data "$par" runs --json | grep -o '"id":' | wc -l | tr -d ' ')" -eq 4
# The fake MCP server over stdio: its tools match a golden, a workflow
# calls echo and the next step uses the output, and no server is left.
mkdir -p "$scratch/mcp/workflows"
cp testdata/workflows/mcp/*.yaml "$scratch/mcp/workflows/"
printf 'mcp_servers:\n  fake:\n    command: ["%s", -log, "%s"]\n' "$scratch/fakemcp" "$scratch/fakemcp.log" >"$scratch/mcp/config.yaml"
"$bin" --data "$scratch/mcp" mcp list fake --json >"$scratch/got.json"
diff -u testdata/golden/mcp-list-fake.json "$scratch/got.json"
"$bin" --data "$scratch/mcp" validate --online >/dev/null
printf '{"word": "hello"}' >"$scratch/payload.json"
"$bin" --data "$scratch/mcp" run echo-chain --payload "$scratch/payload.json" >"$scratch/out.txt"
"$bin" --data "$scratch/mcp" run echo-chain --payload "$scratch/payload.json" --json >>"$scratch/out.txt"
grep -q 'run echo-chain: ok in ' "$scratch/out.txt"
grep -q 'heard: hello hello' "$scratch/out.txt"
# The history shows the mcp step with its output.
"$bin" --data "$scratch/mcp" show 1 --json >"$scratch/show.json"
grep -qF '"name":"say","kind":"mcp","status":"ok"' "$scratch/show.json"
grep -qF '"text":"hello hello"' "$scratch/show.json"
"$bin" --data "$scratch/mcp" show 1 | grep -q 'say'
for pid in $(awk '$1 == "start" {print $2}' "$scratch/fakemcp.log"); do
  tries=0
  while kill -0 "$pid" 2>/dev/null; do
    tries=$((tries + 1))
    if [ "$tries" -gt 30 ]; then echo "fakemcp $pid is still running"; exit 1; fi
    sleep 0.1
  done
done
# The agent step, with no model: the agents list matches a golden; a shell
# script stands in for an agent, gets the prompt and the input on standard
# input, answers in fenced JSON that the next step reads; a secret it is
# given and echoes back is absent from run and show output and from the
# database; a timeout kills the agent and what it started.
mkdir -p "$scratch/agents-list"
cp testdata/config/agents.yaml "$scratch/agents-list/config.yaml"
"$bin" --data "$scratch/agents-list" agents list --json >"$scratch/got.json"
diff -u testdata/golden/agents-list.json "$scratch/got.json"
ag="$scratch/agent"
mkdir -p "$ag/workflows"
cat >"$scratch/fake-agent.sh" <<'SH'
cat >"$AGENT_STDIN"
printf '```json\n{"urgent": true, "summary": "said %s"}\n```\n' "$AGENT_TOKEN"
SH
{
  printf 'agents:\n  fake:\n    command: [sh, "%s"]\n' "$scratch/fake-agent.sh"
  printf '    env: {AGENT_STDIN: "%s", AGENT_TOKEN: "${secrets.agent_token}"}\n' "$scratch/agent-stdin.txt"
  printf '  slow:\n    command: [sh, -c, '"'"'sleep 37 & echo $! >"$PID_FILE"; wait'"'"']\n'
  printf '    env: {PID_FILE: "%s"}\n' "$scratch/agent.pid"
} >"$ag/config.yaml"
cat >"$ag/workflows/triage.yaml" <<'YAML'
name: Agent triage
on:
  webhook:
    path: /hooks/triage
steps:
  - name: triage
    agent:
      use: fake
      prompt: Is this urgent?
      input: ${trigger.body}
      json: true
  - name: alert
    if: ${steps.triage.json.urgent == true}
    command:
      argv: [echo, "alert: ${steps.triage.json.summary}"]
YAML
printf 'name: Slow agent\non:\n  webhook:\n    path: /hooks/slow\nsteps:\n  - name: think\n    timeout: 1s\n    agent:\n      use: slow\n      prompt: take your time\n' >"$ag/workflows/slow.yaml"
agent_secret="accept-agent-secret-5d8e"
printf '%s\n' "$agent_secret" | "$bin" --data "$ag" secrets set agent_token >/dev/null
"$bin" --data "$ag" agents list | grep -q '^fake  *command  *sh '
"$bin" --data "$ag" validate >/dev/null
printf '{"body": {"text": "checkout is down"}}' >"$scratch/payload.json"
"$bin" --data "$ag" run triage --payload "$scratch/payload.json" >"$scratch/out.txt"
"$bin" --data "$ag" --json run triage --payload "$scratch/payload.json" >>"$scratch/out.txt"
"$bin" --data "$ag" show 1 >>"$scratch/out.txt"
"$bin" --data "$ag" show 1 --json >>"$scratch/out.txt"
printf 'Is this urgent?\n\n{\n  "text": "checkout is down"\n}' | cmp - "$scratch/agent-stdin.txt"
grep -q 'run triage: ok in ' "$scratch/out.txt"
grep -qF 'alert: said •••• ${secrets.agent_token}' "$scratch/out.txt"
if grep -qF "$agent_secret" "$scratch/out.txt"; then echo "a secret appears in agent run or show output"; exit 1; fi
if grep -aqF "$agent_secret" "$ag"/onq.db*; then echo "a secret is in the database"; exit 1; fi
# An agent named in a step that is not in config.yaml fails validate, which names the ones that are.
printf 'name: Unknown agent\non:\n  webhook:\n    path: /hooks/x\nsteps:\n  - name: ask\n    agent:\n      use: nobody\n      prompt: hi\n' >"$scratch/unknown-agent.yaml"
code=0
"$bin" --data "$ag" validate "$scratch/unknown-agent.yaml" >"$scratch/out.txt" || code=$?
test "$code" -eq 4
grep -qF 'agent "nobody" is not in config.yaml; the agents are fake and slow' "$scratch/out.txt"
code=0
"$bin" --data "$ag" run slow >"$scratch/out.txt" || code=$?
test "$code" -eq 5
grep -q 'timed out after 1s' "$scratch/out.txt"
pid="$(cat "$scratch/agent.pid")"
tries=0
while kill -0 "$pid" 2>/dev/null; do
  tries=$((tries + 1))
  if [ "$tries" -gt 30 ]; then echo "the agent's child $pid outlived the timeout"; kill "$pid"; exit 1; fi
  sleep 0.1
done
# Serve. It starts on a free port; the address comes from its log and
# readiness from /healthz, never from sleeping a fixed time.
srv="$scratch/serve"
mkdir -p "$srv/workflows"
hook() {
  printf 'name: Hello hook\non:\n  webhook:\n    path: %s\n    secret: hook_token\nsteps:\n  - name: say\n    command:\n      argv: [echo, "%s ${trigger.body.word}"]\n' "$1" "$2" >"$srv/workflows/hello.yaml"
}
hook /hooks/hello v1
# burst keeps the default overlap for a webhook: queue.
printf 'name: Burst\non:\n  webhook:\n    path: /hooks/burst\nsteps:\n  - name: say\n    command:\n      argv: [echo, "n ${trigger.body.word}"]\n' >"$srv/workflows/burst.yaml"
# sync webhook: responds immediately with JSON while a background step finishes.
cat >"$srv/workflows/sync-hook.yaml" <<'YAML'
name: Sync hook
on:
  webhook:
    path: /hooks/sync
    respond:
      mode: sync
      timeout: 5s
steps:
  - name: reply
    respond:
      status: 200
      json:
        challenge: ${trigger.body.challenge}
  - name: after
    command:
      argv: [echo, "bg ${trigger.body.challenge}"]
YAML
"$bin" --data "$srv" serve --listen 127.0.0.1:0 2>"$scratch/serve.log" &
serve_pid=$!
# wait_for <tries of 0.1s> <command...>: retry until the command succeeds.
wait_for() {
  tries=$1; shift
  while ! "$@" >/dev/null 2>&1; do
    tries=$((tries - 1))
    if [ "$tries" -le 0 ]; then echo "timed out waiting for: $*"; cat "$scratch/serve.log"; exit 1; fi
    sleep 0.1
  done
}
wait_for 100 grep -q 'event=listening' "$scratch/serve.log"
base="http://$(sed -n 's/.*event=listening addr=\([^ ]*\).*/\1/p' "$scratch/serve.log" | head -n 1)"
wait_for 100 curl -fsS "$base/healthz"
grep -q '"workflows":3' <<<"$(curl -fsS "$base/healthz")"
# The probe the Docker HEALTHCHECK runs: ok against this serve, 1 when
# nothing listens.
"$bin" --data "$srv" healthcheck --listen "${base#http://}" | grep -q '^healthy: onq '
code=0
"$bin" --data "$srv" healthcheck --listen 127.0.0.1:1 >/dev/null 2>&1 || code=$?
test "$code" -eq 1
grep -q 'web=open-loopback' "$scratch/serve.log"
test "$(curl -sS -o /dev/null -w '%{http_code}' "$base/")" = 200
# post <path> <secret> <word>: prints the status code; the body goes to post.json.
post() {
  curl -sS -o "$scratch/post.json" -w '%{http_code}' -X POST "$base$1" \
    -H "X-OnQ-Secret: $2" -H 'Content-Type: application/json' -d "{\"word\": \"$3\"}"
}
# accepted <path> <secret> <word>: the post is answered 202.
accepted() { test "$(post "$@")" = 202; }
# run_ok <id>: the run is ok in runs --json.
run_ok() { "$bin" --data "$srv" runs --json | grep -q "{\"id\":$1,[^}]*\"status\":\"ok\""; }
# A webhook with the right secret produces a run that runs --json shows as ok.
test "$(post /hooks/hello "$ONQ_SECRET_HOOK_TOKEN" one)" = 202
id="$(sed -n 's/.*"run_id":\([0-9]*\).*/\1/p' "$scratch/post.json")"
test -n "$id"
wait_for 100 run_ok "$id"
"$bin" --data "$srv" show "$id" --json | grep -qF 'v1 one'
# A wrong or missing secret is 401 and creates no run.
test "$(post /hooks/hello wrong-secret two)" = 401
test "$(post /hooks/hello '' two)" = 401
test "$("$bin" --data "$srv" runs hello --json | grep -o '"id":' | wc -l | tr -d ' ')" -eq 1
# Ten webhooks at once to a workflow with the default overlap all run, one
# after another, and none is skipped.
pids=""
for i in 1 2 3 4 5 6 7 8 9 10; do
  curl -sS -o /dev/null -w '%{http_code}\n' -X POST "$base/hooks/burst" -H 'Content-Type: application/json' \
    -d "{\"word\": \"$i\"}" >>"$scratch/burst.txt" &
  pids="$pids $!"
done
for p in $pids; do wait "$p"; done
test "$(grep -c '^202$' "$scratch/burst.txt")" -eq 10
burst_ok() { test "$("$bin" --data "$srv" runs burst --json | grep -o '"status":"ok"' | wc -l | tr -d ' ')" -eq 10; }
wait_for 100 burst_ok
if "$bin" --data "$srv" runs burst --json | grep -q '"status":"skipped"'; then echo "a burst webhook was skipped"; exit 1; fi
# An unknown path is 404.
test "$(post /hooks/nope "$ONQ_SECRET_HOOK_TOKEN" x)" = 404
# A synchronous webhook returns the respond step's JSON and runs later steps in the background.
sync_code="$(curl -sS -D "$scratch/sync.head" -o "$scratch/sync.json" -w '%{http_code}' -X POST "$base/hooks/sync" \
  -H 'Content-Type: application/json' -d '{"challenge":"accept-sync-42"}')"
test "$sync_code" = 200
grep -qF '{"challenge":"accept-sync-42"}' "$scratch/sync.json"
sync_id="$(tr -d '\r' <"$scratch/sync.head" | sed -n 's/^[Xx]-[Oo]n[Qq]-[Rr]un-[Ii]d: *\([0-9]*\).*/\1/p')"
test -n "$sync_id"
wait_for 100 run_ok "$sync_id"
"$bin" --data "$srv" show "$sync_id" --json | grep -qF 'bg accept-sync-42'
# Editing the workflow while serve runs takes effect: the new path answers.
hook /hooks/hello-again v2
wait_for 100 accepted /hooks/hello-again "$ONQ_SECRET_HOOK_TOKEN" three
id="$(sed -n 's/.*"run_id":\([0-9]*\).*/\1/p' "$scratch/post.json")"
wait_for 100 run_ok "$id"
"$bin" --data "$srv" show "$id" --json | grep -qF 'v2 three'
test "$(post /hooks/hello "$ONQ_SECRET_HOOK_TOKEN" x)" = 404
# An invalid edit is logged and the last good version keeps answering.
printf 'name: Broken\non: {}\nsteps: []\n' >"$srv/workflows/hello.yaml"
wait_for 100 grep -q 'event=invalid workflow=hello' "$scratch/serve.log"
grep -q 'event=kept workflow=hello' "$scratch/serve.log"
grep -q '"invalid":1' <<<"$(curl -fsS "$base/healthz")"
test "$(post /hooks/hello-again "$ONQ_SECRET_HOOK_TOKEN" four)" = 202
# A second serve on the same data folder refuses and names the first.
code=0
"$bin" --data "$srv" serve --listen 127.0.0.1:0 >/dev/null 2>"$scratch/err.txt" || code=$?
test "$code" -eq 1
grep -q "process $serve_pid" "$scratch/err.txt"
# No secret and no body in the log, and every line is key=value with a UTC time.
if grep -qF "$ONQ_SECRET_HOOK_TOKEN" "$scratch/serve.log"; then echo "a secret is in the serve log"; exit 1; fi
if grep -q 'three' "$scratch/serve.log"; then echo "a payload is in the serve log"; exit 1; fi
if grep -vqE '^time=[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z event=[a-z-]+' "$scratch/serve.log"; then echo "a serve log line is not key=value"; exit 1; fi
# The web UI on the same serve. The workflows page answers with the
# CSP header and names a workflow, a webhook run's page shows its status
# word, and a re-run posted without the form's token is refused.
curl -sS -D "$scratch/ui.head" -o "$scratch/ui.html" "$base/"
grep -q '^HTTP/1.1 200' "$scratch/ui.head"
grep -qi "^content-security-policy: default-src 'none'" "$scratch/ui.head"
grep -q 'Burst' "$scratch/ui.html"
grep -q '</svg>ok</span>' <<<"$(curl -fsS "$base/runs/$id")"
test "$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$base/runs/$id/rerun")" = 403
# /settings shows the version and secret names (never values), and
# POST /theme sets onq_theme and returns to the page.
ver_html="$(printf '%s' "${ver#onq }" | sed 's/+/\&\#43;/g')"
curl -sS -D "$scratch/settings.head" -o "$scratch/settings.html" "$base/settings"
grep -q '^HTTP/1.1 200' "$scratch/settings.head"
grep -qF "$ver_html" "$scratch/settings.html"
if grep -qF "$ONQ_SECRET_HOOK_TOKEN" "$scratch/settings.html"; then echo "a secret value appears on /settings"; exit 1; fi
curl -sS -c "$scratch/cookies.txt" -o "$scratch/theme-page.html" "$base/settings"
csrf="$(sed -n 's/.*name="csrf" value="\([^"]*\)".*/\1/p' "$scratch/theme-page.html" | head -n 1)"
test -n "$csrf"
test "$(curl -sS -b "$scratch/cookies.txt" -c "$scratch/cookies.txt" -o /dev/null -w '%{http_code}' \
  -X POST "$base/theme" -H "Origin: $base" -d "csrf=$csrf&theme=dark&return=/settings")" = 303
grep -q 'onq_theme[[:space:]]dark' "$scratch/cookies.txt"
grep -q 'data-theme="dark"' <<<"$(curl -fsS -b "$scratch/cookies.txt" "$base/settings")"
# Create a workflow through the browser form, fire it, refuse an invalid
# edit without touching disk, and delete it (runs stay in history).
curl -sS -b "$scratch/cookies.txt" -c "$scratch/cookies.txt" -o "$scratch/new-wf.html" "$base/new"
grep -q 'New workflow' "$scratch/new-wf.html"
csrf="$(sed -n 's/.*name="csrf" value="\([^"]*\)".*/\1/p' "$scratch/new-wf.html" | head -n 1)"
test -n "$csrf"
browser_yaml="$(printf 'name: Browser flow\non:\n  webhook:\n    path: /hooks/browser\nsteps:\n  - name: say\n    command:\n      argv: [echo, from-browser]\n')"
test "$(curl -sS -b "$scratch/cookies.txt" -o /dev/null -w '%{http_code}' \
  -X POST "$base/workflows" -H "Origin: $base" \
  --data-urlencode "csrf=$csrf" --data-urlencode "slug=browser-flow" \
  --data-urlencode "text=$browser_yaml" --data-urlencode "action=save")" = 303
test -f "$srv/workflows/browser-flow.yaml"
grep -q 'Browser flow' <<<"$(curl -fsS -b "$scratch/cookies.txt" "$base/workflows/browser-flow")"
fire_loc="$(curl -sS -b "$scratch/cookies.txt" -D "$scratch/fire.head" -o /dev/null -w '%{http_code}' \
  -X POST "$base/workflows/browser-flow/run" -H "Origin: $base" \
  --data-urlencode "csrf=$csrf" --data-urlencode 'payload={}')"
test "$fire_loc" = 303
browser_run_id="$(sed -n 's/^[Ll]ocation: \/runs\/\([0-9]*\).*/\1/p' "$scratch/fire.head" | tr -d '\r')"
test -n "$browser_run_id"
wait_for 100 run_ok "$browser_run_id"
curl -sS -b "$scratch/cookies.txt" -o "$scratch/edit-wf.html" "$base/workflows/browser-flow/edit"
wf_hash="$(sed -n 's/.*name="hash" value="\([^"]*\)".*/\1/p' "$scratch/edit-wf.html" | head -n 1)"
test -n "$wf_hash"
cp "$srv/workflows/browser-flow.yaml" "$scratch/browser-flow.before.yaml"
test "$(curl -sS -b "$scratch/cookies.txt" -o "$scratch/edit-bad.html" -w '%{http_code}' \
  -X POST "$base/workflows/browser-flow/edit" -H "Origin: $base" \
  --data-urlencode "csrf=$csrf" --data-urlencode "hash=$wf_hash" \
  --data-urlencode "$(printf 'text=name: Bad\non: {}\nsteps: []\n')" --data-urlencode "action=save")" = 422
cmp "$scratch/browser-flow.before.yaml" "$srv/workflows/browser-flow.yaml"
test "$(curl -sS -b "$scratch/cookies.txt" -o /dev/null -w '%{http_code}' \
  -X POST "$base/workflows/browser-flow/delete" -H "Origin: $base" \
  --data-urlencode "csrf=$csrf")" = 303
test ! -e "$srv/workflows/browser-flow.yaml"
"$bin" --data "$srv" runs browser-flow --json | grep -q "\"id\":$browser_run_id"
# SIGTERM stops it cleanly: exit 0.
kill -TERM "$serve_pid"
code=0
wait "$serve_pid" || code=$?
serve_pid=""
test "$code" -eq 0
grep -q 'event=stopped' "$scratch/serve.log"

# Beyond loopback. With no password serve refuses to start and says
# how to set one; with one, the pages want a login while /healthz and the
# webhooks still answer.
code=0
"$bin" --data "$srv" serve --listen 0.0.0.0:0 >/dev/null 2>"$scratch/err.txt" || code=$?
test "$code" -eq 1
grep -q 'onq secrets set web_password' "$scratch/err.txt"
ONQ_SECRET_WEB_PASSWORD="accept-web-password-1" "$bin" --data "$srv" serve --listen 0.0.0.0:0 2>"$scratch/serve2.log" &
serve_pid=$!
wait_for 100 grep -q 'event=listening' "$scratch/serve2.log"
port="$(sed -n 's/.*event=listening addr=[^ ]*:\([0-9][0-9]*\) .*/\1/p' "$scratch/serve2.log" | head -n 1)"
base="http://127.0.0.1:$port"
wait_for 100 curl -fsS "$base/healthz"
test "$(curl -sS -o /dev/null -w '%{http_code} %{redirect_url}' "$base/")" = "303 $base/login"
test "$(curl -sS -o /dev/null -w '%{http_code}' "$base/runs")" = 303
test "$(post /hooks/burst "" five)" = 202
kill -TERM "$serve_pid"
code=0
wait "$serve_pid" || code=$?
serve_pid=""
test "$code" -eq 0

# Loopback with a password: the pages want the login there too, since a tunnel
# or a proxy on this machine reaches loopback for the whole internet.
ONQ_SECRET_WEB_PASSWORD="accept-web-password-1" "$bin" --data "$srv" serve --listen 127.0.0.1:0 2>"$scratch/serve3.log" &
serve_pid=$!
wait_for 100 grep -q 'event=listening' "$scratch/serve3.log"
grep -q 'web=password' "$scratch/serve3.log"
base="http://$(sed -n 's/.*event=listening addr=\([^ ]*\).*/\1/p' "$scratch/serve3.log" | head -n 1)"
wait_for 100 curl -fsS "$base/healthz"
test "$(curl -sS -o /dev/null -w '%{http_code} %{redirect_url}' "$base/")" = "303 $base/login"
test "$(post /hooks/burst "" six)" = 202
kill -TERM "$serve_pid"
wait "$serve_pid" || true
serve_pid=""
# Trusting a proxy with no password does not start.
printf 'trust_proxy: true\n' >"$srv/config.yaml"
code=0
"$bin" --data "$srv" serve --listen 127.0.0.1:0 >/dev/null 2>"$scratch/err.txt" || code=$?
test "$code" -eq 1
grep -q 'trust_proxy' "$scratch/err.txt"
rm "$srv/config.yaml"

# OnQ as an MCP server over stdio and over HTTP on serve.
mcpsrv="$scratch/mcp-serve"
mkdir -p "$mcpsrv/workflows"
cp testdata/workflows/valid/early-stop.yaml "$mcpsrv/workflows/"
: >"$scratch/mcp-stdio.out"
{
  printf '%s\n' \
    '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"accept","version":"1"}}}' \
    '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
    '{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}' \
    '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"run_workflow","arguments":{"slug":"early-stop"}}}'
  tries=100
  while ! grep -q '"id":3' "$scratch/mcp-stdio.out" 2>/dev/null; do
    tries=$((tries - 1))
    [ "$tries" -le 0 ] && break
    sleep 0.05
  done
} | "$bin" --data "$mcpsrv" mcp serve >"$scratch/mcp-stdio.out" 2>"$scratch/mcp-stdio.err"
grep -q '"list_workflows"' "$scratch/mcp-stdio.out"
grep -q '"run_workflow"' "$scratch/mcp-stdio.out"
grep -q '"run_id":1' "$scratch/mcp-stdio.out"
"$bin" --data "$mcpsrv" runs --json | grep -q '"trigger":"mcp"'

# HTTP POST /mcp: 404 without mcp_token, 401 without Bearer token, 200 with it.
"$bin" --data "$srv" serve --listen 127.0.0.1:0 2>"$scratch/serve-nomcp.log" &
serve_pid=$!
wait_for 100 grep -q 'event=listening' "$scratch/serve-nomcp.log"
grep -q 'mcp=off' "$scratch/serve-nomcp.log"
base="http://$(sed -n 's/.*event=listening addr=\([^ ]*\).*/\1/p' "$scratch/serve-nomcp.log" | head -n 1)"
wait_for 100 curl -fsS "$base/healthz"
test "$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$base/mcp" -H 'Content-Type: application/json' -d '{}')" = 404
kill -TERM "$serve_pid"
wait "$serve_pid" || true
serve_pid=""

ONQ_SECRET_MCP_TOKEN="accept-mcp-token-1234" "$bin" --data "$srv" serve --listen 127.0.0.1:0 2>"$scratch/serve-mcp.log" &
serve_pid=$!
wait_for 100 grep -q 'event=listening' "$scratch/serve-mcp.log"
grep -q 'mcp=on' "$scratch/serve-mcp.log"
base="http://$(sed -n 's/.*event=listening addr=\([^ ]*\).*/\1/p' "$scratch/serve-mcp.log" | head -n 1)"
wait_for 100 curl -fsS "$base/healthz"
test "$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$base/mcp" -H 'Content-Type: application/json' -d '{}')" = 401
test "$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$base/mcp" -H 'Authorization: Bearer wrong-token' -H 'Content-Type: application/json' -d '{}')" = 401
test "$(curl -sS -o /dev/null -w '%{http_code}' "$base/mcp")" = 405
curl -fsS -X POST "$base/mcp" \
  -H "Authorization: Bearer accept-mcp-token-1234" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_workflows","arguments":{}}}' \
  >"$scratch/mcp-http.json"
grep -q '"burst"' "$scratch/mcp-http.json"
kill -TERM "$serve_pid"
wait "$serve_pid" || true
serve_pid=""

# Accounts. onq users adds them from standard input; serve starts
# beyond loopback with them and no password; a viewer is refused a fire
# (403), an editor fires, and the run says who fired it.
acc="$scratch/acc"
mkdir -p "$acc/workflows"
cp "$srv/workflows/burst.yaml" "$acc/workflows/"
printf 'accept-admin-pass-1\n' | "$bin" --data "$acc" users add boss >/dev/null
printf 'accept-viewer-pass-2\n' | "$bin" --data "$acc" users add vic --role viewer >/dev/null
printf 'accept-editor-pass-3\n' | "$bin" --data "$acc" users add eddie --role editor --display "Eddie E" >/dev/null
"$bin" --data "$acc" users list --json >"$scratch/users.json"
grep -qF '{"name":"eddie","display":"Eddie E","role":"editor"}' "$scratch/users.json"
if grep -q 'accept-\|pbkdf2' "$scratch/users.json"; then echo "users list shows a password or hash"; exit 1; fi
if grep -q 'accept-' "$acc/users.yaml"; then echo "a password is in users.yaml"; exit 1; fi
code=0
"$bin" --data "$acc" users rm nobody >/dev/null 2>&1 || code=$?
test "$code" -eq 3
"$bin" --data "$acc" serve --listen 0.0.0.0:0 2>"$scratch/serve4.log" &
serve_pid=$!
wait_for 100 grep -q 'event=listening' "$scratch/serve4.log"
grep -q 'web=accounts' "$scratch/serve4.log"
port="$(sed -n 's/.*event=listening addr=[^ ]*:\([0-9][0-9]*\) .*/\1/p' "$scratch/serve4.log" | head -n 1)"
base="http://127.0.0.1:$port"
wait_for 100 curl -fsS "$base/healthz"
# form_token <jar> <path>: the form token of a page, opened with the jar.
form_token() {
  curl -sS -b "$1" -c "$1" -o "$scratch/form.html" "$base$2"
  sed -n 's/.*name="csrf" value="\([^"]*\)".*/\1/p' "$scratch/form.html" | head -n 1
}
# login <name> <password> <jar>: prints the status code of the login.
login() {
  tok="$(form_token "$3" /login)"
  curl -sS -b "$3" -c "$3" -o /dev/null -w '%{http_code}' -X POST "$base/login" -H "Origin: $base" \
    --data-urlencode "csrf=$tok" --data-urlencode "name=$1" --data-urlencode "password=$2"
}
# fire_as <jar>: fires burst by hand; prints the status code, headers to fire.head.
fire_as() {
  tok="$(form_token "$1" /workflows/burst)"
  curl -sS -b "$1" -D "$scratch/fire.head" -o /dev/null -w '%{http_code}' -X POST "$base/workflows/burst/run" \
    -H "Origin: $base" --data-urlencode "csrf=$tok" --data-urlencode 'payload={"word":"by-hand"}'
}
test "$(login vic wrong-password-0 "$scratch/vic.jar")" = 401
test "$(login vic accept-viewer-pass-2 "$scratch/vic.jar")" = 303
if grep -q 'action="/workflows/burst/run"' <<<"$(curl -fsS -b "$scratch/vic.jar" "$base/workflows/burst")"; then echo "a viewer is shown the fire form"; exit 1; fi
test "$(fire_as "$scratch/vic.jar")" = 403
test "$(login eddie accept-editor-pass-3 "$scratch/eddie.jar")" = 303
grep -q 'Eddie E' <<<"$(curl -fsS -b "$scratch/eddie.jar" "$base/")"
test "$(fire_as "$scratch/eddie.jar")" = 303
id="$(tr -d '\r' <"$scratch/fire.head" | sed -n 's/^[Ll]ocation: \/runs\/\([0-9][0-9]*\)$/\1/p')"
test -n "$id"
"$bin" --data "$acc" show "$id" --json | grep -qF '"fired_by":"eddie"'
grep -q 'manual, by eddie' <<<"$(curl -fsS -b "$scratch/eddie.jar" "$base/runs/$id")"
# A viewer is refused the editor; an editor creates a workflow with its form.
test "$(curl -sS -b "$scratch/vic.jar" -o /dev/null -w '%{http_code}' "$base/new")" = 403
tok="$(form_token "$scratch/eddie.jar" /new)"
test "$(curl -sS -b "$scratch/eddie.jar" -o /dev/null -w '%{http_code}' -X POST "$base/workflows" -H "Origin: $base" \
  --data-urlencode "csrf=$tok" --data-urlencode "slug=made-in-browser" --data-urlencode "action=save" \
  --data-urlencode "text=$(printf 'name: Made in the browser\non:\n  webhook:\n    path: /hooks/made\nsteps:\n  - name: say\n    command:\n      argv: [echo, made]\n')")" = 303
test -f "$acc/workflows/made-in-browser.yaml"
"$bin" --data "$acc" validate made-in-browser >/dev/null
if grep -q 'accept-\|pbkdf2' "$scratch/serve4.log"; then echo "a password or hash is in the serve log"; exit 1; fi
kill -TERM "$serve_pid"
wait "$serve_pid" || true
serve_pid=""

# Packaging and docs. The examples validate, and those that need nothing
# but OnQ run; the yaml in the docs validates; no relative link is dead; a
# release archive for this host holds the licences and a binary that prints
# the version it was given.
echo "== examples"
ex="$scratch/examples"
mkdir -p "$ex/workflows"
cat examples/config/config.yaml examples/config/agents.yaml >"$ex/config.yaml"
docs=(docs/INSTALL.md docs/AGENTS-GUIDE.md docs/MIGRATE-PIPEDREAM.md README.md)
# Every secret the examples and the docs name gets a dummy value.
for name in $({ grep -oh 'secrets\.[a-z_0-9]*' examples/*.yaml "${docs[@]}" | sed 's/^secrets\.//'
                grep -h '^ *secret: [a-z_0-9]*$' examples/*.yaml "${docs[@]}" | sed 's/^ *secret: //'; } | sort -u); do
  upper="$(printf '%s' "$name" | tr 'a-z' 'A-Z')"
  export "ONQ_SECRET_$upper=dummy-$name-value"
done
n=0
for f in examples/*.yaml; do
  "$bin" --data "$ex" validate "$f" >/dev/null
  grep -q '^# Needs: ' "$f" || { echo "$f has no Needs line"; exit 1; }
  grep -q '^# Try it: ' "$f" || { echo "$f has no Try it line"; exit 1; }
  n=$((n + 1))
done
if [ "$n" -lt 6 ]; then echo "want at least 6 examples, have $n"; exit 1; fi
# Between them the examples use every trigger and every step kind.
for key in 'schedule:' 'webhook:' 'poll:' 'http:' 'command:' 'mcp:' 'agent:' 'respond:' 'stop:' 'for_each:'; do
  grep -q "^ *$key" examples/*.yaml || { echo "no example uses $key"; exit 1; }
done
# The examples that need nothing run, with the command their header gives.
ran=0
for f in examples/*.yaml; do
  grep -q '^# Needs: nothing' "$f" || continue
  cmd="$(sed -n 's/^# Try it: onq //p' "$f")"
  # shellcheck disable=SC2086
  ONQ_DATA="$ex" "$bin" $cmd >"$scratch/out.txt" || { echo "$f: onq $cmd failed"; cat "$scratch/out.txt"; exit 1; }
  ran=$((ran + 1))
done
if [ "$ran" -lt 2 ]; then echo "want at least 2 examples that run here, ran $ran"; exit 1; fi
# The suite recipes in examples/suite/ validate with their config, and
# each has its Needs and Try it lines. TestSuiteRecipes* in the gate run them
# against fakes of the sibling apps, under run and under serve.
suite="$scratch/suite"
mkdir -p "$suite/workflows"
cp examples/suite/config.yaml "$suite/config.yaml"
# The secrets they name, and the webhook signing secrets named by secret:.
for name in $({ grep -oh 'secrets\.[a-z_0-9]*' examples/suite/*.yaml | sed 's/^secrets\.//'
                grep -h '^ *secret: [a-z_0-9]*$' examples/suite/*.yaml | sed 's/^ *secret: //'; } | sort -u); do
  upper="$(printf '%s' "$name" | tr 'a-z' 'A-Z')"
  export "ONQ_SECRET_$upper=dummy-$name-value"
done
n=0
for f in examples/suite/*.yaml; do
  [ "$(basename "$f")" = config.yaml ] && continue
  "$bin" --data "$suite" validate "$f" >/dev/null
  grep -q '^# Needs: ' "$f" || { echo "$f has no Needs line"; exit 1; }
  grep -q '^# Try it: onq run examples/suite/' "$f" || { echo "$f has no Try it line"; exit 1; }
  payload="$(sed -n 's/^# Try it: .*--payload \([^ ]*\).*/\1/p' "$f")"
  if [ -n "$payload" ]; then test -f "$payload" || { echo "$f names a missing payload $payload"; exit 1; }; fi
  n=$((n + 1))
done
if [ "$n" -lt 5 ]; then echo "want at least 5 suite recipes, have $n"; exit 1; fi

echo "== docs examples"
# Each yaml block in the guides and README follows a
# marker: example (a file in examples/, byte for byte, and it validates),
# config (a file that must be a config.yaml that loads) or workflow (it
# validates).
dd="$scratch/docs-yaml"
mkdir "$dd"
i=0
for doc in "${docs[@]}"; do
  i=$((i + 1))
  mkdir "$dd/$i"
  awk -v dir="$dd/$i" -v doc="$doc" '
    /^<!-- (example|config|workflow)(: [^ ]+)? -->$/ { kind = $2; sub(/:$/, "", kind); path = ($3 == "-->") ? "-" : $3; marked = 1; next }
    /^```yaml$/ {
      if (!marked) { print doc " line " NR ": a yaml block without a marker"; bad = 1; exit 1 }
      n++; out = dir "/" n ".yaml"; print kind " " path " " doc ":" NR > (dir "/" n ".path"); inblock = 1; next
    }
    /^```$/ && inblock { inblock = 0; close(out); marked = 0; next }
    inblock { print > out }
  ' "$doc"
done
validate_doc_example() {
  "$bin" "$@" >"$scratch/out.txt" 2>&1 || {
    code=$?
    echo "$source_line: invalid YAML example" >&2
    cat "$scratch/out.txt" >&2
    exit "$code"
  }
}
n=0
for f in "$dd"/*/*.yaml; do
  read -r kind path source_line <"${f%.yaml}.path"
  case "$kind" in
    example) cmp "$f" "$path" || { echo "$source_line: a yaml block differs from $path"; exit 1; }
             validate_doc_example --data "$ex" validate "$f" ;;
    config) cmp "$f" "$path" || { echo "$source_line: a yaml block differs from $path"; exit 1; }
            mkdir -p "$scratch/doc-cfg/workflows"; cp "$f" "$scratch/doc-cfg/config.yaml"
            validate_doc_example --data "$scratch/doc-cfg" validate ;;
    workflow) validate_doc_example --data "$ex" validate "$f" ;;
    *) echo "unknown marker $kind"; exit 1 ;;
  esac
  n=$((n + 1))
done
if [ "$n" -lt 10 ]; then echo "want at least 10 yaml blocks in the docs, have $n"; exit 1; fi
# The guide stays short; its MCP tables list every tool, resource and prompt.
test "$(wc -l <docs/AGENTS-GUIDE.md | tr -d ' ')" -lt 300
# The Status section says what is true now; history belongs in CHANGELOG.md.
n="$(awk '/^## /{ on = ($0 == "## Status") } on' AGENTS.md | wc -l | tr -d ' ')"
if [ "$n" -eq 0 ]; then echo "AGENTS.md has no Status section"; exit 1; fi
if [ "$n" -gt 25 ]; then echo "AGENTS.md: Status has $n lines, want at most 25: replace a line, do not append"; exit 1; fi

echo "== links"
# A relative link or image in a doc must name a file or folder that exists.
: >"$scratch/dead.txt"
for doc in README.md CHANGELOG.md docs/*.md docs/assets/*.md; do
  dir="$(dirname "$doc")"
  { grep -o '\]([^)]*)' "$doc" | sed 's/^](//; s/)$//'
    grep -o 'src\(set\)\{0,1\}="[^"]*"' "$doc" | sed 's/^[a-z]*="//; s/"$//'; } |
  while read -r link; do
    case "$link" in http://*|https://*|mailto:*|\#*|"") continue ;; esac
    target="${link%%#*}"
    test -e "$dir/$target" || echo "$doc: $link" >>"$scratch/dead.txt"
  done
done
if [ -s "$scratch/dead.txt" ]; then echo "dead links:"; cat "$scratch/dead.txt"; exit 1; fi

echo "== release build"
goos="$(go env GOOS)"
goarch="$(go env GOARCH)"
DIST="$scratch/dist" bash scripts/build-release.sh 9.9.9-accept "$goos/$goarch" >/dev/null
archive="onq_9.9.9-accept_${goos}_${goarch}"
tar -tzf "$scratch/dist/$archive.tar.gz" >"$scratch/list.txt"
for f in onq LICENSE README.md licenses/OFL-Geist.txt licenses/ISC-Lucide.txt; do
  grep -qx "$archive/$f" "$scratch/list.txt" || { echo "the archive lacks $f"; exit 1; }
done
# The verification INSTALL.md gives.
if command -v sha256sum >/dev/null 2>&1; then sum="sha256sum -c -"; else sum="shasum -a 256 -c -"; fi
(cd "$scratch/dist" && grep " $archive.tar.gz\$" checksums.txt | $sum >/dev/null)
mkdir "$scratch/unpacked"
tar -xzf "$scratch/dist/$archive.tar.gz" -C "$scratch/unpacked"
test "$("$scratch/unpacked/$archive/onq" version)" = "onq 9.9.9-accept"

echo "accept: ok"
finished=yes
