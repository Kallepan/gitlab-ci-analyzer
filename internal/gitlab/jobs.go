package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gitlab-ci-analyzer/internal/storage"
)

const (
	pipelineJobsCacheTTL = 15 * time.Second
	maxJobPages          = 10
	maxTraceAttempts     = 3
	maxRetryWait         = 10 * time.Second
)

// RunnerSummary contains lightweight GitLab Runner metadata attached to a job.
type RunnerSummary struct {
	ID          int64  `json:"id"`
	Description string `json:"description"`
	Name        string `json:"name"`
}

// Job represents a GitLab CI job returned by the pipelines jobs endpoint.
type Job struct {
	ID             int64          `json:"id"`
	Name           string         `json:"name"`
	Stage          string         `json:"stage"`
	Status         string         `json:"status"`
	Ref            string         `json:"ref"`
	Tag            bool           `json:"tag"`
	AllowFailure   bool           `json:"allow_failure"`
	CreatedAt      string         `json:"created_at"`
	StartedAt      string         `json:"started_at"`
	FinishedAt     string         `json:"finished_at"`
	Duration       float64        `json:"duration"`
	QueuedDuration float64        `json:"queued_duration"`
	WebURL         string         `json:"web_url"`
	FailureReason  string         `json:"failure_reason"`
	Runner         *RunnerSummary `json:"runner"`
}

// ListPipelineJobs fetches jobs for a pipeline across pages (up to maxJobPages).
func (c *Client) ListPipelineJobs(ctx context.Context, projectID, pipelineID int64, bypassCache bool) ([]Job, error) {
	if projectID <= 0 || pipelineID <= 0 {
		return nil, errors.New("project ID and pipeline ID must be positive")
	}

	var all []Job
	page := 1
	for range maxJobPages {
		apiPath := fmt.Sprintf(
			"/api/v4/projects/%d/pipelines/%d/jobs?include_retried=false&per_page=100&page=%d",
			projectID, pipelineID, page,
		)
		body, nextPage, err := c.getPaginated(ctx, apiPath, pipelineJobsCacheTTL, bypassCache)
		if err != nil {
			return nil, err
		}
		var pageJobs []Job
		if err := json.Unmarshal(body, &pageJobs); err != nil {
			return nil, fmt.Errorf("decode pipeline jobs response: %w", err)
		}
		all = append(all, pageJobs...)
		if nextPage <= page {
			break
		}
		page = nextPage
	}
	return all, nil
}

// StreamJobTrace streams a raw GitLab job trace directly into consume without
// buffering the full response body in memory.
func (c *Client) StreamJobTrace(ctx context.Context, projectID, jobID int64, consume func(io.Reader) error) error {
	if projectID <= 0 || jobID <= 0 {
		return errors.New("project ID and job ID must be positive")
	}
	apiPath := fmt.Sprintf("/api/v4/projects/%d/jobs/%d/trace", projectID, jobID)

	// Share the configured transport (including custom TLS CAs) without enforcing
	// the short 20s metadata timeout on multi-megabyte streaming log downloads.
	streamClient := &http.Client{
		Transport: c.httpClient.Transport,
	}

	var lastErr error
	for attempt := 1; attempt <= maxTraceAttempts; attempt++ {
		req, err := c.newRequest(ctx, http.MethodGet, apiPath)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "text/plain")

		resp, err := streamClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = fmt.Errorf("request %s: %w", apiPath, err)
			if attempt < maxTraceAttempts {
				if waitErr := sleepWithContext(ctx, backoffDuration(attempt)); waitErr != nil {
					return waitErr
				}
				continue
			}
			return lastErr
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			consumeErr := consume(resp.Body)
			_ = resp.Body.Close()
			return consumeErr
		}

		apiErr := parseAPIError(resp)
		_ = resp.Body.Close()

		if isRetryableTraceStatus(resp.StatusCode) && attempt < maxTraceAttempts {
			delay := parseRetryAfter(resp.Header.Get("Retry-After"), backoffDuration(attempt))
			if waitErr := sleepWithContext(ctx, delay); waitErr != nil {
				return waitErr
			}
			lastErr = apiErr
			continue
		}
		return apiErr
	}
	return lastErr
}

func (c *Client) getPaginated(ctx context.Context, apiPath string, ttl time.Duration, bypassCache bool) ([]byte, int, error) {
	now := c.now().Unix()
	cacheKey := c.baseURL + apiPath
	var cached *storage.HTTPCacheEntry

	if c.store != nil && !bypassCache {
		entry, ok, err := c.store.GetHTTPCache(ctx, cacheKey)
		if err == nil && ok {
			if entry.ExpiresAt > now {
				return entry.Body, parseNextPageHeader(entry.ContentType), nil
			}
			cached = entry
		}
	}

	req, err := c.newRequest(ctx, http.MethodGet, apiPath)
	if err != nil {
		return nil, 0, err
	}
	if cached != nil && cached.ETag != "" {
		req.Header.Set("If-None-Match", cached.ETag)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("request %s: %w", sanitizePath(apiPath), err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified && cached != nil {
		cached.ExpiresAt = now + int64(ttl.Seconds())
		cached.UpdatedAt = now
		if c.store != nil {
			_ = c.store.PutHTTPCache(ctx, *cached)
		}
		return cached.Body, parseNextPageHeader(cached.ContentType), nil
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, parseAPIError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", sanitizePath(apiPath), err)
	}

	nextPageRaw := strings.TrimSpace(resp.Header.Get("X-Next-Page"))
	nextPage, _ := strconv.Atoi(nextPageRaw)
	if c.store != nil {
		// Encode X-Next-Page alongside Content-Type in the existing cache row metadata
		// so multi-page cache hits stay accurate without a schema migration.
		meta := resp.Header.Get("Content-Type")
		if nextPage > 0 {
			meta = fmt.Sprintf("%s;x-next-page=%d", meta, nextPage)
		}
		_ = c.store.PutHTTPCache(ctx, storage.HTTPCacheEntry{
			Key:         cacheKey,
			ETag:        resp.Header.Get("ETag"),
			Body:        body,
			ContentType: meta,
			ExpiresAt:   now + int64(ttl.Seconds()),
			UpdatedAt:   now,
		})
	}
	return body, nextPage, nil
}

func parseNextPageHeader(meta string) int {
	for _, part := range strings.Split(meta, ";") {
		part = strings.TrimSpace(part)
		if val, ok := strings.CutPrefix(part, "x-next-page="); ok {
			n, _ := strconv.Atoi(val)
			return n
		}
	}
	return 0
}

func isRetryableTraceStatus(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable ||
		status == http.StatusGatewayTimeout
}

func backoffDuration(attempt int) time.Duration {
	d := time.Duration(attempt) * 250 * time.Millisecond
	if d > maxRetryWait {
		return maxRetryWait
	}
	return d
}

func parseRetryAfter(header string, fallback time.Duration) time.Duration {
	trimmed := strings.TrimSpace(header)
	if trimmed == "" {
		return fallback
	}
	if secs, err := strconv.Atoi(trimmed); err == nil && secs >= 0 {
		d := time.Duration(secs) * time.Second
		if d > maxRetryWait {
			return maxRetryWait
		}
		return d
	}
	return fallback
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
