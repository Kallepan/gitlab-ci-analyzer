package optimizer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"gitlab-ci-analyzer/internal/sourcemap"
)

var dryTargetKeys = []string{"script", "before_script", "rules", "variables"}

type blockOccurrence struct {
	file      string
	jobName   string
	key       string
	startLine int
	endLine   int
	lineCount int
	canonical string
	hash      string
	tokens    map[string]bool
	rawYAML   string
	node      *yaml.Node
}

// DRYAnalyzer detects exact and near-duplicate script, before_script, rules,
// and variables blocks across non-hidden jobs (ADR-0006).
type DRYAnalyzer struct{}

// Name returns the analyzer identifier.
func (DRYAnalyzer) Name() string { return "dry" }

// Analyze scans parsed YAML files for duplicated blocks.
func (DRYAnalyzer) Analyze(_ context.Context, input AnalysisInput) []Finding {
	byKey := make(map[string][]blockOccurrence)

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
				v := jobNode.Content[i+1]
				if !containsString(dryTargetKeys, k.Value) {
					continue
				}
				if v.Tag == "!reference" || v.Kind == yaml.AliasNode {
					continue
				}
				lineCount := nodeLineCount(k, v)
				if lineCount < 2 {
					continue
				}
				canon := canonicalizeNode(v)
				if len(canon) < 24 {
					continue
				}
				h := sha256.Sum256([]byte(canon))
				rawYAML, _ := yaml.Marshal(map[string]any{k.Value: nodeToInterface(v)})
				occ := blockOccurrence{
					file:      pf.Path,
					jobName:   jobName,
					key:       k.Value,
					startLine: k.Line,
					endLine:   maxLine(v, k.Line),
					lineCount: lineCount,
					canonical: canon,
					hash:      hex.EncodeToString(h[:8]),
					tokens:    tokenize(canon),
					rawYAML:   strings.TrimSpace(string(rawYAML)),
					node:      v,
				}
				byKey[k.Value] = append(byKey[k.Value], occ)
			}
		}
	}

	findings := make([]Finding, 0)
	for _, key := range dryTargetKeys {
		occs := byKey[key]
		if len(occs) < 2 {
			continue
		}

		// Group exact structural duplicates first.
		groups := make(map[string][]blockOccurrence)
		for _, o := range occs {
			groups[o.hash] = append(groups[o.hash], o)
		}

		matchedExact := make(map[string]bool)
		hashes := make([]string, 0, len(groups))
		for h := range groups {
			hashes = append(hashes, h)
		}
		sort.Strings(hashes)

		for _, h := range hashes {
			grp := groups[h]
			if len(grp) < 2 {
				continue
			}
			for _, o := range grp {
				matchedExact[o.file+":"+o.jobName+":"+o.key] = true
			}
			sameFile := allSameFile(grp)
			locs := make([]Location, 0, len(grp))
			jobNames := make([]string, 0, len(grp))
			for _, o := range grp {
				locs = append(locs, Location{
					File:      o.file,
					StartLine: o.startLine,
					EndLine:   o.endLine,
					JobName:   o.jobName,
					Key:       o.key,
				})
				jobNames = append(jobNames, o.jobName)
			}
			sort.Strings(jobNames)
			saved := grp[0].lineCount * (len(grp) - 1)

			templateName := ".shared_" + strings.ReplaceAll(key, "_", "") + "_" + h[:4]
			rec, suggested := buildDRYSuggestion(key, templateName, grp[0].rawYAML, jobNames, sameFile)

			severity := SeverityMedium
			if saved >= 8 || len(grp) >= 3 {
				severity = SeverityHigh
			}

			findings = append(findings, Finding{
				RuleID:              "DRY-001",
				Title:               fmt.Sprintf("Duplicated %s block across %d jobs", key, len(grp)),
				Category:            CategoryDRY,
				Severity:            severity,
				Confidence:          ConfidenceHigh,
				Summary:             fmt.Sprintf("Exact structural duplicate of `%s` found in: %s.", key, strings.Join(jobNames, ", ")),
				Recommendation:      rec,
				Locations:           locs,
				SuggestedYAML:       suggested,
				EstimatedLinesSaved: saved,
			})
		}

		// Pairwise Jaccard similarity for near-duplicates: compare unmatched occurrences
		// against other unmatched occurrences and one representative from each exact group.
		candidates := make([]blockOccurrence, 0, len(occs))
		for _, o := range occs {
			if !matchedExact[o.file+":"+o.jobName+":"+o.key] {
				candidates = append(candidates, o)
			}
		}
		for _, h := range hashes {
			if len(groups[h]) >= 2 {
				candidates = append(candidates, groups[h][0])
			}
		}
		used := make(map[int]bool)
		for i := 0; i < len(candidates); i++ {
			if used[i] || len(candidates[i].tokens) < 4 {
				continue
			}
			for j := i + 1; j < len(candidates); j++ {
				if used[j] || len(candidates[j].tokens) < 4 {
					continue
				}
				if candidates[i].hash == candidates[j].hash {
					continue
				}
				if matchedExact[candidates[i].file+":"+candidates[i].jobName+":"+candidates[i].key] &&
					matchedExact[candidates[j].file+":"+candidates[j].jobName+":"+candidates[j].key] {
					continue
				}
				sim := jaccard(candidates[i].tokens, candidates[j].tokens)
				if sim < 0.70 {
					continue
				}
				used[i] = true
				used[j] = true
				a, b := candidates[i], candidates[j]
				sameFile := a.file == b.file
				rec := "Extract the shared portion into a hidden `.template` job and reuse it via `extends:` or `!reference`, overriding only the differing lines."
				if sameFile {
					rec = "Extract the common lines into a YAML anchor (`&shared`) or hidden `.template` in the same file and parameterize differences with job `variables:`."
				}
				saved := max(min(a.lineCount, b.lineCount)-1, 1)
				findings = append(findings, Finding{
					RuleID:         "DRY-002",
					Title:          fmt.Sprintf("Near-duplicate %s block (%.0f%% similar)", key, sim*100),
					Category:       CategoryDRY,
					Severity:       SeverityLow,
					Confidence:     ConfidenceMedium,
					Summary:        fmt.Sprintf("Jobs `%s` and `%s` share %.0f%% of their `%s` tokens.", a.jobName, b.jobName, sim*100, key),
					Recommendation: rec,
					Locations: []Location{
						{File: a.file, StartLine: a.startLine, EndLine: a.endLine, JobName: a.jobName, Key: a.key},
						{File: b.file, StartLine: b.startLine, EndLine: b.endLine, JobName: b.jobName, Key: b.key},
					},
					EstimatedLinesSaved: saved,
				})
				break
			}
		}
	}

	return findings
}

func buildDRYSuggestion(key, templateName, rawYAML string, jobNames []string, sameFile bool) (string, string) {
	indented := indentBlock(rawYAML, "  ")
	if sameFile {
		anchorName := strings.TrimPrefix(templateName, ".")
		rec := fmt.Sprintf("Occurrences share the same file — extract `%s` into a hidden template (`%s`) with `extends:` or a local YAML anchor (`&%s`).", key, templateName, anchorName)
		var b strings.Builder
		fmt.Fprintf(&b, "%s:\n%s\n\n", templateName, indented)
		for _, j := range jobNames {
			fmt.Fprintf(&b, "%s:\n  extends: %s\n", j, templateName)
		}
		return rec, strings.TrimSpace(b.String())
	}

	// Never suggest YAML anchors across files (YAML 1.2 anchors are same-file scoped).
	rec := fmt.Sprintf("Duplicates span multiple files — define a shared hidden template (`%s`) in an included file and reuse via `extends:` or `!reference [%s, %s]` (YAML anchors do not cross files).", templateName, templateName, key)
	var b strings.Builder
	fmt.Fprintf(&b, "# In a shared included file:\n%s:\n%s\n\n", templateName, indented)
	for _, j := range jobNames {
		fmt.Fprintf(&b, "%s:\n  %s: !reference [%s, %s]\n", j, key, templateName, key)
	}
	return rec, strings.TrimSpace(b.String())
}

func canonicalizeNode(n *yaml.Node) string {
	n = unwrapAlias(n)
	if n == nil {
		return ""
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return strings.TrimSpace(n.Value)
	case yaml.SequenceNode:
		parts := make([]string, 0, len(n.Content))
		for _, c := range n.Content {
			parts = append(parts, canonicalizeNode(c))
		}
		return "[" + strings.Join(parts, "|") + "]"
	case yaml.MappingNode:
		type kv struct{ k, v string }
		pairs := make([]kv, 0, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			pairs = append(pairs, kv{
				k: strings.TrimSpace(n.Content[i].Value),
				v: canonicalizeNode(n.Content[i+1]),
			})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].k < pairs[j].k })
		parts := make([]string, 0, len(pairs))
		for _, p := range pairs {
			parts = append(parts, p.k+"="+p.v)
		}
		return "{" + strings.Join(parts, ";") + "}"
	default:
		return ""
	}
}

func nodeToInterface(n *yaml.Node) any {
	n = unwrapAlias(n)
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Value
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			out = append(out, nodeToInterface(c))
		}
		return out
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			out[n.Content[i].Value] = nodeToInterface(n.Content[i+1])
		}
		return out
	default:
		return nil
	}
}

func tokenize(s string) map[string]bool {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' && r != '.'
	})
	set := make(map[string]bool, len(fields))
	for _, f := range fields {
		if len(f) >= 2 {
			set[f] = true
		}
	}
	return set
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func allSameFile(occs []blockOccurrence) bool {
	if len(occs) <= 1 {
		return true
	}
	first := occs[0].file
	for _, o := range occs[1:] {
		if o.file != first {
			return false
		}
	}
	return true
}

func indentBlock(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = prefix + line
	}
	return strings.Join(lines, "\n")
}

func nodeLineCount(k, v *yaml.Node) int {
	end := maxLine(v, k.Line)
	count := end - k.Line + 1
	if count < 1 {
		return 1
	}
	return count
}

func maxLine(n *yaml.Node, cur int) int {
	if n == nil {
		return cur
	}
	if n.Line > cur {
		cur = n.Line
	}
	if n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "\n") {
		extra := strings.Count(strings.TrimSuffix(n.Value, "\n"), "\n")
		if n.Line+extra > cur {
			cur = n.Line + extra
		}
	}
	for _, c := range n.Content {
		cur = maxLine(c, cur)
	}
	return cur
}

func unwrapAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func isReservedTopKey(name string) bool {
	switch name {
	case "default", "include", "stages", "variables", "workflow", "image",
		"services", "before_script", "after_script", "cache", "artifacts", "pages", "spec":
		return true
	default:
		return false
	}
}

func jobLocationFromSourceMap(sm *sourcemap.SourceMapReport, jobName, key string) Location {
	if sm == nil {
		return Location{JobName: jobName, Key: key}
	}
	for _, j := range sm.Jobs {
		if j.JobName != jobName {
			continue
		}
		if key != "" {
			for _, kp := range j.Keys {
				if kp.Key == key && kp.Origin.File != "" {
					return Location{
						File:      kp.Origin.File,
						StartLine: kp.Origin.StartLine,
						EndLine:   kp.Origin.EndLine,
						JobName:   jobName,
						Key:       key,
					}
				}
			}
		}
		return Location{
			File:      j.DefinedAt.File,
			StartLine: j.DefinedAt.StartLine,
			EndLine:   j.DefinedAt.EndLine,
			JobName:   jobName,
			Key:       key,
		}
	}
	return Location{JobName: jobName, Key: key}
}
