#!/usr/bin/env bash
# Prints the floating image channel for a release version (without the leading v).
#   stable (no hyphen)           -> empty
#   X.Y.Z-alpha.N / -beta.N / -rc.N -> alpha / beta / rc
#   any other pre-release        -> empty (only the immutable version tag)
# Usage: release-channel.sh 1.2.3-beta.1
set -euo pipefail

version="${1:-}"
case "$version" in
  *-*)
    first="${version#*-}"
    first="${first%%.*}"
    case "$first" in
      alpha|beta|rc) printf '%s\n' "$first" ;;
      *) printf '\n' ;;
    esac
    ;;
  *) printf '\n' ;;
esac
