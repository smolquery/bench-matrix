package main

import (
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var systems = []string{"smolquery", "victoriametrics"}

type verdict struct {
	Type        string            `json:"type"`
	Queries     int               `json:"queries"`
	RightByName map[string]int    `json:"right_against_raw_data"`
	Agree       int               `json:"systems_agree"`
	Identical   int               `json:"systems_identical"`
	MaxRelDiff  float64           `json:"max_rel_diff"`
	Reasons     map[string]string `json:"reasons,omitempty"`
}

type benchRun struct {
	dir      string
	manifest manifest
	load     map[string]*loadResult
	query    map[string]*queryResult
	verdicts map[string]*verdict
	disk     map[string]map[string]int64
	cpuModel string
}

func runReport(args []string) {
	flags := flag.NewFlagSet("report", flag.ExitOnError)
	out := flags.String("out", "", "markdown file to write")
	verdictsOut := flags.String("verdicts", "", "file for the comparison of the answers, for one run")
	flags.Parse(args)

	var runs []*benchRun
	for _, dir := range flags.Args() {
		runs = append(runs, readRun(dir))
	}
	if len(runs) == 0 {
		fatalf("report: no run directory")
	}
	if *verdictsOut != "" {
		writeJSON(*verdictsOut, runs[0].verdicts)
	}
	text := render(runs)
	if err := os.WriteFile(*out, []byte(text), 0o644); err != nil {
		fatalf("%v", err)
	}
	if problems := findProblems(runs); len(problems) > 0 {
		fatalf("report: %s", strings.Join(problems, "\nreport: "))
	}
}

func readRun(dir string) *benchRun {
	r := &benchRun{
		dir: dir, load: map[string]*loadResult{}, query: map[string]*queryResult{},
		verdicts: map[string]*verdict{}, disk: map[string]map[string]int64{},
	}
	if err := readJSON(filepath.Join(dir, "manifest.json"), &r.manifest); err != nil {
		fatalf("%v", err)
	}
	r.cpuModel = cpuModel(filepath.Join(dir, "machine.txt"))
	truth, err := readAnswers(filepath.Join(dir, "truth.json.gz"))
	if err != nil {
		fatalf("%v", err)
	}
	answers := map[string][]answer{}
	for _, name := range systems {
		var l loadResult
		if readJSON(filepath.Join(dir, name, "load.json"), &l) == nil {
			r.load[name] = &l
		}
		var q queryResult
		if readJSON(filepath.Join(dir, name, "query.json"), &q) == nil {
			r.query[name] = &q
		}
		var d map[string]int64
		if readJSON(filepath.Join(dir, name, "disk.json"), &d) == nil {
			r.disk[name] = d
		}
		if list, err := readAnswers(filepath.Join(dir, name, "answers.json.gz")); err == nil && len(list) == len(truth) {
			answers[name] = list
		}
	}
	for i, want := range truth {
		v := r.verdicts[want.Type]
		if v == nil {
			v = &verdict{Type: want.Type, RightByName: map[string]int{}, Reasons: map[string]string{}}
			r.verdicts[want.Type] = v
		}
		v.Queries++
		for _, name := range systems {
			if answers[name] == nil {
				v.Reasons[name] = name + " has no answers"
				continue
			}
			if c := compareAnswers(want, answers[name][i]); c.Equal {
				v.RightByName[name]++
			} else if v.Reasons[name] == "" {
				v.Reasons[name] = fmt.Sprintf("query %d: raw data against %s: %s", want.ID, name, c.Reason)
			}
		}
		if answers[systems[0]] == nil || answers[systems[1]] == nil {
			continue
		}
		c := compareAnswers(answers[systems[1]][i], answers[systems[0]][i])
		v.MaxRelDiff = math.Max(v.MaxRelDiff, c.MaxRelDiff)
		if c.Equal {
			v.Agree++
		} else if v.Reasons["both"] == "" {
			v.Reasons["both"] = fmt.Sprintf("query %d: victoriametrics against smolquery: %s", want.ID, c.Reason)
		}
		if c.Equal && c.Identical {
			v.Identical++
		}
	}
	return r
}

func (r *benchRun) pass(name, kind string, workers int) (passResult, bool) {
	v := r.verdicts[kind]
	if r.query[name] == nil || v == nil || v.RightByName[name] != v.Queries || v.Agree != v.Queries {
		return passResult{}, false
	}
	for _, t := range r.query[name].Types {
		if t.Type != kind {
			continue
		}
		for _, p := range t.Passes {
			if p.Workers == workers {
				return p, p.Failed == 0 && p.Changed == 0
			}
		}
	}
	return passResult{}, false
}

func findProblems(runs []*benchRun) []string {
	var problems []string
	for _, r := range runs {
		for _, name := range systems {
			if l := r.load[name]; l == nil {
				problems = append(problems, fmt.Sprintf("%s: %s has no load result", r.dir, name))
			} else if !l.AfterSettle.Exact {
				problems = append(problems, fmt.Sprintf("%s: %s does not hold the exact samples", r.dir, name))
			} else if l.SettleLimitPassed {
				problems = append(problems, fmt.Sprintf("%s: %s did not stop its background work in %.0f s (%d left)", r.dir, name, l.SettleSeconds, l.SettleLeft))
			}
			for _, kind := range queryTypes {
				for _, workers := range []int{1, 4} {
					if _, ok := r.pass(name, kind, workers); !ok {
						problems = append(problems, fmt.Sprintf("%s: %s %s at %d workers has no valid time", r.dir, name, kind, workers))
					}
				}
			}
		}
	}
	return problems
}

func spread(values []float64, format string) string {
	if len(values) == 0 {
		return "–"
	}
	sort.Float64s(values)
	mid := fmt.Sprintf(format, percentile(values, 50))
	if len(values) == 1 {
		return mid
	}
	return fmt.Sprintf("%s ("+format+"–"+format+")", mid, values[0], values[len(values)-1])
}

func render(runs []*benchRun) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	m := runs[0].manifest

	line("## Metrics suite: smolquery against VictoriaMetrics\n")
	line("TSBS `cpu-only`: %d samples, %d series, %d remote write bodies, sha256 `%s`.\n",
		m.Samples, sumSeries(m), m.Bodies, m.SHA256)
	for _, name := range systems {
		if l := runs[0].load[name]; l != nil {
			line("- %s: `%s`", name, l.Version)
		}
	}
	if len(runs) == 1 {
		line("- CPU: %s", runs[0].cpuModel)
	} else {
		for _, r := range runs {
			line("- runner %s: %s", filepath.Base(r.dir), r.cpuModel)
		}
	}
	if len(runs) > 1 {
		line("\nEach cell is the median of %d runs, each on its own runner, with the lowest and the highest in brackets.", len(runs))
	}

	line("\n### Answers\n")
	line("Each answer is compared with the raw data and with the other system, to a relative %g.\n", tolerance)
	line("| query | smolquery right | VictoriaMetrics right | both agree | identical | largest difference |")
	line("|---|---:|---:|---:|---:|---:|")
	for _, kind := range queryTypes {
		var total, smol, victoria, agree, identical int
		diff := 0.0
		for _, r := range runs {
			v := r.verdicts[kind]
			total += v.Queries
			smol += v.RightByName["smolquery"]
			victoria += v.RightByName["victoriametrics"]
			agree += v.Agree
			identical += v.Identical
			diff = math.Max(diff, v.MaxRelDiff)
		}
		line("| %s | %d/%d | %d/%d | %d/%d | %d/%d | %.2g |", kind, smol, total, victoria, total, agree, total, identical, total, diff)
	}
	line("")
	for _, r := range runs {
		for _, kind := range queryTypes {
			for _, who := range []string{"smolquery", "victoriametrics", "both"} {
				if reason := r.verdicts[kind].Reasons[who]; reason != "" {
					line("- %s %s: %s", filepath.Base(r.dir), kind, reason)
				}
			}
		}
	}

	line("\n### Load\n")
	line("| measure | smolquery | VictoriaMetrics |")
	line("|---|---:|---:|")
	row := func(title, format string, get func(r *benchRun, l *loadResult) (float64, bool)) {
		cells := make([]string, len(systems))
		for i, name := range systems {
			var values []float64
			for _, r := range runs {
				if l := r.load[name]; l != nil {
					if value, ok := get(r, l); ok {
						values = append(values, value)
					}
				}
			}
			cells[i] = spread(values, format)
		}
		line("| %s | %s | %s |", title, cells[0], cells[1])
	}
	of := func(get func(l *loadResult) float64) func(*benchRun, *loadResult) (float64, bool) {
		return func(_ *benchRun, l *loadResult) (float64, bool) { return get(l), true }
	}
	const gib = 1 << 30
	row("samples counted at the end", "%.0f", of(func(l *loadResult) float64 { return float64(l.AfterSettle.Samples) }))
	row("load, s", "%.1f", of(func(l *loadResult) float64 { return l.LoadSeconds }))
	row("samples/s", "%.0f", of(func(l *loadResult) float64 { return l.SamplesPerSecond }))
	row("write request p50, ms", "%.1f", of(func(l *loadResult) float64 { return l.Request.P50 }))
	row("write request p99, ms", "%.1f", of(func(l *loadResult) float64 { return l.Request.P99 }))
	row("retries", "%.0f", of(func(l *loadResult) float64 { return float64(l.RetriesBusy + l.RetriesOther) }))
	row("a new series is queryable after its write, s", "%.3f", of(func(l *loadResult) float64 { return l.NewSeriesSeconds }))
	row("a new sample of a known series is queryable after the last write, s", "%.3f", of(func(l *loadResult) float64 { return l.MarkerSeconds }))
	row("one query counts all samples after the last write, s", "%.1f", of(func(l *loadResult) float64 { return l.CountedSeconds }))
	row("background work stops after the last write, s", "%.1f", of(func(l *loadResult) float64 { return l.SettleSeconds }))
	row("bytes for each sample, as the system reports", "%.3f", of(func(l *loadResult) float64 { return l.BytesPerSample }))
	row("bytes for each sample, data volume on disk", "%.3f", func(r *benchRun, l *loadResult) (float64, bool) {
		bytes, ok := r.disk[l.System]["data"]
		return float64(bytes) / float64(m.Samples), ok
	})
	row("bytes for each sample, all volumes on disk", "%.3f", func(r *benchRun, l *loadResult) (float64, bool) {
		bytes, ok := r.disk[l.System]["all"]
		return float64(bytes) / float64(m.Samples), ok
	})
	row("files or parts", "%.0f", of(func(l *loadResult) float64 { return float64(l.Storage.Files) }))
	row("server CPU for the load and the background work, s", "%.1f", of(func(l *loadResult) float64 { return sumCPU(l.Usage) }))
	row("server CPU while the load runs, s", "%.1f", func(_ *benchRun, l *loadResult) (float64, bool) {
		return l.LoadCPUSeconds, l.LoadCPUSeconds > 0
	})
	row("load tool CPU, s", "%.1f", of(func(l *loadResult) float64 { return l.ClientCPUSeconds }))
	row("peak memory in the load, GiB", "%.2f", of(func(l *loadResult) float64 { return float64(l.Usage.PeakAnonBytes[l.System]) / gib }))
	row("peak memory in the load with Postgres and RustFS, GiB", "%.2f", of(func(l *loadResult) float64 { return float64(l.Usage.PeakAnonSumBytes) / gib }))
	query := func(get func(q *queryResult) float64) func(*benchRun, *loadResult) (float64, bool) {
		return func(r *benchRun, l *loadResult) (float64, bool) {
			q := r.query[l.System]
			if q == nil {
				return 0, false
			}
			return get(q), true
		}
	}
	row("peak memory in the queries, GiB", "%.2f", query(func(q *queryResult) float64 { return float64(q.Usage.PeakAnonBytes[q.System]) / gib }))
	row("peak memory in the queries with Postgres and RustFS, GiB", "%.2f", query(func(q *queryResult) float64 { return float64(q.Usage.PeakAnonSumBytes) / gib }))

	for _, workers := range []int{1, 4} {
		line("\n### Query time at %d worker(s), ms\n", workers)
		line("A query with a wrong, failed or changed answer gets no time.\n")
		line("| query | smolquery p50 | VictoriaMetrics p50 | ratio of the p50 | smolquery p99 | VictoriaMetrics p99 | smolquery q/s | VictoriaMetrics q/s |")
		line("|---|---:|---:|---:|---:|---:|---:|---:|")
		for _, kind := range queryTypes {
			cells := map[string][]float64{}
			for _, r := range runs {
				var p50 []float64
				for _, name := range systems {
					if p, ok := r.pass(name, kind, workers); ok {
						cells[name+"50"] = append(cells[name+"50"], p.Latency.P50)
						cells[name+"99"] = append(cells[name+"99"], p.Latency.P99)
						cells[name+"qps"] = append(cells[name+"qps"], p.PerSecond)
						p50 = append(p50, p.Latency.P50)
					}
				}
				if len(p50) == 2 {
					cells["ratio"] = append(cells["ratio"], p50[0]/p50[1])
				}
			}
			line("| %s | %s | %s | %s | %s | %s | %s | %s |", kind,
				spread(cells["smolquery50"], "%.1f"), spread(cells["victoriametrics50"], "%.2f"), spread(cells["ratio"], "%.0f"),
				spread(cells["smolquery99"], "%.1f"), spread(cells["victoriametrics99"], "%.2f"),
				spread(cells["smolqueryqps"], "%.1f"), spread(cells["victoriametricsqps"], "%.0f"))
		}
	}
	renderPhases(line, runs)
	return b.String()
}

func renderPhases(line func(string, ...any), runs []*benchRun) {
	line("\n### Where the time goes in smolquery, 1 worker, ms for each query\n")
	line("From the node's own counters around each pass, the average and not the median. `fetch` is the SQL job and the copy of its result. `evaluate` is the rest of the expression.\n")
	line("| query | request | fetch | evaluate | SQL job |")
	line("|---|---:|---:|---:|---:|")
	for i, kind := range queryTypes {
		cells := map[string][]float64{}
		for _, r := range runs {
			q := r.query["smolquery"]
			if q == nil || i >= len(q.Types) {
				continue
			}
			for key, value := range q.Types[i].Phases {
				switch {
				case strings.HasPrefix(key, "smolquery_victoriametrics_request_microseconds_total") && strings.Contains(key, `kind="query"`):
					cells["request"] = append(cells["request"], value/1000)
				case strings.HasPrefix(key, "smolquery_victoriametrics_query_microseconds_total") && strings.Contains(key, `phase="fetch"`):
					cells["fetch"] = append(cells["fetch"], value/1000)
				case strings.HasPrefix(key, "smolquery_victoriametrics_query_microseconds_total") && strings.Contains(key, `phase="evaluate"`):
					cells["evaluate"] = append(cells["evaluate"], value/1000)
				case strings.HasPrefix(key, "smolquery_query_job_milliseconds_total"):
					cells["job"] = append(cells["job"], value)
				}
			}
		}
		line("| %s | %s | %s | %s | %s |", kind, spread(cells["request"], "%.1f"), spread(cells["fetch"], "%.1f"),
			spread(cells["evaluate"], "%.2f"), spread(cells["job"], "%.1f"))
	}

	renderCPU(line, runs)
	renderTraces(line, runs)
	renderLoadPhases(line, runs)
}

func cpuModel(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "unknown"
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if name, value, found := strings.Cut(line, ":"); found && strings.TrimSpace(name) == "Model name" {
			return strings.TrimSpace(value)
		}
	}
	return "unknown"
}

func renderCPU(line func(string, ...any), runs []*benchRun) {
	line("\n### Server CPU for each query, ms\n")
	line("All containers of the system, from their cgroups.\n")
	line("| query | smolquery, 1 worker | VictoriaMetrics, 1 worker | smolquery, 4 workers | VictoriaMetrics, 4 workers |")
	line("|---|---:|---:|---:|---:|")
	for _, kind := range queryTypes {
		var cells []string
		for _, workers := range []int{1, 4} {
			for _, name := range systems {
				var values []float64
				for _, r := range runs {
					if p, ok := r.pass(name, kind, workers); ok && p.ServerCPUSec > 0 {
						values = append(values, p.ServerCPUSec*1000/float64(p.Latency.N))
					}
				}
				cells = append(cells, spread(values, "%.1f"))
			}
		}
		line("| %s | %s |", kind, strings.Join(cells, " | "))
	}
}

func renderTraces(line func(string, ...any), runs []*benchRun) {
	var names []string
	values := map[string]map[string][]float64{}
	for _, r := range runs {
		q := r.query["smolquery"]
		if q == nil {
			continue
		}
		for _, t := range q.Traces {
			if t.N == 0 {
				continue
			}
			if values[t.Name] == nil {
				values[t.Name] = map[string][]float64{}
				names = append(names, t.Name)
			}
			cells := values[t.Name]
			cells["request"] = append(cells["request"], t.WallMs)
			cells["job"] = append(cells["job"], t.JobMs)
			for name, value := range t.SpanMs {
				cells[name] = append(cells[name], value)
			}
		}
	}
	if len(names) == 0 {
		return
	}
	line("\n### Traces of small SQL queries in smolquery, ms\n")
	line("SQL on the API, close to what the edge sends for `single-groupby-1-1-1`, but not equal. Each run gives the median of 20 queries. The last row waits 3 s before each query.\n")
	line("| reads | request | job | statements (prepare the engine) | execute |")
	line("|---|---:|---:|---:|---:|")
	for _, name := range names {
		v := values[name]
		line("| %s | %s | %s | %s | %s |", name, spread(v["request"], "%.1f"), spread(v["job"], "%.1f"),
			spread(v["statements"], "%.1f"), spread(v["execute"], "%.1f"))
	}
}

func renderLoadPhases(line func(string, ...any), runs []*benchRun) {
	values := map[string][]float64{}
	for _, r := range runs {
		if l := r.load["smolquery"]; l != nil {
			for key, value := range l.Phases {
				if strings.Contains(key, "microseconds_total") {
					values[key] = append(values[key], value/1e6)
				}
			}
		}
	}
	if len(values) == 0 {
		return
	}
	line("\n### Where the time goes in the smolquery load, s\n")
	line("The node's own counters, summed over all requests. The requests run 8 at a time, so a sum can be larger than the load time.\n")
	line("| counter | s |")
	line("|---|---:|")
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		line("| `%s` | %s |", key, spread(values[key], "%.1f"))
	}
}

func sumSeries(m manifest) int64 {
	var n int64
	for _, t := range m.TotalsByName {
		n += t.Series
	}
	return n
}

func sumCPU(u usage) float64 {
	total := 0.0
	for _, seconds := range u.CPUSeconds {
		total += seconds
	}
	return total
}
