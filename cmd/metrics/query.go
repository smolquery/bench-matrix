package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type passResult struct {
	Workers      int       `json:"workers"`
	Latency      latencies `json:"latency"`
	PerSecond    float64   `json:"queries_per_s"`
	Failed       int       `json:"failed"`
	Changed      int       `json:"changed"`
	Reason       string    `json:"reason,omitempty"`
	AnswerBytes  float64   `json:"answer_bytes_avg"`
	EachMs       []float64 `json:"each_ms"`
	ClientCPUSec float64   `json:"client_cpu_s"`
	ServerCPUSec float64   `json:"server_cpu_s"`
}

type typeResult struct {
	Type   string             `json:"type"`
	First  latencies          `json:"first_pass"`
	Passes []passResult       `json:"passes"`
	Phases map[string]float64 `json:"phases_per_query_1_worker"`
}

type traceResult struct {
	Name       string             `json:"name"`
	PauseMs    int64              `json:"pause_ms"`
	SQL        string             `json:"sql"`
	N          int                `json:"n"`
	WallMs     float64            `json:"wall_p50_ms"`
	JobMs      float64            `json:"job_p50_ms"`
	SpanMs     map[string]float64 `json:"span_p50_ms"`
	Sealed     tierStats          `json:"sealed"`
	FileCaches map[string]int     `json:"file_caches"`
	Errors     []string           `json:"errors,omitempty"`
}

type queryResult struct {
	System        string        `json:"system"`
	Version       string        `json:"version"`
	StartedAt     time.Time     `json:"started_at"`
	Rounds        int           `json:"rounds"`
	Types         []typeResult  `json:"types"`
	Usage         usage         `json:"usage"`
	StorageBefore storage       `json:"storage_before"`
	StorageAfter  storage       `json:"storage_after"`
	Traces        []traceResult `json:"traces,omitempty"`
}

type reply struct {
	ms     float64
	status int
	body   []byte
	err    error
}

func (s *system) ask(q rangeQuery) reply {
	started := time.Now()
	status, body, err := s.get(s.edge + q.path())
	return reply{ms: msSince(started), status: status, body: body, err: err}
}

func (r reply) answer(q rangeQuery) answer {
	if r.err != nil {
		return answer{Type: q.Type, ID: q.ID, Error: r.err.Error()}
	}
	if r.status != http.StatusOK {
		return answer{Type: q.Type, ID: q.ID, Error: fmt.Sprintf("HTTP %d: %s", r.status, truncate(string(r.body), 300))}
	}
	return parseAnswer(q, r.body)
}

func runQuery(args []string) {
	flags := flag.NewFlagSet("query", flag.ExitOnError)
	name := flags.String("system", "", "smolquery or victoriametrics")
	path := flags.String("queries", "suites/tsbs/queries.jsonl", "query list")
	workerList := flags.String("workers", "1,4", "worker counts of the timed passes")
	rounds := flags.Int("rounds", 3, "times that each timed pass runs each query")
	containers := flags.String("containers", "", "name=id,... of the containers to measure")
	out := flags.String("out", "", "result file")
	answersOut := flags.String("answers", "", "file for the answers of the first pass")
	flags.Parse(args)

	s := newSystem(*name)
	r := queryResult{System: *name, Version: s.version(), StartedAt: time.Now().UTC(), Rounds: *rounds}
	byType := map[string][]rangeQuery{}
	for _, q := range readQueries(*path) {
		byType[q.Type] = append(byType[q.Type], q)
	}
	var err error
	if r.StorageBefore, err = s.stored(); err != nil {
		log.Printf("query: storage: %v", err)
	}

	measured := findContainers(*containers)
	sampler := startSampler(measured)
	var answers []answer
	first := map[string][]answer{}
	for _, kind := range queryTypes {
		t := typeResult{Type: kind}
		var times []float64
		for _, q := range byType[kind] {
			reply := s.ask(q)
			a := reply.answer(q)
			if a.Error != "" {
				log.Printf("query: %s %d: %s", q.Type, q.ID, a.Error)
			}
			times = append(times, reply.ms)
			first[kind] = append(first[kind], a)
		}
		answers = append(answers, first[kind]...)
		t.First = summarize(times)
		r.Types = append(r.Types, t)
		log.Printf("query: %s %s first pass: p50 %.1f ms", *name, kind, t.First.P50)
	}
	writeAnswers(*answersOut, answers)

	for i := range r.Types {
		t := &r.Types[i]
		for text := range strings.SplitSeq(*workerList, ",") {
			workers, err := strconv.Atoi(text)
			if err != nil {
				fatalf("%v", err)
			}
			before, _ := s.scrape()
			cpu := totalCPU(measured)
			pass := timedPass(s, byType[t.Type], first[t.Type], workers, *rounds)
			pass.ServerCPUSec = totalCPU(measured) - cpu
			if workers == 1 {
				after, _ := s.scrape()
				t.Phases = phaseDeltas(before, after, pass.Latency.N)
			}
			t.Passes = append(t.Passes, pass)
			log.Printf("query: %s %s %d workers: p50 %.1f ms, p99 %.1f ms, %d failed, %d changed",
				*name, t.Type, workers, pass.Latency.P50, pass.Latency.P99, pass.Failed, pass.Changed)
		}
	}
	r.Usage = sampler.finish()
	if *name == "smolquery" {
		r.Traces = traceAll(s, byType["single-groupby-1-1-1"])
	}
	if r.StorageAfter, err = s.stored(); err != nil {
		log.Printf("query: storage: %v", err)
	}
	writeJSON(*out, r)
}

func timedPass(s *system, queries []rangeQuery, first []answer, workers, rounds int) passResult {
	total := len(queries) * rounds
	replies := make([]reply, total)
	var next atomic.Int64
	var group sync.WaitGroup
	cpu := clientCPU()
	started := time.Now()
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= total {
					return
				}
				replies[i] = s.ask(queries[i%len(queries)])
			}
		}()
	}
	group.Wait()
	elapsed := time.Since(started).Seconds()
	pass := passResult{Workers: workers, PerSecond: float64(total) / elapsed, ClientCPUSec: clientCPU() - cpu}
	for i, reply := range replies {
		at := i % len(queries)
		a := reply.answer(queries[at])
		pass.EachMs = append(pass.EachMs, reply.ms)
		pass.AnswerBytes += float64(len(reply.body)) / float64(total)
		if a.Error != "" {
			pass.Failed++
			pass.Reason = a.Error
		} else if c := compareAnswers(first[at], a); !c.Equal {
			pass.Changed++
			pass.Reason = c.Reason
		}
	}
	pass.Latency = summarize(pass.EachMs)
	return pass
}

func phaseDeltas(before, after map[string]float64, n int) map[string]float64 {
	out := map[string]float64{}
	for key, value := range after {
		if strings.Contains(key, "_bucket{") {
			continue
		}
		for _, prefix := range []string{
			"smolquery_victoriametrics_", "smolquery_query_", "smolquery_catalog_op", "vm_request_duration_seconds_",
		} {
			if delta := value - before[key]; strings.HasPrefix(key, prefix) && delta != 0 {
				out[key] = delta / float64(n)
			}
		}
	}
	return out
}

func traceAll(s *system, queries []rangeQuery) []traceResult {
	const pause = 3 * time.Second
	constant := func(rangeQuery) (string, error) { return "SELECT 1 AS one", nil }
	noLabel := func(q rangeQuery) (string, error) { return smallSQL(q, false) }
	small := func(q rangeQuery) (string, error) { return smallSQL(q, true) }
	return []traceResult{
		traceOne(s, "no table", queries, constant, 0),
		traceOne(s, "name and time", queries, noLabel, 0),
		traceOne(s, "name, time and host", queries, small, 0),
		traceOne(s, "name, time and host, after a pause", queries, small, pause),
	}
}

func traceOne(s *system, name string, queries []rangeQuery, build func(rangeQuery) (string, error), pause time.Duration) traceResult {
	t := traceResult{Name: name, PauseMs: pause.Milliseconds(), SpanMs: map[string]float64{}, FileCaches: map[string]int{}}
	var walls, jobs []float64
	spans := map[string][]float64{}
	for _, q := range queries {
		sql, err := build(q)
		if err != nil {
			t.Errors = append(t.Errors, err.Error())
			continue
		}
		t.SQL = sql
		time.Sleep(pause)
		started := time.Now()
		a, err := s.sql(sql, true)
		wall := msSince(started)
		if err == nil && a.Job.Trace == nil {
			err = fmt.Errorf("no trace in the answer")
		}
		if err != nil {
			t.Errors = append(t.Errors, err.Error())
			continue
		}
		t.N++
		walls = append(walls, wall)
		jobs = append(jobs, a.Job.DurationMs)
		for _, sp := range a.Job.Trace.Spans {
			spans[sp.Name] = append(spans[sp.Name], float64(sp.DurationUs)/1000)
		}
		if a.Job.Statistics != nil {
			t.Sealed = a.Job.Statistics.Sealed
		}
		cache := "none"
		if a.Job.FileCache != nil {
			cache = *a.Job.FileCache
		}
		t.FileCaches[cache]++
	}
	t.WallMs, t.JobMs = summarize(walls).P50, summarize(jobs).P50
	names := make([]string, 0, len(spans))
	for name := range spans {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.SpanMs[name] = summarize(spans[name]).P50
	}
	return t
}

func smallSQL(q rangeQuery, byHost bool) (string, error) {
	parts := shape.FindStringSubmatch(q.Query)
	if parts == nil {
		return "", fmt.Errorf("no SQL for %q", q.Query)
	}
	m := nameFirst.FindStringSubmatch(parts[3])
	if m == nil {
		return "", fmt.Errorf("no SQL for %q", parts[3])
	}
	host := matcher.FindStringSubmatch(m[2])
	if host == nil || host[1] != "hostname" {
		return "", fmt.Errorf("no SQL for %q", m[2])
	}
	hostFilter := ""
	if byHost {
		hostFilter = fmt.Sprintf("AND labels['hostname'] = '%s' ", host[3])
	}
	stamp := func(seconds int64) string {
		return time.Unix(seconds, 0).UTC().Format("2006-01-02 15:04:05")
	}
	return fmt.Sprintf("SELECT CAST(ceil((epoch_ms(ts) - %d) / %d.0) AS BIGINT) AS k, max(value) AS value "+
		"FROM metrics.samples WHERE name = '%s' AND ts BETWEEN TIMESTAMP '%s' AND TIMESTAMP '%s' "+
		"%sGROUP BY 1",
		q.Start*1000, q.Step*1000, m[1], stamp(q.Start-q.Step), stamp(q.End), hostFilter), nil
}
