package optimizer

import (
	"context"
	"fmt"
	"math"
	"strings"

	"gopkg.in/yaml.v3"

	"gitlab-ci-analyzer/internal/xray"
)

var readOnlyJobHints = []string{"test", "lint", "check", "verify", "scan", "audit", "vet", "typecheck"}

// AntiPatternAnalyzer checks deterministic GitLab CI hygiene and performance rules.
type AntiPatternAnalyzer struct{}

// Name returns the analyzer identifier.
func (AntiPatternAnalyzer) Name() string { return "antipatterns" }

// Analyze scans jobs for unpinned images, cache push waste, missing artifact expiry,
// and high runner overhead observed in Pipeline X-Ray.
func (AntiPatternAnalyzer) Analyze(_ context.Context, input AnalysisInput) []Finding {
	findings := make([]Finding, 0)
	xrayByJob := make(map[string]xray.JobBreakdown)
	if input.XRay != nil {
		for _, j := range input.XRay.Jobs {
			xrayByJob[j.Name] = j
		}
	}

	seenRules := make(map[string]bool)
	emitOnce := func(f Finding) {
		key := f.RuleID + ":"
		if len(f.Locations) > 0 {
			key += f.Locations[0].JobName
		}
		if seenRules[key] {
			return
		}
		seenRules[key] = true
		findings = append(findings, f)
	}

	for _, pf := range input.Files {
		if pf == nil {
			continue
		}
		for _, jobName := range pf.TopOrder {
			if strings.HasPrefix(jobName, ".") || isReservedTopKey(jobName) {
				continue
			}
			jobNode := unwrapAlias(pf.TopLevel[jobName])
			if jobNode == nil || jobNode.Kind != yaml.MappingNode {
				continue
			}
			for i := 0; i+1 < len(jobNode.Content); i += 2 {
				k := jobNode.Content[i]
				v := unwrapAlias(jobNode.Content[i+1])
				loc := Location{
					File:      pf.Path,
					StartLine: k.Line,
					EndLine:   maxLine(v, k.Line),
					JobName:   jobName,
					Key:       k.Value,
				}

				switch k.Value {
				case "image":
					img := extractImageName(v)
					if isUnpinnedImage(img) {
						emitOnce(Finding{
							RuleID:         "CI-IMG-001",
							Title:          fmt.Sprintf("Unpinned container image in `%s`", jobName),
							Category:       CategoryMaintainability,
							Severity:       SeverityLow,
							Confidence:     ConfidenceHigh,
							Summary:        fmt.Sprintf("Image `%s` uses `:latest` or omits an explicit tag/digest, risking non-reproducible builds.", img),
							Recommendation: "Pin an immutable version tag (e.g., `golang:1.27.4-alpine`) or `@sha256:` digest.",
							Locations:      []Location{loc},
						})
					}

				case "cache":
					if isReadOnlyJob(jobName) && !cacheHasPullPolicy(v) {
						var saved float64
						if xr, ok := xrayByJob[jobName]; ok {
							for _, p := range xr.Phases {
								if p.Category == xray.CategoryCacheArchive {
									saved = math.Round(p.DurationSeconds*10) / 10
								}
							}
						}
						summary := fmt.Sprintf("Job `%s` looks read-only/validation-focused but uses default `cache:policy: pull-push`, spending time re-uploading cache archives.", jobName)
						if saved > 0 {
							summary += fmt.Sprintf(" Pipeline X-Ray measured %.1fs in `archive_cache`.", saved)
						}
						emitOnce(Finding{
							RuleID:                "CI-CACHE-001",
							Title:                 fmt.Sprintf("Use `cache:policy: pull` on `%s`", jobName),
							Category:              CategoryPerformance,
							Severity:              SeverityMedium,
							Confidence:            ConfidenceMedium,
							Summary:               summary,
							Recommendation:        "Set `policy: pull` so read-only jobs reuse caches without paying archive/upload overhead.",
							Locations:             []Location{loc},
							SuggestedYAML:         fmt.Sprintf("%s:\n  cache:\n    policy: pull", jobName),
							EstimatedSecondsSaved: saved,
						})
					}

				case "artifacts":
					if v != nil && v.Kind == yaml.MappingNode && !mappingHasKey(v, "expire_in") {
						emitOnce(Finding{
							RuleID:         "CI-ART-001",
							Title:          fmt.Sprintf("Missing `artifacts:expire_in` on `%s`", jobName),
							Category:       CategoryMaintainability,
							Severity:       SeverityLow,
							Confidence:     ConfidenceHigh,
							Summary:        fmt.Sprintf("Job `%s` uploads artifacts without an explicit `expire_in`, relying on instance defaults that can bloat storage.", jobName),
							Recommendation: "Add an explicit retention window (e.g., `expire_in: 7 days`).",
							Locations:      []Location{loc},
							SuggestedYAML:  fmt.Sprintf("%s:\n  artifacts:\n    expire_in: 7 days", jobName),
						})
					}
				}
			}
		}
	}

	// X-Ray-backed runner overhead check.
	if input.XRay != nil {
		for _, j := range input.XRay.Jobs {
			if j.DurationSeconds < 20 {
				continue
			}
			var overhead float64
			for _, p := range j.Phases {
				switch p.Category {
				case xray.CategoryPrepare, xray.CategorySources, xray.CategoryCacheRestore,
					xray.CategoryArtifactsDownload, xray.CategoryCacheArchive,
					xray.CategoryArtifactsUpload, xray.CategoryCleanup:
					overhead += p.DurationSeconds
				}
			}
			ratio := overhead / j.DurationSeconds
			if overhead >= 15 && ratio >= 0.50 {
				emitOnce(Finding{
					RuleID:         "CI-XRAY-001",
					Title:          fmt.Sprintf("High runner overhead (%.0f%%) on `%s`", ratio*100, j.Name),
					Category:       CategoryPerformance,
					Severity:       SeverityHigh,
					Confidence:     ConfidenceHigh,
					Summary:        fmt.Sprintf("Non-script runner overhead took %.1fs out of %.1fs (%.0f%%) in job `%s`.", overhead, j.DurationSeconds, ratio*100, j.Name),
					Recommendation: "Check the Pipeline X-Ray drill-down for the dominant phase: slim container images (`prepare`), set `GIT_DEPTH` (`sources`), switch read-only jobs to `cache:policy: pull`, or narrow artifact globs.",
					Locations:      []Location{jobLocationFromSourceMap(input.SourceMap, j.Name, "")},
				})
			}
		}
	}

	return findings
}

func extractImageName(v *yaml.Node) string {
	if v == nil {
		return ""
	}
	if v.Kind == yaml.ScalarNode {
		return strings.TrimSpace(v.Value)
	}
	if v.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(v.Content); i += 2 {
			if v.Content[i].Value == "name" {
				return strings.TrimSpace(v.Content[i+1].Value)
			}
		}
	}
	return ""
}

func isUnpinnedImage(img string) bool {
	if img == "" || strings.Contains(img, "$") {
		return false
	}
	if strings.Contains(img, "@sha256:") {
		return false
	}
	// Strip optional registry host:port prefix before checking for a tag colon.
	lastSlash := strings.LastIndexByte(img, '/')
	lastColon := strings.LastIndexByte(img, ':')
	if lastColon == -1 || lastColon < lastSlash {
		return true
	}
	tag := img[lastColon+1:]
	return strings.EqualFold(tag, "latest") || tag == ""
}

func isReadOnlyJob(name string) bool {
	lower := strings.ToLower(name)
	for _, hint := range readOnlyJobHints {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

func cacheHasPullPolicy(v *yaml.Node) bool {
	if v == nil {
		return false
	}
	if v.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(v.Content); i += 2 {
			if v.Content[i].Value == "policy" && strings.EqualFold(strings.TrimSpace(v.Content[i+1].Value), "pull") {
				return true
			}
		}
	}
	if v.Kind == yaml.SequenceNode {
		if len(v.Content) == 0 {
			return false
		}
		for _, item := range v.Content {
			if !cacheHasPullPolicy(unwrapAlias(item)) {
				return false
			}
		}
		return true
	}
	return false
}

func mappingHasKey(m *yaml.Node, key string) bool {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return true
		}
	}
	return false
}
