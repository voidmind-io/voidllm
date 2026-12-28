#!/usr/bin/env bash
# Keeps scripts/commercial-files.txt and the SPDX header of the VoidLLM
# Enterprise License in step. Fails when
#   - a line of the list matches no tracked file,
#   - a listed file does not carry the header in line 1, or
#   - a file that is not listed carries the header.
# With a base revision it also fails when a file that carried the header there
#   - is still there without it, or
#   - was renamed, as far as git detects renames, to a file without it.
# A deleted file is fine when git finds no such successor. A mark is removed on
# purpose with a line "unmarked: <path of the file at the base>" in the list,
# where a reviewer sees it.
#
# What the comparison cannot see: code copied or moved into a file without the
# header while the marked file stays, and a rename that changes so much of the
# file that git reports a deletion and a new file (less than half of it is the
# same). Review has to catch these.
#
# Only files that git tracks are looked at. SQL files state the header as a
# "--" comment, all others as "//".
#
# Usage, from the repository root:
#   check-license-headers.sh [base revision]
# Without a usable base revision (none given, not in this clone) it says so and
# only compares the list and the headers.
set -euo pipefail

if [ "${BASH_VERSINFO[0]}" -lt 4 ]; then
  echo "check-license-headers.sh needs bash 4 or newer, this is bash ${BASH_VERSION}" >&2
  exit 2
fi

list="scripts/commercial-files.txt"
spdx="SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise"
# The header as any comment would state it, to find it in files of other types.
stated="^[[:space:]]*(//|/\\*|\\*|#|<!--|--)[[:space:]]*${spdx/: /:[[:space:]]*}"
base="${1:-}"

# The line a marked file starts with.
header_of() {
  case "$1" in
    *.sql) printf -- '-- %s' "$spdx" ;;
    *) printf '// %s' "$spdx" ;;
  esac
}

has_header() {
  local first=""
  IFS= read -r first <"$1" || true
  [ "$first" = "$(header_of "$1")" ]
}

spec=()
declare -A unmarked=()
status=0
while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in
    '' | '#'*) continue ;;
    'unmarked: '*)
      unmarked["${line#unmarked: }"]=1
      continue
      ;;
  esac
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

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

git -c core.quotePath=false ls-files -- "${spec[@]}" >"$tmp/listed"
declare -A listed=()
while IFS= read -r file; do
  listed["$file"]=1
  if ! has_header "$file"; then
    echo "${file}: listed in ${list}, but line 1 is not \"$(header_of "$file")\"" >&2
    status=1
  fi
done <"$tmp/listed"

# git grep exits with 1 when nothing matches.
git -c core.quotePath=false grep -lE -e "$stated" >"$tmp/found" || [ "$?" -eq 1 ]
while IFS= read -r file; do
  if [ -z "${listed[$file]:-}" ]; then
    echo "${file}: carries the Enterprise header, but is not listed in ${list}" >&2
    status=1
  fi
done <"$tmp/found"

for file in "${!unmarked[@]}"; do
  if [ -f "$file" ] && has_header "$file"; then
    echo "${list}: \"unmarked: ${file}\", but the file carries the header; remove that line" >&2
    status=1
  fi
done

if [ -z "$base" ]; then
  echo "no base revision given: removed headers are not looked for"
elif ! git rev-parse -q --verify "${base}^{commit}" >/dev/null; then
  echo "base revision ${base} is not in this clone: removed headers are not looked for"
else
  declare -A marked=()
  git -c core.quotePath=false grep -lE -e "$stated" "$base" >"$tmp/base" || [ "$?" -eq 1 ]
  while IFS= read -r line; do
    marked["${line#"${base}":}"]=1
  done <"$tmp/base"

  # One record per change: status, path, and for a rename the new path.
  git diff-index -r -z -M -l0 --name-status "$base" >"$tmp/changes"
  while IFS= read -r -d '' change; do
    IFS= read -r -d '' old
    new="$old"
    case "$change" in
      R*) IFS= read -r -d '' new ;;
      D) continue ;;
    esac
    if [ -z "${marked[$old]:-}" ] || [ -n "${unmarked[$old]:-}" ] || { [ -f "$new" ] && has_header "$new"; }; then
      continue
    fi
    what="lost the Enterprise header"
    if [ "$new" != "$old" ]; then what="was renamed to ${new}, which has no Enterprise header"; fi
    echo "${old}: ${what}. Restore the header, or remove the mark on purpose with the line \"unmarked: ${old}\" in ${list}" >&2
    status=1
  done <"$tmp/changes"
fi

if [ "$status" -eq 0 ]; then
  echo "license headers match ${list}: ${#listed[@]} files"
fi
exit "$status"
