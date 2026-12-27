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
	"regexp"
	"strconv"
	"strings"
)

var partialSemverRegex = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?$`)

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

// ResolveComponentRef resolves ~latest or partial semver catalog component versions
// (e.g. "1", "1.2", "v1.2") to a concrete GitLab tag or ref.
func (c *Client) ResolveComponentRef(ctx context.Context, projectPath, version string) (string, error) {
	cleanProject := strings.Trim(strings.TrimSpace(projectPath), "/")
	ver := strings.TrimSpace(version)
	if cleanProject == "" || ver == "" {
		return "HEAD", nil
	}
	escapedProj := url.PathEscape(cleanProject)

	if strings.EqualFold(ver, "~latest") {
		var releases []struct {
			TagName string `json:"tag_name"`
		}
		if err := c.getJSONUncached(ctx, fmt.Sprintf("/api/v4/projects/%s/releases?per_page=1", escapedProj), &releases); err == nil && len(releases) > 0 && releases[0].TagName != "" {
			return releases[0].TagName, nil
		} else if err != nil && !isIgnorableProbeError(err) {
			return "", err
		}

		var tags []struct {
			Name string `json:"name"`
		}
		if err := c.getJSONUncached(ctx, fmt.Sprintf("/api/v4/projects/%s/repository/tags?per_page=1", escapedProj), &tags); err == nil && len(tags) > 0 && tags[0].Name != "" {
			return tags[0].Name, nil
		} else if err != nil && !isIgnorableProbeError(err) {
			return "", err
		}
		return "HEAD", nil
	}

	if partialSemverRegex.MatchString(ver) {
		var tags []struct {
			Name string `json:"name"`
		}
		apiPath := fmt.Sprintf("/api/v4/projects/%s/repository/tags?search=%s&per_page=20", escapedProj, url.QueryEscape("^"+ver))
		if err := c.getJSONUncached(ctx, apiPath, &tags); err == nil && len(tags) > 0 {
			best := ""
			var bestParts [3]int
			for _, t := range tags {
				parts, ok := parseSemverTriple(t.Name)
				if !ok {
					continue
				}
				if best == "" || compareSemverTriple(parts, bestParts) > 0 {
					best = t.Name
					bestParts = parts
				}
			}
			if best != "" {
				return best, nil
			}
		} else if err != nil && !isIgnorableProbeError(err) {
			return "", err
		}
	}

	return ver, nil
}

// GetComponentTemplate fetches a GitLab CI/CD catalog component YAML file, trying
// templates/<componentName>.yml first and falling back to templates/<componentName>/template.yml on 404.
func (c *Client) GetComponentTemplate(ctx context.Context, projectPath, componentName, ref string) (string, []byte, error) {
	cleanComp := strings.Trim(strings.TrimSpace(componentName), "/")
	if cleanComp == "" {
		return "", nil, errors.New("component name must not be empty")
	}
	candidates := []string{
		"templates/" + cleanComp + ".yml",
		"templates/" + cleanComp + "/template.yml",
	}
	var lastErr error
	for _, candidate := range candidates {
		data, err := c.GetRawRepositoryFileByProjectPath(ctx, projectPath, candidate, ref)
		if err == nil {
			return candidate, data, nil
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			lastErr = err
			continue
		}
		return "", nil, err
	}
	return "", nil, lastErr
}

func parseSemverTriple(tag string) ([3]int, bool) {
	var out [3]int
	cleaned := strings.TrimPrefix(strings.TrimSpace(tag), "v")
	if idx := strings.IndexAny(cleaned, "-+"); idx != -1 {
		cleaned = cleaned[:idx]
	}
	parts := strings.Split(cleaned, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i := range parts {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func compareSemverTriple(a, b [3]int) int {
	for i := range 3 {
		if a[i] != b[i] {
			if a[i] > b[i] {
				return 1
			}
			return -1
		}
	}
	return 0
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
