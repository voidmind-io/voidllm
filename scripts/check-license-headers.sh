#!/usr/bin/env bash
# Keeps scripts/commercial-files.txt and the SPDX header of the VoidLLM
# Enterprise License in step. Fails when
#   - a line of the list matches no tracked file,
#   - a listed file does not carry the header in line 1, or
#   - a file that is not listed carries the header.
# Only files that git tracks are looked at.
# Run from the repository root.
set -euo pipefail

list="scripts/commercial-files.txt"
header="// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise"
# The header as any comment would state it, to find it in files of other types.
stated='^[[:space:]]*(//|/\*|\*|#|<!--)[[:space:]]*SPDX-License-Identifier:[[:space:]]*LicenseRef-VoidLLM-Enterprise'

spec=()
status=0
while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in '' | '#'*) continue ;; esac
  spec+=("$line")
  if [ -z "$(git ls-files -- "${line#:!}")" ]; then
    echo "${list}: ${line} matches no tracked file" >&2
    status=1
  fi
done <"$list"
if [ "${#spec[@]}" -eq 0 ]; then
  echo "${list} lists no files" >&2
  exit 1
fi

files="$(git ls-files -- "${spec[@]}")"
declare -A listed=()
while IFS= read -r file; do
  [ -n "$file" ] || continue
  listed["$file"]=1
  first=""
  IFS= read -r first <"$file" || true
  if [ "$first" != "$header" ]; then
    echo "${file}: listed in ${list}, but line 1 is not \"${header}\"" >&2
    status=1
  fi
done <<<"$files"

# git grep exits with 1 when nothing matches.
found="$(git grep -lE "$stated")" || [ "$?" -eq 1 ]
while IFS= read -r file; do
  [ -n "$file" ] || continue
  if [ -z "${listed[$file]:-}" ]; then
    echo "${file}: carries the Enterprise header, but is not listed in ${list}" >&2
    status=1
  fi
done <<<"$found"

if [ "$status" -eq 0 ]; then
  echo "license headers match ${list}: ${#listed[@]} files"
fi
exit "$status"
