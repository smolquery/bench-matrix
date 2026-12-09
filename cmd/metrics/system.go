package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	apiKey         = "bench"
	internalSecret = "bench-internal"
	quietPolls     = 3
	unsealedGauge  = "smolquery_buffer_unsealed_entries"
	flushTries     = 3
	flushTimeout   = 90 * time.Second
	tablePath      = "/v1/datasets/metrics/tables/samples"
)

var settlePoll = time.Second

type system struct {
	name    string
	edge    string
	api     string
	metrics string
	client  *http.Client
}

type storage struct {
	Bytes  int64            `json:"bytes"`
	Files  int64            `json:"files"`
	Detail map[string]int64 `json:"detail,omitempty"`
}

func newSystem(name string) *system {
	s := &system{name: name, client: &http.Client{
		Timeout: 2 * time.Minute,
		Transport: &http.Transport{
			MaxIdleConns:        32,
			MaxIdleConnsPerHost: 32,
			DisableCompression:  true,
		},
	}}
	switch name {
	case "smolquery":
		s.edge = env("SMOLQUERY_EDGE_URL", "http://127.0.0.1:8428")
		s.api = env("SMOLQUERY_API_URL", "http://127.0.0.1:4000")
		s.metrics = env("SMOLQUERY_METRICS_URL", "http://127.0.0.1:4003") + "/metrics"
	case "victoriametrics":
		s.edge = env("VICTORIAMETRICS_URL", "http://127.0.0.1:8429")
		s.metrics = s.edge + "/metrics"
	default:
		fatalf("unknown system %q", name)
	}
	return s
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func (s *system) send(req *http.Request) (int, http.Header, []byte, error) {
	if s.name == "smolquery" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("X-Smolquery-Internal", internalSecret)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, body, err
}

func (s *system) get(target string) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return 0, nil, err
	}
	status, _, body, err := s.send(req)
	return status, body, err
}

func (s *system) write(body []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequest(http.MethodPost, s.edge+"/api/v1/write", bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "snappy")
	req.Header.Set("X-Prometheus-Remote-Write-Version", "0.1.0")
	return s.send(req)
}

func (s *system) instant(query string, atMs int64, step string) (answer, error) {
	params := url.Values{
		"query":   {query},
		"time":    {strconv.FormatFloat(float64(atMs)/1000, 'f', 3, 64)},
		"step":    {step},
		"nocache": {"1"},
	}
	status, body, err := s.get(s.edge + "/api/v1/query?" + params.Encode())
	if err != nil {
		return answer{}, err
	}
	if status != http.StatusOK {
		return answer{}, fmt.Errorf("HTTP %d: %s", status, truncate(string(body), 300))
	}
	a := parseAnswer(rangeQuery{}, body)
	if a.Error != "" {
		return a, fmt.Errorf("%s", a.Error)
	}
	return a, nil
}

func (s *system) scalar(query string, atMs int64, step string) (float64, error) {
	a, err := s.instant(query, atMs, step)
	if err != nil {
		return 0, err
	}
	if len(a.Series) != 1 || len(a.Series[0].Values) != 1 {
		return 0, fmt.Errorf("%d series for %s", len(a.Series), query)
	}
	return a.Series[0].Values[0], nil
}

func (s *system) scrape() (map[string]float64, error) {
	status, body, err := s.get(s.metrics)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", status, s.metrics)
	}
	out := map[string]float64{}
	for line := range strings.SplitSeq(string(body), "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 || line[0] == '#' {
			continue
		}
		if value, err := strconv.ParseFloat(line[cut+1:], 64); err == nil {
			out[line[:cut]] = value
		}
	}
	return out, nil
}

func (s *system) prepare() {
	if s.name != "smolquery" {
		return
	}
	table := map[string]any{"id": "samples", "schema": []map[string]any{
		{"name": "name", "type": "STRING", "nullable": false},
		{"name": "series", "type": "INT64", "nullable": false},
		{"name": "labels", "type": "MAP(STRING, STRING)"},
		{"name": "ts", "type": "TIMESTAMP", "nullable": false},
		{"name": "value", "type": "FLOAT64", "nullable": false},
	}}
	s.mustAPI(http.MethodPost, "/v1/datasets", map[string]any{"id": "metrics"})
	s.mustAPI(http.MethodPost, "/v1/datasets/metrics/tables", table)
	s.mustAPI(http.MethodPatch, "/v1/datasets/metrics/tables/samples", map[string]any{"clustering": []string{"name", "ts"}})
}

func (s *system) callAPI(method, path string, body any) (int, []byte, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(method, s.api+path, bytes.NewReader(encoded))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	status, _, raw, err := s.send(req)
	return status, raw, err
}

func (s *system) mustAPI(method, path string, body any) {
	status, raw, err := s.callAPI(method, path, body)
	if err != nil || status/100 != 2 {
		fatalf("%s %s: HTTP %d %v %s", method, path, status, err, truncate(string(raw), 300))
	}
}

type tierStats struct {
	FilesTotal   int64 `json:"filesTotal"`
	FilesScanned int64 `json:"filesScanned"`
	RowsScanned  int64 `json:"rowsScanned"`
	BytesScanned int64 `json:"bytesScanned"`
	FileBytes    int64 `json:"fileBytes"`
}

type span struct {
	Name       string `json:"name"`
	StartUs    int64  `json:"startUs"`
	DurationUs int64  `json:"durationUs"`
}

type sqlAnswer struct {
	Rows []json.RawMessage `json:"rows"`
	Job  struct {
		DurationMs float64 `json:"durationMs"`
		FileCache  *string `json:"fileCache"`
		Statistics *struct {
			Hot    tierStats `json:"hot"`
			Sealed tierStats `json:"sealed"`
		} `json:"statistics"`
		Trace *struct {
			Spans []span `json:"spans"`
		} `json:"trace"`
	} `json:"job"`
}

func (s *system) sql(query string, trace bool) (sqlAnswer, error) {
	var parsed sqlAnswer
	status, raw, err := s.callAPI(http.MethodPost, "/v1/queries", map[string]any{
		"query": query, "timeoutMs": 60_000, "maxResults": 1000, "trace": trace,
	})
	if err != nil {
		return parsed, err
	}
	if status/100 != 2 {
		return parsed, fmt.Errorf("HTTP %d: %s", status, truncate(string(raw), 300))
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return parsed, err
	}
	if parsed.Job.Statistics == nil && !trace {
		return parsed, fmt.Errorf("no statistics in the answer")
	}
	return parsed, nil
}

// busy is the background work left: unsealed micro-segments for smolquery,
// active merges and in-memory parts for VictoriaMetrics. Both come from
// /metrics, which costs the system almost nothing. A smolquery image without
// the smolquery_buffer_unsealed_entries gauge falls back to a SQL query that
// reads the hot files, which costs smolquery CPU. The source tells which.
func (s *system) busy() (left int64, source string, err error) {
	values, err := s.scrape()
	if err != nil {
		return 0, "", err
	}
	if s.name == "smolquery" {
		if n, ok := gauge(values, unsealedGauge); ok {
			return n, "metrics", nil
		}
		a, err := s.sql("SELECT count(*) AS n FROM metrics.samples WHERE value < 0", false)
		if err != nil {
			return 0, "sql", err
		}
		return a.Job.Statistics.Hot.FilesTotal, "sql", nil
	}
	for key, value := range values {
		if strings.HasPrefix(key, "vm_active_merges{") ||
			strings.HasPrefix(key, "vm_data_size_bytes{") && strings.Contains(key, "inmemory") {
			left += int64(value)
		}
	}
	return left, "metrics", nil
}

// gauge is the sum of all series of the metric name, and whether any exists.
func gauge(values map[string]float64, name string) (int64, bool) {
	var sum float64
	found := false
	for key, value := range values {
		if key == name || strings.HasPrefix(key, name+"{") {
			sum += value
			found = true
		}
	}
	return int64(sum), found
}

type flushAnswer struct {
	Status  int             `json:"status"`
	Seconds float64         `json:"s"`
	Answer  json.RawMessage `json:"answer,omitempty"`
	Error   string          `json:"error,omitempty"`
}

type settleResult struct {
	Left           int64
	Seconds        float64
	SettledSeconds float64
	Source         string
	Flush          *flushAnswer
	Last           json.RawMessage
}

type backgroundAnswer struct {
	Settled bool `json:"settled"`
	Buffer  struct {
		UnsealedEntries int64 `json:"unsealedEntries"`
		HeldEntries     int64 `json:"heldEntries"`
	} `json:"buffer"`
	Compaction struct {
		LastChangeAt *int64 `json:"lastChangeAt"`
		Nodes        []struct {
			Status   string `json:"status"`
			WorkLeft bool   `json:"workLeft"`
		} `json:"nodes"`
	} `json:"compaction"`
}

// settle forces a flush where the system has one, then waits until the
// background work stops or the limit passes. smolquery images with the
// background route say themselves when the table has settled. Older images
// fall back to the busy poll. The probe of the route chooses the path.
func (s *system) settle(since time.Time, limit time.Duration) settleResult {
	switch {
	case s.name == "victoriametrics":
		r := settleResult{Flush: s.flush(http.MethodGet, s.edge+"/internal/force_flush", nil)}
		return s.settlePolled(since, limit, r)
	case s.hasBackground():
		r := settleResult{Source: "background", Flush: s.flush(http.MethodPost, s.api+tablePath+"/flush",
			map[string]any{"timeoutMs": flushTimeout.Milliseconds()})}
		return s.settleBackground(since, limit, r)
	default:
		return s.settlePolled(since, limit, settleResult{})
	}
}

func (s *system) hasBackground() bool {
	status, _, err := s.get(s.api + tablePath + "/background")
	if err != nil {
		log.Printf("settle: background probe: %v", err)
	}
	return err != nil || status != http.StatusNotFound
}

func (s *system) flush(method, target string, body any) *flushAnswer {
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return &flushAnswer{Error: err.Error()}
		}
	}
	start := time.Now()
	out := &flushAnswer{}
	for range flushTries {
		req, err := http.NewRequest(method, target, bytes.NewReader(encoded))
		if err != nil {
			out.Error = err.Error()
			break
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		status, _, raw, err := s.send(req)
		*out = flushAnswer{Status: status}
		switch {
		case err != nil:
			out.Error = err.Error()
		case json.Valid(raw):
			out.Answer = raw
		case len(raw) > 0:
			out.Error = truncate(string(raw), 300)
		}
		if err != nil || status != http.StatusServiceUnavailable {
			break
		}
		time.Sleep(settlePoll)
	}
	out.Seconds = time.Since(start).Seconds()
	if out.Error != "" || out.Status/100 != 2 {
		log.Printf("settle: flush: HTTP %d %s %s", out.Status, out.Error, truncate(string(out.Answer), 300))
	}
	return out
}

// settleBackground polls the background route until it says settled. The
// settle time is the last seal or compaction commit after the last write,
// because settled turns true only after one more compaction pass finds
// nothing to do, which can be one compaction interval later.
func (s *system) settleBackground(since time.Time, limit time.Duration, r settleResult) settleResult {
	r.Left = -1
	for time.Since(since) < limit {
		status, raw, err := s.get(s.api + tablePath + "/background")
		var a backgroundAnswer
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("HTTP %d: %s", status, truncate(string(raw), 300))
		}
		if err == nil {
			err = json.Unmarshal(raw, &a)
		}
		if err != nil {
			log.Printf("settle: background: %v", err)
		} else {
			r.Last = raw
			if a.Settled {
				r.Left = 0
				r.SettledSeconds = time.Since(since).Seconds()
				r.Seconds = r.SettledSeconds
				if a.Compaction.LastChangeAt != nil {
					r.Seconds = max(0, float64(*a.Compaction.LastChangeAt-since.UnixMilli())/1000)
				}
				return r
			}
			r.Left = backgroundLeft(a)
		}
		time.Sleep(settlePoll)
	}
	r.Seconds = time.Since(since).Seconds()
	return r
}

// backgroundLeft is the unsealed entries, or when the buffer is empty, the
// storage nodes that have not yet passed over the table with nothing to do.
func backgroundLeft(a backgroundAnswer) int64 {
	if n := a.Buffer.UnsealedEntries + a.Buffer.HeldEntries; n > 0 {
		return n
	}
	var nodes int64
	for _, node := range a.Compaction.Nodes {
		if node.Status != "ok" || node.WorkLeft {
			nodes++
		}
	}
	return max(nodes, 1)
}

func (s *system) settlePolled(since time.Time, limit time.Duration, r settleResult) settleResult {
	lastBusy := time.Now()
	quiet := 0
	r.Left = -1
	for time.Since(since) < limit {
		n, from, err := s.busy()
		if from != "" {
			r.Source = from
		}
		if err != nil {
			log.Printf("settle: %v", err)
		}
		if err == nil && n == 0 {
			r.Left = 0
			if quiet++; quiet == quietPolls {
				r.Seconds = lastBusy.Sub(since).Seconds()
				return r
			}
		} else {
			r.Left, quiet, lastBusy = n, 0, time.Now()
		}
		time.Sleep(settlePoll)
	}
	r.Seconds = time.Since(since).Seconds()
	return r
}

func (s *system) stored() (storage, error) {
	if s.name == "smolquery" {
		a, err := s.sql("SELECT count(*) AS n, sum(value) AS total FROM metrics.samples", false)
		if err != nil {
			return storage{}, err
		}
		sealed := a.Job.Statistics.Sealed
		return storage{Bytes: sealed.FileBytes, Files: sealed.FilesTotal, Detail: map[string]int64{
			"rows": sealed.RowsScanned, "hot_files": a.Job.Statistics.Hot.FilesTotal,
		}}, nil
	}
	values, err := s.scrape()
	if err != nil {
		return storage{}, err
	}
	out := storage{Detail: map[string]int64{}}
	for key, value := range values {
		if strings.HasPrefix(key, "vm_data_size_bytes{") {
			out.Bytes += int64(value)
			out.Detail[key] = int64(value)
		}
		if strings.HasPrefix(key, "vm_parts{") {
			out.Files += int64(value)
		}
	}
	return out, nil
}

var vmVersion = regexp.MustCompile(`vm_app_version\{.*short_version="([^"]+)"`)

func (s *system) version() string {
	if s.name == "smolquery" {
		return env("SMOLQUERY_IMAGE", "unknown")
	}
	status, body, err := s.get(s.metrics)
	if err != nil || status != http.StatusOK {
		return "unknown"
	}
	if m := vmVersion.FindSubmatch(body); m != nil {
		return string(m[1])
	}
	return "unknown"
}
