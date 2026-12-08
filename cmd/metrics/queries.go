package main

import (
	"bufio"
	"encoding/gob"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
)

var queryTypes = []string{
	"single-groupby-1-1-1", "single-groupby-1-1-12", "single-groupby-1-8-1",
	"single-groupby-5-1-1", "single-groupby-5-1-12", "single-groupby-5-8-1",
	"cpu-max-all-1", "cpu-max-all-8",
	"double-groupby-1", "double-groupby-5", "double-groupby-all",
}

type rangeQuery struct {
	Type  string `json:"type"`
	ID    int    `json:"id"`
	Query string `json:"query"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Step  int64  `json:"step"`
}

func (q rangeQuery) path() string {
	params := url.Values{
		"query":   {q.Query},
		"start":   {strconv.FormatInt(q.Start, 10)},
		"end":     {strconv.FormatInt(q.End, 10)},
		"step":    {strconv.FormatInt(q.Step, 10)},
		"nocache": {"1"},
	}
	return "/api/v1/query_range?" + params.Encode()
}

type tsbsQuery struct {
	HumanLabel []byte
	Path       []byte
}

func runQueries(args []string) {
	flags := flag.NewFlagSet("queries", flag.ExitOnError)
	dir := flags.String("dir", "", "directory with one <type>.q file of tsbs_generate_queries for each type")
	out := flags.String("out", "suites/tsbs/queries.jsonl", "query list to write")
	flags.Parse(args)

	var all []rangeQuery
	for _, name := range queryTypes {
		all = append(all, decodeTSBS(name, filepath.Join(*dir, name+".q"))...)
	}
	f, err := os.Create(*out)
	if err != nil {
		fatalf("%v", err)
	}
	encoder := json.NewEncoder(f)
	encoder.SetEscapeHTML(false)
	for _, q := range all {
		if err := encoder.Encode(q); err != nil {
			fatalf("%v", err)
		}
	}
	if err := f.Close(); err != nil {
		fatalf("%v", err)
	}
}

func decodeTSBS(name, path string) []rangeQuery {
	f, err := os.Open(path)
	if err != nil {
		fatalf("%v", err)
	}
	defer f.Close()
	decoder := gob.NewDecoder(bufio.NewReader(f))
	var list []rangeQuery
	for {
		var raw tsbsQuery
		if err := decoder.Decode(&raw); errors.Is(err, io.EOF) {
			return list
		} else if err != nil {
			fatalf("%s: %v", path, err)
		}
		target, err := url.Parse(string(raw.Path))
		if err != nil {
			fatalf("%s: %v", path, err)
		}
		params := target.Query()
		list = append(list, rangeQuery{
			Type:  name,
			ID:    len(list),
			Query: params.Get("query"),
			Start: mustInt(params.Get("start")),
			End:   mustInt(params.Get("end")),
			Step:  mustInt(params.Get("step")),
		})
	}
}

func mustInt(text string) int64 {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		fatalf("%v", err)
	}
	return n
}

func readQueries(path string) []rangeQuery {
	f, err := os.Open(path)
	if err != nil {
		fatalf("%v", err)
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	var list []rangeQuery
	for {
		var q rangeQuery
		if err := decoder.Decode(&q); errors.Is(err, io.EOF) {
			return list
		} else if err != nil {
			fatalf("%s: %v", path, err)
		}
		list = append(list, q)
	}
}
