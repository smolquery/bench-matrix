#!/usr/bin/env bash
set -euo pipefail

history=${1:?usage: benched.sh history.jsonl sha}
sha=${2:?usage: benched.sh history.jsonl sha}

if [ -f "$history" ] && jq -e --arg sha "$sha" 'select(.sha == $sha and .status == "ok")' "$history" >/dev/null 2>&1; then
  exit 0
fi
exit 1
