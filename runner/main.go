package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kingsword09/server-bench/internal/buildinfo"
)

//go:embed web/*
var webAssets embed.FS

type app struct {
	mu     sync.Mutex
	cfg    Config
	config string
	root   string
	ctx    context.Context
	active *job
}

func main() {
	configPath := flag.String("config", "config.json", "JSON configuration file")
	resultsPath := flag.String("results", "results", "directory for reports")
	port := flag.Int("port", 8787, "loopback panel port")
	open := flag.Bool("open", false, "open the web panel in a browser")
	probe := flag.String("probe", "", "probe target ID instead of starting the web panel")
	interval := flag.Duration("interval", 5*time.Second, "probe sampling interval")
	duration := flag.Duration("duration", 8*time.Hour, "probe duration")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	root, err := filepath.Abs(*resultsPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		log.Fatal(err)
	}
	if *probe != "" {
		t, err := cfg.findTarget(*probe)
		if err == nil {
			err = runProbe(ctx, t, root, *interval, *duration)
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		log.Fatal(err)
	}
	a := &app{cfg: cfg, config: *configPath, root: root, ctx: ctx}
	address := "http://" + listener.Addr().String()
	server := &http.Server{Handler: a.handler(listener.Addr().String()),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
	go func() {
		log.Print(address)
		if *open {
			openBrowser(address)
		}
	}()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	a.mu.Lock()
	active := a.active
	a.mu.Unlock()
	if active != nil {
		<-active.done
	}
}

func openBrowser(address string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", address)
	case "darwin":
		cmd = exec.Command("open", address)
	default:
		cmd = exec.Command("xdg-open", address)
	}
	if err := cmd.Run(); err != nil {
		log.Print(err)
	}
}

func (a *app) handler(host string) http.Handler {
	mux := http.NewServeMux()
	contents, _ := fs.Sub(webAssets, "web")
	mux.Handle("GET /", http.FileServerFS(contents))
	mux.HandleFunc("GET /api/config", a.getConfig)
	mux.HandleFunc("PUT /api/config", a.putConfig)
	mux.HandleFunc("POST /api/check", a.checkTarget)
	mux.HandleFunc("GET /api/current", a.getCurrent)
	mux.HandleFunc("POST /api/current", a.startRun)
	mux.HandleFunc("DELETE /api/current", a.stopRun)
	mux.HandleFunc("GET /api/reports", a.getReports)
	mux.HandleFunc("GET /reports/{id}/{file}", a.getArtifact)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, port, _ := net.SplitHostPort(host)
		if r.Host != host && r.Host != net.JoinHostPort("localhost", port) {
			http.Error(w, "invalid host", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func jsonReply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func problem(w http.ResponseWriter, status int, message string) {
	jsonReply(w, status, map[string]string{"error": message})
}

func decode(w http.ResponseWriter, r *http.Request, data any) error {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		return errors.New("需要 application/json 请求")
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(data); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("请求必须包含一个 JSON 对象")
	}
	return nil
}

func (a *app) getConfig(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	jsonReply(w, 200, cfg)
}

func (a *app) putConfig(w http.ResponseWriter, r *http.Request) {
	var cfg Config
	if err := decode(w, r, &cfg); err != nil {
		problem(w, 400, err.Error())
		return
	}
	if err := cfg.validate(); err != nil {
		problem(w, 400, err.Error())
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := writeJSON(a.config, cfg); err != nil {
		problem(w, 500, "无法保存配置："+err.Error())
		return
	}
	a.cfg = cfg
	jsonReply(w, 200, cfg)
}

func (a *app) startRun(w http.ResponseWriter, req *http.Request) {
	var input struct{ Target, Scene, Profile string }
	if err := decode(w, req, &input); err != nil {
		problem(w, 400, err.Error())
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active != nil {
		select {
		case <-a.active.done:
		default:
			problem(w, 409, "已有一轮压测在运行")
			return
		}
	}
	t, err := a.cfg.findTarget(input.Target)
	index := slices.IndexFunc(a.cfg.Profiles, func(p Profile) bool { return p.ID == input.Profile })
	if err != nil || index < 0 || scenes[input.Scene] == "" {
		problem(w, 400, "请选择有效的目标、场景和档位")
		return
	}
	tool := "k6"
	if isPG(input.Scene) {
		tool = "pgbench"
		if t.PGHost == "" {
			problem(w, 400, "此目标未配置 PostgreSQL")
			return
		}
	} else if t.HTTPURL == "" {
		problem(w, 400, "此目标未配置 HTTP")
		return
	}
	path, err := toolPath(tool)
	if err != nil {
		problem(w, 400, err.Error())
		return
	}
	c := a.cfg
	report := Report{ID: newID(), Started: time.Now().UTC(), Scene: input.Scene, Target: t, Profile: c.Profiles[index],
		Rows: c.Rows, WritePercent: c.WritePercent, PGSample: c.PGSample, HTTPTimeout: c.HTTPTimeout, Revision: buildinfo.Git(),
		Runner: runtime.GOOS + "/" + runtime.GOARCH + " " + runtime.Version(), Status: "preparing", Executable: path}
	if report.Profile.Warmup > 0 {
		report.Status = "warming"
	}
	if err := os.Mkdir(filepath.Join(a.root, report.ID), 0700); err != nil {
		problem(w, 500, "无法创建报告目录："+err.Error())
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	j := &job{report: report, cancel: cancel, done: make(chan struct{})}
	a.active = j
	go j.execute(ctx, a.root)
	jsonReply(w, http.StatusAccepted, report)
}

func (a *app) getCurrent(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	j := a.active
	a.mu.Unlock()
	if j == nil {
		jsonReply(w, 200, nil)
		return
	}
	r, samples := j.snapshot()
	jsonReply(w, 200, map[string]any{"report": r, "samples": samples})
}

func (a *app) stopRun(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	if a.active != nil {
		a.active.cancel()
	}
	a.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) getReports(w http.ResponseWriter, _ *http.Request) {
	entries, err := os.ReadDir(a.root)
	if err != nil {
		problem(w, 500, err.Error())
		return
	}
	reports := []Report{}
	for i := len(entries) - 1; i >= 0; i-- {
		id := entries[i].Name()
		if !entries[i].IsDir() || !reportID.MatchString(id) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(a.root, id, "report.json"))
		if err == nil {
			var report Report
			if json.Unmarshal(data, &report) == nil && report.ID == id {
				reports = append(reports, report)
			}
		}
	}
	jsonReply(w, 200, reports)
}

func (a *app) getArtifact(w http.ResponseWriter, req *http.Request) {
	id, name := req.PathValue("id"), req.PathValue("file")
	if !reportID.MatchString(id) || !slices.Contains([]string{"report.html", "report.csv", "timeline.csv", "report.json", "tool.log", "warmup.log"}, name) {
		http.NotFound(w, req)
		return
	}
	if strings.HasSuffix(name, ".csv") || strings.HasSuffix(name, ".log") {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	}
	http.ServeFile(w, req, filepath.Join(a.root, id, name))
}
