package main

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

type point struct {
	tsMs  int64
	value float64
}

type rawData struct {
	series map[string]map[string][]point
}

func newRawData() *rawData {
	return &rawData{series: map[string]map[string][]point{}}
}

func (r *rawData) add(name, host string, tsMs int64, value float64) {
	hosts, ok := r.series[name]
	if !ok {
		hosts = map[string][]point{}
		r.series[name] = hosts
	}
	hosts[host] = append(hosts[host], point{tsMs, value})
}

func (r *rawData) totals() map[string]metricTotals {
	out := map[string]metricTotals{}
	for name, hosts := range r.series {
		t := metricTotals{Series: int64(len(hosts))}
		first := true
		for _, points := range hosts {
			t.Samples += int64(len(points))
			for _, p := range points {
				t.Sum += p.value
				if first || p.value > t.Max {
					t.Max = p.value
				}
				first = false
			}
		}
		out[name] = t
	}
	return out
}

var (
	shape     = regexp.MustCompile(`^(max|avg)\((max|avg)_over_time\((.*)\[(\w+)\]\)\) by \((.*)\)$`)
	nameFirst = regexp.MustCompile(`^(\w+)\{(.*)\}$`)
	matcher   = regexp.MustCompile(`(\w+)(=~|=)['"]([^'"]*)['"]`)
)

func (r *rawData) evaluate(q rangeQuery) (answer, error) {
	a := answer{Type: q.Type, ID: q.ID, ResultType: "matrix"}
	parts := shape.FindStringSubmatch(q.Query)
	if parts == nil {
		return a, fmt.Errorf("no reference for %q", q.Query)
	}
	if parts[1] != parts[2] {
		return a, fmt.Errorf("no reference for %s over %s_over_time", parts[1], parts[2])
	}
	window, err := time.ParseDuration(parts[4])
	if err != nil {
		return a, err
	}
	names, hosts, err := selector(parts[3])
	if err != nil {
		return a, err
	}
	byHost := strings.Contains(parts[5], "hostname")
	if (parts[1] == "avg") != byHost {
		return a, fmt.Errorf("no reference for %s by (%s)", parts[1], parts[5])
	}

	groups := map[string]map[int64]float64{}
	labels := map[string]map[string]string{}
	for name, byHostname := range r.series {
		if !names.MatchString(name) {
			continue
		}
		for host, points := range byHostname {
			if !hosts.MatchString(host) {
				continue
			}
			key, set := name, map[string]string{"__name__": name}
			if byHost {
				key, set = name+"\xff"+host, map[string]string{"__name__": name, "hostname": host}
			}
			if groups[key] == nil {
				groups[key] = map[int64]float64{}
				labels[key] = set
			}
			for t := q.Start; t <= q.End; t += q.Step {
				value, ok := rollup(points, t*1000-window.Milliseconds(), t*1000, parts[2])
				if !ok {
					continue
				}
				if have, seen := groups[key][t]; !seen || value > have {
					groups[key][t] = value
				}
			}
		}
	}
	for key, values := range groups {
		if len(values) == 0 {
			continue
		}
		s := series{Labels: labels[key]}
		for t := q.Start; t <= q.End; t += q.Step {
			if value, ok := values[t]; ok {
				s.Times = append(s.Times, float64(t))
				s.Values = append(s.Values, value)
			}
		}
		a.Series = append(a.Series, s)
	}
	a.sort()
	return a, nil
}

func selector(text string) (names, hosts *regexp.Regexp, err error) {
	name, host := ".*", ".*"
	body := strings.TrimSuffix(strings.TrimPrefix(text, "{"), "}")
	if m := nameFirst.FindStringSubmatch(text); m != nil {
		name, body = regexp.QuoteMeta(m[1]), m[2]
	}
	for _, m := range matcher.FindAllStringSubmatch(body, -1) {
		value := m[3]
		if m[2] == "=" {
			value = regexp.QuoteMeta(value)
		}
		switch m[1] {
		case "__name__":
			name = value
		case "hostname":
			host = value
		default:
			return nil, nil, fmt.Errorf("no reference for label %s", m[1])
		}
	}
	if names, err = regexp.Compile("^(?:" + name + ")$"); err != nil {
		return nil, nil, err
	}
	hosts, err = regexp.Compile("^(?:" + host + ")$")
	return names, hosts, err
}

func rollup(points []point, afterMs, untilMs int64, kind string) (float64, bool) {
	from := sort.Search(len(points), func(i int) bool { return points[i].tsMs > afterMs })
	to := sort.Search(len(points), func(i int) bool { return points[i].tsMs > untilMs })
	if from >= to {
		return 0, false
	}
	best, sum := points[from].value, 0.0
	for _, p := range points[from:to] {
		best = max(best, p.value)
		sum += p.value
	}
	if kind == "avg" {
		return sum / float64(to-from), true
	}
	return best, true
}
