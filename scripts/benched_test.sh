#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
history=$dir/history.jsonl
cat > "$history" <<'LINES'
{"id":"1","sha":"aaaa","status":"ok"}
{"id":"2","sha":"bbbb","status":"smolquery query_failed"}
{"id":"3","sha":"cccc","status":"load_failed"}
{"id":"4","sha":"cccc","status":"ok"}
{"id":"5","sha":"dddd","status":"settle_incomplete","systems":{"smolquery":{"status":"ok"}}}
LINES

failed=0
expect() {
  local want=$1 file=$2 sha=$3 got=benched
  ./benched.sh "$file" "$sha" || got=not
  if [ "$got" != "$want" ]; then
    echo "FAIL: $sha in $(basename "$file"): want $want, got $got"
    failed=1
  fi
}

expect benched "$history" aaaa
expect not "$history" bbbb
expect benched "$history" cccc
expect not "$history" dddd
expect not "$history" eeee
expect not "$dir/missing.jsonl" aaaa

if [ "$failed" = 0 ]; then echo "benched.sh: all cases pass"; fi
exit "$failed"
