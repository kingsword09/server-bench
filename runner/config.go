package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Target struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Network     string `json:"network"`
	HTTPURL     string `json:"httpUrl"`
	HTTPPath    string `json:"httpPath"`
	ReadPath    string `json:"readPath"`
	WritePath   string `json:"writePath"`
	Telemetry   bool   `json:"telemetry"`
	PGHost      string `json:"pgHost"`
	PGPort      int    `json:"pgPort"`
	PGDatabase  string `json:"pgDatabase"`
	PGUser      string `json:"pgUser"`
	PGSSLMode   string `json:"pgSslMode"`
	PasswordEnv string `json:"passwordEnv"`
}

type Profile struct {
	ID           string  `json:"id"`
	Seconds      int     `json:"seconds"`
	Warmup       int     `json:"warmup"`
	RPS          int     `json:"rps"`
	Clients      int     `json:"clients"`
	MaxVUs       int     `json:"maxVUs"`
	P95MS        float64 `json:"p95Ms"`
	ErrorPercent float64 `json:"errorPercent"`
	MinSuccess   float64 `json:"minSuccess"`
	MinTPS       float64 `json:"minTps"`
}

type Config struct {
	Targets      []Target  `json:"targets"`
	Profiles     []Profile `json:"profiles"`
	Rows         int       `json:"rows"`
	WritePercent int       `json:"writePercent"`
	PGSample     float64   `json:"pgSample"`
	HTTPTimeout  int       `json:"httpTimeout"`
}

var (
	slug     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,39}$`)
	envName  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	dbName   = regexp.MustCompile(`^[[:alnum:]_.-]+$`)
	reportID = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}$`)
	scenes   = map[string]string{"http": "Go HTTP", "pg-read": "PostgreSQL 点查", "pg-write": "PostgreSQL 读写", "mixed": "Go + PostgreSQL"}
)

func defaults() Config {
	cfg := Config{Rows: 100000, WritePercent: 20, PGSample: 0.1, HTTPTimeout: 5}
	cfg.Profiles = []Profile{{ID: "smoke", Seconds: 10, Warmup: 2, RPS: 10,
		Clients: 2, MaxVUs: 20, P95MS: 200, ErrorPercent: 1, MinSuccess: 97, MinTPS: 1}}
	for i, rate := range []int{10, 25, 50, 100} {
		cfg.Profiles = append(cfg.Profiles, Profile{
			ID: fmt.Sprint(rate), Seconds: 300, Warmup: 30, RPS: rate,
			Clients: []int{1, 4, 16, 32}[i], MaxVUs: max(20, rate*2),
			P95MS: 200, ErrorPercent: 0.1, MinSuccess: 99,
		})
	}
	cfg.Profiles = append(cfg.Profiles, Profile{ID: "endurance", Seconds: 28800, Warmup: 30, RPS: 25,
		Clients: 4, MaxVUs: 50, P95MS: 200, ErrorPercent: 0.1, MinSuccess: 99})
	return cfg
}

func loadConfig(path string) (Config, error) {
	cfg := defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		cfg.Targets = []Target{}
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	cfg = Config{}
	if err := d.Decode(&cfg); err != nil {
		return cfg, err
	}
	if d.Decode(new(any)) != io.EOF {
		return cfg, errors.New("配置必须包含一个 JSON 对象")
	}
	return cfg, cfg.validate()
}

func (c *Config) validate() error {
	if c.Rows < 1 || c.Rows > 100_000_000 || c.WritePercent < 0 || c.WritePercent > 100 ||
		c.PGSample <= 0 || c.PGSample > 1 || c.HTTPTimeout < 1 || c.HTTPTimeout > 60 {
		return errors.New("数据行数、写入比例、pgbench 采样率或 HTTP 超时超出范围")
	}
	if len(c.Profiles) == 0 {
		return errors.New("至少需要一个负载档位")
	}
	seen := map[string]bool{}
	for _, p := range c.Profiles {
		if !slug.MatchString(p.ID) || seen[p.ID] || p.Seconds < 1 || p.Seconds > 86400 ||
			p.Warmup < 0 || p.Warmup > 3600 || p.RPS < 1 || p.RPS > 100000 ||
			p.MaxVUs < 1 || p.MaxVUs > 10000 || p.Clients < 1 || p.Clients > 1000 ||
			p.P95MS <= 0 || p.ErrorPercent < 0 || p.ErrorPercent > 100 || p.MinSuccess < 0 ||
			p.MinSuccess > 100 || p.MinTPS < 0 {
			return fmt.Errorf("负载档位 %q 无效或重复", p.ID)
		}
		seen[p.ID] = true
	}
	clear(seen)
	for i := range c.Targets {
		t := &c.Targets[i]
		t.HTTPURL = strings.TrimRight(strings.TrimSpace(t.HTTPURL), "/")
		t.PGHost = strings.TrimSpace(t.PGHost)
		if !slug.MatchString(t.ID) || seen[t.ID] || strings.TrimSpace(t.Name) == "" ||
			(t.HTTPURL == "" && t.PGHost == "") {
			return fmt.Errorf("目标 %q 无效或重复", t.ID)
		}
		seen[t.ID] = true
		if t.HTTPURL != "" {
			u, err := url.Parse(t.HTTPURL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
				u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
				return fmt.Errorf("目标 %s 的 HTTP 地址无效", t.ID)
			}
			for _, path := range []string{t.HTTPPath, t.ReadPath, t.WritePath} {
				if path != "" && (!strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\r\n#") || strings.HasPrefix(path, "//")) {
					return fmt.Errorf("目标 %s 的 HTTP 路径无效", t.ID)
				}
			}
		}
		if t.PGHost != "" {
			if strings.ContainsAny(t.PGHost, " ,/=%\t\r\n[]") || t.PGPort < 1 || t.PGPort > 65535 ||
				!dbName.MatchString(t.PGDatabase) || t.PGUser == "" ||
				(t.PasswordEnv != "" && !envName.MatchString(t.PasswordEnv)) {
				return fmt.Errorf("目标 %s 的 PostgreSQL 配置无效", t.ID)
			}
			switch t.PGSSLMode {
			case "disable", "prefer", "require", "verify-ca", "verify-full":
			default:
				return fmt.Errorf("目标 %s 的 PostgreSQL SSL 模式无效", t.ID)
			}
		}
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".server-bench-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, append(data, '\n'))
}

func (t Target) routes() (string, string, string) {
	plain, read, write := t.HTTPPath, t.ReadPath, t.WritePath
	if plain == "" {
		plain = "/http"
	}
	if read == "" {
		read = "/items/{id}"
	}
	if write == "" {
		write = "/items/{id}"
	}
	return plain, read, write
}

func (c Config) findTarget(id string) (Target, error) {
	for _, t := range c.Targets {
		if t.ID == id {
			return t, nil
		}
	}
	return Target{}, fmt.Errorf("未找到目标 %q", id)
}
