package main

import (
	"strings"
	"testing"
)

func entryOn(cpu, sha string, sum float64) metricsEntry {
	p50 := map[string]float64{}
	if sum > 0 {
		p50[smallestQuery] = sum
	}
	return metricsEntry{
		Date: "2026-12-09T06:17:00Z", SHA: sha, Status: "ok", CPUModel: cpu,
		Systems: map[string]systemEntry{
			"smolquery":       {Status: "ok", P50SumMs: sum, P50Ms: p50},
			"victoriametrics": {Status: "ok", P50SumMs: 1, P50Ms: map[string]float64{smallestQuery: 1}},
		},
	}
}

func TestChangesCompareOnlyTheSameCPUModel(t *testing.T) {
	history := []metricsEntry{
		entryOn("Xeon", "aaaaaaa1", 100),
		entryOn("EPYC", "bbbbbbb2", 200),
		entryOn("Xeon", "ccccccc3", 0),
		entryOn("Xeon", "ddddddd4", 110),
	}
	if prev := previousSumOnCPU(history, 3, "smolquery"); prev == nil || prev.SHA != "aaaaaaa1" {
		t.Fatalf("previous sum %+v, want the first Xeon run", prev)
	}
	if prev := previousOnCPU(history, 3, "smolquery", smallestQuery); prev == nil || prev.SHA != "aaaaaaa1" {
		t.Fatalf("previous type %+v, want the first Xeon run", prev)
	}
	if prev := previousSumOnCPU(history, 1, "smolquery"); prev != nil {
		t.Fatalf("the only EPYC run has a previous run %+v", prev)
	}
	if got := sumChange(history, 3, "smolquery"); got != "+10%" {
		t.Fatalf("change %q, want +10%%", got)
	}
	text := renderHistory(history)
	if strings.Index(text, "#### Xeon") > strings.Index(text, "#### EPYC") {
		t.Fatal("the CPU model of the latest run is not first")
	}
	if !strings.Contains(text, "CPU: **Xeon**") {
		t.Fatal("the latest run does not name its CPU model")
	}
}

func TestOneFailedSystemKeepsTheOtherTimes(t *testing.T) {
	r := &benchRun{
		load:     map[string]*loadResult{"victoriametrics": {Version: "v1", AfterSettle: totalsCheck{Exact: true}}},
		query:    map[string]*queryResult{"victoriametrics": {}},
		verdicts: map[string]*verdict{},
	}
	for _, kind := range queryTypes {
		r.verdicts[kind] = &verdict{Type: kind, Queries: 2, RightByName: map[string]int{"victoriametrics": 2}}
		r.query["victoriametrics"].Types = append(r.query["victoriametrics"].Types, typeResult{
			Type: kind, Passes: []passResult{{Workers: 1, Latency: latencies{P50: 2}}},
		})
	}
	e := summarizeRun(r)
	if e.Systems["smolquery"].Status != "load_failed" || e.Status != "smolquery load_failed" {
		t.Fatalf("status %q, smolquery %q", e.Status, e.Systems["smolquery"].Status)
	}
	if v := e.Systems["victoriametrics"]; v.Status != "ok" || v.P50SumMs != 22 {
		t.Fatalf("victoriametrics %+v", v)
	}
	if e.CPUModel != unknownCPU {
		t.Fatalf("cpu %q", e.CPUModel)
	}
}

func TestPercentChange(t *testing.T) {
	for _, c := range []struct {
		now, before float64
		want        string
	}{{100, 100, "0%"}, {99.8, 100, "0%"}, {110, 100, "+10%"}, {90, 100, "-10%"}, {1, 0, ""}} {
		if got := percentChange(c.now, c.before); got != c.want {
			t.Errorf("percentChange(%v, %v) = %q, want %q", c.now, c.before, got, c.want)
		}
	}
}

func completeRun() *benchRun {
	r := &benchRun{
		dir:      "run",
		load:     map[string]*loadResult{},
		query:    map[string]*queryResult{},
		verdicts: map[string]*verdict{},
	}
	for _, kind := range queryTypes {
		r.verdicts[kind] = &verdict{Type: kind, Queries: 2, Agree: 2, RightByName: map[string]int{}}
	}
	for _, name := range systems {
		r.load[name] = &loadResult{System: name, AfterSettle: totalsCheck{Exact: true}}
		q := &queryResult{System: name}
		for _, kind := range queryTypes {
			r.verdicts[kind].RightByName[name] = 2
			q.Types = append(q.Types, typeResult{Type: kind, Passes: []passResult{
				{Workers: 1, Latency: latencies{P50: 2}}, {Workers: 4, Latency: latencies{P50: 3}},
			}})
		}
		r.query[name] = q
	}
	return r
}

func TestRunStatus(t *testing.T) {
	cases := []struct {
		name   string
		change func(r *benchRun)
		want   string
	}{
		{"complete", func(*benchRun) {}, "ok"},
		{"no load", func(r *benchRun) { delete(r.load, "smolquery") }, "load_failed"},
		{"wrong samples", func(r *benchRun) { r.load["smolquery"].AfterSettle.Exact = false }, "samples_wrong"},
		{"background work did not stop", func(r *benchRun) {
			r.load["smolquery"].SettleLimitPassed = true
			r.load["smolquery"].SettleLeft = 37
		}, "settle_incomplete"},
		{"no queries", func(r *benchRun) { delete(r.query, "smolquery") }, "query_failed"},
		{"wrong answer", func(r *benchRun) { r.verdicts[smallestQuery].RightByName["smolquery"] = 1 }, "answers_wrong"},
		{"failed query", func(r *benchRun) { r.query["smolquery"].Types[0].Passes[0].Failed = 1 }, "query_errors"},
	}
	for _, c := range cases {
		r := completeRun()
		c.change(r)
		e := summarizeRun(r)
		if got := e.Systems["smolquery"].Status; got != c.want {
			t.Errorf("%s: status %q, want %q", c.name, got, c.want)
		}
		if got := e.Systems["victoriametrics"].Status; got != "ok" {
			t.Errorf("%s: victoriametrics status %q, want ok", c.name, got)
		}
		wantRun := "ok"
		if c.want != "ok" {
			wantRun = "smolquery " + c.want
		}
		if e.Status != wantRun {
			t.Errorf("%s: run status %q, want %q", c.name, e.Status, wantRun)
		}
	}
}

func TestReportFindsBackgroundWorkThatDidNotStop(t *testing.T) {
	r := completeRun()
	if problems := findProblems([]*benchRun{r}); len(problems) != 0 {
		t.Fatalf("a complete run has problems: %v", problems)
	}
	r.load["smolquery"].SettleLimitPassed = true
	r.load["smolquery"].SettleSeconds = 900
	r.load["smolquery"].SettleLeft = 37
	problems := findProblems([]*benchRun{r})
	if len(problems) != 1 || !strings.Contains(problems[0], "did not stop its background work") {
		t.Fatalf("problems %v", problems)
	}
}

func TestGaugeSumsTheSeriesOfOneName(t *testing.T) {
	values := map[string]float64{
		"smolquery_buffer_unsealed_entries":        3,
		"smolquery_buffer_unsealed_entries_limit":  5000,
		`smolquery_buffer_unsealed_entries{t="a"}`: 2,
	}
	if n, ok := gauge(values, unsealedGauge); !ok || n != 5 {
		t.Fatalf("gauge = %d %v, want 5", n, ok)
	}
	if _, ok := gauge(map[string]float64{"other": 1}, unsealedGauge); ok {
		t.Fatal("a missing gauge was found")
	}
}
