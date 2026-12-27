package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"gitlab-ci-analyzer/internal/auth"
	"gitlab-ci-analyzer/internal/config"
	"gitlab-ci-analyzer/internal/gitlab"
	"gitlab-ci-analyzer/internal/storage"
	"gitlab-ci-analyzer/internal/xray"
)

func newMockGitLabServer(t *testing.T, expectedToken string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/version", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"401 Unauthorized"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "19.1.0"})
	})
	mux.HandleFunc("GET /api/v4/personal_access_tokens/self", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "dev-ro", "scopes": []string{"read_api"}, "active": true})
	})
	mux.HandleFunc("GET /api/v4/user", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"username": "alice", "name": "Alice"})
	})
	mux.HandleFunc("GET /api/v4/projects", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode([]gitlab.Project{{ID: 7, Name: "api", PathWithNamespace: "org/api"}})
	})
	mux.HandleFunc("GET /api/v4/projects/7/pipelines", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode([]gitlab.Pipeline{{ID: 99, IID: 3, ProjectID: 7, Ref: "main", Status: "success"}})
	})
	mux.HandleFunc("GET /api/v4/projects/7/pipelines/99/jobs", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode([]gitlab.Job{
			{
				ID: 501, Name: "build", Stage: "build", Status: "success",
				CreatedAt: "2026-12-24T10:00:00Z", StartedAt: "2026-12-24T10:00:02Z", FinishedAt: "2026-12-24T10:00:22Z",
				QueuedDuration: 2, Duration: 20,
				Runner: &gitlab.RunnerSummary{Description: "docker-runner-01"},
			},
		})
	})
	mux.HandleFunc("GET /api/v4/projects/7/jobs/501/trace", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(
			"section_start:100:prepare_executor\r\x1b[0Ksection_end:104:prepare_executor\r\x1b[0K" +
				"section_start:104:restore_cache\r\x1b[0Ksection_end:107:restore_cache\r\x1b[0K" +
				"section_start:107:step_script\r\x1b[0Ksection_end:119:step_script\r\x1b[0K\n",
		))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestHealthzAndSecurityHeaders(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	h := NewHandler(Options{
		Version: "v0.1.0",
		Config:  config.Config{},
		Store:   store,
	})

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("unexpected CSP header: %q", csp)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing nosniff header")
	}
	if !strings.Contains(rec.Body.String(), `"version":"v0.1.0"`) {
		t.Errorf("unexpected body: %s", rec.Body.String())
	}
}

func TestCapabilitiesDoesNotLeakToken(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	secret := "glpat-must-never-leak"
	h := NewHandler(Options{
		Version: "v0.1.0",
		Config: config.Config{
			GitLabURL:   "https://gitlab.example.com",
			GitLabToken: secret,
		},
		Store: store,
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("response leaked token: %s", rec.Body.String())
	}

	var got capabilitiesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.GitLabConfigured || !got.ZeroTelemetry || !got.AirGapSafe {
		t.Errorf("unexpected capability flags: %+v", got)
	}
	if got.PersistenceMode != "sqlite" {
		t.Errorf("persistenceMode = %q, want sqlite", got.PersistenceMode)
	}
	if got.AuthSource != auth.SourceEnv {
		t.Errorf("authSource = %q, want env", got.AuthSource)
	}
}

func TestAuthConnectProjectsPipelinesAndEncryptedProfiles(t *testing.T) {
	const token = "glpat-test-ro-token"
	mockGL := newMockGitLabServer(t, token)

	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	h := NewHandler(Options{
		Version: "v0.1.0",
		Store:   store,
	})

	// CSRF guard rejects mutating POST without X-Requested-With: fetch.
	badCSRF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/connect", bytes.NewBufferString(`{}`))
	badCSRFRec := httptest.NewRecorder()
	h.ServeHTTP(badCSRFRec, badCSRF)
	if badCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing CSRF header, got %d", badCSRFRec.Code)
	}

	// Connect with opt-in encrypted SQLite profile.
	body, _ := json.Marshal(connectRequest{
		GitLabURL:        mockGL.URL,
		Token:            token,
		PersistEncrypted: true,
		ProfileName:      "Local Mock",
		Passphrase:       "strong-pass",
	})
	connReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/connect", bytes.NewReader(body))
	connReq.Header.Set("X-Requested-With", "fetch")
	connRec := httptest.NewRecorder()
	h.ServeHTTP(connRec, connReq)
	if connRec.Code != http.StatusOK {
		t.Fatalf("connect failed: %d %s", connRec.Code, connRec.Body.String())
	}
	if strings.Contains(connRec.Body.String(), token) {
		t.Fatalf("connect response leaked token")
	}

	cookies := connRec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected session cookies: %+v", cookies)
	}
	sessionCookie := cookies[0]

	// List projects using session cookie.
	projReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	projReq.AddCookie(sessionCookie)
	projRec := httptest.NewRecorder()
	h.ServeHTTP(projRec, projReq)
	if projRec.Code != http.StatusOK || !strings.Contains(projRec.Body.String(), "org/api") {
		t.Fatalf("projects failed: %d %s", projRec.Code, projRec.Body.String())
	}

	// List pipelines for project 7.
	pipeReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects/7/pipelines", nil)
	pipeReq.AddCookie(sessionCookie)
	pipeRec := httptest.NewRecorder()
	h.ServeHTTP(pipeRec, pipeReq)
	if pipeRec.Code != http.StatusOK || !strings.Contains(pipeRec.Body.String(), `"id":99`) {
		t.Fatalf("pipelines failed: %d %s", pipeRec.Code, pipeRec.Body.String())
	}

	// Pipeline X-Ray streams trace on first request and caches in SQLite.
	xrayReq1 := httptest.NewRequest(http.MethodGet, "/api/v1/projects/7/pipelines/99/xray", nil)
	xrayReq1.AddCookie(sessionCookie)
	xrayRec1 := httptest.NewRecorder()
	h.ServeHTTP(xrayRec1, xrayReq1)
	if xrayRec1.Code != http.StatusOK {
		t.Fatalf("xray failed: %d %s", xrayRec1.Code, xrayRec1.Body.String())
	}
	var report1 xray.PipelineXRay
	if err := json.Unmarshal(xrayRec1.Body.Bytes(), &report1); err != nil {
		t.Fatal(err)
	}
	if report1.Summary.FetchedJobs != 1 || report1.Summary.CachedJobs != 0 || len(report1.Jobs) != 1 {
		t.Fatalf("unexpected first xray report: %+v", report1.Summary)
	}
	if report1.Jobs[0].QueueSeconds != 2 || len(report1.Jobs[0].Sections) != 3 {
		t.Fatalf("unexpected job breakdown: %+v", report1.Jobs[0])
	}

	xrayReq2 := httptest.NewRequest(http.MethodGet, "/api/v1/projects/7/pipelines/99/xray", nil)
	xrayReq2.AddCookie(sessionCookie)
	xrayRec2 := httptest.NewRecorder()
	h.ServeHTTP(xrayRec2, xrayReq2)
	var report2 xray.PipelineXRay
	if err := json.Unmarshal(xrayRec2.Body.Bytes(), &report2); err != nil {
		t.Fatal(err)
	}
	if report2.Summary.CachedJobs != 1 || !report2.Jobs[0].FromCache {
		t.Fatalf("expected cached second xray report, got %+v", report2.Summary)
	}

	// Disconnect clears session.
	discReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/disconnect", nil)
	discReq.Header.Set("X-Requested-With", "fetch")
	discReq.AddCookie(sessionCookie)
	discRec := httptest.NewRecorder()
	h.ServeHTTP(discRec, discReq)
	if discRec.Code != http.StatusOK {
		t.Fatalf("disconnect failed: %d", discRec.Code)
	}

	// Subsequent project call returns 401.
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	unauthReq.AddCookie(sessionCookie)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after disconnect, got %d", unauthRec.Code)
	}

	// List saved encrypted profiles.
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/profiles", nil)
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, listReq)
	var listResp struct {
		Profiles []storage.ProfileMetadata `json:"profiles"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || len(listResp.Profiles) != 1 {
		t.Fatalf("expected 1 saved profile, got %s err=%v", listRec.Body.String(), err)
	}
	pid := listResp.Profiles[0].ID

	// Unlock with wrong passphrase returns 401.
	badUnlock := httptest.NewRequest(http.MethodPost, "/api/v1/auth/profiles/"+pid+"/unlock", bytes.NewBufferString(`{"passphrase":"wrong"}`))
	badUnlock.Header.Set("X-Requested-With", "fetch")
	badUnlockRec := httptest.NewRecorder()
	h.ServeHTTP(badUnlockRec, badUnlock)
	if badUnlockRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong passphrase, got %d", badUnlockRec.Code)
	}

	// Unlock with right passphrase succeeds.
	okUnlock := httptest.NewRequest(http.MethodPost, "/api/v1/auth/profiles/"+pid+"/unlock", bytes.NewBufferString(`{"passphrase":"strong-pass"}`))
	okUnlock.Header.Set("X-Requested-With", "fetch")
	okUnlockRec := httptest.NewRecorder()
	h.ServeHTTP(okUnlockRec, okUnlock)
	if okUnlockRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for right passphrase, got %d %s", okUnlockRec.Code, okUnlockRec.Body.String())
	}

	// Delete profile succeeds.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/profiles/"+pid, nil)
	delReq.Header.Set("X-Requested-With", "fetch")
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for profile delete, got %d", delRec.Code)
	}
}

func TestSPAFallbackAndMissingAPIRoute(t *testing.T) {
	assets := fstest.MapFS{
		"index.html": {Data: []byte("<html><body>dashboard</body></html>")},
		"app.js":     {Data: []byte("console.log('ok');")},
	}
	h := NewHandler(Options{Version: "dev", Assets: assets})

	req := httptest.NewRequest(http.MethodGet, "/pipelines/42", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dashboard") {
		t.Fatalf("expected SPA index fallback, got %d %q", rec.Code, rec.Body.String())
	}

	apiReq := httptest.NewRequest(http.MethodGet, "/api/v1/nonexistent", nil)
	apiRec := httptest.NewRecorder()
	h.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown API path, got %d", apiRec.Code)
	}
}
