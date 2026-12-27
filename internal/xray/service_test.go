package xray

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"gitlab-ci-analyzer/internal/gitlab"
	"gitlab-ci-analyzer/internal/storage"
)

func TestService_WorkerPoolCacheAndMissingTrace(t *testing.T) {
	var (
		traceCalls    atomic.Int32
		activeWorkers atomic.Int32
		maxConcurrent atomic.Int32
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/projects/7/pipelines/99/jobs", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]gitlab.Job{
			{
				ID: 1, Name: "build", Stage: "build", Status: "success",
				CreatedAt: "2026-12-24T10:00:00Z", StartedAt: "2026-12-24T10:00:03Z", FinishedAt: "2026-12-24T10:00:23Z",
				QueuedDuration: 3, Duration: 20,
			},
			{
				ID: 2, Name: "test-a", Stage: "test", Status: "success",
				CreatedAt: "2026-12-24T10:00:23Z", StartedAt: "2026-12-24T10:00:25Z", FinishedAt: "2026-12-24T10:00:45Z",
				QueuedDuration: 2, Duration: 20,
			},
			{
				ID: 3, Name: "test-b", Stage: "test", Status: "success",
				CreatedAt: "2026-12-24T10:00:23Z", StartedAt: "2026-12-24T10:00:24Z", FinishedAt: "2026-12-24T10:00:34Z",
				QueuedDuration: 1, Duration: 10,
			},
			{
				ID: 4, Name: "erased", Stage: "deploy", Status: "success",
				CreatedAt: "2026-12-24T10:00:45Z", StartedAt: "2026-12-24T10:00:46Z", FinishedAt: "2026-12-24T10:00:56Z",
				QueuedDuration: 1, Duration: 10,
			},
			{
				ID: 5, Name: "manual-job", Stage: "deploy", Status: "manual",
				CreatedAt: "2026-12-24T10:00:45Z",
			},
		})
	})

	serveTrace := func(w http.ResponseWriter, body string) {
		cur := activeWorkers.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer activeWorkers.Add(-1)
		traceCalls.Add(1)
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte(body))
	}

	mux.HandleFunc("GET /api/v4/projects/7/jobs/1/trace", func(w http.ResponseWriter, _ *http.Request) {
		serveTrace(w, "section_start:100:prepare_executor\r\x1b[0Ksection_end:104:prepare_executor\r\x1b[0Ksection_start:104:step_script\r\x1b[0Ksection_end:118:step_script\r\x1b[0K\n")
	})
	mux.HandleFunc("GET /api/v4/projects/7/jobs/2/trace", func(w http.ResponseWriter, _ *http.Request) {
		serveTrace(w, "section_start:200:restore_cache\r\x1b[0Ksection_end:205:restore_cache\r\x1b[0Ksection_start:205:step_script\r\x1b[0Ksection_end:219:step_script\r\x1b[0K\n")
	})
	mux.HandleFunc("GET /api/v4/projects/7/jobs/3/trace", func(w http.ResponseWriter, _ *http.Request) {
		serveTrace(w, "section_start:300:step_script\r\x1b[0Ksection_end:309:step_script\r\x1b[0K\n")
	})
	mux.HandleFunc("GET /api/v4/projects/7/jobs/4/trace", func(w http.ResponseWriter, _ *http.Request) {
		traceCalls.Add(1)
		w.WriteHeader(http.StatusNotFound)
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

	svc := NewService(client, store, 2)
	res, err := svc.AnalyzePipeline(context.Background(), 7, 99, false)
	if err != nil {
		t.Fatalf("AnalyzePipeline: %v", err)
	}
	if maxConcurrent.Load() > 2 {
		t.Fatalf("worker pool exceeded bound 2: maxConcurrent=%d", maxConcurrent.Load())
	}
	if res.Summary.TotalJobs != 5 || res.Summary.FetchedJobs != 4 || res.Summary.TraceUnavailableJobs != 1 {
		t.Fatalf("unexpected summary: %+v", res.Summary)
	}
	if traceCalls.Load() != 4 {
		t.Fatalf("expected 4 trace fetches, got %d", traceCalls.Load())
	}
	if res.Summary.WallClockSeconds <= 0 {
		t.Fatalf("expected positive wall-clock duration, got %+v", res.Summary)
	}

	// Second call reuses SQLite cache with zero extra trace requests.
	res2, err := svc.AnalyzePipeline(context.Background(), 7, 99, false)
	if err != nil {
		t.Fatalf("second AnalyzePipeline: %v", err)
	}
	if res2.Summary.CachedJobs != 4 || res2.Summary.FetchedJobs != 0 {
		t.Fatalf("expected 4 cached jobs and 0 fetched, got %+v", res2.Summary)
	}
	if traceCalls.Load() != 4 {
		t.Fatalf("expected no extra trace fetches on cached run, got %d", traceCalls.Load())
	}

	// forceRefresh re-fetches all started traces.
	res3, err := svc.AnalyzePipeline(context.Background(), 7, 99, true)
	if err != nil {
		t.Fatalf("forceRefresh AnalyzePipeline: %v", err)
	}
	if res3.Summary.FetchedJobs != 4 || traceCalls.Load() != 8 {
		t.Fatalf("expected 4 re-fetched traces (total 8), got fetched=%d calls=%d", res3.Summary.FetchedJobs, traceCalls.Load())
	}
}
