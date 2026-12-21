#!/usr/bin/env bash
# Fails unless the tag (first argument, default $GITHUB_REF_NAME) is a strict
# SemVer release tag v<major>.<minor>.<patch>[-<pre-release>] and does not end
# in -ner, which is reserved for the tags of the NER image.
set -euo pipefail

tag="${1:-${GITHUB_REF_NAME:-}}"
re='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+(\.[0-9A-Za-z-]+|-[0-9A-Za-z-]+)*)?$'
if [[ ! "$tag" =~ $re ]]; then
  echo "::error::release tag '${tag}' is not v<major>.<minor>.<patch>[-<pre-release>]"
  exit 1
fi
if [[ "$tag" == *-ner ]]; then
  echo "::error::release tag '${tag}' ends in -ner, which is reserved for the NER image tag"
  exit 1
fi
