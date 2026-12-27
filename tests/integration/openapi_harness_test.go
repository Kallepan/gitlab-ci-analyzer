//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
)

const (
	validIntegrationToken = "glpat-integration-ro"
	openAPISpecPath       = "../../testdata/gitlab-openapi.yaml"
)

func init() {
	openapi3filter.RegisterBodyDecoder("text/plain", func(r io.Reader, _ http.Header, _ *openapi3.SchemaRef, _ openapi3filter.EncodingFn) (any, error) {
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		return string(b), nil
	})
}

func loadOpenAPIDoc(t *testing.T) *openapi3.T {
	t.Helper()
	absPath, err := filepath.Abs(openAPISpecPath)
	if err != nil {
		t.Fatal(err)
	}
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile(absPath)
	if err != nil {
		t.Fatalf("load OpenAPI spec %s: %v", absPath, err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("invalid OpenAPI spec %s: %v", absPath, err)
	}
	// Clear absolute servers so relative httptest URLs match cleanly.
	doc.Servers = nil
	return doc
}

type mockGitLabHarness struct {
	server        *httptest.Server
	projectHits   atomic.Int32
	traceHits5001 atomic.Int32
	traceHits5002 atomic.Int32
}

func newContractValidatedMockGitLab(t *testing.T) *mockGitLabHarness {
	t.Helper()
	doc := loadOpenAPIDoc(t)
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		t.Fatalf("build OpenAPI router: %v", err)
	}

	h := &mockGitLabHarness{}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v4/version", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != validIntegrationToken {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "401 Unauthorized"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"version": "19.1.0", "revision": "f0a9c3e2b1d"})
	})

	mux.HandleFunc("GET /api/v4/personal_access_tokens/self", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != validIntegrationToken {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "401 Unauthorized"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":         77,
			"name":       "ci-analyzer-readonly",
			"scopes":     []string{"read_api"},
			"active":     true,
			"expires_at": "2027-06-01",
		})
	})

	mux.HandleFunc("GET /api/v4/user", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"id":       12,
			"username": "dev-user",
			"name":     "Dev User",
		})
	})

	mux.HandleFunc("GET /api/v4/projects", func(w http.ResponseWriter, r *http.Request) {
		h.projectHits.Add(1)
		if r.Header.Get("If-None-Match") == `"projects-etag-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"projects-etag-1"`)
		writeJSON(w, http.StatusOK, []map[string]any{
			{
				"id":                  42,
				"name":                "payments-api",
				"name_with_namespace": "Platform / payments-api",
				"path_with_namespace": "platform/payments-api",
				"default_branch":      "main",
				"web_url":             "https://gitlab.example.com/platform/payments-api",
				"last_activity_at":    "2026-12-24T18:10:00.000Z",
			},
		})
	})

	mux.HandleFunc("GET /api/v4/projects/42/pipelines", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, []map[string]any{
			{
				"id":         1001,
				"iid":        84,
				"project_id": 42,
				"sha":        "abc1234def5678901234567890abcdef12345678",
				"ref":        "main",
				"status":     "success",
				"source":     "push",
				"created_at": "2026-12-24T18:00:00.000Z",
				"updated_at": "2026-12-24T18:02:15.000Z",
				"web_url":    "https://gitlab.example.com/platform/payments-api/-/pipelines/1001",
			},
		})
	})

	mux.HandleFunc("GET /api/v4/projects/42/pipelines/1001/jobs", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, []map[string]any{
			{
				"id":              5001,
				"name":            "unit-tests",
				"stage":           "test",
				"status":          "success",
				"ref":             "main",
				"tag":             false,
				"allow_failure":   false,
				"created_at":      "2026-12-24T18:00:00.000Z",
				"started_at":      "2026-12-24T18:00:04.000Z",
				"finished_at":     "2026-12-24T18:00:44.000Z",
				"duration":        40.0,
				"queued_duration": 4.0,
				"web_url":         "https://gitlab.example.com/platform/payments-api/-/jobs/5001",
				"runner": map[string]any{
					"id":          9,
					"description": "k8s-amd64-runner-01",
					"name":        "gitlab-runner",
				},
			},
			{
				"id":              5002,
				"name":            "erased-job",
				"stage":           "deploy",
				"status":          "success",
				"ref":             "main",
				"tag":             false,
				"allow_failure":   false,
				"created_at":      "2026-12-24T18:00:44.000Z",
				"started_at":      "2026-12-24T18:00:46.000Z",
				"finished_at":     "2026-12-24T18:00:56.000Z",
				"duration":        10.0,
				"queued_duration": 2.0,
				"web_url":         "https://gitlab.example.com/platform/payments-api/-/jobs/5002",
			},
		})
	})

	mux.HandleFunc("GET /api/v4/projects/42/jobs/5001/trace", func(w http.ResponseWriter, _ *http.Request) {
		if h.traceHits5001.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"message": "429 Too Many Requests"})
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(
			"Running with gitlab-runner 19.1.0\n" +
				"section_start:1766599204:prepare_executor\r\x1b[0KPreparing executor\n" +
				"section_end:1766599210:prepare_executor\r\x1b[0K" +
				"section_start:1766599210:get_sources\r\x1b[0KFetching\n" +
				"section_end:1766599214:get_sources\r\x1b[0K" +
				"section_start:1766599214:restore_cache\r\x1b[0KCache\n" +
				"section_end:1766599219:restore_cache\r\x1b[0K" +
				"section_start:1766599219:step_script\r\x1b[0K$ go test ./...\n" +
				"section_end:1766599240:step_script\r\x1b[0K" +
				"section_start:1766599240:archive_cache\r\x1b[0KArchive\n" +
				"section_end:1766599244:archive_cache\r\x1b[0K\n",
		))
	})

	mux.HandleFunc("GET /api/v4/projects/42/jobs/5002/trace", func(w http.ResponseWriter, _ *http.Request) {
		h.traceHits5002.Add(1)
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "404 Not Found"})
	})

	mux.HandleFunc("POST /api/v4/projects/42/ci/lint", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"valid": true,
			"merged_yaml": "stages:\n  - test\nunit:\n  image: golang:1.27-alpine\n  stage: test\n  before_script:\n    - go env\n  script:\n    - go test ./...\n",
			"errors":   []string{},
			"warnings": []string{},
			"includes": []map[string]any{
				{"type": "local", "location": ".gitlab/ci/test.yml"},
			},
		})
	})

	mux.HandleFunc("GET /api/v4/projects/42/repository/files/{file_path}/raw", func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := url.PathUnescape(r.PathValue("file_path"))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		switch decoded {
		case ".gitlab-ci.yml":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("include:\n  - local: .gitlab/ci/test.yml\nstages:\n  - test\nunit:\n  extends: .go-base\n  stage: test\n  before_script: !reference [.go-base, before_script]\n  script:\n    - go test ./...\n"))
		case ".gitlab/ci/test.yml":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(".go-base:\n  image: golang:1.27-alpine\n  before_script:\n    - go env\n"))
		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "404 File Not Found"})
		}
	})

	validator := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqBody, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(reqBody))

		route, pathParams, err := router.FindRoute(r)
		if err != nil {
			t.Errorf("OpenAPI route mismatch for %s %s: %v", r.Method, r.URL.String(), err)
			http.NotFound(w, r)
			return
		}

		reqInput := &openapi3filter.RequestValidationInput{
			Request:    r,
			PathParams: pathParams,
			Route:      route,
			Options: &openapi3filter.Options{
				MultiError: true,
				AuthenticationFunc: func(_ context.Context, input *openapi3filter.AuthenticationInput) error {
					if input.RequestValidationInput.Request.Header.Get("PRIVATE-TOKEN") == "" {
						return io.EOF
					}
					return nil
				},
			},
		}
		if err := openapi3filter.ValidateRequest(r.Context(), reqInput); err != nil {
			t.Errorf("OpenAPI request validation failed for %s %s: %v", r.Method, r.URL.String(), err)
		}

		r.Body = io.NopCloser(bytes.NewReader(reqBody))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)

		respInput := &openapi3filter.ResponseValidationInput{
			RequestValidationInput: reqInput,
			Status:                 rec.Code,
			Header:                 rec.Header(),
			Options: &openapi3filter.Options{
				IncludeResponseStatus: true,
				MultiError:            true,
			},
		}
		respInput.SetBodyBytes(rec.Body.Bytes())
		if err := openapi3filter.ValidateResponse(r.Context(), respInput); err != nil {
			t.Errorf("OpenAPI response validation failed for %s %s (HTTP %d): %v", r.Method, r.URL.String(), rec.Code, err)
		}

		for k, vals := range rec.Header() {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})

	h.server = httptest.NewServer(validator)
	t.Cleanup(h.server.Close)
	return h
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
