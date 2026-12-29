#!/usr/bin/env bash
# Fails when onq.css styles a class no page uses, or a template names a class
# onq.css has no rule for. Bash 3.2 compatible (macOS).
set -eu
export LC_ALL=C # comm needs one sort order everywhere

cd "$(dirname "$0")/../internal/web"
tmp="$(mktemp -d)"
trap 'rm -r "$tmp"' EXIT

# The classes the stylesheet has rules for, comments and url() left out.
tr '\n' ' ' <static/onq.css |
  sed -E 's#/\*([^*]|\*+[^*/])*\*+/# #g; s/url\([^)]*\)//g' |
  grep -oE '\.[a-zA-Z_][a-zA-Z0-9_-]*' | sed 's/^\.//' | sort -u >"$tmp/css"
# The classes the templates name. An action becomes a space, so
# class="status status--{{.}}" gives "status" and the prefix "status--"; a word
# an {{if}} adds straight after a prefix is part of that prefix.
cat templates/*.html | sed -E 's/--\{\{if [^}]*\}\}[a-z]+/-- /g; s/\{\{[^}]*\}\}/ /g' |
  grep -oE 'class="[^"]*"' | sed -E 's/^class="//; s/"$//' |
  tr -s ' ' '\n' | sed '/^$/d' | sort -u >"$tmp/all"
sed -n '/--$/p' "$tmp/all" >"$tmp/prefixes"
sed '/--$/d' "$tmp/all" >"$tmp/markup"
# The classes Go code gives an element: the strings on the lines that build a
# payload segment or write a class attribute.
for f in *.go; do case "$f" in *_test.go) ;; *) cat "$f" ;; esac; done |
  grep -E 'seg\{|appendRedacted\(|class="' |
  grep -oE '"[a-zA-Z_][a-zA-Z0-9_-]*"' | tr -d '"' | sort -u >"$tmp/go"

bad=0
for c in $(comm -23 "$tmp/markup" "$tmp/css"); do
  echo "templates: class $c has no rule in onq.css"
  bad=1
done
sort -u "$tmp/markup" "$tmp/go" >"$tmp/used"
for c in $(comm -23 "$tmp/css" "$tmp/used"); do
  while read -r p; do
    case "$c" in "$p"*) continue 2 ;; esac
  done <"$tmp/prefixes"
  echo "onq.css: nothing uses class $c"
  bad=1
done
exit "$bad"
