package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	DefaultAddr           = ":8080"
	DefaultDataDir        = "/data"
	DefaultGitLabURL      = "https://gitlab.com"
	DefaultCustomCertsDir = "/certs"
	DefaultTraceWorkers   = 4
	DefaultLogLevel       = "info"
)

// Config holds runtime configuration loaded from environment variables.
type Config struct {
	Addr                  string
	DataDir               string
	GitLabURL             string
	GitLabToken           string
	CustomCertsDir        string
	TraceWorkers          int
	MasterKey             string
	LogLevel              string
	TLSInsecureSkipVerify bool
}

// Load reads configuration from the process environment.
func Load() (Config, error) {
	return LoadFromEnv(os.Getenv)
}

// LoadFromEnv reads configuration using the supplied lookup function.
func LoadFromEnv(getenv func(string) string) (Config, error) {
	cfg := Config{
		Addr:           defaultString(getenv("ADDR"), DefaultAddr),
		DataDir:        defaultString(getenv("DATA_DIR"), DefaultDataDir),
		CustomCertsDir: defaultString(getenv("CUSTOM_CERTS_DIR"), DefaultCustomCertsDir),
		LogLevel:       defaultString(getenv("LOG_LEVEL"), DefaultLogLevel),
	}

	rawURL := defaultString(getenv("GITLAB_URL"), DefaultGitLabURL)
	normalizedURL, err := NormalizeGitLabURL(rawURL)
	if err != nil {
		return Config{}, fmt.Errorf("invalid GITLAB_URL: %w", err)
	}
	cfg.GitLabURL = normalizedURL

	token, err := readEnvOrFile(getenv("GITLAB_TOKEN"), getenv("GITLAB_TOKEN_FILE"))
	if err != nil {
		return Config{}, fmt.Errorf("load GITLAB_TOKEN: %w", err)
	}
	cfg.GitLabToken = token

	masterKey, err := readEnvOrFile(getenv("ANALYZER_MASTER_KEY"), getenv("ANALYZER_MASTER_KEY_FILE"))
	if err != nil {
		return Config{}, fmt.Errorf("load ANALYZER_MASTER_KEY: %w", err)
	}
	cfg.MasterKey = masterKey

	if rawWorkers := strings.TrimSpace(getenv("TRACE_WORKERS")); rawWorkers != "" {
		w, err := strconv.Atoi(rawWorkers)
		if err != nil || w < 1 || w > 32 {
			return Config{}, fmt.Errorf("invalid TRACE_WORKERS %q: must be an integer between 1 and 32", rawWorkers)
		}
		cfg.TraceWorkers = w
	} else {
		cfg.TraceWorkers = DefaultTraceWorkers
	}

	if rawInsecure := strings.TrimSpace(getenv("GITLAB_TLS_INSECURE")); rawInsecure != "" {
		b, err := strconv.ParseBool(rawInsecure)
		if err != nil {
			return Config{}, fmt.Errorf("invalid GITLAB_TLS_INSECURE %q: %w", rawInsecure, err)
		}
		cfg.TLSInsecureSkipVerify = b
	}

	return cfg, nil
}

// NormalizeGitLabURL validates scheme/host and strips trailing slashes while
// preserving relative URL subpaths (e.g. https://gitlab.corp.internal/gitlab).
func NormalizeGitLabURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("must not be empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("unsupported scheme %q (expected http or https)", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("missing host")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// LogValue implements slog.LogValuer so secrets are never emitted to logs.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("addr", c.Addr),
		slog.String("data_dir", c.DataDir),
		slog.String("gitlab_url", c.GitLabURL),
		slog.String("gitlab_token", redact(c.GitLabToken)),
		slog.String("custom_certs_dir", c.CustomCertsDir),
		slog.Int("trace_workers", c.TraceWorkers),
		slog.String("master_key", redact(c.MasterKey)),
		slog.String("log_level", c.LogLevel),
		slog.Bool("tls_insecure_skip_verify", c.TLSInsecureSkipVerify),
	)
}

func defaultString(val, fallback string) string {
	if trimmed := strings.TrimSpace(val); trimmed != "" {
		return trimmed
	}
	return fallback
}

func readEnvOrFile(directVal, filePath string) (string, error) {
	if path := strings.TrimSpace(filePath); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read file %q: %w", path, err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	return strings.TrimSpace(directVal), nil
}

func redact(secret string) string {
	if secret == "" {
		return ""
	}
	return "[REDACTED]"
}
