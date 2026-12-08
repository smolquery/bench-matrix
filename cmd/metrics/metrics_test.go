package main

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestRollupWindowIsOpenAtTheStart(t *testing.T) {
	points := []point{{0, 9}, {10_000, 1}, {20_000, 3}, {30_000, 8}}
	if got, ok := rollup(points, 0, 20_000, "max"); !ok || got != 3 {
		t.Fatalf("max = %v %v, want 3", got, ok)
	}
	if got, ok := rollup(points, 0, 20_000, "avg"); !ok || got != 2 {
		t.Fatalf("avg = %v %v, want 2", got, ok)
	}
	if _, ok := rollup(points, 30_000, 40_000, "max"); ok {
		t.Fatal("an empty window has a value")
	}
}

func TestEvaluateFiltersAndGroups(t *testing.T) {
	raw := newRawData()
	for i, host := range []string{"host_1", "host_10", "host_2"} {
		raw.add("cpu_usage_user", host, 60_000, float64(i+1))
		raw.add("cpu_usage_idle", host, 60_000, float64(10*(i+1)))
	}
	q := rangeQuery{Start: 60, End: 120, Step: 60,
		Query: "max(max_over_time({__name__=~'cpu_(usage_user|usage_idle)', hostname=~'host_1|host_2'}[1m])) by (__name__)"}
	a, err := raw.evaluate(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Series) != 2 || a.Series[0].Values[0] != 30 || a.Series[1].Values[0] != 3 || len(a.Series[0].Values) != 1 {
		t.Fatalf("answer %+v", a)
	}
	q.Query = "avg(avg_over_time(cpu_usage_user{}[1m])) by (__name__, hostname)"
	if a, err = raw.evaluate(q); err != nil || len(a.Series) != 3 {
		t.Fatalf("answer %+v %v", a, err)
	}
}

func TestCompareAnswersUsesTheTolerance(t *testing.T) {
	make := func(v float64) answer {
		return answer{ResultType: "matrix", Series: []series{{Times: []float64{1}, Values: []float64{v}}}}
	}
	if c := compareAnswers(make(1), make(1+1e-12)); !c.Equal || c.Identical {
		t.Fatalf("%+v", c)
	}
	if c := compareAnswers(make(1), make(1+1e-6)); c.Equal {
		t.Fatalf("%+v", c)
	}
	if c := compareAnswers(make(1), make(math.NaN())); c.Equal {
		t.Fatalf("%+v", c)
	}
	if c := compareAnswers(answer{Error: "x"}, make(1)); c.Equal {
		t.Fatalf("%+v", c)
	}
}

func TestAppendSeriesLayout(t *testing.T) {
	buf := appendSeries(nil, []label{{[]byte("a"), []byte("b")}}, 1.5, 300)
	want := []byte{0x0a, 22, 0x0a, 6, 0x0a, 1, 'a', 0x12, 1, 'b', 0x12, 12, 0x09}
	want = binary.LittleEndian.AppendUint64(want, math.Float64bits(1.5))
	want = append(want, 0x10, 0xac, 0x02)
	if string(buf) != string(want) {
		t.Fatalf("% x\n% x", buf, want)
	}
}
