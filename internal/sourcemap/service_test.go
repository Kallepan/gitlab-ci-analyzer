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
