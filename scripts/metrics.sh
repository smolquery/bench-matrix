#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

: "${SMOLQUERY_IMAGE:?set SMOLQUERY_IMAGE to the image under test}"
system=${1:?usage: metrics.sh smolquery|victoriametrics}
out=out/$system
compose=(docker compose -f compose.yaml -f compose.metrics.yaml)
mkdir -p "$out"

case "$system" in
  smolquery)
    services=(smolquery postgres rustfs)
    volumes=(rustfs-data postgres-data smolquery-data smolquery-cache)
    data_volume=rustfs-data
    health=http://127.0.0.1:8428/health
    ;;
  victoriametrics)
    services=(victoriametrics)
    volumes=(victoriametrics-data)
    data_volume=victoriametrics-data
    health=http://127.0.0.1:8429/health
    ;;
  *) echo "unknown system $system"; exit 2 ;;
esac

finish() {
  "${compose[@]}" logs --no-color > "$out/compose.log" 2>&1 || true
  "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
}
trap finish EXIT

wait_for() {
  for _ in $(seq 1 120); do
    if curl -fs --max-time 5 "$1" >/dev/null; then return 0; fi
    sleep 1
  done
  echo "$1 did not answer"
  "${compose[@]}" logs --tail 100
  return 1
}

"${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
"${compose[@]}" pull --quiet "${services[@]}"
if [ "$system" = smolquery ]; then
  "${compose[@]}" up -d --wait postgres rustfs
  status=""
  for _ in $(seq 1 60); do
    status=$(curl -s -o /dev/null -w '%{http_code}' -X PUT \
      --aws-sigv4 "aws:amz:us-east-1:s3" --user bench-access:bench-secret-key \
      http://127.0.0.1:9000/smolquery-sealed || true)
    case "$status" in 200|409) break ;; esac
    sleep 1
  done
  case "$status" in
    200|409) ;;
    *) echo "rustfs did not create the bucket (HTTP $status)"; exit 1 ;;
  esac
fi
"${compose[@]}" up -d "$system"
wait_for "$health"
if [ "$system" = smolquery ]; then wait_for http://127.0.0.1:4000/healthz; fi

containers=""
for service in "${services[@]}"; do
  containers+="$service=$("${compose[@]}" ps -q --no-trunc "$service"),"
done

bin/metrics load -system "$system" -containers "${containers%,}" -out "$out/load.json"

sync
all=0
for volume in "${volumes[@]}"; do
  path=$(docker volume inspect -f '{{.Mountpoint}}' "bench-metrics_$volume")
  bytes=$(sudo du -s --block-size=1 "$path" | cut -f1)
  all=$((all + bytes))
  if [ "$volume" = "$data_volume" ]; then data=$bytes; fi
done
echo "{\"data\": $data, \"all\": $all}" > "$out/disk.json"
cat "$out/disk.json"

bin/metrics query -system "$system" -containers "${containers%,}" -out "$out/query.json" -answers "$out/answers.json.gz"
