package xray

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"
	"time"

	"gitlab-ci-analyzer/internal/gitlab"
	"gitlab-ci-analyzer/internal/storage"
)

const defaultWorkers = 4

// Service orchestrates on-demand Pipeline X-Ray analysis with bounded concurrency
// and SQLite caching of structured job timing breakdowns (ADR-0005).
type Service struct {
	client  *gitlab.Client
	store   *storage.Store
	workers int
}

// NewService constructs a Pipeline X-Ray service.
func NewService(client *gitlab.Client, store *storage.Store, workers int) *Service {
	if workers <= 0 {
		workers = defaultWorkers
	}
	return &Service{
		client:  client,
		store:   store,
		workers: workers,
	}
}

type cachedPayload struct {
	TraceAvailable bool            `json:"traceAvailable"`
	TraceNote      string          `json:"traceNote,omitempty"`
	Sections       []SectionTiming `json:"sections"`
}

// AnalyzePipeline fetches jobs for a pipeline, reuses cached terminal breakdowns,
// and streams missing job traces through a bounded worker pool.
func (s *Service) AnalyzePipeline(ctx context.Context, projectID, pipelineID int64, forceRefresh bool) (*PipelineXRay, error) {
	jobs, err := s.client.ListPipelineJobs(ctx, projectID, pipelineID, forceRefresh)
	if err != nil {
		return nil, err
	}

	cached := make(map[int64]storage.JobTimingRecord)
	if s.store != nil && !forceRefresh {
		cached, err = s.store.GetPipelineJobTimings(ctx, projectID, pipelineID, ParserVersion)
		if err != nil {
			return nil, fmt.Errorf("load cached job timings: %w", err)
		}
	}

	results := make([]JobBreakdown, len(jobs))
	toFetch := make([]int, 0, len(jobs))
	var summary PipelineSummary
	summary.TotalJobs = len(jobs)

	for i, job := range jobs {
		started := job.StartedAt != "" || job.Duration > 0
		if !started {
			note := "Job has not started"
			if job.Status == "skipped" || job.Status == "manual" {
				note = "Job did not execute (" + job.Status + ")"
			}
			results[i] = buildJobBreakdownFromSections(job, nil, false, false, note)
			continue
		}

		if rec, ok := cached[job.ID]; ok && IsTerminalStatus(rec.Status) {
			var payload cachedPayload
			if err := json.Unmarshal(rec.SectionsJSON, &payload); err == nil {
				results[i] = buildJobBreakdownFromSections(job, payload.Sections, payload.TraceAvailable, true, payload.TraceNote)
				summary.CachedJobs++
				summary.AnalyzedJobs++
				if !payload.TraceAvailable {
					summary.TraceUnavailableJobs++
				}
				continue
			}
		}

		toFetch = append(toFetch, i)
	}

	if len(toFetch) > 0 {
		workerCount := min(s.workers, len(toFetch))
		indexCh := make(chan int, len(toFetch))
		for _, idx := range toFetch {
			indexCh <- idx
		}
		close(indexCh)

		var (
			wg        sync.WaitGroup
			mu        sync.Mutex
			firstErr  error
			workerCtx = ctx
		)

		for range workerCount {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range indexCh {
					if workerCtx.Err() != nil {
						return
					}
					job := jobs[idx]
					bd, err := s.analyzeSingleJob(workerCtx, projectID, pipelineID, job)
					if err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					results[idx] = bd
					mu.Lock()
					summary.FetchedJobs++
					summary.AnalyzedJobs++
					if !bd.TraceAvailable {
						summary.TraceUnavailableJobs++
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		if firstErr != nil {
			return nil, firstErr
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	stages := computeOffsetsAndSummary(results, &summary)
	return &PipelineXRay{
		ProjectID:     projectID,
		PipelineID:    pipelineID,
		ParserVersion: ParserVersion,
		Summary:       summary,
		Stages:        stages,
		Jobs:          results,
	}, nil
}

func (s *Service) analyzeSingleJob(ctx context.Context, projectID, pipelineID int64, job gitlab.Job) (JobBreakdown, error) {
	var parsed *TraceResult
	traceAvailable := true
	traceNote := ""

	err := s.client.StreamJobTrace(ctx, projectID, job.ID, func(r io.Reader) error {
		var parseErr error
		parsed, parseErr = ParseTrace(r)
		return parseErr
	})
	if err != nil {
		if ctx.Err() != nil {
			return JobBreakdown{}, ctx.Err()
		}
		var apiErr *gitlab.APIError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusForbidden) {
			traceAvailable = false
			traceNote = "Job trace unavailable or expired on GitLab"
		} else {
			traceAvailable = false
			traceNote = err.Error()
		}
	} else if parsed == nil || parsed.MarkersFound == 0 {
		traceNote = "Trace contains no GitLab Runner section_start/section_end markers"
	}

	bd := BuildJobBreakdown(job, parsed, traceAvailable, traceNote)

	if s.store != nil && IsTerminalStatus(job.Status) {
		payloadBytes, marshalErr := json.Marshal(cachedPayload{
			TraceAvailable: bd.TraceAvailable,
			TraceNote:      bd.TraceNote,
			Sections:       bd.Sections,
		})
		if marshalErr == nil {
			var finishedPtr *int64
			if fin := parseTimeUnix(job.FinishedAt); fin > 0 {
				finishedPtr = &fin
			}
			_ = s.store.UpsertJobTiming(ctx, storage.JobTimingRecord{
				ProjectID:       projectID,
				PipelineID:      pipelineID,
				JobID:           job.ID,
				ParserVersion:   ParserVersion,
				Status:          job.Status,
				QueuedSeconds:   bd.QueueSeconds,
				DurationSeconds: bd.DurationSeconds,
				SectionsJSON:    payloadBytes,
				CreatedAt:       parseTimeUnix(job.CreatedAt),
				FinishedAt:      finishedPtr,
				CachedAt:        time.Now().Unix(),
			})
		}
	}

	return bd, nil
}

func computeOffsetsAndSummary(jobs []JobBreakdown, summary *PipelineSummary) []string {
	var minStart time.Time
	var maxEnd time.Time
	stageSeen := make(map[string]bool)
	stages := make([]string, 0)

	phaseTotals := make(map[string]float64)

	for i := range jobs {
		j := &jobs[i]
		if j.Stage != "" && !stageSeen[j.Stage] {
			stageSeen[j.Stage] = true
			stages = append(stages, j.Stage)
		}

		if start, ok := earliestJobTime(*j); ok {
			if minStart.IsZero() || start.Before(minStart) {
				minStart = start
			}
			end := start.Add(time.Duration(j.TotalSeconds * float64(time.Second)))
			if fin, okF := parseTime(j.FinishedAt); okF && fin.After(end) {
				end = fin
			}
			if maxEnd.IsZero() || end.After(maxEnd) {
				maxEnd = end
			}
		}

		summary.TotalRunnerSeconds += j.DurationSeconds
		summary.TotalQueueSeconds += j.QueueSeconds
		for _, p := range j.Phases {
			phaseTotals[p.Category] += p.DurationSeconds
			switch p.Category {
			case CategoryScript:
				summary.TotalScriptSeconds += p.DurationSeconds
			case CategoryPrepare, CategorySources, CategoryCacheRestore, CategoryArtifactsDownload,
				CategoryCacheArchive, CategoryArtifactsUpload, CategoryCleanup:
				summary.TotalOverheadSeconds += p.DurationSeconds
			}
		}
	}

	if !minStart.IsZero() {
		for i := range jobs {
			if start, ok := earliestJobTime(jobs[i]); ok {
				off := start.Sub(minStart).Seconds()
				if off < 0 {
					off = 0
				}
				jobs[i].OffsetSeconds = roundTenths(off)
			}
		}
		if maxEnd.After(minStart) {
			summary.WallClockSeconds = roundTenths(maxEnd.Sub(minStart).Seconds())
		}
	}

	summary.TotalRunnerSeconds = roundTenths(summary.TotalRunnerSeconds)
	summary.TotalQueueSeconds = roundTenths(summary.TotalQueueSeconds)
	summary.TotalScriptSeconds = roundTenths(summary.TotalScriptSeconds)
	summary.TotalOverheadSeconds = roundTenths(summary.TotalOverheadSeconds)
	summary.PhaseTotals = buildOrderedPhases(phaseTotals)

	sort.SliceStable(jobs, func(i, j int) bool {
		if jobs[i].OffsetSeconds != jobs[j].OffsetSeconds {
			return jobs[i].OffsetSeconds < jobs[j].OffsetSeconds
		}
		return jobs[i].JobID < jobs[j].JobID
	})

	return stages
}

func earliestJobTime(j JobBreakdown) (time.Time, bool) {
	if c, ok := parseTime(j.CreatedAt); ok {
		return c, true
	}
	return parseTime(j.StartedAt)
}
