# Metrics pilot: smolquery against VictoriaMetrics

This folder holds the queries of the pilot of PL-82 (T-772). The pilot is on the branch `metrics-pilot` only.

- **Data:** TSBS `cpu-only` at `8323e59c7402`, seed 123, 100 hosts, 10 s, 24 h from 2026-01-01. That is 8,640,000 samples in 1,000 series.
- **Queries:** `queries.jsonl` has 20 queries of each of the 11 TSBS types that have a PromQL form. `tsbs_generate_queries` made them with the same seed and window, and `metrics queries` wrote them as text.
- **Write:** both systems get the same Prometheus remote write bodies, encoded before the clock starts.
- **Answers:** each answer is compared with the raw data and with the other system, to a relative 1e-9. A wrong answer gets no time.
- **Versions:** smolquery 0.29.4 (`9192f10`) and VictoriaMetrics v1.157.0.

The remote write encoder and the retry rules come from `smolquery/random-bench`, `tools/tsbsrw` and `tools/tsbsdigest` at `788228a`.

A push to `metrics-pilot` starts a run only if it changes `pilot-run.txt`. The run has read-only permissions. It writes its results as artifacts and as the job summary, and it changes nothing in the repo.

To run it on a machine with Docker:

```sh
export SMOLQUERY_IMAGE=ghcr.io/smolquery/smolquery:sha-9192f10807e9115008d020f18eb5ee715790ced9
go build -o bin/metrics ./cmd/metrics
scripts/metrics-fetch.sh
scripts/metrics.sh smolquery
scripts/metrics.sh victoriametrics
bin/metrics report -out out/report.md -verdicts out/verdicts.json out
```
