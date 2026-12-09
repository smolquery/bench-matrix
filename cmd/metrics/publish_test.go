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
