package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"gitlab-ci-analyzer/internal/storage"
)

func TestListPipelineJobs_PaginationAndCache(t *testing.T) {
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/projects/7/pipelines/99/jobs", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("X-Next-Page", "2")
			_ = json.NewEncoder(w).Encode([]Job{{ID: 1, Name: "build", Stage: "build", Status: "success"}})
			return
		}
		_ = json.NewEncoder(w).Encode([]Job{{ID: 2, Name: "test", Stage: "test", Status: "success"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store, err := storage.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	c, err := NewClient(Options{BaseURL: srv.URL, Token: "ok", Store: store})
	if err != nil {
		t.Fatal(err)
	}

	jobs, err := c.ListPipelineJobs(context.Background(), 7, 99, false)
	if err != nil || len(jobs) != 2 || jobs[0].ID != 1 || jobs[1].ID != 2 {
		t.Fatalf("expected 2 paginated jobs, got %+v err=%v", jobs, err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected 2 upstream page requests, got %d", got)
	}

	// Second call hits cache including X-Next-Page metadata.
	cachedJobs, err := c.ListPipelineJobs(context.Background(), 7, 99, false)
	if err != nil || len(cachedJobs) != 2 {
		t.Fatalf("expected 2 cached jobs, got %+v err=%v", cachedJobs, err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected cache hit with 0 extra requests, got total %d", got)
	}
}

func TestStreamJobTrace_RetryAndNotFound(t *testing.T) {
	var attempts atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/projects/7/jobs/11/trace", func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("section_start:100:step_script\r\x1b[0Khello\nsection_end:110:step_script\r\x1b[0K\n"))
	})
	mux.HandleFunc("GET /api/v4/projects/7/jobs/12/trace", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"404 Not found"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, err := NewClient(Options{BaseURL: srv.URL, Token: "ok"})
	if err != nil {
		t.Fatal(err)
	}

	var got string
	err = c.StreamJobTrace(context.Background(), 7, 11, func(r io.Reader) error {
		b, err := io.ReadAll(r)
		got = string(b)
		return err
	})
	if err != nil {
		t.Fatalf("StreamJobTrace retry failed: %v", err)
	}
	if attempts.Load() != 2 || got == "" {
		t.Fatalf("expected 2 attempts and non-empty trace, got attempts=%d len=%d", attempts.Load(), len(got))
	}

	err = c.StreamJobTrace(context.Background(), 7, 12, func(_ io.Reader) error { return nil })
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 APIError, got %v", err)
	}
}
