package optimizer

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"gitlab-ci-analyzer/internal/sourcemap"
)

type jobSpec struct {
	name         string
	stage        string
	hasNeeds     bool
	dependencies []string
}

// DAGAnalyzer finds stage-barrier bottlenecks and dependencies-without-needs
// opportunities, combining static structure with observed Pipeline X-Ray timings.
type DAGAnalyzer struct{}

// Name returns the analyzer identifier.
func (DAGAnalyzer) Name() string { return "dag" }

// Analyze inspects stages, job dependencies, needs edges, and optional X-Ray durations.
func (DAGAnalyzer) Analyze(_ context.Context, input AnalysisInput) []Finding {
	stages, jobs := extractPipelineGraph(input.MergedDoc, input.Files)
	if len(jobs) == 0 {
		return nil
	}

	durations := make(map[string]float64)
	if input.XRay != nil {
		for _, j := range input.XRay.Jobs {
			if j.TotalSeconds > 0 {
				durations[j.Name] = j.TotalSeconds
			}
		}
	}

	stageIndex := make(map[string]int, len(stages))
	for i, s := range stages {
		stageIndex[s] = i
	}
	jobsByStage := make(map[string][]jobSpec)
	stageMaxDur := make(map[string]float64)
	stageMinDur := make(map[string]float64)
	for _, j := range jobs {
		jobsByStage[j.stage] = append(jobsByStage[j.stage], j)
		if d, ok := durations[j.name]; ok {
			if d > stageMaxDur[j.stage] {
				stageMaxDur[j.stage] = d
			}
			if cur, exists := stageMinDur[j.stage]; !exists || d < cur {
				stageMinDur[j.stage] = d
			}
		}
	}

	findings := make([]Finding, 0)
	jobsWithNeeds := 0
	for _, j := range jobs {
		if j.hasNeeds {
			jobsWithNeeds++
		}
	}

	// DAG-001: jobs using `dependencies:` without `needs:`.
	for _, j := range jobs {
		if len(j.dependencies) == 0 || j.hasNeeds {
			continue
		}
		var saved float64
		if idx, ok := stageIndex[j.stage]; ok && idx > 0 {
			prevStage := stages[idx-1]
			prevMax := stageMaxDur[prevStage]
			var depMax float64
			for _, dep := range j.dependencies {
				if d, ok := durations[dep]; ok && d > depMax {
					depMax = d
				}
			}
			if prevMax > depMax && depMax > 0 {
				saved = math.Round((prevMax-depMax)*10) / 10
			}
		}

		needsYAML := buildNeedsYAML(j.name, j.dependencies)
		summary := fmt.Sprintf("Job `%s` specifies `dependencies: [%s]` without `needs:`, so it still waits for the entire previous stage barrier.", j.name, strings.Join(j.dependencies, ", "))
		if saved > 0 {
			summary += fmt.Sprintf(" Based on Pipeline X-Ray timings, switching to `needs:` could start it ~%.1fs earlier.", saved)
		}

		findings = append(findings, Finding{
			RuleID:                "DAG-001",
			Title:                 fmt.Sprintf("Replace stage barrier with `needs:` on `%s`", j.name),
			Category:              CategoryDAG,
			Severity:              SeverityMedium,
			Confidence:            ConfidenceHigh,
			Summary:               summary,
			Recommendation:        "Add `needs:` mirroring the declared `dependencies:` list so this job starts immediately after its required artifact producers finish.",
			Caveat:                "Verify this job has no implicit ordering dependency on other jobs in the previous stage (such as shared deployment environments or external state).",
			Locations:             []Location{jobLocationFromSourceMap(input.SourceMap, j.name, "dependencies")},
			SuggestedYAML:         needsYAML,
			EstimatedSecondsSaved: saved,
		})
	}

	// DAG-002: stage-barrier bottlenecks backed by X-Ray timing spread (or wide static stage pipelines).
	emittedBarrier := false
	for i := 1; i < len(stages); i++ {
		prevStage := stages[i-1]
		curStage := stages[i]
		prevJobs := jobsByStage[prevStage]
		if len(prevJobs) < 2 {
			continue
		}
		spread := stageMaxDur[prevStage] - stageMinDur[prevStage]
		if spread < 15 {
			continue
		}
		waiting := make([]string, 0)
		locs := make([]Location, 0)
		for _, j := range jobsByStage[curStage] {
			if !j.hasNeeds {
				waiting = append(waiting, j.name)
				locs = append(locs, jobLocationFromSourceMap(input.SourceMap, j.name, "stage"))
			}
		}
		if len(waiting) == 0 {
			continue
		}
		sort.Strings(waiting)
		emittedBarrier = true
		findings = append(findings, Finding{
			RuleID:                "DAG-002",
			Title:                 fmt.Sprintf("Stage barrier `%s` -> `%s` has %.0fs job spread", prevStage, curStage, spread),
			Category:              CategoryDAG,
			Severity:              SeverityMedium,
			Confidence:            ConfidenceMedium,
			Summary:               fmt.Sprintf("Stage `%s` ranges from %.1fs to %.1fs, blocking downstream job(s) without `needs:`: %s.", prevStage, stageMinDur[prevStage], stageMaxDur[prevStage], strings.Join(waiting, ", ")),
			Recommendation:        "Introduce explicit `needs:` edges on independent downstream jobs so they start as soon as their specific upstream jobs finish rather than waiting for the slowest peer.",
			Caveat:                "Do not bypass stage gates that intentionally prevent deployments before tests/security scans complete.",
			Locations:             locs,
			EstimatedSecondsSaved: math.Round(spread*10) / 10,
		})
	}

	if !emittedBarrier && len(stages) >= 3 && len(jobs) >= 3 && jobsWithNeeds == 0 {
		findings = append(findings, Finding{
			RuleID:         "DAG-002",
			Title:          "Pipeline uses strict stage barriers with zero `needs:` edges",
			Category:       CategoryDAG,
			Severity:       SeverityLow,
			Confidence:     ConfidenceMedium,
			Summary:        fmt.Sprintf("Detected %d stages and %d jobs with no DAG `needs:` declarations; every job waits for all jobs in earlier stages.", len(stages), len(jobs)),
			Recommendation: "Run Pipeline X-Ray on a recent pipeline to identify the critical path, then add targeted `needs:` edges for independent build/test/lint jobs.",
			Caveat:         "Preserve stage barriers before release/deploy jobs where full prior-stage success is required.",
			Locations:      []Location{},
		})
	}

	return findings
}

func extractPipelineGraph(merged *sourcemap.ParsedFile, files []*sourcemap.ParsedFile) ([]string, []jobSpec) {
	doc := merged
	if doc == nil || len(doc.TopLevel) == 0 {
		if len(files) > 0 {
			doc = files[len(files)-1]
		}
	}
	if doc == nil {
		return nil, nil
	}

	stages := []string{"test"}
	if stNode, ok := doc.TopLevel["stages"]; ok {
		if parsed := nodeStringList(stNode); len(parsed) > 0 {
			stages = parsed
		}
	}

	jobs := make([]jobSpec, 0)
	for _, name := range doc.TopOrder {
		if strings.HasPrefix(name, ".") || isReservedTopKey(name) {
			continue
		}
		node := unwrapAlias(doc.TopLevel[name])
		if node == nil || node.Kind != yaml.MappingNode {
			continue
		}
		spec := jobSpec{name: name, stage: "test"}
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i].Value
			v := unwrapAlias(node.Content[i+1])
			switch k {
			case "stage":
				if v != nil && v.Kind == yaml.ScalarNode && strings.TrimSpace(v.Value) != "" {
					spec.stage = strings.TrimSpace(v.Value)
				}
			case "needs":
				spec.hasNeeds = true
			case "dependencies":
				spec.dependencies = nodeStringList(v)
			}
		}
		jobs = append(jobs, spec)
	}
	return stages, jobs
}

func nodeStringList(n *yaml.Node) []string {
	n = unwrapAlias(n)
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	out := make([]string, 0, len(n.Content))
	for _, item := range n.Content {
		item = unwrapAlias(item)
		if item != nil && item.Kind == yaml.ScalarNode && strings.TrimSpace(item.Value) != "" {
			out = append(out, strings.TrimSpace(item.Value))
		}
	}
	return out
}

func buildNeedsYAML(jobName string, deps []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s:\n  needs:\n", jobName)
	for _, d := range deps {
		fmt.Fprintf(&b, "    - job: %s\n      artifacts: true\n", d)
	}
	return strings.TrimSpace(b.String())
}
