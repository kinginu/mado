#!/usr/bin/env bash
# Fetch draw.io's web app for page diagrams and unpack it where the hub serves it from.
#
#   deploy/install-drawio.sh [--dir ~/.local/share/mado/drawio]
#
# draw.io is not part of this repository: its web app is about 140 MB, and its icon sets,
# stencil libraries and templates come with terms of their own beside the Apache License
# 2.0 of the code (see the README of github.com/jgraph/drawio). This script takes one
# release from its repository, named by its commit, and leaves out the server classes
# and the templates. It needs curl and tar. Then set in hub.toml:
#
#   [drawio]
#   dir = "~/.local/share/mado/drawio"
#
# and restart the hub. The hub serves the files to a sandboxed frame that can load from
# the hub alone, so the editor never reaches another host.
set -euo pipefail

tag="v33.0.3"
commit="a8eacfb7a481caaafceef5ab7dd7453d12bb1c50"
url="https://codeload.github.com/jgraph/drawio/tar.gz/$commit"
dir="$HOME/.local/share/mado/drawio"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --dir) dir="$2"; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/src.tgz" "$url"
tar -xzf "$tmp/src.tgz" -C "$tmp" "drawio-$commit/src/main/webapp" "drawio-$commit/LICENSE"
app="$tmp/drawio-$commit/src/main/webapp"
[[ -f "$app/js/viewer-static.min.js" && -f "$app/index.html" ]] || { echo "the web app is not in $tag" >&2; exit 1; }
rm -rf "$app/WEB-INF" "$app/META-INF" "$app/templates"
cp "$tmp/drawio-$commit/LICENSE" "$app/LICENSE"
echo "$tag $commit" > "$app/MADO-DRAWIO-VERSION"

mkdir -p "$(dirname "$dir")"
rm -rf "$dir.new"
mv "$app" "$dir.new"
if [[ -e "$dir" ]]; then rm -rf "$dir.old"; mv "$dir" "$dir.old"; fi
mv "$dir.new" "$dir"
rm -rf "$dir.old"
echo "draw.io $tag in $dir ($(du -sh "$dir" | cut -f1))"
