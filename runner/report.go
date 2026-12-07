package main

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"html/template"
	"path/filepath"
	"strconv"
	"time"
)

var headings = []string{"轮次", "设备", "网络", "开始时间 UTC", "结束时间 UTC", "场景", "档位", "目标 RPS", "并发客户端",
	"时长 (秒)", "预热 (秒)", "实际 RPS/TPS", "完成数", "失败数", "P95 (ms)", "P99 (ms)", "失败率 (%)", "未启动迭代",
	"成功请求 / 计划 (%)", "数据库延迟样本", "Go CPU 峰值 (%)", "Go 堆峰值 (MiB)", "PG 锁等待连接峰值", "结果",
	"Git", "发压端", "发压工具", "被测 Go", "被测 PostgreSQL"}

func optionalNumber(v *float64) string {
	if v == nil {
		return ""
	}
	return number(*v)
}

func reportRow(r Report) []string {
	s, p := r.Summary, r.Profile
	var targetRate, clients, dropped, pgSamples, heap, locks, goVersion, pgVersion string
	if isPG(r.Scene) {
		clients = strconv.Itoa(p.Clients)
		pgSamples = strconv.FormatInt(s.PGSamples, 10)
	} else {
		targetRate = strconv.Itoa(p.RPS)
		dropped = strconv.FormatInt(s.Dropped, 10)
	}
	if s.PeakHeap != nil {
		heap = number(float64(*s.PeakHeap) / (1024 * 1024))
	}
	if s.PeakLocks != nil {
		locks = strconv.Itoa(*s.PeakLocks)
	}
	if r.Device != nil {
		goVersion, pgVersion = r.Device.GoVersion, r.Device.PGVersion
	}
	return []string{r.ID, r.Target.Name, r.Target.Network, r.Started.Format(time.RFC3339), r.Finished.Format(time.RFC3339),
		scenes[r.Scene], p.ID, targetRate, clients, strconv.Itoa(p.Seconds), strconv.Itoa(p.Warmup), number(s.Throughput),
		strconv.FormatInt(s.Count, 10), strconv.FormatInt(s.Failed, 10), optionalNumber(s.P95MS), optionalNumber(s.P99MS),
		optionalNumber(s.ErrorPercent), dropped, optionalNumber(s.Success), pgSamples, optionalNumber(s.PeakCPU), heap, locks,
		r.Status, r.Revision, r.Runner, r.ToolVersion, goVersion, pgVersion}
}

func saveCSV(path string, records [][]string) error {
	var body bytes.Buffer
	// Excel detects UTF-8 CSV more reliably with a BOM.
	body.WriteString("\ufeff")
	writer := csv.NewWriter(&body)
	if err := writer.WriteAll(records); err != nil {
		return err
	}
	return writeAtomic(path, body.Bytes())
}

func safeCSV(value string) string {
	if value != "" && bytes.ContainsRune([]byte("=+-@\t\r"), rune(value[0])) {
		return "'" + value
	}
	return value
}

func saveReport(dir string, r Report, samples []Sample) error {
	row := reportRow(r)
	csvRow := append([]string{}, row...)
	for i := range csvRow {
		csvRow[i] = safeCSV(csvRow[i])
	}
	if err := saveCSV(filepath.Join(dir, "report.csv"), [][]string{headings, csvRow}); err != nil {
		return err
	}
	timeline := [][]string{{"seconds", "throughput", "latency_ms", "error_percent", "dropped", "go_cpu_percent", "go_heap_bytes",
		"goroutines", "gc_cycles", "pool_in_use", "pool_wait_count", "pool_wait_ms", "pg_lock_waits"}}
	for _, s := range samples {
		entry := []string{number(s.Seconds), number(s.Throughput), optionalNumber(s.LatencyMS), optionalNumber(s.ErrorPercent),
			strconv.FormatInt(s.Dropped, 10)}
		if m := s.Telemetry; m != nil {
			entry = append(entry, optionalNumber(m.CPUPercent), field(m.HeapBytes), field(m.Goroutines), field(m.GCCycles),
				field(m.PoolInUse), field(m.PoolWaitCount), field(m.PoolWaitMS), field(m.PGLockWaits))
		} else {
			entry = append(entry, make([]string, 8)...)
		}
		timeline = append(timeline, entry)
	}
	if err := saveCSV(filepath.Join(dir, "timeline.csv"), timeline); err != nil {
		return err
	}

	display := struct {
		Report Report
		Scene  string
		Rows   [][2]string
	}{Report: r, Scene: scenes[r.Scene]}
	for i, heading := range headings {
		if row[i] != "" {
			display.Rows = append(display.Rows, [2]string{heading, row[i]})
		}
	}
	var html bytes.Buffer
	if err := reportTemplate.Execute(&html, display); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, "report.html"), html.Bytes()); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, "report.json"), r)
}

func field[T ~int | ~int64 | ~uint64](value *T) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(*value)
}

var reportTemplate = template.Must(template.New("report").Parse(`<!doctype html>
<html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Server Bench · {{.Report.ID}}</title>
<style>
body{background:#f4f5f1;color:#182b28;font:16px/1.6 system-ui,sans-serif;margin:0}
main{max-width:760px;margin:3rem auto;padding:0 1.25rem}h1{line-height:1.2}
table{width:100%;background:white;border-collapse:collapse}td,th{text-align:left;padding:.6rem .9rem;border-bottom:1px solid #dee3de;overflow-wrap:anywhere}
a{color:#176755}small{color:#49635c}
</style>
<main><small>SERVER BENCH · 压测报告</small><h1>{{.Report.Target.Name}} · {{.Scene}}</h1>
{{if .Report.Message}}<p>{{.Report.Message}}</p>{{end}}
<p><a href="report.csv">摘要 CSV</a> · <a href="timeline.csv">时间序列 CSV</a> · <a href="tool.log">发压日志</a></p>
<table><tbody>{{range .Rows}}<tr><th scope="row">{{index . 0}}</th><td>{{index . 1}}</td></tr>{{end}}</tbody></table>
</main></html>`))
