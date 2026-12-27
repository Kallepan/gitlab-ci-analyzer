package optimizer

import (
	"context"
	"fmt"
	"math"
	"sort"
)

// Engine runs composable deterministic analyzers and an optional RefactorAdvisor.
type Engine struct {
	analyzers []Analyzer
	advisor   RefactorAdvisor
}

// NewEngine creates the default v1 deterministic optimization engine with NoopAdvisor.
func NewEngine() *Engine {
	return &Engine{
		analyzers: []Analyzer{
			DRYAnalyzer{},
			DAGAnalyzer{},
			AntiPatternAnalyzer{},
		},
		advisor: NoopAdvisor{},
	}
}

// Analyze executes all registered analyzers deterministically and summarizes impact.
func (e *Engine) Analyze(ctx context.Context, input AnalysisInput, pipelineID int64) (*OptimizationReport, error) {
	findings := make([]Finding, 0)
	for _, a := range e.analyzers {
		findings = append(findings, a.Analyze(ctx, input)...)
	}

	sort.SliceStable(findings, func(i, j int) bool {
		si, sj := severityRank(findings[i].Severity), severityRank(findings[j].Severity)
		if si != sj {
			return si > sj
		}
		if findings[i].EstimatedSecondsSaved != findings[j].EstimatedSecondsSaved {
			return findings[i].EstimatedSecondsSaved > findings[j].EstimatedSecondsSaved
		}
		if findings[i].EstimatedLinesSaved != findings[j].EstimatedLinesSaved {
			return findings[i].EstimatedLinesSaved > findings[j].EstimatedLinesSaved
		}
		if findings[i].RuleID != findings[j].RuleID {
			return findings[i].RuleID < findings[j].RuleID
		}
		return findings[i].Title < findings[j].Title
	})

	advisor := e.advisor
	if advisor == nil {
		advisor = NoopAdvisor{}
	}
	var err error
	if advisor.Enabled() {
		findings, err = advisor.Enrich(ctx, findings)
		if err != nil {
			return nil, fmt.Errorf("refactor advisor: %w", err)
		}
	}

	summary := OptimizationSummary{
		TotalFindings: len(findings),
		ByCategory:    make(map[string]int),
	}
	for i := range findings {
		findings[i].ID = fmt.Sprintf("%s-%02d", findings[i].RuleID, i+1)
		switch findings[i].Severity {
		case SeverityHigh:
			summary.HighCount++
		case SeverityMedium:
			summary.MediumCount++
		default:
			summary.LowCount++
		}
		summary.ByCategory[findings[i].Category]++
		summary.EstimatedLinesSaved += findings[i].EstimatedLinesSaved
		summary.EstimatedSecSaved += findings[i].EstimatedSecondsSaved
	}
	summary.EstimatedSecSaved = math.Round(summary.EstimatedSecSaved*10) / 10

	return &OptimizationReport{
		ProjectID:         input.ProjectID,
		Ref:               input.Ref,
		CommitSHA:         input.CommitSHA,
		PipelineID:        pipelineID,
		DeterministicOnly: !advisor.Enabled(),
		AdvisorEnabled:    advisor.Enabled(),
		Summary:           summary,
		Findings:          findings,
	}, nil
}

func severityRank(sev string) int {
	switch sev {
	case SeverityHigh:
		return 3
	case SeverityMedium:
		return 2
	default:
		return 1
	}
}
