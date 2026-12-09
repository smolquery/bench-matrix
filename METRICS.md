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
3. It waits until the background work stops ("settle s"). It reads
   `/metrics` once each second: `smolquery_buffer_unsealed_entries` for
   smolquery, and the active merges and in-memory parts for VictoriaMetrics.
   The background work has stopped after 3 polls in a row that show none.
4. It stops the CPU and memory sampler. "Server CPU s" is the CPU of all
   containers of the system, from before the load to this point.
5. Only then does it run the 80 queries that check the totals and the query
   that reads the storage size. So these checks are not in the CPU or in the
   settle time.

The two systems do not get the same treatment in step 3:

- **VictoriaMetrics gets a forced flush.** The harness calls
  `/internal/force_flush` before it polls. smolquery has no flush endpoint
  yet, so it seals on its own schedule, and its settle time includes that
  wait. The suite will use the smolquery endpoint when it exists.
- **The poll can cost smolquery CPU.** A smolquery image without the
  `smolquery_buffer_unsealed_entries` gauge falls back to a SQL query that
  reads the hot files, once each second. That query costs smolquery CPU, and
  it is counted. `load.json` records the source of the poll in
  `settle_source` (`metrics` or `sql`).

A run whose background work does not stop in 15 minutes gets the status
`settle_incomplete`, because its query times were measured while sealing still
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
No run yet.
<!-- metrics-results:end -->
