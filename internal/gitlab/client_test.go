package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitlab-ci-analyzer/internal/storage"
	"gitlab-ci-analyzer/internal/tlsutil"
)

func TestProbeConnection_SubpathAndScopes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /gitlab/api/v4/version", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "glpat-valid" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"401 Unauthorized"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "19.1.0", "revision": "abc123"})
	})
	mux.HandleFunc("GET /gitlab/api/v4/personal_access_tokens/self", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":       "analyzer-ro",
			"scopes":     []string{"read_api"},
			"expires_at": "2027-06-01",
			"active":     true,
		})
	})
	mux.HandleFunc("GET /gitlab/api/v4/user", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"username": "dev", "name": "Dev User"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := NewClient(Options{BaseURL: srv.URL + "/gitlab/", Token: "glpat-valid"})
	if err != nil {
		t.Fatal(err)
	}
	probe, err := client.ProbeConnection(context.Background())
	if err != nil {
		t.Fatalf("ProbeConnection: %v", err)
	}
	if probe.Version != "19.1.0" || !probe.HasReadAPI || probe.Username != "dev" || len(probe.Warnings) != 0 {
		t.Fatalf("unexpected probe: %+v", probe)
	}

	// Verify 401 message does not leak secret token and mentions read_api/CI_JOB_TOKEN.
	secret := "glpat-bad-secret-value"
	badClient, err := NewClient(Options{BaseURL: srv.URL + "/gitlab", Token: secret})
	if err != nil {
		t.Fatal(err)
	}
	_, err = badClient.ProbeConnection(context.Background())
	if err == nil {
		t.Fatal("expected error for invalid token")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked token: %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || !strings.Contains(apiErr.Message, "CI_JOB_TOKEN") {
		t.Fatalf("unexpected API error: %v", err)
	}
}

func TestProbeConnection_MissingScopeWarningAndFallback(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "19.0.0"})
	})
	mux.HandleFunc("GET /api/v4/personal_access_tokens/self", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") == "no-scope" {
			_ = json.NewEncoder(w).Encode(map[string]any{"scopes": []string{"read_user"}, "active": true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("GET /api/v4/user", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c1, _ := NewClient(Options{BaseURL: srv.URL, Token: "no-scope"})
	p1, err := c1.ProbeConnection(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p1.HasReadAPI || len(p1.Warnings) == 0 {
		t.Fatalf("expected missing read_api warning, got %+v", p1)
	}

	c2, _ := NewClient(Options{BaseURL: srv.URL, Token: "restricted-token"})
	p2, err := c2.ProbeConnection(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p2.Version != "19.0.0" || len(p2.Warnings) == 0 {
		t.Fatalf("expected graceful 404/403 fallback, got %+v", p2)
	}
}

func TestListProjectsAndPipelines_CacheAndETag(t *testing.T) {
	var projectHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/projects", func(w http.ResponseWriter, r *http.Request) {
		projectHits.Add(1)
		if r.Header.Get("If-None-Match") == `"etag-v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"etag-v1"`)
		_ = json.NewEncoder(w).Encode([]Project{{ID: 42, Name: "demo", PathWithNamespace: "team/demo"}})
	})
	mux.HandleFunc("GET /api/v4/projects/42/pipelines", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]Pipeline{{ID: 1001, IID: 12, ProjectID: 42, Ref: "main", Status: "success"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store, err := storage.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now()
	client, err := NewClient(Options{BaseURL: srv.URL, Token: "ok", Store: store})
	if err != nil {
		t.Fatal(err)
	}
	client.now = func() time.Time { return now }

	// First call hits upstream.
	p1, err := client.ListProjects(context.Background(), "", 1, 25)
	if err != nil || len(p1) != 1 || p1[0].ID != 42 {
		t.Fatalf("unexpected projects: %+v err=%v", p1, err)
	}
	// Second call served from SQLite cache.
	p2, err := client.ListProjects(context.Background(), "", 1, 25)
	if err != nil || len(p2) != 1 {
		t.Fatalf("unexpected cached projects: %+v err=%v", p2, err)
	}
	if got := projectHits.Load(); got != 1 {
		t.Fatalf("expected 1 upstream call, got %d", got)
	}

	// Advance past TTL: client sends If-None-Match and handles 304.
	now = now.Add(2 * time.Minute)
	p3, err := client.ListProjects(context.Background(), "", 1, 25)
	if err != nil || len(p3) != 1 || p3[0].PathWithNamespace != "team/demo" {
		t.Fatalf("unexpected revalidated projects: %+v err=%v", p3, err)
	}
	if got := projectHits.Load(); got != 2 {
		t.Fatalf("expected 2 upstream calls (initial + 304), got %d", got)
	}

	pipes, err := client.ListPipelines(context.Background(), 42, "main", 1, 20)
	if err != nil || len(pipes) != 1 || pipes[0].ID != 1001 {
		t.Fatalf("unexpected pipelines: %+v err=%v", pipes, err)
	}
}

func TestClient_CustomTLSCert(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "19.2.0"})
	}))
	defer srv.Close()

	// Write server certificate PEM into temp certs directory.
	certsDir := t.TempDir()
	cert := srv.Certificate()
	pemBytes := pemEncodeCert(cert.Raw)
	if err := os.WriteFile(filepath.Join(certsDir, "gitlab-ca.crt"), pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	tlsCfg, err := tlsutil.LoadTLSConfig(certsDir, false)
	if err != nil {
		t.Fatal(err)
	}

	client, err := NewClient(Options{BaseURL: srv.URL, Token: "ok", TLSConfig: tlsCfg})
	if err != nil {
		t.Fatal(err)
	}
	probe, err := client.ProbeConnection(context.Background())
	if err != nil {
		t.Fatalf("expected custom CA TLS connection to succeed: %v", err)
	}
	if probe.Version != "19.2.0" {
		t.Fatalf("version = %q, want 19.2.0", probe.Version)
	}
}
