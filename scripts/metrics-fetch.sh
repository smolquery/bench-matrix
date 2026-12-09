#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

tsbs_version=v0.0.0-20260527045238-8323e59c7402
data=data/tsbs/cpu-only.lp

mkdir -p bin data/tsbs out
GOBIN="$PWD/bin" go install "github.com/timescale/tsbs/cmd/tsbs_generate_data@$tsbs_version"
bin/tsbs_generate_data --use-case=cpu-only --seed=123 --scale=100 --log-interval=10s \
  --timestamp-start=2026-01-01T00:00:00Z --timestamp-end=2026-01-02T00:00:00Z \
  --format=victoriametrics --file="$data"
ls -l "$data"
bin/metrics encode -data "$data"
rm "$data"
