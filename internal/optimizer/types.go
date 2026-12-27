package optimizer

import (
	"context"

	"gitlab-ci-analyzer/internal/sourcemap"
	"gitlab-ci-analyzer/internal/xray"
)

const (
	CategoryDRY             = "DRY"
	CategoryDAG             = "DAG"
	CategoryPerformance     = "Performance"
	CategoryMaintainability = "Maintainability"

	SeverityHigh   = "high"
	SeverityMedium = "medium"
	SeverityLow    = "low"

	ConfidenceHigh   = "high"
	ConfidenceMedium = "medium"
)

// Location points to a job/key span inside a source YAML file.
type Location struct {
	File      string `json:"file"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	JobName   string `json:"jobName,omitempty"`
	Key       string `json:"key,omitempty"`
}

// Finding represents a single deterministic optimization or DRY recommendation.
type Finding struct {
	ID                    string     `json:"id"`
	RuleID                string     `json:"ruleID"`
	Title                 string     `json:"title"`
	Category              string     `json:"category"`
	Severity              string     `json:"severity"`
	Confidence            string     `json:"confidence"`
	Summary               string     `json:"summary"`
	Recommendation        string     `json:"recommendation"`
	Caveat                string     `json:"caveat,omitempty"`
	Locations             []Location `json:"locations"`
	SuggestedYAML         string     `json:"suggestedYAML,omitempty"`
	EstimatedLinesSaved   int        `json:"estimatedLinesSaved,omitempty"`
	EstimatedSecondsSaved float64    `json:"estimatedSecondsSaved,omitempty"`
}

// AnalysisInput bundles parsed YAML ASTs, authoritative merged config, and optional X-Ray timings.
type AnalysisInput struct {
	ProjectID  int64
	Ref        string
	CommitSHA  string
	SourceMap  *sourcemap.SourceMapReport
	Files      []*sourcemap.ParsedFile
	MergedDoc  *sourcemap.ParsedFile
	XRay       *xray.PipelineXRay
}

// Analyzer inspects CI configuration and optional timing data to emit deterministic findings.
type Analyzer interface {
	Name() string
	Analyze(ctx context.Context, input AnalysisInput) []Finding
}

// RefactorAdvisor is the disabled-by-default post-v1 extension point for optional
// opt-in LLM refactoring suggestions (ADR-0006). Zero network dependencies in v1.
type RefactorAdvisor interface {
	Enabled() bool
	Enrich(ctx context.Context, findings []Finding) ([]Finding, error)
}

// NoopAdvisor is the default v1 advisor that keeps analysis 100% local and deterministic.
type NoopAdvisor struct{}

// Enabled always returns false.
func (NoopAdvisor) Enabled() bool { return false }

// Enrich returns findings unchanged.
func (NoopAdvisor) Enrich(_ context.Context, findings []Finding) ([]Finding, error) {
	return findings, nil
}

// OptimizationSummary aggregates counts and estimated impact across findings.
type OptimizationSummary struct {
	TotalFindings       int            `json:"totalFindings"`
	HighCount           int            `json:"highCount"`
	MediumCount         int            `json:"mediumCount"`
	LowCount            int            `json:"lowCount"`
	ByCategory          map[string]int `json:"byCategory"`
	EstimatedLinesSaved int            `json:"estimatedLinesSaved"`
	EstimatedSecSaved   float64        `json:"estimatedSecondsSaved"`
}

// OptimizationReport is the API response for GET /api/v1/projects/{id}/optimize.
type OptimizationReport struct {
	ProjectID         int64               `json:"projectID"`
	Ref               string              `json:"ref"`
	CommitSHA         string              `json:"commitSHA"`
	PipelineID        int64               `json:"pipelineID,omitempty"`
	DeterministicOnly bool                `json:"deterministicOnly"`
	AdvisorEnabled    bool                `json:"advisorEnabled"`
	Summary           OptimizationSummary `json:"summary"`
	Findings          []Finding           `json:"findings"`
}
