package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/golang/snappy"
)

const (
	maxAttempts   = 30
	maxRetryAfter = 5 * time.Second
	wideStep      = "90000"
	markerName    = "bench_marker"
	allSamples    = "sum(count_over_time({__name__=~'cpu_.+'}[25h]))"
)

type latencies struct {
	P50 float64 `json:"p50_ms"`
	P90 float64 `json:"p90_ms"`
	P99 float64 `json:"p99_ms"`
	Max float64 `json:"max_ms"`
	N   int     `json:"n"`
}

type totalsCheck struct {
	Samples int64             `json:"samples"`
	Exact   bool              `json:"exact"`
	Wrong   map[string]string `json:"wrong,omitempty"`
}

type loadResult struct {
	System               string             `json:"system"`
	Version              string             `json:"version"`
	StartedAt            time.Time          `json:"started_at"`
	Workers              int                `json:"workers"`
	SamplesSent          int64              `json:"samples_sent"`
	SamplesAccepted      int64              `json:"samples_accepted"`
	Statuses             map[string]int     `json:"statuses"`
	RetriesBusy          int64              `json:"retries_busy"`
	RetriesOther         int64              `json:"retries_other"`
	LoadSeconds          float64            `json:"load_s"`
	SamplesPerSecond     float64            `json:"samples_per_s"`
	ClientCPUSeconds     float64            `json:"client_cpu_s"`
	Request              latencies          `json:"request"`
	NewSeriesSeconds     float64            `json:"new_series_queryable_s"`
	MarkerSeconds        float64            `json:"marker_queryable_s"`
	CountedSeconds       float64            `json:"all_samples_counted_s"`
	SettleSeconds        float64            `json:"settle_s"`
	SettleLeft           int64              `json:"settle_left"`
	SettleSource         string             `json:"settle_source"`
	SettledAnswerSeconds float64            `json:"settled_answer_s,omitempty"`
	SettleAnswer         json.RawMessage    `json:"settle_answer,omitempty"`
	Flush                *flushAnswer       `json:"flush,omitempty"`
	AfterSettle          totalsCheck        `json:"after_settle"`
	Storage              storage            `json:"storage"`
	BytesPerSample       float64            `json:"bytes_per_sample"`
	Usage                usage              `json:"usage"`
	LoadCPUSeconds       float64            `json:"load_server_cpu_s"`
	Phases               map[string]float64 `json:"phases_total"`
	BodiesSHA256         string             `json:"bodies_sha256"`
	SettleLimitPassed    bool               `json:"settle_limit_passed"`
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := p / 100 * float64(len(sorted)-1)
	lo := int(rank)
	hi := min(lo+1, len(sorted)-1)
	return sorted[lo] + (sorted[hi]-sorted[lo])*(rank-float64(lo))
}

func summarize(values []float64) latencies {
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return latencies{
		P50: percentile(sorted, 50), P90: percentile(sorted, 90), P99: percentile(sorted, 99),
		Max: percentile(sorted, 100), N: len(sorted),
	}
}

func clientCPU() float64 {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		return 0
	}
	return float64(u.Utime.Nano()+u.Stime.Nano()) / 1e9
}

func msSince(t time.Time) float64 {
	return float64(time.Since(t).Microseconds()) / 1000
}

func runLoad(args []string) {
	flags := flag.NewFlagSet("load", flag.ExitOnError)
	name := flags.String("system", "", "smolquery or victoriametrics")
	manifestPath := flags.String("manifest", "out/manifest.json", "manifest of the encoded bodies")
	bodiesDir := flags.String("bodies", "data/tsbs/bodies", "directory with the remote write bodies")
	workers := flags.Int("workers", 8, "concurrent requests")
	containers := flags.String("containers", "", "name=id,... of the containers to measure")
	settleLimit := flags.Duration("settle", 15*time.Minute, "longest wait for background work")
	out := flags.String("out", "", "result file")
	flags.Parse(args)

	var m manifest
	if err := readJSON(*manifestPath, &m); err != nil {
		fatalf("%v", err)
	}
	bodies := readBodies(*bodiesDir, m.Bodies)
	s := newSystem(*name)
	s.prepare()

	r := loadResult{
		System: *name, Version: s.version(), StartedAt: time.Now().UTC(), Workers: *workers,
		SamplesSent: m.Samples, Statuses: map[string]int{}, BodiesSHA256: m.SHA256,
	}
	measured := findContainers(*containers)
	sampler := startSampler(measured)
	r.NewSeriesSeconds = waitMarker(s, 1, m.FirstMs, time.Now())
	before, _ := s.scrape()
	cpu := totalCPU(measured)
	lastAck := sendAll(s, bodies, m, *workers, &r)
	r.LoadCPUSeconds = totalCPU(measured) - cpu
	after, _ := s.scrape()
	r.Phases = loadDeltas(before, after)
	log.Printf("load: %s took %d samples in %.1f s, %.0f/s, %d busy retries, %d other retries",
		*name, r.SamplesAccepted, r.LoadSeconds, r.SamplesPerSecond, r.RetriesBusy, r.RetriesOther)

	r.MarkerSeconds = waitMarker(s, 2, m.LastMs, lastAck)
	r.CountedSeconds = waitCounted(s, m, lastAck, time.Minute)
	log.Printf("load: marker after %.3f s, all samples counted after %.1f s", r.MarkerSeconds, r.CountedSeconds)

	settled := s.settle(lastAck, *settleLimit)
	r.SettleLeft, r.SettleSeconds, r.SettleSource = settled.Left, settled.Seconds, settled.Source
	r.SettledAnswerSeconds, r.Flush, r.SettleAnswer = settled.SettledSeconds, settled.Flush, settled.Last
	r.SettleLimitPassed = r.SettleLeft != 0
	r.Usage = sampler.finish()
	r.AfterSettle = checkTotals(s, m)
	stored, err := s.stored()
	if err != nil {
		log.Printf("load: storage: %v", err)
	}
	r.Storage = stored
	r.BytesPerSample = float64(stored.Bytes) / float64(m.Samples)
	log.Printf("load: settled after %.1f s, %.3f bytes for each sample, exact %v",
		r.SettleSeconds, r.BytesPerSample, r.AfterSettle.Exact)
	writeJSON(*out, r)
	if r.SamplesAccepted != m.Samples || !r.AfterSettle.Exact {
		fatalf("load: the samples are not complete: %+v", r.AfterSettle)
	}
}

func readBodies(dir string, count int) [][]byte {
	bodies := make([][]byte, count)
	for i := range bodies {
		body, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%06d.snappy", i)))
		if err != nil {
			fatalf("%v", err)
		}
		bodies[i] = body
	}
	return bodies
}

func sendAll(s *system, bodies [][]byte, m manifest, workers int, r *loadResult) time.Time {
	var mu sync.Mutex
	var next, accepted, busy, other atomic.Int64
	var times []float64
	var lastAck time.Time
	record := func(status int) {
		mu.Lock()
		r.Statuses[strconv.Itoa(status)]++
		mu.Unlock()
	}
	cpu := clientCPU()
	started := time.Now()
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(bodies) {
					return
				}
				backoff := time.Second
				for attempt := 1; ; attempt++ {
					sent := time.Now()
					status, header, text, err := s.write(bodies[i])
					record(status)
					if err == nil && status/100 == 2 {
						took := msSince(sent)
						n := int64(m.SamplesInBody)
						if i == len(bodies)-1 {
							n = m.Samples - int64(len(bodies)-1)*int64(m.SamplesInBody)
						}
						accepted.Add(n)
						mu.Lock()
						times = append(times, took)
						lastAck = time.Now()
						mu.Unlock()
						break
					}
					if err == nil && (status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable) {
						busy.Add(1)
						wait := time.Second
						if v, err := strconv.ParseFloat(header.Get("Retry-After"), 64); err == nil {
							wait = min(time.Duration(v*float64(time.Second)), maxRetryAfter)
						}
						time.Sleep(wait)
						continue
					}
					if err == nil && status/100 == 4 || attempt == maxAttempts {
						fatalf("body %d: HTTP %d %v %s", i, status, err, truncate(string(text), 300))
					}
					other.Add(1)
					log.Printf("body %d attempt %d: HTTP %d %v %s", i, attempt, status, err, truncate(string(text), 300))
					time.Sleep(backoff)
					backoff = min(backoff*2, 8*time.Second)
				}
			}
		}()
	}
	group.Wait()
	r.LoadSeconds = lastAck.Sub(started).Seconds()
	r.SamplesAccepted = accepted.Load()
	r.SamplesPerSecond = float64(r.SamplesAccepted) / r.LoadSeconds
	r.RetriesBusy, r.RetriesOther = busy.Load(), other.Load()
	r.ClientCPUSeconds = clientCPU() - cpu
	r.Request = summarize(times)
	return lastAck
}

func waitMarker(s *system, want float64, atMs int64, since time.Time) float64 {
	labels := []label{{name: []byte("__name__"), value: []byte(markerName)}}
	body := snappy.Encode(nil, appendSeries(nil, labels, want, atMs))
	for {
		status, _, text, err := s.write(body)
		if err == nil && status/100 == 2 {
			break
		}
		if time.Since(since) > time.Minute {
			fatalf("marker: HTTP %d %v %s", status, err, truncate(string(text), 300))
		}
		time.Sleep(50 * time.Millisecond)
	}
	for time.Since(since) < time.Minute {
		if got, err := s.scalar(markerName, atMs+1000, "60"); err == nil && got == want {
			return time.Since(since).Seconds()
		}
		time.Sleep(10 * time.Millisecond)
	}
	return -1
}

// waitCounted is the time from since until one query counts all samples,
// or -1 after limit. It runs no other check, so the background work after the
// load pays only for this query.
func waitCounted(s *system, m manifest, since time.Time, limit time.Duration) float64 {
	for time.Since(since) < limit {
		got, err := s.scalar(allSamples, m.LastMs, wideStep)
		if err != nil {
			log.Printf("load: count: %v", err)
		}
		if int64(got) == m.Samples {
			return time.Since(since).Seconds()
		}
		time.Sleep(50 * time.Millisecond)
	}
	return -1
}

func checkTotals(s *system, m manifest) totalsCheck {
	check := totalsCheck{Exact: true, Wrong: map[string]string{}}
	for name, want := range m.TotalsByName {
		for _, one := range []struct {
			query string
			want  float64
		}{
			{"sum(count_over_time(" + name + "[25h]))", float64(want.Samples)},
			{"count(count_over_time(" + name + "[25h]))", float64(want.Series)},
			{"sum(sum_over_time(" + name + "[25h]))", want.Sum},
			{"max(max_over_time(" + name + "[25h]))", want.Max},
		} {
			got, err := s.scalar(one.query, m.LastMs, wideStep)
			if err != nil || got != one.want {
				check.Exact = false
				check.Wrong[one.query] = fmt.Sprintf("want %v, got %v %v", one.want, got, err)
			}
			if one.query[:9] == "sum(count" {
				check.Samples += int64(got)
			}
		}
	}
	return check
}

func loadDeltas(before, after map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for key, value := range after {
		if strings.Contains(key, "_bucket{") {
			continue
		}
		for _, prefix := range []string{
			"smolquery_victoriametrics_", "smolquery_ingest_", "smolquery_buffer_", "smolquery_seal_", "smolquery_compaction",
		} {
			if delta := value - before[key]; strings.HasPrefix(key, prefix) && delta != 0 {
				out[key] = delta
			}
		}
	}
	return out
}
