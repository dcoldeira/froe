#!/usr/bin/env bash
# dist.sh: build the release archive for Linux on x86-64 into dist/.
#
#   make dist
#
# The archive holds the binary, the scripts that start a model, the Neovim
# plugin, and the licences of the Go modules compiled into the binary, which
# their terms require. Refuses a dirty tree: a release must be a commit.
set -euo pipefail
cd "$(dirname "$0")/.."
GO="${GO:-go}"

version="$(git describe --tags --always --dirty)"
case "$version" in
  *-dirty) [ "${ALLOW_DIRTY:-}" = 1 ] || { echo "dist: uncommitted changes; commit first (ALLOW_DIRTY=1 for a trial)" >&2; exit 1; } ;;
esac
name="froe-$version-linux-amd64"
out="dist/$name"
rm -rf "$out" "$out.tar.gz" "$out.tar.gz.sha256"
mkdir -p "$out/licenses"

export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
"$GO" build -trimpath -ldflags "-s -w -X main.version=$version" -o "$out/froe" ./cmd/froe
install -m755 scripts/froe-llamacpp scripts/froe-colibri "$out/"
cp LICENSE README.md "$out/"
mkdir "$out/nvim" && cp -r nvim/lua nvim/README.md nvim/froe.lua.example "$out/nvim/"

cp "$("$GO" env GOROOT)/LICENSE" "$out/licenses/go.txt"
"$GO" list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/froe | sort -u |
while read -r mod dir; do
  found=0
  for f in "$dir"/LICEN[SC]E* "$dir"/COPYING* "$dir"/NOTICE*; do
    [ -f "$f" ] || continue
    cat "$f" >> "$out/licenses/${mod//\//_}.txt"; found=1
  done
  [ "$found" = 1 ] || { echo "dist: no licence found for $mod" >&2; exit 1; }
done

tar -C dist --owner=0 --group=0 --sort=name -czf "$out.tar.gz" "$name"
(cd dist && sha256sum "$name.tar.gz" > "$name.tar.gz.sha256")
echo "$out.tar.gz"
