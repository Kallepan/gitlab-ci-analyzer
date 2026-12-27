package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"gitlab-ci-analyzer/internal/storage"
)

func TestLintProjectCI_AndRawFileCache(t *testing.T) {
	var lintHits, fileHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v4/projects/42/ci/lint", func(w http.ResponseWriter, r *http.Request) {
		lintHits.Add(1)
		var req CILintRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !req.IncludeMergedYAML {
			t.Errorf("expected include_merged_yaml=true")
		}
		_ = json.NewEncoder(w).Encode(CILintResult{
			Valid:      true,
			MergedYAML: "stages:\n  - test\n",
			Includes:   []CILintInclude{{Type: "local", Location: ".gitlab/ci/test.yml"}},
		})
	})
	mux.HandleFunc("GET /api/v4/projects/42/repository/files/{file_path}/raw", func(w http.ResponseWriter, r *http.Request) {
		fileHits.Add(1)
		if !strings.Contains(r.URL.RawPath, "%2F") && strings.Contains(r.PathValue("file_path"), "/") {
			t.Errorf("expected URL-escaped path separator in RawPath, got %q", r.URL.RawPath)
		}
		if r.URL.Query().Get("ref") != "abc1234" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("unit:\n  script: [go test ./...]\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store, err := storage.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	client, err := NewClient(Options{BaseURL: srv.URL, Token: "ok", Store: store})
	if err != nil {
		t.Fatal(err)
	}

	req := CILintRequest{Content: "stages: [test]", IncludeMergedYAML: true, Ref: "main"}
	res1, cached1, err := client.LintProjectCI(context.Background(), 42, req, "abc1234", false)
	if err != nil || cached1 || !res1.Valid {
		t.Fatalf("first LintProjectCI: res=%+v cached=%v err=%v", res1, cached1, err)
	}
	res2, cached2, err := client.LintProjectCI(context.Background(), 42, req, "abc1234", false)
	if err != nil || !cached2 || !res2.Valid || lintHits.Load() != 1 {
		t.Fatalf("expected cached second lint call, cached=%v hits=%d err=%v", cached2, lintHits.Load(), err)
	}

	raw1, fCached1, err := client.GetRawRepositoryFile(context.Background(), 42, "/.gitlab/ci/test.yml", "abc1234", "abc1234", false)
	if err != nil || fCached1 || !strings.Contains(string(raw1), "go test") {
		t.Fatalf("first GetRawRepositoryFile: cached=%v raw=%q err=%v", fCached1, string(raw1), err)
	}
	raw2, fCached2, err := client.GetRawRepositoryFile(context.Background(), 42, ".gitlab/ci/test.yml", "abc1234", "abc1234", false)
	if err != nil || !fCached2 || string(raw2) != string(raw1) || fileHits.Load() != 1 {
		t.Fatalf("expected cached second raw file call, cached=%v hits=%d err=%v", fCached2, fileHits.Load(), err)
	}
}

func TestResolveComponentRef_AndGetComponentTemplate(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/projects/{proj}/releases", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]string{{"tag_name": "2.4.0"}})
	})
	mux.HandleFunc("GET /api/v4/projects/{proj}/repository/tags", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]string{
			{"name": "1.2.0"},
			{"name": "1.10.3"},
			{"name": "1.4.1"},
		})
	})
	mux.HandleFunc("GET /api/v4/projects/{proj}/repository/files/{file_path}/raw", func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := url.PathUnescape(r.PathValue("file_path"))
		if decoded == "templates/go-build/template.yml" && r.URL.Query().Get("ref") == "2.4.0" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("spec:\n  inputs:\n    job_prefix:\n      default: go\n---\n$[[ inputs.job_prefix ]]:build:\n  script: [go build]\n"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := NewClient(Options{BaseURL: srv.URL, Token: "ok"})
	if err != nil {
		t.Fatal(err)
	}

	latest, err := client.ResolveComponentRef(context.Background(), "org/ci/components", "~latest")
	if err != nil || latest != "2.4.0" {
		t.Fatalf("ResolveComponentRef(~latest) = (%q, %v), want 2.4.0", latest, err)
	}
	partial, err := client.ResolveComponentRef(context.Background(), "org/ci/components", "1")
	if err != nil || partial != "1.10.3" {
		t.Fatalf("ResolveComponentRef(1) = (%q, %v), want 1.10.3", partial, err)
	}

	filePath, body, err := client.GetComponentTemplate(context.Background(), "org/ci/components", "go-build", latest)
	if err != nil || filePath != "templates/go-build/template.yml" || !strings.Contains(string(body), "go build") {
		t.Fatalf("GetComponentTemplate fallback failed: path=%q err=%v body=%q", filePath, err, string(body))
	}
}
