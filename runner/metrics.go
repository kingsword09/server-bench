package main

import (
	"bufio"
	"encoding/json"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Sample struct {
	Seconds      float64  `json:"seconds"`
	Throughput   float64  `json:"throughput"`
	LatencyMS    *float64 `json:"latencyMs"`
	ErrorPercent *float64 `json:"errorPercent"`
	Dropped      int64    `json:"dropped"`
	Telemetry    *Reading `json:"telemetry,omitempty"`
}

type stream struct {
	mu                  sync.Mutex
	count, failed, drop int64
	latency             histogram
	pg                  *Sample
}

// Logarithmic buckets bound memory usage for long runs and keep quantile error below 1%.
type histogram struct {
	bins  [4096]int64
	count int64
	total float64
}

func (h *histogram) add(ms float64) {
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return
	}
	i := min(len(h.bins)-1, int(math.Log1p(ms*1000)/math.Log(1.01)))
	h.bins[i]++
	h.count++
	h.total += ms
}

func (h *histogram) percentile(fraction float64) *float64 {
	if h.count == 0 {
		return nil
	}
	rank := int64(math.Ceil(float64(h.count) * fraction))
	for i, n := range h.bins {
		rank -= n
		if rank <= 0 {
			value := math.Expm1(float64(i)*math.Log(1.01)) / 1000
			return &value
		}
	}
	return nil
}

func (s *stream) ingestK6(line []byte) bool {
	var item struct {
		Type   string
		Metric string
		Data   struct{ Value float64 }
	}
	if len(line) == 0 || line[0] != '{' || json.Unmarshal(line, &item) != nil || item.Type == "" {
		return false
	}
	if item.Type != "Point" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch item.Metric {
	case "bench_requests":
		s.count += int64(item.Data.Value)
	case "bench_failed":
		s.failed += int64(item.Data.Value)
	case "bench_latency":
		s.latency.add(item.Data.Value)
	case "dropped_iterations":
		s.drop += int64(item.Data.Value)
	}
	return true
}

var pgProgress = regexp.MustCompile(`progress: +([0-9.]+) s, ([0-9.]+) tps, lat ([0-9.]+) ms stddev [0-9.]+(?:, ([0-9]+) failed)?`)

func (s *stream) ingestPG(line []byte) {
	m := pgProgress.FindSubmatch(line)
	if m == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seconds, _ := strconv.ParseFloat(string(m[1]), 64)
	rate, _ := strconv.ParseFloat(string(m[2]), 64)
	mean, _ := strconv.ParseFloat(string(m[3]), 64)
	failed, _ := strconv.ParseFloat(string(m[4]), 64)
	interval := seconds
	if s.pg != nil {
		interval = seconds - s.pg.Seconds
	}
	sample := Sample{Seconds: seconds, Throughput: rate}
	if rate > 0 {
		sample.LatencyMS = &mean
	}
	if count := rate*interval + failed; count > 0 {
		percent := failed * 100 / count
		sample.ErrorPercent = &percent
	}
	s.pg = &sample
}

func (s *stream) take(seconds, interval float64, previousPG float64, pg bool) (Sample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pg {
		if s.pg == nil || s.pg.Seconds == previousPG {
			return Sample{}, false
		}
		return *s.pg, true
	}
	rate := float64(s.count) / interval
	sample := Sample{Seconds: seconds, Throughput: rate, LatencyMS: s.latency.percentile(0.95), Dropped: s.drop}
	if s.count > 0 {
		percent := float64(s.failed) * 100 / float64(s.count)
		sample.ErrorPercent = &percent
	}
	s.count, s.failed, s.drop, s.latency = 0, 0, 0, histogram{}
	return sample, true
}

func readLines(r io.Reader, receive func([]byte)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 32*1024), 1024*1024)
	for scanner.Scan() {
		receive(scanner.Bytes())
	}
	return scanner.Err()
}

func numeric(line string) float64 {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return 0
	}
	value, _ := strconv.ParseFloat(strings.TrimSuffix(fields[0], "%"), 64)
	return value
}

func number(value float64) string {
	return strconv.FormatFloat(value, 'f', 3, 64)
}

func measureTime(start time.Time) float64 {
	return time.Since(start).Seconds()
}
