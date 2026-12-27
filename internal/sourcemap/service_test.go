package sourcemap

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"gitlab-ci-analyzer/internal/gitlab"
	"gitlab-ci-analyzer/internal/storage"
)

func TestService_AnalyzeAndCache(t *testing.T) {
	var rawHits, lintHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/projects/42/repository/files/{file_path}/raw", func(w http.ResponseWriter, r *http.Request) {
		rawHits.Add(1)
		decoded, _ := url.PathUnescape(r.PathValue("file_path"))
		w.Header().Set("Content-Type", "text/plain")
		switch decoded {
		case ".gitlab-ci.yml":
			_, _ = w.Write([]byte("include:\n  - local: .gitlab/ci/test.yml\n  - template: Auto-DevOps.gitlab-ci.yml\nstages:\n  - test\n"))
		case ".gitlab/ci/test.yml":
			_, _ = w.Write([]byte("unit:\n  stage: test\n  script:\n    - go test ./...\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mux.HandleFunc("POST /api/v4/projects/42/ci/lint", func(w http.ResponseWriter, _ *http.Request) {
		lintHits.Add(1)
		_ = json.NewEncoder(w).Encode(gitlab.CILintResult{
			Valid:      true,
			MergedYAML: "stages:\n  - test\nunit:\n  stage: test\n  script:\n    - go test ./...\n",
			Includes:   []gitlab.CILintInclude{{Type: "local", Location: ".gitlab/ci/test.yml"}},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store, err := storage.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	client, err := gitlab.NewClient(gitlab.Options{BaseURL: srv.URL, Token: "ok", Store: store})
	if err != nil {
		t.Fatal(err)
	}

	svc := NewService(client, store)
	rep1, err := svc.Analyze(context.Background(), 42, "main", "abc1234", ".gitlab-ci.yml", false)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if !rep1.Valid || len(rep1.Files) != 2 || len(rep1.Includes) != 2 {
		t.Fatalf("unexpected report: valid=%v files=%d includes=%d", rep1.Valid, len(rep1.Files), len(rep1.Includes))
	}
	if !rep1.Includes[0].Resolved || rep1.Includes[1].Resolved {
		t.Fatalf("unexpected include resolution flags: %+v", rep1.Includes)
	}
	if rawHits.Load() != 2 || lintHits.Load() != 1 {
		t.Fatalf("expected 2 raw hits and 1 lint hit, got raw=%d lint=%d", rawHits.Load(), lintHits.Load())
	}

	// Second call hits immutable SQLite cache with zero extra API requests.
	rep2, err := svc.Analyze(context.Background(), 42, "main", "abc1234", ".gitlab-ci.yml", false)
	if err != nil {
		t.Fatalf("cached Analyze: %v", err)
	}
	if !rep2.FromCache || rawHits.Load() != 2 || lintHits.Load() != 1 {
		t.Fatalf("expected cached report with no extra hits, fromCache=%v raw=%d lint=%d", rep2.FromCache, rawHits.Load(), lintHits.Load())
	}
}

func TestService_AnalyzeCatalogComponentAndAirGapGuard(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/projects/42/repository/files/{file_path}/raw", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(`include:
  - component: $CI_SERVER_FQDN/org/ci/components/go-build@~latest
    inputs:
      job_prefix: svc
  - component: gitlab.other.example/foo/bar/baz@1.0.0
stages:
  - build
`))
	})
	mux.HandleFunc("GET /api/v4/projects/{proj}/releases", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]string{{"tag_name": "3.0.0"}})
	})
	mux.HandleFunc("GET /api/v4/projects/{proj}/repository/files/{file_path}/raw", func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := url.PathUnescape(r.PathValue("file_path"))
		if decoded == "templates/go-build/template.yml" && r.URL.Query().Get("ref") == "3.0.0" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("spec:\n  inputs:\n    job_prefix:\n      default: app\n---\n$[[ inputs.job_prefix ]]:build:\n  stage: build\n  script:\n    - go build ./...\n"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("POST /api/v4/projects/42/ci/lint", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(gitlab.CILintResult{
			Valid:      true,
			MergedYAML: "stages:\n  - build\nsvc:build:\n  stage: build\n  script:\n    - go build ./...\n",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store, err := storage.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	client, err := gitlab.NewClient(gitlab.Options{BaseURL: srv.URL, Token: "ok", Store: store})
	if err != nil {
		t.Fatal(err)
	}

	svc := NewService(client, store)
	rep, err := svc.Analyze(context.Background(), 42, "main", "abc1234", ".gitlab-ci.yml", false)
	if err != nil {
		t.Fatalf("Analyze catalog component: %v", err)
	}
	if len(rep.Includes) != 2 {
		t.Fatalf("expected 2 includes, got %+v", rep.Includes)
	}
	if !rep.Includes[0].Resolved || rep.Includes[0].Ref != "3.0.0" || rep.Includes[0].File != "templates/go-build/template.yml" {
		t.Fatalf("expected resolved catalog component, got %+v", rep.Includes[0])
	}
	if rep.Includes[1].Resolved || rep.Includes[1].Error == "" {
		t.Fatalf("expected foreign-host component to remain unresolved (air-gap guard), got %+v", rep.Includes[1])
	}

	foundSvcBuild := false
	for _, j := range rep.Jobs {
		if j.JobName == "svc:build" && j.DefinedAt.File == "templates/go-build/template.yml" && j.DefinedAt.Project == "org/ci/components" {
			foundSvcBuild = true
		}
	}
	if !foundSvcBuild {
		t.Fatalf("expected svc:build mapped to templates/go-build/template.yml, got %+v", rep.Jobs)
	}
}
