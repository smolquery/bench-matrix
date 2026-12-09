# Metrics suite: smolquery against VictoriaMetrics

This suite benches the VictoriaMetrics edge of smolquery against a
single-node [VictoriaMetrics](https://github.com/VictoriaMetrics/VictoriaMetrics)
on the same machine. Both systems get the same Prometheus remote write bytes
and the same MetricsQL queries. Each answer is checked against the raw data.

It runs beside the ClickBench suite (see `README.md`), in its own job on its
own runner. A failure in one suite does not stop the other suite or hide its
results.

## What runs

| bench | what it does | what it measures |
|---|---|---|
| **load** | Sends TSBS `cpu-only` (100 hosts, 1,000 series, 24 h at 10 s, 8,640,000 samples) as 864 snappy remote write bodies, then waits for background work to stop. | Samples/s, request latency, retries, the time until new data is queryable, server CPU, memory and disk. An exact sample count check. |
| **query** | Runs 20 queries of each of the 11 TSBS query types that have a PromQL form, at 1 and 4 workers. | p50, p99 and queries/s for each type. A query with a wrong, failed or changed answer gets no time. |

- **Data:** TSBS `cpu-only` at `8323e59c7402`, seed 123, from 2026-01-01. The
  job generates and encodes it before the clock starts.
- **Answers:** each answer is compared with an answer calculated from the raw
  data, and with the other system, to a relative 1e-9.
- **smolquery:** the image of the commit under test, with Postgres and RustFS
  as in the ClickBench suite. `compose.metrics.yaml` holds the settings.
- **VictoriaMetrics:** `v1.157.0`, pinned in `compose.metrics.yaml`.
- **Runner:** the free GitHub `ubuntu-24.04` runner (4 vCPU, 16 GB).

`suites/tsbs/README.md` has the details of the data and the queries.

## When it runs

The `Bench` workflow (`.github/workflows/bench.yml`) runs this suite in the
`Metrics (VictoriaMetrics)` job:

- **On each push to smolquery `main`**, with the commit of the
  `smolquery-main` dispatch.
- **Daily at 06:17 UTC**, for the smolquery `main` head, if this suite has no
  good run (status `ok`) for that commit yet. A failed or cancelled run does
  not count, so the daily run tries that commit again. ClickBench has its own
  check, so one suite can run when the other does not.
- **Manually**, with the `sha` input. The `suites` input runs `all`,
  `clickbench` or `metrics`. A run from a branch other than `main` commits no
  results. It writes them to the job summary.

The job has a limit of 60 minutes. The smolquery bench has 38 minutes and the
VictoriaMetrics bench has 6. In the pilot the job took 23 to 33 minutes.

A cancelled run publishes nothing.

## How the load is measured

After the last write is acknowledged, the harness does these steps in order:

1. It waits until a new sample of a known series is queryable.
2. It runs one query that counts all samples, again and again, until the
   count is exact. This gives "one query counts all samples after the last
   write". smolquery usually needs one or two of these queries.
3. It forces a flush and waits until the background work stops ("settle s").
   - **smolquery:** `POST /v1/datasets/metrics/tables/samples/flush` seals
     what the buffer holds. Then the harness reads
     `GET /v1/datasets/metrics/tables/samples/background` once each second
     until it says `settled`. `settled` is true when the buffer holds nothing
     unsealed, and a compaction pass that began after the last seal or
     compaction commit found no work. "Settle s" is the time of that last
     commit after the last write. The pass that confirms it can come up to one
     compaction interval later (`SMOLQUERY_COMPACT_INTERVAL_MS`, 5 minutes by
     default).
   - **VictoriaMetrics:** `/internal/force_flush` writes the in-memory data.
     Then the harness reads `/metrics` once each second: the active merges
     and the in-memory parts. The background work has stopped after 3 polls
     in a row that show none.
4. It stops the CPU and memory sampler. "Server CPU s" is the CPU of all
   containers of the system, from before the load to this point. For
   smolquery, this includes the seals and the compaction after the load.
5. Only then does it run the 80 queries that check the totals and the query
   that reads the storage size. So these checks are not in the CPU or in the
   settle time.

`load.json` records the flush answer and its time in `flush`, and the source
of the settle signal in `settle_source`. For smolquery it also records the time
of the first `settled` answer in `settled_answer_s`, and that answer in
`settle_answer`.

About step 3:

- **Both systems get a forced flush, and neither gets a forced merge.** The
  harness does not call the smolquery `POST .../compact` route, because
  VictoriaMetrics gets no forced merge.
- **An older smolquery image falls back to a poll.** The harness probes the
  background route. An image without it answers 404, for example in a manual
  run of an old commit. Then the harness does not flush, and it polls the
  `smolquery_buffer_unsealed_entries` gauge on `/metrics` as for
  VictoriaMetrics (`settle_source` `metrics`). That signal does not include
  the compaction, so its settle time and CPU are lower than with the
  background route, and the two do not compare. An image without the gauge
  falls back to a SQL query that reads the hot files once each second
  (`settle_source` `sql`). That query costs smolquery CPU, and it is counted.

A run whose background work does not stop in 15 minutes gets the status
`settle_incomplete`, because its query times were measured while background work still
ran.

## Compare only runs on the same CPU model

GitHub gives runners with different CPU models. In the pilot, one model gave
query times 44% lower and a load rate 1.9 times higher than another. On one
model, repeats agreed to about 3%.

So each run records the CPU model: in `machine.txt`, `meta.json`, the history
and the job summary. A change in the results compares a run only with the last
earlier run on the same CPU model. The history has one table for each model.

## Where the results are

- `results/metrics/history.jsonl`: one summary line per run, append-only.
- `results/metrics/runs/<timestamp>_<sha>/`: `meta.json`, `machine.txt`,
  `manifest.json`, `verdicts.json`, and `load.json`, `query.json` and
  `disk.json` for each system.
- The section below: the latest run, its change against the last run on the
  same CPU model, and the history for each CPU model. `metrics publish`
  rewrites it after each run.
- Each workflow run uploads `out/` with the full report, the answers and the
  container logs as an artifact.

## Run it locally

You need Docker, Go 1.26 and `curl`.

```sh
export SMOLQUERY_IMAGE=ghcr.io/smolquery/smolquery:sha-<full sha>
go build -o bin/metrics ./cmd/metrics
scripts/metrics-fetch.sh
scripts/metrics.sh smolquery
scripts/metrics.sh victoriametrics
bin/metrics report -out out/report.md -verdicts out/verdicts.json out
```

## Results

<!-- metrics-results:start -->
### Latest run

[`30a6bf8`](https://github.com/smolquery/smolquery/commit/30a6bf86b410c324c5c2740e697fd766b20e1626) on 2026-12-09: **ok** ([workflow run](https://github.com/smolquery/bench-matrix/actions/runs/48425474087))

CPU: **Intel(R) Xeon(R) 6975P-C**. Changes compare only with runs on this CPU model.

| system | version | status | samples/s | load s | settle s | server CPU s | bytes/sample | answers right | p50 sum ms | change |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|
| smolquery | [`30a6bf8`](https://github.com/smolquery/smolquery/commit/30a6bf86b410c324c5c2740e697fd766b20e1626) | ok | 110903 | 77.9 | 62.3 | 304.2 | 2.30 | 220/220 | 6115 | +1% |
| VictoriaMetrics | v1.157.0 | ok | 2701492 | 3.2 | 10.9 | 12.8 | 0.40 | 220/220 | 41 | -7% |

The p50 sum adds the p50 of the 11 query types at one worker. It is blank when a type has no valid time.

<details><summary>p50 by query type at one worker, ms, against the last run on the same CPU model</summary>

| query | smolquery | previous | change | VictoriaMetrics | previous | change |
|---|---:|---:|---:|---:|---:|---:|
| single-groupby-1-1-1 | 210 | 206 | +2% | 0.24 | 0.25 | -4% |
| single-groupby-1-1-12 | 325 | 403 | -19% | 0.37 | 0.37 | -1% |
| single-groupby-1-8-1 | 218 | 195 | +12% | 0.41 | 0.41 | -1% |
| single-groupby-5-1-1 | 371 | 349 | +6% | 0.39 | 0.38 | +3% |
| single-groupby-5-1-12 | 722 | 707 | +2% | 0.89 | 0.91 | -2% |
| single-groupby-5-8-1 | 361 | 354 | +2% | 1.00 | 1.04 | -4% |
| cpu-max-all-1 | 644 | 611 | +5% | 0.50 | 0.51 | -2% |
| cpu-max-all-8 | 814 | 798 | +2% | 1.84 | 1.93 | -5% |
| double-groupby-1 | 357 | 344 | +4% | 2.48 | 2.67 | -7% |
| double-groupby-5 | 940 | 928 | +1% | 11 | 12 | -8% |
| double-groupby-all | 1152 | 1140 | +1% | 22 | 24 | -8% |

</details>

### History by CPU model

GitHub gives runners with different CPU models, and the numbers differ by up to a factor of two between them. Each table holds the runs on one model, latest first. A change compares a run with the run below it in the same table.

#### Intel(R) Xeon(R) 6975P-C

| date | commit | status | smolquery samples/s | smolquery p50 sum ms | change | smallest query p50 ms | largest query p50 ms | VictoriaMetrics samples/s | VictoriaMetrics p50 sum ms |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| 2026-12-09 | [`30a6bf8`](https://github.com/smolquery/smolquery/commit/30a6bf86b410c324c5c2740e697fd766b20e1626) | ok | 110903 | 6115 | +1% | 210 | 1152 | 2701492 | 41 |
| 2026-12-09 | [`e1a41af`](https://github.com/smolquery/smolquery/commit/e1a41aff6183be0de30dc25ae8ace560e19e0083) | ok | 114376 | 6035 |  | 206 | 1140 | 2670485 | 44 |
<!-- metrics-results:end -->
