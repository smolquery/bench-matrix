# Metrics suite: smolquery against VictoriaMetrics

This folder holds the queries of the metrics suite. `METRICS.md` at the top of
the repository describes the suite, when it runs and where its results are.

- **Data:** TSBS `cpu-only` at `8323e59c7402`, seed 123, 100 hosts, 10 s, 24 h from 2026-01-01. That is 8,640,000 samples in 1,000 series.
- **Queries:** `queries.jsonl` has 20 queries of each of the 11 TSBS types that have a PromQL form. `tsbs_generate_queries` made them with the same seed and window, and `metrics queries` wrote them as text.
- **Write:** both systems get the same Prometheus remote write bodies, encoded before the clock starts.
- **Answers:** each answer is compared with the raw data and with the other system, to a relative 1e-9. A wrong answer gets no time.
- **Versions:** the smolquery image of the commit under test, and VictoriaMetrics v1.157.0.

The remote write encoder and the retry rules come from `smolquery/random-bench`, `tools/tsbsrw` and `tools/tsbsdigest` at `788228a`.

The suite started as the pilot of PL-82 (T-772) on the branch `metrics-pilot`.
