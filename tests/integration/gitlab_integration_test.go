//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitlab-ci-analyzer/internal/config"
	"gitlab-ci-analyzer/internal/gitlab"
	"gitlab-ci-analyzer/internal/optimizer"
	"gitlab-ci-analyzer/internal/server"
	"gitlab-ci-analyzer/internal/sourcemap"
	"gitlab-ci-analyzer/internal/storage"
	"gitlab-ci-analyzer/internal/xray"
)

func TestOpenAPISpecValid(t *testing.T) {
	_ = loadOpenAPIDoc(t)
}

func TestIntegration_AuthProjectsETagAndXRay(t *testing.T) {
	harness := newContractValidatedMockGitLab(t)

	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	handler := server.NewHandler(server.Options{
		Version: "v0.1.0-integration",
		Config:  config.Config{TraceWorkers: 2},
		Store:   store,
	})

	// 1. Connect via session cookie against OpenAPI-validated GitLab 19.1.0 mock.
	connBody, _ := json.Marshal(map[string]any{
		"gitlabURL": harness.server.URL,
		"token":     validIntegrationToken,
	})
	connReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/connect", bytes.NewReader(connBody))
	connReq.Header.Set("X-Requested-With", "fetch")
	connRec := httptest.NewRecorder()
	handler.ServeHTTP(connRec, connReq)
	if connRec.Code != http.StatusOK {
		t.Fatalf("connect failed: %d %s", connRec.Code, connRec.Body.String())
	}
	cookies := connRec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected session cookies: %+v", cookies)
	}
	sessionCookie := cookies[0]

	// 2. Projects list populates SQLite cache.
	projReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	projReq.AddCookie(sessionCookie)
	projRec := httptest.NewRecorder()
	handler.ServeHTTP(projRec, projReq)
	if projRec.Code != http.StatusOK || !strings.Contains(projRec.Body.String(), "platform/payments-api") {
		t.Fatalf("projects failed: %d %s", projRec.Code, projRec.Body.String())
	}
	if got := harness.projectHits.Load(); got != 1 {
		t.Fatalf("expected 1 upstream project request, got %d", got)
	}

	// Expire cached projects entry to force ETag If-None-Match -> 304 Not Modified.
	if _, err := store.PruneExpiredCache(context.Background(), 1<<62); err != nil {
		t.Fatal(err)
	}
	// Seed expired entry with ETag via direct client call, then verify 304 preserves body.
	glClient, err := gitlab.NewClient(gitlab.Options{BaseURL: harness.server.URL, Token: validIntegrationToken, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := glClient.ListProjects(context.Background(), "", 1, 25); err != nil {
		t.Fatal(err)
	}
	cacheKey := harness.server.URL + "/api/v4/projects?membership=true&order_by=last_activity_at&page=1&per_page=25&simple=true&sort=desc"
	entry, ok, err := store.GetHTTPCache(context.Background(), cacheKey)
	if err != nil || !ok {
		t.Fatalf("expected cached projects row, got ok=%v err=%v", ok, err)
	}
	entry.ExpiresAt = 1
	if err := store.PutHTTPCache(context.Background(), *entry); err != nil {
		t.Fatal(err)
	}
	revalidated, err := glClient.ListProjects(context.Background(), "", 1, 25)
	if err != nil || len(revalidated) != 1 || revalidated[0].ID != 42 {
		t.Fatalf("ETag 304 revalidation failed: %+v err=%v", revalidated, err)
	}

	// 3. Pipelines list.
	pipeReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects/42/pipelines", nil)
	pipeReq.AddCookie(sessionCookie)
	pipeRec := httptest.NewRecorder()
	handler.ServeHTTP(pipeRec, pipeReq)
	if pipeRec.Code != http.StatusOK || !strings.Contains(pipeRec.Body.String(), `"id":1001`) {
		t.Fatalf("pipelines failed: %d %s", pipeRec.Code, pipeRec.Body.String())
	}

	// 4. Pipeline X-Ray handles 429 Retry-After, streaming ANSI sections, and graceful 404.
	xrayReq1 := httptest.NewRequest(http.MethodGet, "/api/v1/projects/42/pipelines/1001/xray", nil)
	xrayReq1.AddCookie(sessionCookie)
	xrayRec1 := httptest.NewRecorder()
	handler.ServeHTTP(xrayRec1, xrayReq1)
	if xrayRec1.Code != http.StatusOK {
		t.Fatalf("xray failed: %d %s", xrayRec1.Code, xrayRec1.Body.String())
	}
	var report xray.PipelineXRay
	if err := json.Unmarshal(xrayRec1.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary.FetchedJobs != 2 || report.Summary.TraceUnavailableJobs != 1 {
		t.Fatalf("unexpected xray summary: %+v", report.Summary)
	}
	if harness.traceHits5001.Load() != 2 {
		t.Fatalf("expected 2 attempts on job 5001 (429 retry + 200 stream), got %d", harness.traceHits5001.Load())
	}
	if harness.traceHits5002.Load() != 1 {
		t.Fatalf("expected 1 attempt on job 5002 (404), got %d", harness.traceHits5002.Load())
	}

	// Second X-Ray call is served purely from SQLite cache with zero extra trace requests.
	xrayReq2 := httptest.NewRequest(http.MethodGet, "/api/v1/projects/42/pipelines/1001/xray", nil)
	xrayReq2.AddCookie(sessionCookie)
	xrayRec2 := httptest.NewRecorder()
	handler.ServeHTTP(xrayRec2, xrayReq2)
	var cachedReport xray.PipelineXRay
	if err := json.Unmarshal(xrayRec2.Body.Bytes(), &cachedReport); err != nil {
		t.Fatal(err)
	}
	if cachedReport.Summary.CachedJobs != 2 || cachedReport.Summary.FetchedJobs != 0 {
		t.Fatalf("expected 2 cached jobs and 0 fetched, got %+v", cachedReport.Summary)
	}
	if harness.traceHits5001.Load() != 2 || harness.traceHits5002.Load() != 1 {
		t.Fatalf("expected no extra trace requests on cached call")
	}
}

func TestIntegration_Milestone3ContractEndpoints(t *testing.T) {
	harness := newContractValidatedMockGitLab(t)

	// Project-scoped CI Lint (GitLab 19.x).
	lintReq, _ := http.NewRequest(
		http.MethodPost,
		harness.server.URL+"/api/v4/projects/42/ci/lint",
		bytes.NewBufferString(`{"dry_run":true,"include_merged_yaml":true,"ref":"main"}`),
	)
	lintReq.Header.Set("PRIVATE-TOKEN", validIntegrationToken)
	lintReq.Header.Set("Content-Type", "application/json")
	lintResp, err := http.DefaultClient.Do(lintReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = lintResp.Body.Close()
	if lintResp.StatusCode != http.StatusOK {
		t.Fatalf("ci/lint status = %d, want 200", lintResp.StatusCode)
	}

	// Raw repository file fetch at pinned commit SHA.
	rawReq, _ := http.NewRequest(
		http.MethodGet,
		harness.server.URL+"/api/v4/projects/42/repository/files/.gitlab-ci.yml/raw?ref=abc1234",
		nil,
	)
	rawReq.Header.Set("PRIVATE-TOKEN", validIntegrationToken)
	rawResp, err := http.DefaultClient.Do(rawReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = rawResp.Body.Close()
	if rawResp.StatusCode != http.StatusOK {
		t.Fatalf("repository raw file status = %d, want 200", rawResp.StatusCode)
	}
}

func TestIntegration_ConfigSourceMapping(t *testing.T) {
	harness := newContractValidatedMockGitLab(t)

	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	handler := server.NewHandler(server.Options{
		Version: "v0.1.0-integration",
		Store:   store,
	})

	connBody, _ := json.Marshal(map[string]any{
		"gitlabURL": harness.server.URL,
		"token":     validIntegrationToken,
	})
	connReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/connect", bytes.NewReader(connBody))
	connReq.Header.Set("X-Requested-With", "fetch")
	connRec := httptest.NewRecorder()
	handler.ServeHTTP(connRec, connReq)
	if connRec.Code != http.StatusOK {
		t.Fatalf("connect failed: %d %s", connRec.Code, connRec.Body.String())
	}
	sessionCookie := connRec.Result().Cookies()[0]

	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/projects/42/sourcemap?ref=main&sha=abc1234", nil)
	req1.AddCookie(sessionCookie)
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("sourcemap failed: %d %s", rec1.Code, rec1.Body.String())
	}
	var rep1 sourcemap.SourceMapReport
	if err := json.Unmarshal(rec1.Body.Bytes(), &rep1); err != nil {
		t.Fatal(err)
	}
	if !rep1.Valid || len(rep1.Files) != 2 {
		t.Fatalf("unexpected sourcemap report: valid=%v files=%d", rep1.Valid, len(rep1.Files))
	}

	// Verify extends & !reference trace back to .gitlab/ci/test.yml.
	var foundExtends, foundRef bool
	for _, j := range rep1.Jobs {
		if j.JobName != "unit" {
			continue
		}
		for _, k := range j.Keys {
			if k.Key == "image" && k.Origin.File == ".gitlab/ci/test.yml" && k.Origin.Kind == sourcemap.KindExtended {
				foundExtends = true
			}
			if k.Key == "before_script" && k.Origin.File == ".gitlab/ci/test.yml" && k.Origin.Kind == sourcemap.KindReferenced {
				foundRef = true
			}
		}
	}
	if !foundExtends || !foundRef {
		t.Fatalf("expected extends and !reference provenance, foundExtends=%v foundRef=%v jobs=%+v", foundExtends, foundRef, rep1.Jobs)
	}

	// Second call hits immutable SQLite cache.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/projects/42/sourcemap?ref=main&sha=abc1234", nil)
	req2.AddCookie(sessionCookie)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	var rep2 sourcemap.SourceMapReport
	if err := json.Unmarshal(rec2.Body.Bytes(), &rep2); err != nil {
		t.Fatal(err)
	}
	if !rep2.FromCache {
		t.Fatalf("expected cached sourcemap report on second call")
	}
}

func TestIntegration_Optimization(t *testing.T) {
	harness := newContractValidatedMockGitLab(t)

	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	handler := server.NewHandler(server.Options{
		Version: "v0.1.0-integration",
		Config:  config.Config{TraceWorkers: 2},
		Store:   store,
	})

	connBody, _ := json.Marshal(map[string]any{
		"gitlabURL": harness.server.URL,
		"token":     validIntegrationToken,
	})
	connReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/connect", bytes.NewReader(connBody))
	connReq.Header.Set("X-Requested-With", "fetch")
	connRec := httptest.NewRecorder()
	handler.ServeHTTP(connRec, connReq)
	if connRec.Code != http.StatusOK {
		t.Fatalf("connect failed: %d %s", connRec.Code, connRec.Body.String())
	}
	sessionCookie := connRec.Result().Cookies()[0]

	optReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects/42/optimize?ref=main&sha=abc1234&pipeline_id=1001", nil)
	optReq.AddCookie(sessionCookie)
	optRec := httptest.NewRecorder()
	handler.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusOK {
		t.Fatalf("optimize failed: %d %s", optRec.Code, optRec.Body.String())
	}
	var optRep optimizer.OptimizationReport
	if err := json.Unmarshal(optRec.Body.Bytes(), &optRep); err != nil {
		t.Fatal(err)
	}
	if !optRep.DeterministicOnly || optRep.AdvisorEnabled {
		t.Fatalf("expected deterministic-only report with advisor disabled, got %+v", optRep)
	}
	if optRep.PipelineID != 1001 {
		t.Fatalf("expected pipelineID 1001, got %d", optRep.PipelineID)
	}
}
