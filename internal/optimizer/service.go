package optimizer

import (
	"context"
	"fmt"

	"gitlab-ci-analyzer/internal/sourcemap"
	"gitlab-ci-analyzer/internal/xray"
)

// Service orchestrates Config Source Mapping, optional Pipeline X-Ray timings,
// and deterministic optimization analysis (ADR-0006).
type Service struct {
	sourceMap *sourcemap.Service
	xray      *xray.Service
	engine    *Engine
}

// NewService constructs an optimization Service.
func NewService(sourceMap *sourcemap.Service, xraySvc *xray.Service, engine *Engine) *Service {
	if engine == nil {
		engine = NewEngine()
	}
	return &Service{
		sourceMap: sourceMap,
		xray:      xraySvc,
		engine:    engine,
	}
}

// Analyze fetches config source mapping (and optional pipeline timings) and runs all analyzers.
func (s *Service) Analyze(
	ctx context.Context,
	projectID int64,
	ref string,
	commitSHA string,
	entryFile string,
	pipelineID int64,
	forceRefresh bool,
) (*OptimizationReport, error) {
	sm, err := s.sourceMap.Analyze(ctx, projectID, ref, commitSHA, entryFile, forceRefresh)
	if err != nil {
		return nil, fmt.Errorf("source map analysis: %w", err)
	}

	parsedFiles := make([]*sourcemap.ParsedFile, 0, len(sm.Files))
	for _, f := range sm.Files {
		pf, parseErr := sourcemap.ParseYAMLFile(f.Path, f.Project, f.Ref, f.Content)
		if parseErr != nil {
			continue
		}
		parsedFiles = append(parsedFiles, pf)
	}

	var mergedDoc *sourcemap.ParsedFile
	if sm.MergedYAML != "" {
		mergedDoc, _ = sourcemap.ParseYAMLFile("merged_yaml", "", "", sm.MergedYAML)
	}

	var xr *xray.PipelineXRay
	if pipelineID > 0 && s.xray != nil {
		// X-Ray enrichment is best-effort so static YAML optimizations still work if traces fail.
		if res, xrErr := s.xray.AnalyzePipeline(ctx, projectID, pipelineID, forceRefresh); xrErr == nil {
			xr = res
		}
	}

	return s.engine.Analyze(ctx, AnalysisInput{
		ProjectID: projectID,
		Ref:       sm.Ref,
		CommitSHA: sm.CommitSHA,
		SourceMap: sm,
		Files:     parsedFiles,
		MergedDoc: mergedDoc,
		XRay:      xr,
	}, pipelineID)
}
