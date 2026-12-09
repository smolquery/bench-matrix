package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	docStart       = "<!-- metrics-results:start -->"
	docEnd         = "<!-- metrics-results:end -->"
	historyPerCPU  = 30
	smallestQuery  = "single-groupby-1-1-1"
	largestQuery   = "double-groupby-all"
	unknownCPU     = "unknown"
	publishWorkers = 1
)

// systemEntry is the summary of one system in one published run. Query
// times are the p50 at one worker, and only for query types whose answers
// were all right against the raw data.
type systemEntry struct {
	Version        string             `json:"version,omitempty"`
	Status         string             `json:"status"`
	Samples        int64              `json:"samples"`
	LoadS          float64            `json:"load_s"`
	SamplesPerS    float64            `json:"samples_per_s"`
	SettleS        float64            `json:"settle_s"`
	ServerCPUS     float64            `json:"server_cpu_s"`
	BytesPerSample float64            `json:"bytes_per_sample"`
	AnswersRight   int                `json:"answers_right"`
	Answers        int                `json:"answers"`
	TypesTimed     int                `json:"types_timed"`
	P50SumMs       float64            `json:"p50_sum_ms"`
	P50Ms          map[string]float64 `json:"p50_ms,omitempty"`
}

// metricsEntry is one line of results/metrics/history.jsonl.
type metricsEntry struct {
	ID       string                 `json:"id"`
	Date     string                 `json:"date"`
	SHA      string                 `json:"sha"`
	Subject  string                 `json:"subject,omitempty"`
	Status   string                 `json:"status"`
	CPUModel string                 `json:"cpu_model"`
	Runner   string                 `json:"runner"`
	RunURL   string                 `json:"run_url,omitempty"`
	Systems  map[string]systemEntry `json:"systems"`
}

func runPublish(args []string) {
	flags := flag.NewFlagSet("publish", flag.ExitOnError)
	runDir := flags.String("run", "out", "directory of one run: manifest.json, truth.json.gz, machine.txt and <system>/")
	results := flags.String("results", "results/metrics", "results root of the metrics suite")
	doc := flags.String("doc", "METRICS.md", "document whose results section is rewritten")
	sha := flags.String("sha", "", "smolquery commit under test (required)")
	subject := flags.String("subject", "", "commit subject line")
	image := flags.String("image", "", "image reference under test")
	digest := flags.String("digest", "", "image digest under test")
	trigger := flags.String("trigger", "manual", "what started the run")
	flags.Parse(args)
	if len(*sha) < 7 {
		fatalf("publish: -sha is required")
	}

	now := time.Now().UTC()
	run := readRun(*runDir)
	entry := summarizeRun(run)
	entry.ID = now.Format("2006-01-02T150405Z") + "_" + (*sha)[:7]
	entry.Date = now.Format(time.RFC3339)
	entry.SHA = *sha
	entry.Subject = *subject
	entry.Runner = describeRunner()
	if os.Getenv("GITHUB_RUN_ID") != "" {
		entry.RunURL = fmt.Sprintf("%s/%s/actions/runs/%s", os.Getenv("GITHUB_SERVER_URL"), os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID"))
	}

	dir := filepath.Join(*results, "runs", entry.ID)
	copyRun(*runDir, dir)
	writeJSON(filepath.Join(dir, "verdicts.json"), run.verdicts)
	writeJSON(filepath.Join(dir, "meta.json"), map[string]any{
		"id":           entry.ID,
		"published_at": entry.Date,
		"sha":          entry.SHA,
		"subject":      entry.Subject,
		"image":        *image,
		"digest":       *digest,
		"trigger":      *trigger,
		"cpu_model":    entry.CPUModel,
		"runner":       entry.Runner,
		"run_url":      entry.RunURL,
	})

	historyPath := filepath.Join(*results, "history.jsonl")
	history := append(readMetricsHistory(historyPath), entry)
	line, err := json.Marshal(entry)
	if err != nil {
		fatalf("%v", err)
	}
	f, err := os.OpenFile(historyPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fatalf("%v", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		fatalf("%v", err)
	}
	if err := f.Close(); err != nil {
		fatalf("%v", err)
	}

	if err := rewriteDoc(*doc, renderHistory(history)); err != nil {
		fatalf("publish: %v", err)
	}
	fmt.Printf("publish: %s (%s, %s) -> %s\n", entry.ID, entry.Status, entry.CPUModel, dir)
}

// summarizeRun gives the status and the numbers of each system in a run.
// The CPU model comes from the run's machine.txt.
func summarizeRun(r *benchRun) metricsEntry {
	e := metricsEntry{CPUModel: r.cpuModel, Systems: map[string]systemEntry{}}
	if e.CPUModel == "" {
		e.CPUModel = unknownCPU
	}
	var failed []string
	for _, name := range systems {
		s := summarizeOne(r, name)
		e.Systems[name] = s
		if s.Status != "ok" {
			failed = append(failed, name+" "+s.Status)
		}
	}
	e.Status = "ok"
	if len(failed) > 0 {
		e.Status = strings.Join(failed, ", ")
	}
	return e
}

func summarizeOne(r *benchRun, name string) systemEntry {
	s := systemEntry{Status: "ok", P50Ms: map[string]float64{}}
	l := r.load[name]
	q := r.query[name]
	for _, kind := range queryTypes {
		v := r.verdicts[kind]
		if v == nil {
			continue
		}
		s.Answers += v.Queries
		s.AnswersRight += v.RightByName[name]
		if p, ok := r.ownPass(name, kind, publishWorkers); ok {
			s.P50Ms[kind] = p.Latency.P50
			s.P50SumMs += p.Latency.P50
			s.TypesTimed++
		}
	}
	if l != nil {
		s.Version = l.Version
		s.Samples = l.AfterSettle.Samples
		s.LoadS = l.LoadSeconds
		s.SamplesPerS = l.SamplesPerSecond
		s.SettleS = l.SettleSeconds
		s.ServerCPUS = sumCPU(l.Usage)
		s.BytesPerSample = l.BytesPerSample
	}
	switch {
	case l == nil:
		s.Status = "load_failed"
	case !l.AfterSettle.Exact:
		s.Status = "samples_wrong"
	case l.SettleLimitPassed:
		s.Status = "settle_incomplete"
	case q == nil:
		s.Status = "query_failed"
	case s.AnswersRight < s.Answers:
		s.Status = "answers_wrong"
	case s.TypesTimed < len(queryTypes):
		s.Status = "query_errors"
	}
	if s.TypesTimed < len(queryTypes) {
		s.P50SumMs = 0
	}
	return s
}

// ownPass is the pass of one system at the given workers, when all its
// answers of that type were right against the raw data and none failed or
// changed. Unlike pass, it does not ask the other system to agree, so one
// system that fails does not take the times of the other.
func (r *benchRun) ownPass(name, kind string, workers int) (passResult, bool) {
	v := r.verdicts[kind]
	if r.query[name] == nil || v == nil || v.RightByName[name] != v.Queries {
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

func copyRun(from, to string) {
	files := []string{"machine.txt", "manifest.json"}
	for _, name := range systems {
		for _, file := range []string{"load.json", "query.json", "disk.json"} {
			files = append(files, filepath.Join(name, file))
		}
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(from, file))
		if err != nil {
			continue
		}
		path := filepath.Join(to, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			fatalf("%v", err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			fatalf("%v", err)
		}
	}
}

func readMetricsHistory(path string) []metricsEntry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []metricsEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var e metricsEntry
		if json.Unmarshal(scanner.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

// previousOnCPU is the last run before history[i] on the same CPU model
// in which the system has a query time for the type, or nil.
func previousOnCPU(history []metricsEntry, i int, name, kind string) *metricsEntry {
	for j := i - 1; j >= 0; j-- {
		if history[j].CPUModel != history[i].CPUModel {
			continue
		}
		if _, ok := history[j].Systems[name].P50Ms[kind]; ok {
			return &history[j]
		}
	}
	return nil
}

// previousSumOnCPU is the last run before history[i] on the same CPU model
// with a complete p50 sum for the system, or nil.
func previousSumOnCPU(history []metricsEntry, i int, name string) *metricsEntry {
	for j := i - 1; j >= 0; j-- {
		if history[j].CPUModel == history[i].CPUModel && history[j].Systems[name].P50SumMs > 0 {
			return &history[j]
		}
	}
	return nil
}

func renderHistory(history []metricsEntry) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	last := len(history) - 1
	e := history[last]

	line("### Latest run\n")
	run := ""
	if e.RunURL != "" {
		run = fmt.Sprintf(" ([workflow run](%s))", e.RunURL)
	}
	line("%s on %s: **%s**%s\n", commitLink(e.SHA), e.Date[:10], e.Status, run)
	line("CPU: **%s**. Changes compare only with runs on this CPU model.\n", e.CPUModel)
	line("| system | version | status | samples/s | load s | settle s | server CPU s | bytes/sample | answers right | p50 sum ms | change |")
	line("|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, name := range systems {
		s := e.Systems[name]
		version := s.Version
		if name == "smolquery" {
			version = commitLink(e.SHA)
		}
		line("| %s | %s | %s | %.0f | %.1f | %.1f | %.1f | %.2f | %d/%d | %s | %s |",
			systemLabel(name), version, s.Status, s.SamplesPerS, s.LoadS, s.SettleS, s.ServerCPUS,
			s.BytesPerSample, s.AnswersRight, s.Answers, formatSum(s.P50SumMs), sumChange(history, last, name))
	}

	line("\nThe p50 sum adds the p50 of the 11 query types at one worker. It is blank when a type has no valid time.\n")
	line("<details><summary>p50 by query type at one worker, ms, against the last run on the same CPU model</summary>\n")
	line("| query | smolquery | previous | change | VictoriaMetrics | previous | change |")
	line("|---|---:|---:|---:|---:|---:|---:|")
	for _, kind := range queryTypes {
		cells := []string{kind}
		for _, name := range systems {
			now, ok := e.Systems[name].P50Ms[kind]
			prev := previousOnCPU(history, last, name, kind)
			switch {
			case !ok:
				cells = append(cells, "–", "", "")
			case prev == nil:
				cells = append(cells, formatP50(now), "", "")
			default:
				before := prev.Systems[name].P50Ms[kind]
				cells = append(cells, formatP50(now), formatP50(before), percentChange(now, before))
			}
		}
		line("| %s |", strings.Join(cells, " | "))
	}
	line("\n</details>\n")

	line("### History by CPU model\n")
	line("GitHub gives runners with different CPU models, and the numbers differ by up to a factor of two between them. Each table holds the runs on one model, latest first. A change compares a run with the run below it in the same table.\n")
	for _, model := range cpuModelsByRecency(history) {
		var rows []int
		for i := last; i >= 0 && len(rows) < historyPerCPU; i-- {
			if history[i].CPUModel == model {
				rows = append(rows, i)
			}
		}
		count := 0
		for _, h := range history {
			if h.CPUModel == model {
				count++
			}
		}
		line("#### %s\n", model)
		if count > len(rows) {
			line("The last %d of %d runs. `results/metrics/history.jsonl` has all of them.\n", len(rows), count)
		}
		line("| date | commit | status | smolquery samples/s | smolquery p50 sum ms | change | smallest query p50 ms | largest query p50 ms | VictoriaMetrics samples/s | VictoriaMetrics p50 sum ms |")
		line("|---|---|---|---:|---:|---:|---:|---:|---:|---:|")
		for _, i := range rows {
			h := history[i]
			smol := h.Systems["smolquery"]
			victoria := h.Systems["victoriametrics"]
			line("| %s | %s | %s | %.0f | %s | %s | %s | %s | %.0f | %s |",
				h.Date[:10], commitLink(h.SHA), h.Status, smol.SamplesPerS, formatSum(smol.P50SumMs),
				sumChange(history, i, "smolquery"), formatOptional(smol.P50Ms, smallestQuery), formatOptional(smol.P50Ms, largestQuery),
				victoria.SamplesPerS, formatSum(victoria.P50SumMs))
		}
		line("")
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func cpuModelsByRecency(history []metricsEntry) []string {
	var models []string
	for i := len(history) - 1; i >= 0; i-- {
		if !slices.Contains(models, history[i].CPUModel) {
			models = append(models, history[i].CPUModel)
		}
	}
	return models
}

func sumChange(history []metricsEntry, i int, name string) string {
	now := history[i].Systems[name].P50SumMs
	prev := previousSumOnCPU(history, i, name)
	if now == 0 || prev == nil {
		return ""
	}
	return percentChange(now, prev.Systems[name].P50SumMs)
}

func percentChange(now, before float64) string {
	if before == 0 {
		return ""
	}
	change := math.Round((now - before) / before * 100)
	if change == 0 {
		return "0%"
	}
	return fmt.Sprintf("%+.0f%%", change)
}

func formatSum(v float64) string {
	if v == 0 {
		return ""
	}
	return fmt.Sprintf("%.0f", v)
}

func formatP50(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.2f", v)
	}
	return fmt.Sprintf("%.0f", v)
}

func formatOptional(values map[string]float64, kind string) string {
	if v, ok := values[kind]; ok {
		return formatP50(v)
	}
	return ""
}

func systemLabel(name string) string {
	if name == "victoriametrics" {
		return "VictoriaMetrics"
	}
	return name
}

func commitLink(sha string) string {
	short := sha
	if len(short) > 7 {
		short = short[:7]
	}
	return fmt.Sprintf("[`%s`](https://github.com/smolquery/smolquery/commit/%s)", short, sha)
}

func rewriteDoc(path, section string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := string(raw)
	start := strings.Index(text, docStart)
	end := strings.Index(text, docEnd)
	if start < 0 || end < start {
		return fmt.Errorf("%s has no %s ... %s section", path, docStart, docEnd)
	}
	text = text[:start+len(docStart)] + "\n" + section + text[end:]
	return os.WriteFile(path, []byte(text), 0o644)
}

func describeRunner() string {
	name := os.Getenv("RUNNER_NAME")
	if name == "" {
		name, _ = os.Hostname()
	}
	return fmt.Sprintf("%s (%s/%s, %d vCPU)", name, runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
}
