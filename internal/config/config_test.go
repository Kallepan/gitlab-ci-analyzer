package config

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFromEnv_Defaults(t *testing.T) {
	cfg, err := LoadFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Addr != DefaultAddr {
		t.Errorf("Addr = %q, want %q", cfg.Addr, DefaultAddr)
	}
	if cfg.DataDir != DefaultDataDir {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, DefaultDataDir)
	}
	if cfg.GitLabURL != DefaultGitLabURL {
		t.Errorf("GitLabURL = %q, want %q", cfg.GitLabURL, DefaultGitLabURL)
	}
	if cfg.TraceWorkers != DefaultTraceWorkers {
		t.Errorf("TraceWorkers = %d, want %d", cfg.TraceWorkers, DefaultTraceWorkers)
	}
	if cfg.GitLabToken != "" {
		t.Errorf("expected empty secrets by default")
	}
}

func TestLoadFromEnv_SubpathAndFileOverrides(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	masterFile := filepath.Join(dir, "master")
	if err := os.WriteFile(tokenFile, []byte("glpat-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(masterFile, []byte("master-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"GITLAB_URL":               "https://gitlab.corp.internal/gitlab///",
		"GITLAB_TOKEN":             "glpat-ignored-when-file-set",
		"GITLAB_TOKEN_FILE":        tokenFile,
		"ANALYZER_MASTER_KEY_FILE": masterFile,
		"TRACE_WORKERS":            "6",
	}

	cfg, err := LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.GitLabURL != "https://gitlab.corp.internal/gitlab" {
		t.Errorf("GitLabURL = %q, want subpath preserved without trailing slash", cfg.GitLabURL)
	}
	if cfg.GitLabToken != "glpat-from-file" {
		t.Errorf("GitLabToken = %q, want glpat-from-file", cfg.GitLabToken)
	}
	if cfg.MasterKey != "master-from-file" {
		t.Errorf("MasterKey = %q, want master-from-file", cfg.MasterKey)
	}
	if cfg.TraceWorkers != 6 {
		t.Errorf("TraceWorkers = %d, want 6", cfg.TraceWorkers)
	}
}

func TestLoadFromEnv_InvalidValues(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{name: "bad scheme", env: map[string]string{"GITLAB_URL": "ftp://gitlab.example"}},
		{name: "missing host", env: map[string]string{"GITLAB_URL": "https://"}},
		{name: "workers zero", env: map[string]string{"TRACE_WORKERS": "0"}},
		{name: "workers too high", env: map[string]string{"TRACE_WORKERS": "99"}},
		{name: "workers non-int", env: map[string]string{"TRACE_WORKERS": "abc"}},
		{name: "bad tls flag", env: map[string]string{"GITLAB_TLS_INSECURE": "maybe"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadFromEnv(func(k string) string { return tc.env[k] }); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestConfig_LogRedaction(t *testing.T) {
	cfg := Config{
		Addr:        ":8080",
		GitLabURL:   "https://gitlab.com",
		GitLabToken: "glpat-super-secret",
		MasterKey:   "super-master-key",
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("loaded config", "config", cfg)

	out := buf.String()
	if strings.Contains(out, "glpat-super-secret") {
		t.Errorf("log output leaked GitLabToken: %s", out)
	}
	if strings.Contains(out, "super-master-key") {
		t.Errorf("log output leaked MasterKey: %s", out)
	}
	if strings.Count(out, "[REDACTED]") != 2 {
		t.Errorf("expected two [REDACTED] markers in %s", out)
	}
}
