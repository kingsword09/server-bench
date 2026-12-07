package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

type Reading struct {
	ServerStarted time.Time `json:"started,omitzero"`
	ServerRev     string    `json:"revision,omitempty"`
	GoVersion     string    `json:"go_version,omitempty"`
	ServerOS      string    `json:"os,omitempty"`
	ServerArch    string    `json:"arch,omitempty"`
	CPUs          int       `json:"cpus,omitempty"`
	CPUSeconds    *float64  `json:"cpu_seconds,omitempty"`
	CPUPercent    *float64  `json:"cpu_percent,omitempty"`
	HeapBytes     *uint64   `json:"heap_bytes,omitempty"`
	Goroutines    *int      `json:"goroutines,omitempty"`
	GCCycles      *uint64   `json:"gc_cycles,omitempty"`
	PoolMax       *int      `json:"pool_max,omitempty"`
	PoolInUse     *int      `json:"pool_in_use,omitempty"`
	PoolWaitCount *int64    `json:"pool_wait_count,omitempty"`
	PoolWaitMS    *int64    `json:"pool_wait_ms,omitempty"`
	PGLockWaits   *int      `json:"pgLockWaits,omitempty"`
	PGVersion     string    `json:"pgVersion,omitempty"`
}

var httpClient = &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

func getTarget(ctx context.Context, address string, body any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if body != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(body)
	}
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return err
}

func (t Target) pgURL() string {
	var user *url.Userinfo
	if pass, ok := os.LookupEnv(t.PasswordEnv); t.PasswordEnv != "" && ok {
		user = url.UserPassword(t.PGUser, pass)
	} else {
		user = url.User(t.PGUser)
	}
	u := url.URL{Scheme: "postgresql", Host: net.JoinHostPort(t.PGHost, strconv.Itoa(t.PGPort)),
		User: user, Path: "/" + t.PGDatabase, RawQuery: "sslmode=" + t.PGSSLMode + "&connect_timeout=3"}
	return u.String()
}

type observer struct {
	target   Target
	db       *pgx.Conn
	prevCPU  *float64
	prevTime time.Time
	started  time.Time
}

func (o *observer) postgres(ctx context.Context) (*pgx.Conn, error) {
	if o.db != nil && !o.db.IsClosed() {
		return o.db, nil
	}
	var err error
	o.db, err = pgx.Connect(ctx, o.target.pgURL())
	return o.db, err
}

func (o *observer) close() {
	if o.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = o.db.Close(ctx)
	}
}

func (o *observer) read(ctx context.Context) *Reading {
	t := o.target
	result := &Reading{}
	if t.Telemetry && t.HTTPURL != "" {
		var remote Reading
		if getTarget(ctx, t.HTTPURL+"/metrics", &remote) == nil && remote.GoVersion != "" {
			result = &remote
			now := time.Now()
			if result.CPUSeconds != nil && o.prevCPU != nil && o.started.Equal(result.ServerStarted) {
				percent := (*result.CPUSeconds - *o.prevCPU) * 100 / now.Sub(o.prevTime).Seconds()
				result.CPUPercent = &percent
			}
			o.prevCPU, o.prevTime, o.started = result.CPUSeconds, now, result.ServerStarted
		}
	}
	if t.PGHost != "" {
		var locks int
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if db, err := o.postgres(ctx); err == nil &&
			db.QueryRow(ctx, `SELECT current_setting('server_version'), count(*)::int
				FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).
				Scan(&result.PGVersion, &locks) == nil {
			result.PGLockWaits = &locks
		}
	}
	if result.GoVersion == "" && result.PGVersion == "" {
		return nil
	}
	return result
}
