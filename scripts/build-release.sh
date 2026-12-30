#!/usr/bin/env bash
# Build the release archives and checksums.txt. The release workflow and the
# acceptance run this exact script. Bash 3.2 compatible (macOS).
#
#   scripts/build-release.sh <version> [<os>/<arch> ...]
#
# <version> is the tag without its leading v (0.1.0). With no targets it builds
# linux, darwin and windows on amd64 and arm64. Output goes to dist/, or to $DIST.
# Each archive is onq_<version>_<os>_<arch>.tar.gz (Windows uses .zip) holding one folder of the
# same name with the binary, LICENSE, README.md and licenses/ (the licences of the
# Geist fonts and the Lucide icons the web UI embeds).
set -eu

cd "$(dirname "$0")/.."
version="${1:?usage: scripts/build-release.sh <version> [<os>/<arch> ...]}"
shift
case "$version" in v*) echo "version is written without the leading v: ${version#v}"; exit 1 ;; esac
if [ "$#" -eq 0 ]; then set -- linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; fi
dist="${DIST:-dist}"
fonts_licence=internal/web/static/fonts/OFL.txt
icons_licence=internal/web/static/icons/LICENSE
for f in LICENSE README.md "$fonts_licence" "$icons_licence"; do
  if [ ! -f "$f" ]; then echo "missing $f, which the archives must carry"; exit 1; fi
done

# sha256 <file>: the hash alone, with sha256sum on Linux and shasum on macOS.
sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi
}

# Archives list files as root-owned so they do not depend on who built them.
if tar --version 2>/dev/null | grep -q GNU; then
  owner="--owner=0 --group=0 --numeric-owner"
else
  owner="--uid 0 --gid 0"
fi

mkdir -p "$dist"
work="$(mktemp -d)"
# The bash of macOS ends with 0 when a variable is not set and there is a trap,
# so only a script that got to its last line has passed.
finished=""
cleanup() {
  local status=$?
  rm -rf "$work"
  [ -n "$finished" ] || [ "$status" -ne 0 ] || status=1
  exit "$status"
}
trap cleanup EXIT

for target in "$@"; do
  os="${target%%/*}"
  arch="${target##*/}"
  name="onq_${version}_${os}_${arch}"
  stage="$work/$name"
  mkdir -p "$stage"
  echo "== $name"
  binary=onq
  if [ "$os" = windows ]; then binary=onq.exe; fi
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$stage/$binary" ./cmd/onq
  cp LICENSE README.md "$stage/"
  mkdir "$stage/licenses"
  cp "$fonts_licence" "$stage/licenses/OFL-Geist.txt"
  cp "$icons_licence" "$stage/licenses/ISC-Lucide.txt"
  # Fixed file times and no name inside the gzip, so the build time is not in the archive.
  find "$stage" -exec touch -t 202601010000 {} +
  if [ "$os" = windows ]; then
    (cd "$work" && zip -Xqr "$name.zip" "$name")
    mv "$work/$name.zip" "$dist/"
    continue
  fi
  # shellcheck disable=SC2086
  (cd "$work" && tar $owner -cf - "$name" | gzip -n -9 >"$name.tar.gz")
  mv "$work/$name.tar.gz" "$dist/"
done

# The checksums file lists every archive in dist/, not only this run's.
(cd "$dist" && for f in onq_*.tar.gz onq_*.zip; do [ -f "$f" ] || continue; printf '%s  %s\n' "$(sha256 "$f")" "$f"; done) >"$dist/checksums.txt"
echo "== $dist"
ls "$dist"
finished=yes
