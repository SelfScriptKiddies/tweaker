package config

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func validHooks() HooksConfig {
	return HooksConfig{
		Enabled:         true,
		Domain:          "hooks.example.com",
		ManagementHost:  "tweaker.hooks.example.com",
		PublicIP:        "203.0.113.10",
		NS:              []string{"ns1.hooks.example.com", "ns2.hooks.example.com"},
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
	}
}

func TestLoadFillsHooksDefaults(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	want := HooksConfig{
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
	}
	if !reflect.DeepEqual(cfg.Hooks, want) {
		t.Fatalf("Hooks = %+v, want %+v", cfg.Hooks, want)
	}
}

func TestLoadNormalizesHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "hooks:\n  enabled: true\n  domain: Hooks.Example.COM.\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hooks.Domain != "hooks.example.com" {
		t.Errorf("Domain = %q", cfg.Hooks.Domain)
	}
	if cfg.Hooks.ManagementHost != "tweaker.hooks.example.com" {
		t.Errorf("ManagementHost = %q", cfg.Hooks.ManagementHost)
	}
	if !reflect.DeepEqual(cfg.Hooks.NS, []string{"ns1.hooks.example.com", "ns2.hooks.example.com"}) {
		t.Errorf("NS = %v", cfg.Hooks.NS)
	}
}

func TestLoadKeepsDefaultsForEmptyHooks(t *testing.T) {
	for _, body := range []string{"hooks:\n", "hooks: {}\n"} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		os.WriteFile(path, []byte(body), 0o644)
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if cfg.Hooks.Enabled || cfg.Hooks.HTTPAddr != ":80" || cfg.Hooks.RetentionHours != 168 {
			t.Errorf("%q: defaults lost: %+v", body, cfg.Hooks)
		}
	}
}

func TestValidateRejectsBadHooks(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*HooksConfig)
		want string
	}{
		{"enabled without domain", func(h *HooksConfig) { h.Domain = "" }, "hooks.domain is required"},
		{"bad domain", func(h *HooksConfig) { h.Domain = "bad_name.example" }, "not a valid DNS name"},
		{"management host outside zone", func(h *HooksConfig) { h.ManagementHost = "tweaker.example.com" }, "under hooks.domain"},
		{"bad public ip", func(h *HooksConfig) { h.PublicIP = "999.1.1.1" }, "not an IPv4 address"},
		{"bad ipv6", func(h *HooksConfig) { h.PublicIPv6 = "203.0.113.10" }, "not an IPv6 address"},
		{"bad ns", func(h *HooksConfig) { h.NS = []string{"ns 1.example.com"} }, "hooks.ns"},
		{"cert without key", func(h *HooksConfig) { h.TLSCert = "/etc/cert.pem" }, "must be set together"},
		{"https addr with cert", func(h *HooksConfig) { h.TLSCert, h.TLSKey, h.HTTPSAddr = "c", "k", "" }, "hooks.https_addr is required"},
		{"bad addr", func(h *HooksConfig) { h.DNSAddr = ":99999" }, "hooks.dns_addr"},
		{"db inside files", func(h *HooksConfig) { h.DBPath = "files/data/hooks.db" }, "outside files.directory"},
		{"db inside files with dot", func(h *HooksConfig) { h.DBPath = "./files/data/hooks.db" }, "outside files.directory"},
		{"zero retention", func(h *HooksConfig) { h.RetentionHours = 0 }, "hooks.retention_hours"},
		{"zero body limit", func(h *HooksConfig) { h.MaxBodyBytes = 0 }, "hooks.max_body_bytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{Files: FilesConfig{Directory: "files/"}}
			cfg.Hooks = validHooks()
			tc.mut(&cfg.Hooks)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateSMTPSessions(t *testing.T) {
	for _, n := range []int{0, 1025, -1} {
		cfg := &Config{Files: FilesConfig{Directory: "./files"}}
		cfg.Hooks = validHooks()
		cfg.Hooks.SMTPSessions = n
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "hooks.smtp_sessions must be between 1 and 1024") {
			t.Errorf("SMTPSessions %d: Validate() = %v, want range error", n, err)
		}
	}
	for _, n := range []int{1, 1024} {
		cfg := &Config{Files: FilesConfig{Directory: "./files"}}
		cfg.Hooks = validHooks()
		cfg.Hooks.SMTPSessions = n
		if err := cfg.Validate(); err != nil {
			t.Errorf("SMTPSessions %d: Validate() = %v, want nil", n, err)
		}
	}
}

func TestValidateAcceptsValidHooks(t *testing.T) {
	cfg := &Config{Files: FilesConfig{Directory: "./files"}}
	cfg.Hooks = validHooks()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
	if err := (&Config{}).Validate(); err != nil {
		t.Fatalf("disabled hooks: Validate() = %v, want nil", err)
	}
}

func TestGenerateWritesHooksSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := Generate(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "hooks:") || !strings.Contains(string(data), "retention_hours: 168") || !strings.Contains(string(data), "smtp_sessions: 64") {
		t.Fatalf("generated config lacks the hooks section:\n%s", data)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("generated config does not load: %v", err)
	}
}

func TestLoadRejectsInvalidHooksBeforePrinting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("hooks:\n  enabled: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	saved := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	_, loadErr := Load(path)
	w.Close()
	os.Stdout = saved
	out, _ := io.ReadAll(r)

	if loadErr == nil || !strings.Contains(loadErr.Error(), "hooks.domain is required") {
		t.Fatalf("Load() = %v, want hooks.domain is required", loadErr)
	}
	if len(out) != 0 {
		t.Fatalf("Load printed %q for an invalid config", out)
	}
}
