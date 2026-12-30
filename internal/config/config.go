package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/SelfScriptKiddies/tweaker/internal/middleware"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Server    ServerConfig    `yaml:"server"`
	Log       LogConfig       `yaml:"log"`
	Auth      AuthConfig      `yaml:"auth"`
	Files     FilesConfig     `yaml:"files"`
	Shells    ShellsConfig    `yaml:"shells"`
	Templates TemplatesConfig `yaml:"templates"`
	Hooks     HooksConfig     `yaml:"hooks"`
}

type ServerConfig struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
}

type LogConfig struct {
	Level string `yaml:"level"`
	Env   string `yaml:"env"`
}

type AuthConfig struct {
	Username     string `yaml:"username"`
	Password     string `yaml:"password"`
	SecretCookie string `yaml:"secret_cookie"`
}

type FilesConfig struct {
	Directory string `yaml:"directory"`
}

type ShellsConfig struct {
	ListenPort int `yaml:"listen_port"`
}

type TemplatesConfig struct {
	File string `yaml:"file"`
}

type HooksConfig struct {
	Enabled         bool     `yaml:"enabled"`
	Domain          string   `yaml:"domain"`
	ManagementHost  string   `yaml:"management_host"`
	PublicIP        string   `yaml:"public_ip"`
	PublicIPv6      string   `yaml:"public_ipv6"`
	NS              []string `yaml:"ns"`
	TLSCert         string   `yaml:"tls_cert"`
	TLSKey          string   `yaml:"tls_key"`
	HTTPAddr        string   `yaml:"http_addr"`
	HTTPSAddr       string   `yaml:"https_addr"`
	DNSAddr         string   `yaml:"dns_addr"`
	SMTPAddr        string   `yaml:"smtp_addr"`
	SMTPSessions    int      `yaml:"smtp_sessions"`
	DBPath          string   `yaml:"db_path"`
	RetentionHours  int      `yaml:"retention_hours"`
	MaxBodyBytes    int64    `yaml:"max_body_bytes"`
	MaxMessageBytes int64    `yaml:"max_message_bytes"`
	MaxStoreBytes   int64    `yaml:"max_store_bytes"`
}

const defaultConfigYAML = `server:
  host: "0.0.0.0"
  port: 8080

log:
  level: "info"          # debug, info, warn, error
  env: "local"           # local, prod

auth:
  username: "admin"
  password: ""           # auto-generated if empty (printed to stdout)
  secret_cookie: ""      # auto-generated if empty

files:
  directory: "./files"   # file storage directory

shells:
  listen_port: 4444      # TCP port for reverse shell connections

templates:
  file: "templates.yaml" # command templates file (created on first run)

hooks:
  enabled: false         # webhook inbox: leases with HTTP, DNS and SMTP capture
  domain: ""             # zone this instance owns, leases are <label>.<domain>
  management_host: ""    # default tweaker.<domain>
  public_ip: ""          # IPv4 answered for leases and shown in the UI
  public_ipv6: ""
  ns: []                 # default ns1.<domain> and ns2.<domain>
  tls_cert: ""           # wildcard certificate for *.<domain>, PEM
  tls_key: ""
  http_addr: ":80"
  https_addr: ":443"
  dns_addr: ":53"
  smtp_addr: ":25"
  smtp_sessions: 64           # concurrent SMTP sessions, the next connection gets 421
  db_path: "./data/hooks.db"
  retention_hours: 168
  max_body_bytes: 1048576    # HTTP request body kept per event
  max_message_bytes: 10485760
  max_store_bytes: 536870912 # encoded event records and bodies
`

func Generate(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	}
	return os.WriteFile(path, []byte(defaultConfigYAML), 0644)
}

func Load(path string) (*Config, error) {
	cfg := &Config{
		Server:    ServerConfig{Host: "0.0.0.0", Port: 8080},
		Log:       LogConfig{Level: "info", Env: "local"},
		Auth:      AuthConfig{Username: "admin"},
		Files:     FilesConfig{Directory: "./files"},
		Shells:    ShellsConfig{ListenPort: 4444},
		Templates: TemplatesConfig{File: "templates.yaml"},
		Hooks: HooksConfig{
			HTTPAddr:        ":80",
			HTTPSAddr:       ":443",
			DNSAddr:         ":53",
			SMTPAddr:        ":25",
			SMTPSessions:    64,
			DBPath:          "./data/hooks.db",
			RetentionHours:  168,
			MaxBodyBytes:    1 << 20,
			MaxMessageBytes: 10 << 20,
			MaxStoreBytes:   512 << 20,
		},
	}

	if path != "" {
		data, err := os.ReadFile(path)
		if err == nil {
			if err := yaml.Unmarshal(data, cfg); err != nil {
				return nil, fmt.Errorf("config parse error: %w", err)
			}
		}
	}

	cfg.normalizeHooks()

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	if cfg.Auth.SecretCookie == "" {
		cookie, err := middleware.GenerateRandomHex(32)
		if err != nil {
			return nil, err
		}
		cfg.Auth.SecretCookie = cookie
	}

	if cfg.Auth.Password == "" {
		password, err := middleware.GenerateRandomHex(16)
		if err != nil {
			return nil, err
		}
		cfg.Auth.Password = password
		fmt.Printf("Generated credentials: %s:%s\n", cfg.Auth.Username, cfg.Auth.Password)
	}

	return cfg, nil
}

func (c *Config) normalizeHooks() {
	h := &c.Hooks
	h.Domain = normalizeDNSName(h.Domain)
	h.ManagementHost = normalizeDNSName(h.ManagementHost)
	for i := range h.NS {
		h.NS[i] = normalizeDNSName(h.NS[i])
	}
	if h.Domain == "" {
		return
	}
	if h.ManagementHost == "" {
		h.ManagementHost = "tweaker." + h.Domain
	}
	if len(h.NS) == 0 {
		h.NS = []string{"ns1." + h.Domain, "ns2." + h.Domain}
	}
}

func normalizeDNSName(s string) string {
	return strings.TrimSuffix(strings.ToLower(s), ".")
}

func (c *Config) Validate() error {
	h := c.Hooks
	if !h.Enabled {
		return nil
	}
	if h.Domain == "" {
		return fmt.Errorf("hooks.domain is required")
	}
	if !validDNSName(h.Domain) {
		return fmt.Errorf("hooks.domain is not a valid DNS name")
	}
	for _, ns := range h.NS {
		if !validDNSName(ns) {
			return fmt.Errorf("hooks.ns entry %q is not a valid DNS name", ns)
		}
	}
	if !managementHostValid(h.ManagementHost, h.Domain) {
		return fmt.Errorf("hooks.management_host must be a single label under hooks.domain")
	}
	if h.PublicIP != "" {
		if ip := net.ParseIP(h.PublicIP); ip == nil || ip.To4() == nil {
			return fmt.Errorf("hooks.public_ip is not an IPv4 address")
		}
	}
	if h.PublicIPv6 != "" {
		if ip := net.ParseIP(h.PublicIPv6); ip == nil || ip.To4() != nil || !strings.Contains(h.PublicIPv6, ":") {
			return fmt.Errorf("hooks.public_ipv6 is not an IPv6 address")
		}
	}
	if (h.TLSCert == "") != (h.TLSKey == "") {
		return fmt.Errorf("hooks.tls_cert and hooks.tls_key must be set together")
	}
	if h.TLSCert != "" && h.HTTPSAddr == "" {
		return fmt.Errorf("hooks.https_addr is required when a certificate is configured")
	}
	if h.HTTPAddr == "" {
		return fmt.Errorf("hooks.http_addr is required")
	}
	for _, addr := range []struct {
		name  string
		value string
	}{
		{"http", h.HTTPAddr},
		{"https", h.HTTPSAddr},
		{"dns", h.DNSAddr},
		{"smtp", h.SMTPAddr},
	} {
		if addr.value == "" && addr.name != "http" {
			continue
		}
		if !validAddr(addr.value) {
			return fmt.Errorf("hooks.%s_addr is not a valid address", addr.name)
		}
	}
	if h.DBPath == "" {
		return fmt.Errorf("hooks.db_path is required")
	}
	absDB, err := filepath.Abs(h.DBPath)
	if err != nil {
		return err
	}
	absFiles, err := filepath.Abs(c.Files.Directory)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(absFiles, absDB); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("hooks.db_path must be outside files.directory")
	}
	if h.RetentionHours < 1 {
		return fmt.Errorf("hooks.retention_hours must be at least 1")
	}
	if h.MaxBodyBytes <= 0 || h.MaxMessageBytes <= 0 || h.MaxStoreBytes <= 0 {
		return fmt.Errorf("hooks.max_body_bytes, hooks.max_message_bytes and hooks.max_store_bytes must be positive")
	}
	if h.SMTPSessions < 1 || h.SMTPSessions > 1024 {
		return fmt.Errorf("hooks.smtp_sessions must be between 1 and 1024")
	}
	return nil
}

func validDNSName(s string) bool {
	if len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 || len(labels) > 127 {
		return false
	}
	for _, label := range labels {
		if !validDNSLabel(label) {
			return false
		}
	}
	return true
}

func managementHostValid(host, domain string) bool {
	suffix := "." + strings.ToLower(domain)
	lower := strings.ToLower(host)
	if !strings.HasSuffix(lower, suffix) {
		return false
	}
	label := lower[:len(lower)-len(suffix)]
	if strings.Contains(label, ".") {
		return false
	}
	return validDNSLabel(label)
}

func validDNSLabel(label string) bool {
	if len(label) < 1 || len(label) > 63 {
		return false
	}
	for i := 0; i < len(label); i++ {
		ch := label[i]
		alnum := ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9'
		if i == 0 || i == len(label)-1 {
			if !alnum {
				return false
			}
		} else if !alnum && ch != '-' {
			return false
		}
	}
	return true
}

func validAddr(s string) bool {
	_, port, err := net.SplitHostPort(s)
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func InitLogger(logCfg LogConfig) (*zap.Logger, error) {
	level := zapcore.InfoLevel
	if err := level.Set(strings.ToLower(logCfg.Level)); err != nil {
		return nil, err
	}

	if strings.ToLower(logCfg.Env) == "prod" {
		cfg := zap.NewProductionConfig()
		cfg.Level = zap.NewAtomicLevelAt(level)
		return cfg.Build()
	}

	encoderConfig := zapcore.EncoderConfig{
		TimeKey:        "T",
		LevelKey:       "L",
		NameKey:        "N",
		CallerKey:      "C",
		FunctionKey:    zapcore.OmitKey,
		MessageKey:     "M",
		StacktraceKey:  "S",
		LineEnding:     zapcore.DefaultLineEnding,
		EncodeLevel:    zapcore.CapitalColorLevelEncoder,
		EncodeTime:     zapcore.TimeEncoderOfLayout("01.01 15:04:05"),
		EncodeDuration: zapcore.SecondsDurationEncoder,
		EncodeCaller:   zapcore.ShortCallerEncoder,
	}

	core := zapcore.NewCore(
		zapcore.NewConsoleEncoder(encoderConfig),
		zapcore.AddSync(os.Stdout),
		zap.NewAtomicLevelAt(level),
	)

	return zap.New(core, zap.AddCaller(), zap.AddStacktrace(zapcore.ErrorLevel)), nil
}
