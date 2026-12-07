package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kingsword09/server-bench/benchmarks"
)

type Summary struct {
	Throughput   float64  `json:"throughput"`
	Count        int64    `json:"count"`
	Failed       int64    `json:"failed"`
	P95MS        *float64 `json:"p95Ms"`
	P99MS        *float64 `json:"p99Ms"`
	ErrorPercent *float64 `json:"errorPercent"`
	Dropped      int64    `json:"dropped"`
	Success      *float64 `json:"successPercent,omitempty"`
	PGSamples    int64    `json:"pgSamples,omitempty"`
	PeakCPU      *float64 `json:"peakCpu,omitempty"`
	PeakHeap     *uint64  `json:"peakHeap,omitempty"`
	PeakLocks    *int     `json:"peakLocks,omitempty"`
}

type Report struct {
	ID           string    `json:"id"`
	Started      time.Time `json:"started"`
	Finished     time.Time `json:"finished,omitzero"`
	Scene        string    `json:"scene"`
	Target       Target    `json:"target"`
	Profile      Profile   `json:"profile"`
	Rows         int       `json:"rows"`
	WritePercent int       `json:"writePercent"`
	PGSample     float64   `json:"pgSample"`
	HTTPTimeout  int       `json:"httpTimeout"`
	Revision     string    `json:"revision"`
	Runner       string    `json:"runner"`
	ToolVersion  string    `json:"toolVersion"`
	Status       string    `json:"status"`
	Message      string    `json:"message,omitempty"`
	Executable   string    `json:"-"`
	Summary      Summary   `json:"summary"`
	Device       *Reading  `json:"device,omitempty"`
}

type job struct {
	mu      sync.Mutex
	report  Report
	samples []Sample
	cancel  context.CancelFunc
	done    chan struct{}
}

func (j *job) snapshot() (Report, []Sample) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.report, append([]Sample{}, j.samples[max(0, len(j.samples)-360):]...)
}

func (j *job) mutate(f func(*Report)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	f(&j.report)
}

func (j *job) add(sample Sample) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.samples = append(j.samples, sample)
}

func newID() string {
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	return time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(suffix[:])
}

func toolPath(name string) (string, error) {
	exe, _ := os.Executable()
	base := name
	if runtime.GOOS == "windows" {
		base += ".exe"
	}
	for _, dir := range []string{filepath.Join(filepath.Dir(exe), "tools", name), filepath.Join(filepath.Dir(exe), "tools")} {
		path := filepath.Join(dir, base)
		if stat, err := os.Stat(path); err == nil && !stat.IsDir() {
			return path, nil
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return filepath.Abs(path)
	}
	return "", fmt.Errorf("找不到 %s，请使用便携包或将工具加入 PATH", name)
}

func isPG(scene string) bool { return strings.HasPrefix(scene, "pg-") }

func setEnv(c *exec.Cmd, settings map[string]string) {
	c.Env = c.Environ()
	for k, v := range settings {
		c.Env = append(c.Env, k+"="+v)
	}
}

func (r Report) command(ctx context.Context, dir string, seconds int, warm bool) *exec.Cmd {
	t, p := r.Target, r.Profile
	var c *exec.Cmd
	if isPG(r.Scene) {
		script := "read.sql"
		if r.Scene == "pg-write" {
			script = "write.sql"
		}
		args := []string{"-n", "-M", "prepared", "-c", strconv.Itoa(p.Clients), "-j",
			strconv.Itoa(min(p.Clients, 4)), "-T", strconv.Itoa(seconds), "-P", "5",
			"-D", "nrows=" + strconv.Itoa(r.Rows), "-f", script}
		if !warm {
			args = append(args, "-l", "--log-prefix=transactions")
			if r.PGSample < 1 {
				args = append(args, "--sampling-rate="+strconv.FormatFloat(r.PGSample, 'f', -1, 64))
			}
		}
		c = exec.CommandContext(ctx, r.Executable, append(args, "--", t.PGDatabase)...)
		env := map[string]string{"PGHOST": t.PGHost, "PGHOSTADDR": "", "PGPORT": strconv.Itoa(t.PGPort),
			"PGUSER": t.PGUser, "PGSSLMODE": t.PGSSLMode, "PGCONNECT_TIMEOUT": "3", "LC_ALL": "C"}
		if t.PasswordEnv != "" {
			env["PGPASSWORD"] = os.Getenv(t.PasswordEnv)
		}
		setEnv(c, env)
	} else {
		args := []string{"run", "--quiet", "--no-color", "--address=", "--system-tags=name,scenario,status"}
		if !warm {
			args = append(args, "--out", "json=-")
		}
		c = exec.CommandContext(ctx, r.Executable, append(args, "http.js")...)
		plain, read, write := t.routes()
		env := map[string]string{
			"BENCH_URL": t.HTTPURL, "BENCH_RATE": strconv.Itoa(p.RPS), "BENCH_DURATION": fmt.Sprintf("%ds", seconds),
			"BENCH_HTTP_PATH": plain, "BENCH_READ_PATH": read, "BENCH_WRITE_PATH": write,
			"BENCH_TIMEOUT": fmt.Sprintf("%ds", r.HTTPTimeout), "BENCH_ROWS": strconv.Itoa(r.Rows),
			"BENCH_WRITE_PERCENT": strconv.Itoa(r.WritePercent), "BENCH_VUS": strconv.Itoa(min(p.MaxVUs, max(5, p.RPS/5))),
			"BENCH_MAX_VUS": strconv.Itoa(p.MaxVUs), "BENCH_MIXED": "0", "BENCH_EXPECT_BODY": "0",
			"K6_WEB_DASHBOARD": "false",
		}
		if r.Scene == "mixed" {
			env["BENCH_MIXED"] = "1"
		}
		if t.HTTPPath == "" {
			env["BENCH_EXPECT_BODY"] = "1"
		}
		setEnv(c, env)
	}
	c.Dir = dir
	c.WaitDelay = 5 * time.Second
	return c
}

func (j *job) execute(ctx context.Context, root string) {
	defer close(j.done)
	defer j.cancel()
	r, _ := j.snapshot()
	dir := filepath.Join(root, r.ID)
	summary, err := j.measure(ctx, dir, r)
	j.mu.Lock()
	r = j.report
	samples := j.samples
	j.mu.Unlock()
	for _, s := range samples {
		if s.Telemetry == nil {
			continue
		}
		m := s.Telemetry
		if m.CPUPercent != nil && (summary.PeakCPU == nil || *m.CPUPercent > *summary.PeakCPU) {
			summary.PeakCPU = m.CPUPercent
		}
		if m.HeapBytes != nil && (summary.PeakHeap == nil || *m.HeapBytes > *summary.PeakHeap) {
			summary.PeakHeap = m.HeapBytes
		}
		if m.PGLockWaits != nil && (summary.PeakLocks == nil || *m.PGLockWaits > *summary.PeakLocks) {
			summary.PeakLocks = m.PGLockWaits
		}
	}
	r.Summary, r.Finished = summary, time.Now().UTC()
	switch {
	case ctx.Err() != nil:
		r.Status, r.Message = "cancelled", "已停止"
	case err != nil:
		r.Status, r.Message = "error", err.Error()
	default:
		r.Status, r.Message = assess(r)
	}
	if err := saveReport(dir, r, samples); err != nil {
		r.Status, r.Message = "error", "保存报告失败："+err.Error()
		_ = writeJSON(filepath.Join(dir, "report.json"), r)
	}
	j.mutate(func(current *Report) { *current = r })
}

func (j *job) measure(ctx context.Context, dir string, r Report) (Summary, error) {
	var empty Summary
	toolCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	version, err := exec.CommandContext(toolCtx, r.Executable, "--version").Output()
	cancel()
	if err != nil {
		return empty, fmt.Errorf("无法启动发压工具：%w", err)
	}
	j.mutate(func(r *Report) { r.ToolVersion = strings.TrimSpace(string(version)) })
	scriptNames := []string{"http.js"}
	if isPG(r.Scene) {
		scriptNames = []string{"read.sql", "write.sql"}
	}
	for _, name := range scriptNames {
		body, err := benchmarks.Files.ReadFile(name)
		if err != nil {
			return empty, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0600); err != nil {
			return empty, err
		}
	}
	if r.Profile.Warmup > 0 {
		log, err := os.Create(filepath.Join(dir, "warmup.log"))
		if err != nil {
			return empty, err
		}
		c := r.command(ctx, dir, r.Profile.Warmup, true)
		c.Stderr, c.Stdout = log, log
		err = c.Run()
		_ = log.Close()
		if err != nil {
			return empty, fmt.Errorf("预热失败：%w，请查看 warmup.log", err)
		}
		if !isPG(r.Scene) {
			if err := os.Rename(filepath.Join(dir, "k6-summary.json"), filepath.Join(dir, "k6-warmup.json")); err != nil {
				return empty, fmt.Errorf("预热结果缺失：%w", err)
			}
		}
	}
	o := observer{target: r.Target}
	if r.Scene == "http" {
		o.target.PGHost = ""
	}
	defer o.close()
	if data := o.read(ctx); data != nil {
		j.mutate(func(r *Report) { r.Device = data })
	}
	j.mutate(func(r *Report) { r.Status = "running" })
	start := time.Now()
	c := r.command(ctx, dir, r.Profile.Seconds, false)
	metrics := &stream{}
	log, err := os.Create(filepath.Join(dir, "tool.log"))
	if err != nil {
		return empty, err
	}
	defer log.Close()
	if _, err := fmt.Fprintf(log, "scene=%s profile=%s duration=%ds\n", r.Scene, r.Profile.ID, r.Profile.Seconds); err != nil {
		return empty, err
	}
	parser := &lineWriter{log: log, metrics: metrics, pg: isPG(r.Scene)}
	c.Stdout, c.Stderr = parser, parser
	if err := c.Start(); err != nil {
		return empty, err
	}
	process := make(chan error, 1)
	go func() { process <- c.Wait() }()

	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	last := 0.0
	for {
		select {
		case err := <-process:
			parser.flush()
			elapsed := measureTime(start)
			if sample, ok := metrics.take(elapsed, max(0.001, elapsed-last), last, parser.pg); ok &&
				(parser.pg || elapsed-last >= 1) {
				j.add(sample)
			}
			if err != nil {
				return empty, fmt.Errorf("发压工具退出：%w，请查看 tool.log", err)
			}
			if parser.pg {
				return loadPGSummary(dir)
			}
			return loadK6Summary(dir, r.Profile)
		case <-tick.C:
			elapsed := measureTime(start)
			if sample, ok := metrics.take(elapsed, max(0.001, elapsed-last), last, parser.pg); ok {
				last = sample.Seconds
				sample.Telemetry = o.read(ctx)
				if sample.Telemetry != nil {
					j.mutate(func(r *Report) {
						if r.Device == nil {
							r.Device = sample.Telemetry
						}
					})
				}
				j.add(sample)
			}
		}
	}
}

type lineWriter struct {
	log     *os.File
	metrics *stream
	pending []byte
	pg      bool
}

func (w *lineWriter) Write(body []byte) (int, error) {
	n := len(body)
	for len(body) > 0 {
		pos := bytes.IndexByte(body, '\n')
		if pos < 0 {
			w.pending = append(w.pending, body...)
			break
		}
		line := append(w.pending, body[:pos]...)
		if err := w.line(line); err != nil {
			return 0, err
		}
		w.pending = w.pending[:0]
		body = body[pos+1:]
	}
	return n, nil
}

func (w *lineWriter) line(line []byte) error {
	if w.pg {
		w.metrics.ingestPG(line)
	} else if w.metrics.ingestK6(line) {
		return nil
	}
	_, err := w.log.Write(append(line, '\n'))
	return err
}

func (w *lineWriter) flush() {
	if len(w.pending) > 0 {
		_ = w.line(w.pending)
	}
}

func loadK6Summary(dir string, p Profile) (Summary, error) {
	body, err := os.ReadFile(filepath.Join(dir, "k6-summary.json"))
	if err != nil {
		return Summary{}, err
	}
	var metrics map[string]map[string]float64
	if err := json.Unmarshal(body, &metrics); err != nil {
		return Summary{}, err
	}
	count := metrics["bench_requests"]["count"]
	s := Summary{Count: int64(count), Throughput: count / float64(p.Seconds),
		Dropped: int64(metrics["dropped_iterations"]["count"])}
	if count > 0 {
		errRate := metrics["bench_failed"]["rate"]
		s.Failed = int64(count*errRate + 0.5)
		success := min(100, float64(s.Count-s.Failed)*100/(float64(p.RPS)*float64(p.Seconds)))
		s.Success = &success
		percent := errRate * 100
		s.ErrorPercent = &percent
		if value, ok := metrics["bench_latency"]["p(95)"]; ok {
			s.P95MS = &value
		}
		if value, ok := metrics["bench_latency"]["p(99)"]; ok {
			s.P99MS = &value
		}
	}
	return s, nil
}

func loadPGSummary(dir string) (Summary, error) {
	var s Summary
	file, err := os.Open(filepath.Join(dir, "tool.log"))
	if err != nil {
		return s, err
	}
	defer file.Close()
	var captured bool
	if err := readLines(file, func(b []byte) {
		line := string(b)
		if value, ok := strings.CutPrefix(line, "tps = "); ok {
			s.Throughput = numeric(value)
			return
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return
		}
		switch key {
		case "number of transactions actually processed":
			s.Count = int64(numeric(value))
			captured = true
		case "number of failed transactions":
			s.Failed = int64(numeric(value))
		}
	}); err != nil {
		return s, err
	}
	if !captured {
		return s, errors.New("pgbench 未生成完整摘要")
	}
	if s.Count+s.Failed > 0 {
		percent := float64(s.Failed) * 100 / float64(s.Count+s.Failed)
		s.ErrorPercent = &percent
	}
	logs, err := filepath.Glob(filepath.Join(dir, "transactions.*"))
	if err != nil {
		return s, err
	}
	var h histogram
	for _, path := range logs {
		file, err := os.Open(path)
		if err != nil {
			return s, err
		}
		err = readLines(file, func(b []byte) {
			fields := bytes.Fields(b)
			if len(fields) < 6 {
				return
			}
			if usec, err := strconv.ParseFloat(string(fields[2]), 64); err == nil {
				h.add(usec / 1000)
			}
		})
		_ = file.Close()
		if err != nil {
			return s, err
		}
	}
	s.P95MS, s.P99MS, s.PGSamples = h.percentile(0.95), h.percentile(0.99), h.count
	return s, nil
}

func assess(r Report) (string, string) {
	s, p := r.Summary, r.Profile
	var reasons []string
	if s.Count == 0 || s.P95MS == nil || s.ErrorPercent == nil {
		reasons = append(reasons, "有效样本不足")
	} else {
		if *s.P95MS > p.P95MS {
			reasons = append(reasons, "P95 超过阈值")
		}
		if *s.ErrorPercent > p.ErrorPercent {
			reasons = append(reasons, "失败率超过阈值")
		}
	}
	if s.Success != nil && *s.Success < p.MinSuccess {
		reasons = append(reasons, "HTTP 成功请求低于计划比例")
	}
	if isPG(r.Scene) && s.Throughput < p.MinTPS {
		reasons = append(reasons, "TPS 低于阈值")
	}
	if len(reasons) > 0 {
		return "failed", strings.Join(reasons, "、")
	}
	return "passed", ""
}
