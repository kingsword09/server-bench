package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

type unexpectedHTTPStatus int

func (status unexpectedHTTPStatus) Error() string { return fmt.Sprintf("HTTP %d", status) }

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
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return unexpectedHTTPStatus(resp.StatusCode)
	}
	if body != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(body)
	}
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return err
}

type checkResult struct {
	Service string `json:"service"`
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

func (a *app) checkTarget(w http.ResponseWriter, r *http.Request) {
	var request struct{ Target string }
	if err := decode(w, r, &request); err != nil {
		problem(w, 400, err.Error())
		return
	}
	a.mu.Lock()
	t, err := a.cfg.findTarget(request.Target)
	rows := a.cfg.Rows
	a.mu.Unlock()
	if err != nil {
		problem(w, 404, err.Error())
		return
	}
	var results []checkResult
	if t.HTTPURL != "" {
		path, _, _ := t.routes()
		results = append(results, checkHTTP(r.Context(), t.HTTPURL+path, t.HTTPPath == ""))
	}
	if t.PGHost != "" {
		results = append(results, checkPostgres(r.Context(), t, rows))
	}
	jsonReply(w, 200, results)
}

func checkHTTP(ctx context.Context, address string, builtIn bool) checkResult {
	result := checkResult{Service: "HTTP"}
	var response struct{ Message string }
	var body any
	if builtIn {
		body = &response
	}
	var status unexpectedHTTPStatus
	switch err := getTarget(ctx, address, body); {
	case errors.As(err, &status):
		result.Message = status.Error() + "，请检查 HTTP 路径"
	case err != nil:
		result.Message = "请求失败，请检查地址、端口、服务状态和响应格式"
	case builtIn && response.Message != "server-bench":
		result.Message = "响应与示例服务不一致，请检查 HTTP 路径"
	default:
		result.OK, result.Message = true, "请求成功"
	}
	return result
}

func checkPostgres(ctx context.Context, t Target, rows int) checkResult {
	result := checkResult{Service: "PostgreSQL"}
	if t.PasswordEnv != "" && os.Getenv(t.PasswordEnv) == "" {
		result.Message = "请在启动面板前设置 " + t.PasswordEnv
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	o := observer{target: t}
	defer o.close()
	db, err := o.postgres(ctx)
	var serverError *pgconn.PgError
	switch {
	case errors.As(err, &serverError):
		result.Message = "登录被拒绝，请检查用户、密码、数据库和允许访问的发压机 IP（SQLSTATE " + serverError.Code + "）"
		return result
	case err != nil:
		result.Message = "连接失败，请检查地址、端口和 SSL 配置"
		return result
	}
	var seeded bool
	err = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bench_items WHERE id = 1)
		AND EXISTS (SELECT 1 FROM bench_items WHERE id = $1)`, rows).Scan(&seeded)
	if err != nil || !seeded {
		result.Message = "登录成功，测试数据检查失败，请确认已初始化且配置行数正确"
		return result
	}
	result.OK, result.Message = true, "登录成功，已找到测试数据"
	return result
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
