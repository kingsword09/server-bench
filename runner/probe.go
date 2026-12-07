package main

import (
	"context"
	"encoding/csv"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"
)

func runProbe(ctx context.Context, target Target, root string, interval, duration time.Duration) error {
	if interval < time.Second || duration <= 0 {
		return errors.New("探测间隔至少为 1 秒，时长必须大于零")
	}
	path := filepath.Join(root, "probe-"+newID()+".csv")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := csv.NewWriter(file)
	if err := writer.Write([]string{"timestamp_utc", "target", "http", "http_ms", "postgres", "postgres_ms", "server_started_utc"}); err != nil {
		return err
	}
	log.Print(path)
	o := observer{target: target}
	defer o.close()
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		start := time.Now()
		var httpStatus, httpMS, pgStatus, pgMS, serverStarted string
		if target.HTTPURL != "" {
			httpStatus = probeStatus(getTarget(ctx, target.HTTPURL+"/health", nil))
			httpMS = number(float64(time.Since(start).Microseconds()) / 1000)
		}
		if target.PGHost != "" {
			begin := time.Now()
			pgCtx, stop := context.WithTimeout(ctx, 3*time.Second)
			conn, err := o.postgres(pgCtx)
			if err == nil {
				err = conn.Ping(pgCtx)
			}
			stop()
			pgStatus, pgMS = probeStatus(err), number(float64(time.Since(begin).Microseconds())/1000)
		} else if target.Telemetry && httpStatus == "ok" {
			pgStatus = probeStatus(getTarget(ctx, target.HTTPURL+"/db/health", nil))
		}
		if target.Telemetry && httpStatus == "ok" {
			var remote Reading
			if getTarget(ctx, target.HTTPURL+"/metrics", &remote) == nil && !remote.ServerStarted.IsZero() {
				serverStarted = remote.ServerStarted.Format(time.RFC3339Nano)
			}
		}
		if err := writer.Write([]string{start.UTC().Format(time.RFC3339Nano), target.ID, httpStatus, httpMS,
			pgStatus, pgMS, serverStarted}); err != nil {
			return err
		}
		writer.Flush()
		if err := writer.Error(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}

func probeStatus(err error) string {
	if err != nil {
		return "failed"
	}
	return "ok"
}
