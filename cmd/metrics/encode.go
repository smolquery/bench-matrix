package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/golang/snappy"
)

type label struct {
	name  []byte
	value []byte
}

type metricTotals struct {
	Samples int64   `json:"samples"`
	Series  int64   `json:"series"`
	Sum     float64 `json:"sum"`
	Max     float64 `json:"max"`
}

type manifest struct {
	Samples       int64                   `json:"samples"`
	Bodies        int                     `json:"bodies"`
	BytesEncoded  int64                   `json:"bytes_encoded"`
	BytesDecoded  int64                   `json:"bytes_decoded"`
	SHA256        string                  `json:"sha256"`
	FirstMs       int64                   `json:"first_ms"`
	LastMs        int64                   `json:"last_ms"`
	TotalsByName  map[string]metricTotals `json:"totals_by_name"`
	SamplesInBody int                     `json:"samples_in_body"`
}

type sampleLine struct {
	host   string
	labels []label
	nameAt int
	fields []field
	tsMs   int64
}

type field struct {
	name  string
	value float64
}

func runEncode(args []string) {
	flags := flag.NewFlagSet("encode", flag.ExitOnError)
	data := flags.String("data", "data/tsbs/cpu-only.lp", "TSBS data file in the victoriametrics format")
	queries := flags.String("queries", "suites/tsbs/queries.jsonl", "query list")
	bodies := flags.String("bodies", "data/tsbs/bodies", "directory for the remote write bodies")
	samples := flags.Int("samples", 10_000, "samples in each body")
	out := flags.String("out", "out/manifest.json", "manifest to write")
	truth := flags.String("truth", "out/truth.json.gz", "expected answers to write")
	flags.Parse(args)

	if err := os.RemoveAll(*bodies); err != nil {
		fatalf("%v", err)
	}
	if err := os.MkdirAll(*bodies, 0o755); err != nil {
		fatalf("%v", err)
	}
	f, err := os.Open(*data)
	if err != nil {
		fatalf("%v", err)
	}
	defer f.Close()

	m := manifest{SamplesInBody: *samples, TotalsByName: map[string]metricTotals{}}
	digest := sha256.New()
	raw := newRawData()
	var proto []byte
	inBody := 0
	flush := func() {
		if inBody == 0 {
			return
		}
		body := snappy.Encode(nil, proto)
		digest.Write(body)
		if err := os.WriteFile(filepath.Join(*bodies, fmt.Sprintf("%06d.snappy", m.Bodies)), body, 0o644); err != nil {
			fatalf("%v", err)
		}
		m.Bodies++
		m.BytesEncoded += int64(len(body))
		m.BytesDecoded += int64(len(proto))
		proto = proto[:0]
		inBody = 0
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		if len(scanner.Bytes()) == 0 {
			continue
		}
		line, err := parseLine(scanner.Bytes())
		if err != nil {
			fatalf("%v", err)
		}
		if m.Samples == 0 {
			m.FirstMs, m.LastMs = line.tsMs, line.tsMs
		}
		m.FirstMs = min(m.FirstMs, line.tsMs)
		m.LastMs = max(m.LastMs, line.tsMs)
		for _, fl := range line.fields {
			line.labels[line.nameAt].value = []byte(fl.name)
			proto = appendSeries(proto, line.labels, fl.value, line.tsMs)
			raw.add(fl.name, line.host, line.tsMs, fl.value)
			m.Samples++
			inBody++
		}
		if inBody >= *samples {
			flush()
		}
	}
	if err := scanner.Err(); err != nil {
		fatalf("%v", err)
	}
	flush()
	m.SHA256 = hex.EncodeToString(digest.Sum(nil))
	m.TotalsByName = raw.totals()
	writeJSON(*out, m)

	var expected []answer
	for _, q := range readQueries(*queries) {
		a, err := raw.evaluate(q)
		if err != nil {
			fatalf("%s %d: %v", q.Type, q.ID, err)
		}
		expected = append(expected, a)
	}
	writeAnswers(*truth, expected)
	log.Printf("encode: %d samples in %d bodies, %d bytes (%d before snappy), sha256 %s, %d expected answers",
		m.Samples, m.Bodies, m.BytesEncoded, m.BytesDecoded, m.SHA256, len(expected))
}

func parseLine(raw []byte) (sampleLine, error) {
	raw = bytes.Clone(raw)
	parts := bytes.SplitN(raw, []byte{' '}, 3)
	if len(parts) != 3 {
		return sampleLine{}, fmt.Errorf("line has %d parts, want 3: %q", len(parts), raw)
	}
	tsNs, err := strconv.ParseInt(string(bytes.TrimSpace(parts[2])), 10, 64)
	if err != nil {
		return sampleLine{}, fmt.Errorf("timestamp: %w in %q", err, raw)
	}
	line := sampleLine{tsMs: tsNs / 1_000_000}
	tags := bytes.Split(parts[0], []byte{','})
	line.labels = append(line.labels, label{name: []byte("__name__")})
	for _, tag := range tags[1:] {
		name, value, found := bytes.Cut(tag, []byte{'='})
		if !found {
			return sampleLine{}, fmt.Errorf("tag without '=': %q", tag)
		}
		if string(name) == "hostname" {
			line.host = string(value)
		}
		line.labels = append(line.labels, label{name: name, value: value})
	}
	sort.Slice(line.labels, func(i, j int) bool {
		return bytes.Compare(line.labels[i].name, line.labels[j].name) < 0
	})
	for i, l := range line.labels {
		if string(l.name) == "__name__" {
			line.nameAt = i
		}
	}
	for _, pair := range bytes.Split(parts[1], []byte{','}) {
		name, text, found := bytes.Cut(pair, []byte{'='})
		if !found {
			return sampleLine{}, fmt.Errorf("field without '=': %q", pair)
		}
		value, err := strconv.ParseFloat(string(bytes.TrimRight(text, "iu")), 64)
		if err != nil {
			return sampleLine{}, fmt.Errorf("value: %w in %q", err, pair)
		}
		line.fields = append(line.fields, field{name: string(tags[0]) + "_" + string(name), value: value})
	}
	return line, nil
}

func appendBytesField(buf []byte, tag byte, value []byte) []byte {
	buf = append(buf, tag)
	buf = binary.AppendUvarint(buf, uint64(len(value)))
	return append(buf, value...)
}

func appendSeries(buf []byte, labels []label, value float64, tsMs int64) []byte {
	var series, pair []byte
	for _, l := range labels {
		pair = appendBytesField(pair[:0], 0x0a, l.name)
		pair = appendBytesField(pair, 0x12, l.value)
		series = appendBytesField(series, 0x0a, pair)
	}
	sample := make([]byte, 0, 20)
	sample = append(sample, 0x09)
	sample = binary.LittleEndian.AppendUint64(sample, math.Float64bits(value))
	sample = append(sample, 0x10)
	sample = binary.AppendUvarint(sample, uint64(tsMs))
	series = appendBytesField(series, 0x12, sample)
	return appendBytesField(buf, 0x0a, series)
}
