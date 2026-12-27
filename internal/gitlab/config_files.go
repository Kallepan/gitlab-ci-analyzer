package gitlab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// CILintRequest matches GitLab's project-scoped POST /api/v4/projects/:id/ci/lint payload.
type CILintRequest struct {
	Content           string `json:"content,omitempty"`
	DryRun            bool   `json:"dry_run,omitempty"`
	IncludeMergedYAML bool   `json:"include_merged_yaml"`
	Ref               string `json:"ref,omitempty"`
	ContentRef        string `json:"content_ref,omitempty"`
}

// CILintInclude describes an include entry reported by GitLab's CI Lint API.
type CILintInclude struct {
	Type     string         `json:"type"`
	Location string         `json:"location"`
	Blob     string         `json:"blob,omitempty"`
	Raw      string         `json:"raw,omitempty"`
	Extra    map[string]any `json:"extra,omitempty"`
}

// CILintResult holds the response from POST /api/v4/projects/:id/ci/lint.
type CILintResult struct {
	Valid      bool            `json:"valid"`
	MergedYAML string          `json:"merged_yaml,omitempty"`
	Errors     []string        `json:"errors"`
	Warnings   []string        `json:"warnings"`
	Includes   []CILintInclude `json:"includes,omitempty"`
}

// LintProjectCI calls the project-scoped CI Lint endpoint (GitLab.com & self-hosted through 19.x).
// Never calls the removed global /api/v4/ci/lint endpoint (ADR-0004).
func (c *Client) LintProjectCI(
	ctx context.Context,
	projectID int64,
	reqPayload CILintRequest,
	commitSHA string,
	bypassCache bool,
) (*CILintResult, bool, error) {
	if projectID <= 0 {
		return nil, false, errors.New("project ID must be positive")
	}

	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, false, fmt.Errorf("marshal ci lint request: %w", err)
	}
	hashBytes := sha256.Sum256(bodyBytes)
	configHash := hex.EncodeToString(hashBytes[:])
	refName := strings.TrimSpace(reqPayload.Ref)
	sha := strings.TrimSpace(commitSHA)

	if c.store != nil && !bypassCache && sha != "" {
		cached, ok, cacheErr := c.store.GetCILint(ctx, projectID, sha, refName, configHash)
		if cacheErr == nil && ok {
			var res CILintResult
			if err := json.Unmarshal(cached, &res); err == nil {
				normalizeLintResult(&res)
				return &res, true, nil
			}
		}
	}

	apiPath := fmt.Sprintf("/api/v4/projects/%d/ci/lint", projectID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+apiPath, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, false, fmt.Errorf("build ci lint request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("PRIVATE-TOKEN", c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("request %s: %w", apiPath, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false, parseAPIError(resp)
	}

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", apiPath, err)
	}

	var res CILintResult
	if err := json.Unmarshal(respBytes, &res); err != nil {
		return nil, false, fmt.Errorf("decode %s: %w", apiPath, err)
	}
	normalizeLintResult(&res)

	if c.store != nil && sha != "" {
		_ = c.store.PutCILint(ctx, projectID, sha, refName, configHash, respBytes)
	}
	return &res, false, nil
}

// GetRawRepositoryFile fetches raw file content from a numeric project ID at ref,
// caching immutably in SQLite when commitSHA is provided.
func (c *Client) GetRawRepositoryFile(
	ctx context.Context,
	projectID int64,
	filePath string,
	ref string,
	commitSHA string,
	bypassCache bool,
) ([]byte, bool, error) {
	if projectID <= 0 {
		return nil, false, errors.New("project ID must be positive")
	}
	cleanPath := strings.TrimPrefix(strings.TrimSpace(filePath), "/")
	if cleanPath == "" {
		return nil, false, errors.New("file path must not be empty")
	}
	targetRef := strings.TrimSpace(ref)
	if targetRef == "" {
		targetRef = strings.TrimSpace(commitSHA)
	}
	if targetRef == "" {
		return nil, false, errors.New("ref or commit SHA is required")
	}
	sha := strings.TrimSpace(commitSHA)

	if c.store != nil && !bypassCache && sha != "" {
		cached, ok, cacheErr := c.store.GetRepoFile(ctx, projectID, sha, cleanPath)
		if cacheErr == nil && ok {
			return cached, true, nil
		}
	}

	apiPath := fmt.Sprintf(
		"/api/v4/projects/%d/repository/files/%s/raw?ref=%s",
		projectID,
		url.PathEscape(cleanPath),
		url.QueryEscape(targetRef),
	)
	data, err := c.fetchRawText(ctx, apiPath)
	if err != nil {
		return nil, false, err
	}

	if c.store != nil && sha != "" {
		_ = c.store.PutRepoFile(ctx, projectID, sha, cleanPath, data)
	}
	return data, false, nil
}

// GetRawRepositoryFileByProjectPath fetches a raw file from another project by
// namespace/project path (used for include:project directives).
func (c *Client) GetRawRepositoryFileByProjectPath(
	ctx context.Context,
	projectPath string,
	filePath string,
	ref string,
) ([]byte, error) {
	cleanProject := strings.Trim(strings.TrimSpace(projectPath), "/")
	cleanPath := strings.TrimPrefix(strings.TrimSpace(filePath), "/")
	if cleanProject == "" || cleanPath == "" {
		return nil, errors.New("project path and file path must not be empty")
	}
	targetRef := strings.TrimSpace(ref)
	if targetRef == "" {
		targetRef = "HEAD"
	}
	apiPath := fmt.Sprintf(
		"/api/v4/projects/%s/repository/files/%s/raw?ref=%s",
		url.PathEscape(cleanProject),
		url.PathEscape(cleanPath),
		url.QueryEscape(targetRef),
	)
	return c.fetchRawText(ctx, apiPath)
}

func (c *Client) fetchRawText(ctx context.Context, apiPath string) ([]byte, error) {
	req, err := c.newRequest(ctx, http.MethodGet, apiPath)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/plain")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", sanitizePath(apiPath), err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(resp)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", sanitizePath(apiPath), err)
	}
	return data, nil
}

func normalizeLintResult(r *CILintResult) {
	if r.Errors == nil {
		r.Errors = []string{}
	}
	if r.Warnings == nil {
		r.Warnings = []string{}
	}
	if r.Includes == nil {
		r.Includes = []CILintInclude{}
	}
}
