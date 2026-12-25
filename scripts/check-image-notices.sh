#!/usr/bin/env bash
# Fails when an image lacks one of the given files or one of them is empty.
# Nothing of the image runs, so this works for any platform and for images
# without a shell.
# Usage: check-image-notices.sh <image> <platform> <path>...
set -euo pipefail

usage="usage: check-image-notices.sh <image> <platform> <path>..."
image="${1:?$usage}"
platform="${2:?$usage}"
shift 2
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }

work=""
container=""
cleanup() {
  if [ -n "$container" ]; then docker rm -f -v "$container" >/dev/null 2>&1 || true; fi
  if [ -n "$work" ]; then rm -rf "$work"; fi
}
trap cleanup EXIT
work="$(mktemp -d)"
container="$(docker create --platform "$platform" "$image")"

status=0
for path in "$@"; do
  if docker cp "${container}:${path}" "$work/file" && [ -s "$work/file" ]; then
    echo "${platform}: ${path} present"
  else
    echo "${platform}: ${path} is missing or empty in ${image}" >&2
    status=1
  fi
  rm -f "$work/file"
done
exit "$status"
