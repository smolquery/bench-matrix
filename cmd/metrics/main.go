// metrics runs the metrics suite: smolquery against VictoriaMetrics on the
// TSBS cpu-only workload (PL-82, T-772). The remote write encoder, the retry
// rules and the canonical answers come from smolquery/random-bench,
// tools/tsbsrw and tools/tsbsdigest at 788228a.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) < 2 {
		help()
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "queries":
		runQueries(args)
	case "encode":
		runEncode(args)
	case "load":
		runLoad(args)
	case "query":
		runQuery(args)
	case "report":
		runReport(args)
	case "publish":
		runPublish(args)
	default:
		help()
	}
}

func help() {
	fmt.Fprintln(os.Stderr, "usage: metrics queries|encode|load|query|report|publish [flags]")
	os.Exit(2)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func writeJSON(path string, value any) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		fatalf("encode %s: %v", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fatalf("%v", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		fatalf("%v", err)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
