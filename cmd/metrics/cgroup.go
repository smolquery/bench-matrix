package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type container struct {
	name string
	dir  string
}

type usage struct {
	PeakAnonBytes    map[string]int64   `json:"peak_anon_bytes"`
	PeakAnonSumBytes int64              `json:"peak_anon_sum_bytes"`
	CPUSeconds       map[string]float64 `json:"cpu_seconds"`
	OOMKills         int64              `json:"oom_kills"`
}

type sampler struct {
	containers []container
	stop       chan struct{}
	done       sync.WaitGroup
	result     usage
	cpuBefore  map[string]float64
}

func findContainers(spec string) []container {
	var list []container
	for pair := range strings.SplitSeq(spec, ",") {
		name, id, found := strings.Cut(pair, "=")
		if !found {
			continue
		}
		var dir string
		for _, candidate := range []string{
			"/sys/fs/cgroup/system.slice/docker-" + id + ".scope",
			"/sys/fs/cgroup/docker/" + id,
		} {
			if _, err := os.Stat(filepath.Join(candidate, "memory.stat")); err == nil {
				dir = candidate
			}
		}
		if dir == "" {
			fatalf("no cgroup for container %s (%s)", name, id)
		}
		list = append(list, container{name: name, dir: dir})
	}
	return list
}

func (c container) stat(file, key string) (int64, error) {
	data, err := os.ReadFile(filepath.Join(c.dir, file))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if name, value, _ := strings.Cut(line, " "); name == key {
			return strconv.ParseInt(value, 10, 64)
		}
	}
	return 0, fmt.Errorf("no %s in %s", key, file)
}

func (c container) cpuSeconds() float64 {
	usec, err := c.stat("cpu.stat", "usage_usec")
	if err != nil {
		return 0
	}
	return float64(usec) / 1e6
}

func totalCPU(containers []container) float64 {
	total := 0.0
	for _, c := range containers {
		total += c.cpuSeconds()
	}
	return total
}

func startSampler(containers []container) *sampler {
	s := &sampler{
		containers: containers,
		stop:       make(chan struct{}),
		cpuBefore:  map[string]float64{},
		result:     usage{PeakAnonBytes: map[string]int64{}, CPUSeconds: map[string]float64{}},
	}
	for _, c := range containers {
		s.cpuBefore[c.name] = c.cpuSeconds()
	}
	s.done.Add(1)
	go func() {
		defer s.done.Done()
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			s.sample()
			select {
			case <-s.stop:
				return
			case <-ticker.C:
			}
		}
	}()
	return s
}

func (s *sampler) sample() {
	var sum int64
	for _, c := range s.containers {
		anon, err := c.stat("memory.stat", "anon")
		if err != nil {
			continue
		}
		sum += anon
		s.result.PeakAnonBytes[c.name] = max(s.result.PeakAnonBytes[c.name], anon)
	}
	s.result.PeakAnonSumBytes = max(s.result.PeakAnonSumBytes, sum)
}

func (s *sampler) finish() usage {
	close(s.stop)
	s.done.Wait()
	for _, c := range s.containers {
		s.result.CPUSeconds[c.name] = c.cpuSeconds() - s.cpuBefore[c.name]
		if kills, err := c.stat("memory.events", "oom_kill"); err == nil {
			s.result.OOMKills += kills
		}
	}
	return s.result
}
