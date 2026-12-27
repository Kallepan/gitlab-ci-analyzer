package gitlab

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gitlab-ci-analyzer/internal/config"
	"gitlab-ci-analyzer/internal/storage"
)

const (
	projectsCacheTTL  = 60 * time.Second
	pipelinesCacheTTL = 30 * time.Second
	defaultTimeout    = 20 * time.Second
	maxErrorBodyBytes = 4096
)

// APIError represents an HTTP error returned by the GitLab API with redacted context.
type APIError struct {
	StatusCode int
	Message    string
	RetryAfter string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("gitlab API error (HTTP %d): %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("gitlab API error (HTTP %d)", e.StatusCode)
}

// Client talks to GitLab's REST v4 API with optional SQLite TTL/ETag caching.
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
	store      *storage.Store
	now        func() time.Time
}

// Options configures a GitLab API Client.
type Options struct {
	BaseURL   string
	Token     string
	TLSConfig *tls.Config
	Store     *storage.Store
	Timeout   time.Duration
}

// NewClient constructs a GitLab API client with normalized baseURL.
func NewClient(opts Options) (*Client, error) {
	baseURL, err := config.NormalizeGitLabURL(opts.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid GitLab URL: %w", err)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if opts.TLSConfig != nil {
		transport.TLSClientConfig = opts.TLSConfig
	}
	return &Client{
		baseURL: baseURL,
		token:   strings.TrimSpace(opts.Token),
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
		store: opts.Store,
		now:   time.Now,
	}, nil
}

// BaseURL returns the normalized GitLab instance base URL.
func (c *Client) BaseURL() string {
	return c.baseURL
}

// ConnectionProbe captures the result of validating a GitLab token and instance.
type ConnectionProbe struct {
	GitLabURL  string   `json:"gitlabURL"`
	Version    string   `json:"version"`
	Revision   string   `json:"revision,omitempty"`
	Username   string   `json:"username,omitempty"`
	Name       string   `json:"name,omitempty"`
	TokenName  string   `json:"tokenName,omitempty"`
	Scopes     []string `json:"scopes,omitempty"`
	ExpiresAt  string   `json:"expiresAt,omitempty"`
	HasReadAPI bool     `json:"hasReadAPI"`
	Warnings   []string `json:"warnings"`
}

// Project represents a minimal GitLab project summary.
type Project struct {
	ID                int64  `json:"id"`
	Name              string `json:"name"`
	NameWithNamespace string `json:"name_with_namespace"`
	PathWithNamespace string `json:"path_with_namespace"`
	DefaultBranch     string `json:"default_branch"`
	WebURL            string `json:"web_url"`
	LastActivityAt    string `json:"last_activity_at"`
}

// Pipeline represents a GitLab pipeline summary.
type Pipeline struct {
	ID        int64  `json:"id"`
	IID       int64  `json:"iid"`
	ProjectID int64  `json:"project_id"`
	SHA       string `json:"sha"`
	Ref       string `json:"ref"`
	Status    string `json:"status"`
	Source    string `json:"source"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	WebURL    string `json:"web_url"`
}

// ProbeConnection validates authentication, GitLab version (through 19.x), token
// scopes (when accessible), and user info.
func (c *Client) ProbeConnection(ctx context.Context) (*ConnectionProbe, error) {
	probe := &ConnectionProbe{
		GitLabURL: c.baseURL,
		Warnings:  []string{},
	}

	var ver struct {
		Version  string `json:"version"`
		Revision string `json:"revision"`
	}
	if err := c.getJSONUncached(ctx, "/api/v4/version", &ver); err != nil {
		return nil, err
	}
	probe.Version = ver.Version
	probe.Revision = ver.Revision

	var tokenInfo struct {
		Name      string   `json:"name"`
		Scopes    []string `json:"scopes"`
		ExpiresAt string   `json:"expires_at"`
		Active    *bool    `json:"active"`
	}
	err := c.getJSONUncached(ctx, "/api/v4/personal_access_tokens/self", &tokenInfo)
	if err == nil {
		probe.TokenName = tokenInfo.Name
		probe.Scopes = tokenInfo.Scopes
		probe.ExpiresAt = tokenInfo.ExpiresAt
		for _, s := range tokenInfo.Scopes {
			if s == "read_api" || s == "api" {
				probe.HasReadAPI = true
				break
			}
		}
		if !probe.HasReadAPI {
			probe.Warnings = append(probe.Warnings, "Token does not list the read_api (or api) scope; CI Lint and repository reads may fail.")
		}
		if tokenInfo.Active != nil && !*tokenInfo.Active {
			probe.Warnings = append(probe.Warnings, "Token is reported as inactive.")
		}
	} else if !isIgnorableProbeError(err) {
		return nil, err
	} else {
		// Some project/group tokens or older policies restrict /personal_access_tokens/self.
		probe.HasReadAPI = true
		probe.Warnings = append(probe.Warnings, "Could not introspect token scopes directly; continuing with validated API access.")
	}

	var user struct {
		Username string `json:"username"`
		Name     string `json:"name"`
	}
	if err := c.getJSONUncached(ctx, "/api/v4/user", &user); err == nil {
		probe.Username = user.Username
		probe.Name = user.Name
	} else if !isIgnorableProbeError(err) {
		return nil, err
	}

	return probe, nil
}

// ListProjects fetches projects accessible to the authenticated token using tiered caching.
func (c *Client) ListProjects(ctx context.Context, search string, page, perPage int) ([]Project, error) {
	q := url.Values{}
	q.Set("membership", "true")
	q.Set("simple", "true")
	q.Set("order_by", "last_activity_at")
	q.Set("sort", "desc")
	q.Set("page", strconv.Itoa(clampPage(page)))
	q.Set("per_page", strconv.Itoa(clampPerPage(perPage, 25)))
	if s := strings.TrimSpace(search); s != "" {
		q.Set("search", s)
	}

	apiPath := "/api/v4/projects?" + q.Encode()
	body, err := c.getCached(ctx, apiPath, projectsCacheTTL)
	if err != nil {
		return nil, err
	}
	var projects []Project
	if err := json.Unmarshal(body, &projects); err != nil {
		return nil, fmt.Errorf("decode projects response: %w", err)
	}
	return projects, nil
}

// ListPipelines fetches recent pipelines for a project using tiered caching.
func (c *Client) ListPipelines(ctx context.Context, projectID int64, ref string, page, perPage int) ([]Pipeline, error) {
	if projectID <= 0 {
		return nil, errors.New("project ID must be positive")
	}
	q := url.Values{}
	q.Set("page", strconv.Itoa(clampPage(page)))
	q.Set("per_page", strconv.Itoa(clampPerPage(perPage, 20)))
	if r := strings.TrimSpace(ref); r != "" {
		q.Set("ref", r)
	}

	apiPath := fmt.Sprintf("/api/v4/projects/%d/pipelines?%s", projectID, q.Encode())
	body, err := c.getCached(ctx, apiPath, pipelinesCacheTTL)
	if err != nil {
		return nil, err
	}
	var pipelines []Pipeline
	if err := json.Unmarshal(body, &pipelines); err != nil {
		return nil, fmt.Errorf("decode pipelines response: %w", err)
	}
	return pipelines, nil
}

func (c *Client) getJSONUncached(ctx context.Context, apiPath string, out any) error {
	req, err := c.newRequest(ctx, http.MethodGet, apiPath)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("request %s: %w", sanitizePath(apiPath), err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s: %w", sanitizePath(apiPath), err)
	}
	return nil
}

func (c *Client) getCached(ctx context.Context, apiPath string, ttl time.Duration) ([]byte, error) {
	now := c.now().Unix()
	cacheKey := c.baseURL + apiPath
	var cached *storage.HTTPCacheEntry

	if c.store != nil {
		entry, ok, err := c.store.GetHTTPCache(ctx, cacheKey)
		if err == nil && ok {
			if entry.ExpiresAt > now {
				return entry.Body, nil
			}
			cached = entry
		}
	}

	req, err := c.newRequest(ctx, http.MethodGet, apiPath)
	if err != nil {
		return nil, err
	}
	if cached != nil && cached.ETag != "" {
		req.Header.Set("If-None-Match", cached.ETag)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", sanitizePath(apiPath), err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified && cached != nil {
		cached.ExpiresAt = now + int64(ttl.Seconds())
		cached.UpdatedAt = now
		if c.store != nil {
			_ = c.store.PutHTTPCache(ctx, *cached)
		}
		return cached.Body, nil
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", sanitizePath(apiPath), err)
	}

	if c.store != nil {
		_ = c.store.PutHTTPCache(ctx, storage.HTTPCacheEntry{
			Key:         cacheKey,
			ETag:        resp.Header.Get("ETag"),
			Body:        body,
			ContentType: resp.Header.Get("Content-Type"),
			ExpiresAt:   now + int64(ttl.Seconds()),
			UpdatedAt:   now,
		})
	}
	return body, nil
}

func (c *Client) newRequest(ctx context.Context, method, apiPath string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("PRIVATE-TOKEN", c.token)
	}
	return req, nil
}

func parseAPIError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	var payload struct {
		Message          any    `json:"message"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	msg := ""
	if err := json.Unmarshal(raw, &payload); err == nil {
		switch m := payload.Message.(type) {
		case string:
			msg = m
		default:
			if payload.ErrorDescription != "" {
				msg = payload.ErrorDescription
			} else if payload.Error != "" {
				msg = payload.Error
			}
		}
	}
	if resp.StatusCode == http.StatusUnauthorized {
		msg = "Unauthorized. Ensure you are using a Personal, Project, or Group Access Token with read_api scope (CI_JOB_TOKEN is rejected by GitLab CI Lint)."
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &APIError{
		StatusCode: resp.StatusCode,
		Message:    msg,
		RetryAfter: resp.Header.Get("Retry-After"),
	}
}

func isIgnorableProbeError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusForbidden || apiErr.StatusCode == http.StatusNotFound
}

func sanitizePath(apiPath string) string {
	if idx := strings.IndexByte(apiPath, '?'); idx != -1 {
		return apiPath[:idx]
	}
	return apiPath
}

func clampPage(p int) int {
	if p < 1 {
		return 1
	}
	return p
}

func clampPerPage(p, fallback int) int {
	if p < 1 {
		return fallback
	}
	if p > 100 {
		return 100
	}
	return p
}
