package xray

import (
	"math"
	"strings"
	"time"

	"gitlab-ci-analyzer/internal/gitlab"
)

const (
	CategoryQueueing          = "queueing"
	CategoryPrepare           = "prepare"
	CategorySources           = "sources"
	CategoryCacheRestore      = "cache_restore"
	CategoryArtifactsDownload = "artifacts_download"
	CategoryScript            = "script"
	CategoryAfterScript       = "after_script"
	CategoryCacheArchive      = "cache_archive"
	CategoryArtifactsUpload   = "artifacts_upload"
	CategoryCleanup           = "cleanup"
	CategoryCustom            = "custom"
	CategoryUnattributed      = "unattributed"
)

var phaseOrder = []struct {
	category string
	label    string
}{
	{CategoryQueueing, "Queueing"},
	{CategoryPrepare, "Prepare / Image"},
	{CategorySources, "Git Sources"},
	{CategoryCacheRestore, "Cache Restore"},
	{CategoryArtifactsDownload, "Artifacts Download"},
	{CategoryScript, "Script"},
	{CategoryAfterScript, "After Script"},
	{CategoryCacheArchive, "Cache Archive"},
	{CategoryArtifactsUpload, "Artifacts Upload"},
	{CategoryCleanup, "Cleanup"},
	{CategoryCustom, "Custom Sections"},
	{CategoryUnattributed, "Unattributed"},
}

// SectionTiming is a categorized section timing record for drill-down UI and caching.
type SectionTiming struct {
	Name            string  `json:"name"`
	Category        string  `json:"category"`
	StartTS         int64   `json:"startTS"`
	EndTS           int64   `json:"endTS"`
	DurationSeconds float64 `json:"durationSeconds"`
	Depth           int     `json:"depth"`
	Unclosed        bool    `json:"unclosed,omitempty"`
}

// PhaseSummary aggregates duration for a single timing category.
type PhaseSummary struct {
	Category        string  `json:"category"`
	Label           string  `json:"label"`
	DurationSeconds float64 `json:"durationSeconds"`
}

// JobBreakdown holds the reconciled timing breakdown for one CI job.
type JobBreakdown struct {
	JobID               int64           `json:"jobID"`
	Name                string          `json:"name"`
	Stage               string          `json:"stage"`
	Status              string          `json:"status"`
	RunnerName          string          `json:"runnerName,omitempty"`
	WebURL              string          `json:"webURL,omitempty"`
	FailureReason       string          `json:"failureReason,omitempty"`
	AllowFailure        bool            `json:"allowFailure"`
	CreatedAt           string          `json:"createdAt,omitempty"`
	StartedAt           string          `json:"startedAt,omitempty"`
	FinishedAt          string          `json:"finishedAt,omitempty"`
	OffsetSeconds       float64         `json:"offsetSeconds"`
	QueueSeconds        float64         `json:"queueSeconds"`
	DurationSeconds     float64         `json:"durationSeconds"`
	TotalSeconds        float64         `json:"totalSeconds"`
	UnattributedSeconds float64         `json:"unattributedSeconds"`
	TraceAvailable      bool            `json:"traceAvailable"`
	HasSections         bool            `json:"hasSections"`
	FromCache           bool            `json:"fromCache"`
	TraceNote           string          `json:"traceNote,omitempty"`
	Phases              []PhaseSummary  `json:"phases"`
	Sections            []SectionTiming `json:"sections"`
}

// PipelineSummary aggregates X-Ray metrics across all jobs in a pipeline.
type PipelineSummary struct {
	TotalJobs            int            `json:"totalJobs"`
	AnalyzedJobs         int            `json:"analyzedJobs"`
	CachedJobs           int            `json:"cachedJobs"`
	FetchedJobs          int            `json:"fetchedJobs"`
	TraceUnavailableJobs int            `json:"traceUnavailableJobs"`
	WallClockSeconds     float64        `json:"wallClockSeconds"`
	TotalRunnerSeconds   float64        `json:"totalRunnerSeconds"`
	TotalQueueSeconds    float64        `json:"totalQueueSeconds"`
	TotalScriptSeconds   float64        `json:"totalScriptSeconds"`
	TotalOverheadSeconds float64        `json:"totalOverheadSeconds"`
	PhaseTotals          []PhaseSummary `json:"phaseTotals"`
}

// PipelineXRay is the API response returned by GET .../pipelines/{pipeline_id}/xray.
type PipelineXRay struct {
	ProjectID     int64           `json:"projectID"`
	PipelineID    int64           `json:"pipelineID"`
	ParserVersion int             `json:"parserVersion"`
	Summary       PipelineSummary `json:"summary"`
	Stages        []string        `json:"stages"`
	Jobs          []JobBreakdown  `json:"jobs"`
}

// IsTerminalStatus reports whether a GitLab job status is finished and safe to cache.
func IsTerminalStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "success", "failed", "canceled", "skipped", "manual":
		return true
	default:
		return false
	}
}

// CategorizeSection maps a GitLab Runner section name to a stable phase category.
func CategorizeSection(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "prepare_executor", "prepare_script":
		return CategoryPrepare
	case "get_sources":
		return CategorySources
	case "restore_cache":
		return CategoryCacheRestore
	case "download_artifacts":
		return CategoryArtifactsDownload
	case "step_script", "build_script":
		return CategoryScript
	case "after_script":
		return CategoryAfterScript
	case "archive_cache", "archive_cache_on_failure":
		return CategoryCacheArchive
	case "upload_artifacts_on_success", "upload_artifacts_on_failure":
		return CategoryArtifactsUpload
	case "cleanup_file_variables":
		return CategoryCleanup
	default:
		return CategoryCustom
	}
}

// BuildJobBreakdown reconciles GitLab Job API timestamps with parsed ANSI sections.
func BuildJobBreakdown(job gitlab.Job, parsed *TraceResult, traceAvailable bool, traceNote string) JobBreakdown {
	sections := make([]SectionTiming, 0)
	finishedTS := parseTimeUnix(job.FinishedAt)
	if parsed != nil {
		for _, s := range parsed.Sections {
			endTS := s.EndTS
			dur := s.DurationSeconds
			if s.Unclosed && finishedTS > s.StartTS {
				endTS = finishedTS
				dur = float64(endTS - s.StartTS)
			}
			sections = append(sections, SectionTiming{
				Name:            s.Name,
				Category:        CategorizeSection(s.Name),
				StartTS:         s.StartTS,
				EndTS:           endTS,
				DurationSeconds: roundTenths(dur),
				Depth:           s.Depth,
				Unclosed:        s.Unclosed,
			})
		}
	}

	return buildJobBreakdownFromSections(job, sections, traceAvailable, false, traceNote)
}

func buildJobBreakdownFromSections(
	job gitlab.Job,
	sections []SectionTiming,
	traceAvailable bool,
	fromCache bool,
	traceNote string,
) JobBreakdown {
	queueSec := computeQueueSeconds(job)
	durSec := computeDurationSeconds(job)

	phaseTotals := make(map[string]float64)
	if queueSec > 0 {
		phaseTotals[CategoryQueueing] = queueSec
	}

	// Only sum top-level sections (Depth == 0) so nested custom sections do not double-count.
	var topLevelSum float64
	for _, s := range sections {
		if s.Depth == 0 && s.DurationSeconds > 0 {
			cat := s.Category
			if cat == "" {
				cat = CategorizeSection(s.Name)
			}
			phaseTotals[cat] += s.DurationSeconds
			topLevelSum += s.DurationSeconds
		}
	}

	unattributed := durSec - topLevelSum
	if unattributed < 0 {
		unattributed = 0
	}
	if unattributed > 0 {
		phaseTotals[CategoryUnattributed] = unattributed
	}

	phases := buildOrderedPhases(phaseTotals)

	runnerName := ""
	if job.Runner != nil {
		if job.Runner.Description != "" {
			runnerName = job.Runner.Description
		} else {
			runnerName = job.Runner.Name
		}
	}

	if sections == nil {
		sections = []SectionTiming{}
	}

	return JobBreakdown{
		JobID:               job.ID,
		Name:                job.Name,
		Stage:               job.Stage,
		Status:              job.Status,
		RunnerName:          runnerName,
		WebURL:              job.WebURL,
		FailureReason:       job.FailureReason,
		AllowFailure:        job.AllowFailure,
		CreatedAt:           job.CreatedAt,
		StartedAt:           job.StartedAt,
		FinishedAt:          job.FinishedAt,
		QueueSeconds:        roundTenths(queueSec),
		DurationSeconds:     roundTenths(durSec),
		TotalSeconds:        roundTenths(queueSec + durSec),
		UnattributedSeconds: roundTenths(unattributed),
		TraceAvailable:      traceAvailable,
		HasSections:         len(sections) > 0,
		FromCache:           fromCache,
		TraceNote:           traceNote,
		Phases:              phases,
		Sections:            sections,
	}
}

func buildOrderedPhases(totals map[string]float64) []PhaseSummary {
	out := make([]PhaseSummary, 0, len(phaseOrder))
	for _, item := range phaseOrder {
		val := roundTenths(totals[item.category])
		if val <= 0 {
			continue
		}
		out = append(out, PhaseSummary{
			Category:        item.category,
			Label:           item.label,
			DurationSeconds: val,
		})
	}
	return out
}

func computeQueueSeconds(job gitlab.Job) float64 {
	if job.QueuedDuration > 0 {
		return job.QueuedDuration
	}
	created, okC := parseTime(job.CreatedAt)
	started, okS := parseTime(job.StartedAt)
	if okC && okS && started.After(created) {
		return started.Sub(created).Seconds()
	}
	return 0
}

func computeDurationSeconds(job gitlab.Job) float64 {
	if job.Duration > 0 {
		return job.Duration
	}
	started, okS := parseTime(job.StartedAt)
	finished, okF := parseTime(job.FinishedAt)
	if okS && okF && finished.After(started) {
		return finished.Sub(started).Seconds()
	}
	return 0
}

func parseTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func parseTimeUnix(raw string) int64 {
	t, ok := parseTime(raw)
	if !ok {
		return 0
	}
	return t.Unix()
}

func roundTenths(v float64) float64 {
	return math.Round(v*10) / 10
}
