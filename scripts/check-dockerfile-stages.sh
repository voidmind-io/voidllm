#!/usr/bin/env bash
# Fails when the ui-builder and go-builder stages of two Dockerfiles use
# different base images or pins. Defaults to Dockerfile and Dockerfile.ner.
set -euo pipefail

a="${1:-Dockerfile}"
b="${2:-Dockerfile.ner}"

stage_from() {
  local file="$1" stage="$2" line
  line=$(grep -iE "^FROM .* AS ${stage}\$" "$file" | head -n 1 \
    | sed -E 's/^[Ff][Rr][Oo][Mm] /FROM /; s/ [Aa][Ss] ([^ ]+)$/ AS \1/' || true)
  if [ -z "$line" ]; then
    echo "stage ${stage} not found in ${file}" >&2
    return 1
  fi
  printf '%s\n' "$line"
}

status=0
for stage in ui-builder go-builder; do
  fa=$(stage_from "$a" "$stage") || exit 1
  fb=$(stage_from "$b" "$stage") || exit 1
  if [ "$fa" != "$fb" ]; then
    echo "stage ${stage} differs between ${a} and ${b}:" >&2
    echo "  ${a}: ${fa}" >&2
    echo "  ${b}: ${fb}" >&2
    status=1
  fi
done
exit "$status"
