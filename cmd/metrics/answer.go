package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const tolerance = 1e-9

type series struct {
	Labels map[string]string `json:"labels"`
	Times  []float64         `json:"times"`
	Values []float64         `json:"values"`
}

type answer struct {
	Type       string   `json:"type"`
	ID         int      `json:"id"`
	ResultType string   `json:"result_type"`
	Series     []series `json:"series"`
	Error      string   `json:"error,omitempty"`
}

type comparison struct {
	Equal      bool    `json:"equal"`
	Identical  bool    `json:"identical"`
	MaxRelDiff float64 `json:"max_rel_diff"`
	Points     int     `json:"points"`
	Reason     string  `json:"reason,omitempty"`
}

func (s series) key() string {
	keys := make([]string, 0, len(s.Labels))
	for k := range s.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%q,", k, s.Labels[k])
	}
	return b.String()
}

func (a *answer) sort() {
	sort.Slice(a.Series, func(i, j int) bool { return a.Series[i].key() < a.Series[j].key() })
}

func parseAnswer(q rangeQuery, body []byte) answer {
	a := answer{Type: q.Type, ID: q.ID}
	var raw struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
				Value  *[2]any           `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		a.Error = "decode: " + err.Error()
		return a
	}
	if raw.Status != "success" {
		a.Error = raw.Error
		return a
	}
	a.ResultType = raw.Data.ResultType
	for _, r := range raw.Data.Result {
		s := series{Labels: r.Metric}
		values := r.Values
		if r.Value != nil {
			values = append(values, *r.Value)
		}
		for _, pair := range values {
			ts, okTime := pair[0].(float64)
			text, okValue := pair[1].(string)
			value, err := strconv.ParseFloat(text, 64)
			if !okTime || !okValue || err != nil {
				a.Error = fmt.Sprintf("bad point %v", pair)
				return a
			}
			s.Times = append(s.Times, ts)
			s.Values = append(s.Values, value)
		}
		a.Series = append(a.Series, s)
	}
	a.sort()
	return a
}

func compareAnswers(want, got answer) comparison {
	fail := func(format string, args ...any) comparison {
		return comparison{Reason: fmt.Sprintf(format, args...)}
	}
	if want.Error != "" || got.Error != "" {
		return fail("error: %q against %q", want.Error, got.Error)
	}
	if want.ResultType != got.ResultType {
		return fail("type %s against %s", want.ResultType, got.ResultType)
	}
	if len(want.Series) != len(got.Series) {
		return fail("%d series against %d", len(want.Series), len(got.Series))
	}
	c := comparison{Equal: true, Identical: true}
	for i, w := range want.Series {
		g := got.Series[i]
		if w.key() != g.key() {
			return fail("series {%s} against {%s}", w.key(), g.key())
		}
		if len(w.Times) != len(g.Times) {
			return fail("{%s}: %d points against %d", w.key(), len(w.Times), len(g.Times))
		}
		for j := range w.Times {
			if w.Times[j] != g.Times[j] {
				return fail("{%s}: time %v against %v", w.key(), w.Times[j], g.Times[j])
			}
			c.Points++
			a, b := w.Values[j], g.Values[j]
			if a == b {
				continue
			}
			c.Identical = false
			diff := math.Abs(a-b) / math.Max(math.Abs(a), math.Abs(b))
			c.MaxRelDiff = math.Max(c.MaxRelDiff, diff)
			if !(diff <= tolerance) && c.Equal {
				c.Equal = false
				c.Reason = fmt.Sprintf("{%s} at %v: %v against %v", w.key(), w.Times[j], a, b)
			}
		}
	}
	return c
}

func writeAnswers(path string, answers []answer) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fatalf("%v", err)
	}
	f, err := os.Create(path)
	if err != nil {
		fatalf("%v", err)
	}
	zip := gzip.NewWriter(f)
	if err := json.NewEncoder(zip).Encode(answers); err != nil {
		fatalf("%v", err)
	}
	if err := zip.Close(); err != nil {
		fatalf("%v", err)
	}
	if err := f.Close(); err != nil {
		fatalf("%v", err)
	}
}

func readAnswers(path string) ([]answer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zip, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	var answers []answer
	return answers, json.NewDecoder(zip).Decode(&answers)
}
