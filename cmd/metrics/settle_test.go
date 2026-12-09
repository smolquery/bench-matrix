package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSmolquery struct {
	background []string
	gauges     []string
	flushes    []int
	calls      map[string]*atomic.Int64
	flushBody  atomic.Value
}

func (f *fakeSmolquery) count(name string) int64 {
	return f.calls[name].Load()
}

func (f *fakeSmolquery) start(t *testing.T) *system {
	t.Helper()
	f.calls = map[string]*atomic.Int64{}
	for _, name := range []string{"background", "flush", "compact", "metrics", "other"} {
		f.calls[name] = &atomic.Int64{}
	}
	pick := func(answers []string, n int64) string {
		return answers[min(int(n), len(answers)-1)]
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == tablePath+"/background":
			n := f.calls["background"].Add(1) - 1
			if f.background == nil {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":404}}`)
				return
			}
			fmt.Fprint(w, pick(f.background, n))
		case r.Method == http.MethodPost && r.URL.Path == tablePath+"/flush":
			n := f.calls["flush"].Add(1) - 1
			body, _ := io.ReadAll(r.Body)
			f.flushBody.Store(string(body))
			status := http.StatusOK
			if f.flushes != nil {
				status = f.flushes[min(int(n), len(f.flushes)-1)]
			}
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"unsealedBefore":{"entries":12,"bytes":900},"unsealedAfter":{"entries":0,"bytes":0},"elapsedMs":40,"call":%d}`, n)
		case strings.HasSuffix(r.URL.Path, "/compact"):
			f.calls["compact"].Add(1)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/metrics":
			n := f.calls["metrics"].Add(1) - 1
			fmt.Fprint(w, pick(f.gauges, n))
		default:
			f.calls["other"].Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	old := settlePoll
	settlePoll = time.Millisecond
	t.Cleanup(func() { settlePoll = old })
	return &system{name: "smolquery", api: srv.URL, metrics: srv.URL + "/metrics", client: srv.Client()}
}

func TestSettleFlushesAndWaitsForTheBackgroundRoute(t *testing.T) {
	since := time.Now()
	changed := since.Add(2500 * time.Millisecond).UnixMilli()
	f := &fakeSmolquery{background: []string{
		`{"settled":false,"buffer":{"unsealedEntries":7,"heldEntries":2},"compaction":{"lastChangeAt":null,"nodes":[{"status":"unknown"}]}}`,
		`{"settled":false,"buffer":{"unsealedEntries":7,"heldEntries":2},"compaction":{"lastChangeAt":null,"nodes":[{"status":"unknown"}]}}`,
		`{"settled":false,"buffer":{"unsealedEntries":0,"heldEntries":0},"compaction":{"lastChangeAt":1,"nodes":[{"status":"ok","workLeft":true}]}}`,
		fmt.Sprintf(`{"settled":true,"buffer":{"unsealedEntries":0,"heldEntries":0},"compaction":{"lastChangeAt":%d,"nodes":[{"status":"ok","workLeft":false}]}}`, changed),
	}}
	s := f.start(t)

	r := s.settle(since, time.Minute)

	if r.Source != "background" || r.Left != 0 {
		t.Fatalf("source %q, left %d, want background and 0", r.Source, r.Left)
	}
	if r.Seconds < 2.4 || r.Seconds > 2.6 {
		t.Fatalf("settle %.3f s, want the last change at 2.5 s", r.Seconds)
	}
	if r.SettledSeconds <= 0 || !strings.Contains(string(r.Last), `"settled":true`) {
		t.Fatalf("settled answer %.3f s, last answer %s", r.SettledSeconds, r.Last)
	}
	if r.Flush == nil || r.Flush.Status != http.StatusOK || !strings.Contains(string(r.Flush.Answer), `"unsealedBefore"`) {
		t.Fatalf("flush %+v", r.Flush)
	}
	var body map[string]int64
	if err := json.Unmarshal([]byte(f.flushBody.Load().(string)), &body); err != nil || body["timeoutMs"] != flushTimeout.Milliseconds() {
		t.Fatalf("flush body %v %v", body, err)
	}
	if f.count("flush") != 1 || f.count("compact") != 0 || f.count("metrics") != 0 || f.count("background") != 4 {
		t.Fatalf("flush %d, compact %d, metrics %d, background %d calls",
			f.count("flush"), f.count("compact"), f.count("metrics"), f.count("background"))
	}
}

func TestSettleFallsBackToTheGaugeWithoutTheRoute(t *testing.T) {
	f := &fakeSmolquery{gauges: []string{
		unsealedGauge + `{table="metrics.samples"} 4` + "\n",
		unsealedGauge + `{table="metrics.samples"} 0` + "\n",
	}}
	s := f.start(t)

	r := s.settle(time.Now(), time.Minute)

	if r.Source != "metrics" || r.Left != 0 || r.Flush != nil {
		t.Fatalf("source %q, left %d, flush %+v, want metrics, 0, no flush", r.Source, r.Left, r.Flush)
	}
	if f.count("flush") != 0 || f.count("compact") != 0 || f.count("metrics") != 1+quietPolls {
		t.Fatalf("flush %d, compact %d, metrics %d calls", f.count("flush"), f.count("compact"), f.count("metrics"))
	}
}

func TestSettleLimitPassesWhileACompactionPassIsDue(t *testing.T) {
	f := &fakeSmolquery{background: []string{
		`{"settled":false,"buffer":{"unsealedEntries":0,"heldEntries":0},"compaction":{"lastChangeAt":5,"nodes":[{"status":"ok","workLeft":true},{"status":"ok","workLeft":false}]}}`,
	}}
	s := f.start(t)

	r := s.settle(time.Now(), 50*time.Millisecond)

	if r.Left != 1 || r.Source != "background" || r.SettledSeconds != 0 {
		t.Fatalf("left %d, source %q, settled answer %.3f s, want 1 node left", r.Left, r.Source, r.SettledSeconds)
	}
}

func TestFlushRetriesWhenTheBufferOwnerChanged(t *testing.T) {
	f := &fakeSmolquery{
		flushes:    []int{http.StatusServiceUnavailable, http.StatusOK},
		background: []string{`{"settled":true,"compaction":{"lastChangeAt":null}}`},
	}
	s := f.start(t)

	r := s.settle(time.Now(), time.Minute)

	if f.count("flush") != 2 || r.Flush.Status != http.StatusOK || !strings.Contains(string(r.Flush.Answer), `"call":1`) {
		t.Fatalf("%d flush calls, flush %+v", f.count("flush"), r.Flush)
	}
}
