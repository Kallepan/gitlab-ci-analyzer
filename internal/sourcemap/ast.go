package sourcemap

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var inputExprRegex = regexp.MustCompile(`\$\[\[\s*inputs\.([A-Za-z0-9_-]+)(?:\s*\|[^]]*)?\s*\]\]`)

// globalKeywords are reserved top-level GitLab CI keys that are not job definitions.
var globalKeywords = map[string]bool{
	"default":       true,
	"include":       true,
	"stages":        true,
	"variables":     true,
	"workflow":      true,
	"image":         true,
	"services":      true,
	"before_script": true,
	"after_script":  true,
	"cache":         true,
	"artifacts":     true,
	"pages":         true,
	"spec":          true,
}

// ParsedFile holds the yaml.v3 AST and indexed metadata for a single raw CI YAML file.
type ParsedFile struct {
	Path         string
	Project      string
	Ref          string
	Content      string
	Root         *yaml.Node
	TopLevel     map[string]*yaml.Node
	KeyNodes     map[string]*yaml.Node
	TopOrder     []string
	Anchors      map[string]*yaml.Node
	SpecDefaults map[string]string
	Inputs       map[string]string
}

// ParseYAMLFile parses single- or multi-document raw YAML (including GitLab CI/CD
// component `spec: inputs: ... ---` headers) preserving exact line/column metadata.
func ParseYAMLFile(path, project, ref, content string) (*ParsedFile, error) {
	return ParseYAMLFileWithInputs(path, project, ref, content, nil)
}

// ParseYAMLFileWithInputs parses raw YAML and merges spec input defaults with caller overrides
// for interpolating `$[[ inputs.<name> ]]` placeholders in job/template names.
func ParseYAMLFileWithInputs(path, project, ref, content string, inputOverrides map[string]string) (*ParsedFile, error) {
	pf := &ParsedFile{
		Path:         path,
		Project:      project,
		Ref:          ref,
		Content:      content,
		TopLevel:     make(map[string]*yaml.Node),
		KeyNodes:     make(map[string]*yaml.Node),
		Anchors:      make(map[string]*yaml.Node),
		SpecDefaults: make(map[string]string),
		Inputs:       make(map[string]string),
	}

	if strings.TrimSpace(content) != "" {
		dec := yaml.NewDecoder(strings.NewReader(content))
		for {
			var doc yaml.Node
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("parse YAML %s: %w", path, err)
			}
			if pf.Root == nil {
				pf.Root = &doc
			}
			root := unwrapDocument(&doc)
			if root != nil && root.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(root.Content); i += 2 {
					k := root.Content[i]
					v := root.Content[i+1]
					if k.Kind != yaml.ScalarNode {
						continue
					}
					if k.Value == "spec" {
						extractSpecDefaults(v, pf.SpecDefaults)
					}
					if _, exists := pf.TopLevel[k.Value]; !exists {
						pf.TopOrder = append(pf.TopOrder, k.Value)
					}
					pf.TopLevel[k.Value] = v
					pf.KeyNodes[k.Value] = k
				}
			}
			indexAnchors(root, pf.Anchors)
		}
	}

	for k, v := range pf.SpecDefaults {
		pf.Inputs[k] = v
	}
	for k, v := range inputOverrides {
		pf.Inputs[k] = v
	}

	return pf, nil
}

func extractSpecDefaults(specNode *yaml.Node, out map[string]string) {
	specNode = resolveAlias(specNode)
	if specNode == nil || specNode.Kind != yaml.MappingNode {
		return
	}
	inputsNode := findSubkey(specNode, "inputs")
	inputsNode = resolveAlias(inputsNode)
	if inputsNode == nil || inputsNode.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(inputsNode.Content); i += 2 {
		name := strings.TrimSpace(inputsNode.Content[i].Value)
		defSpec := resolveAlias(inputsNode.Content[i+1])
		if defSpec == nil || defSpec.Kind != yaml.MappingNode {
			continue
		}
		defVal := resolveAlias(findSubkey(defSpec, "default"))
		if defVal != nil && defVal.Kind == yaml.ScalarNode {
			out[name] = defVal.Value
		}
	}
}

func interpolateInputs(s string, inputs map[string]string) string {
	if len(inputs) == 0 || !strings.Contains(s, "$[[") {
		return s
	}
	return inputExprRegex.ReplaceAllStringFunc(s, func(match string) string {
		m := inputExprRegex.FindStringSubmatch(match)
		if len(m) < 2 {
			return match
		}
		if val, ok := inputs[m[1]]; ok {
			return val
		}
		return match
	})
}

// ExtractIncludes reads top-level include directives from a parsed YAML file.
func ExtractIncludes(pf *ParsedFile) []IncludeNode {
	if pf == nil {
		return nil
	}
	incNode, ok := pf.TopLevel["include"]
	if !ok || incNode == nil {
		return nil
	}
	incNode = resolveAlias(incNode)

	out := make([]IncludeNode, 0)
	appendString := func(s string, line int) {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return
		}
		incType := "local"
		if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
			incType = "remote"
		}
		out = append(out, IncludeNode{
			Type:     incType,
			Location: trimmed,
			File:     strings.TrimPrefix(trimmed, "/"),
			FromFile: pf.Path,
			Line:     line,
		})
	}

	switch incNode.Kind {
	case yaml.ScalarNode:
		appendString(incNode.Value, incNode.Line)
	case yaml.SequenceNode:
		for _, item := range incNode.Content {
			item = resolveAlias(item)
			if item.Kind == yaml.ScalarNode {
				appendString(item.Value, item.Line)
				continue
			}
			if item.Kind != yaml.MappingNode {
				continue
			}
			fields := mappingToMap(item)
			if local := scalarVal(fields["local"]); local != "" {
				out = append(out, IncludeNode{
					Type:     "local",
					Location: local,
					File:     strings.TrimPrefix(local, "/"),
					FromFile: pf.Path,
					Line:     item.Line,
				})
			} else if proj := scalarVal(fields["project"]); proj != "" {
				ref := scalarVal(fields["ref"])
				for _, f := range scalarOrList(fields["file"]) {
					out = append(out, IncludeNode{
						Type:     "project",
						Location: proj + ":" + f,
						Project:  proj,
						Ref:      ref,
						File:     strings.TrimPrefix(f, "/"),
						FromFile: pf.Path,
						Line:     item.Line,
					})
				}
			} else if tmpl := scalarVal(fields["template"]); tmpl != "" {
				out = append(out, IncludeNode{
					Type:     "template",
					Location: tmpl,
					FromFile: pf.Path,
					Line:     item.Line,
					Error:    "Built-in GitLab template (not stored in repository)",
				})
			} else if comp := scalarVal(fields["component"]); comp != "" {
				var inputs map[string]string
				if inNode := resolveAlias(fields["inputs"]); inNode != nil && inNode.Kind == yaml.MappingNode {
					inputs = make(map[string]string, len(inNode.Content)/2)
					for j := 0; j+1 < len(inNode.Content); j += 2 {
						ik := strings.TrimSpace(inNode.Content[j].Value)
						iv := resolveAlias(inNode.Content[j+1])
						if ik != "" && iv != nil && iv.Kind == yaml.ScalarNode {
							inputs[ik] = iv.Value
						}
					}
				}
				out = append(out, IncludeNode{
					Type:     "component",
					Location: comp,
					Inputs:   inputs,
					FromFile: pf.Path,
					Line:     item.Line,
				})
			} else if rem := scalarVal(fields["remote"]); rem != "" {
				out = append(out, IncludeNode{
					Type:     "remote",
					Location: rem,
					FromFile: pf.Path,
					Line:     item.Line,
					Error:    "Remote URL include (not fetched in air-gap safe mode)",
				})
			}
		}
	}
	return out
}

type rawEntry struct {
	file    *ParsedFile
	keyNode *yaml.Node
	valNode *yaml.Node
	kind    ResolutionKind
}

type rawSection struct {
	name      string
	isGlobal  bool
	isHidden  bool
	definedAt SourceLocation
	extends   []string
	keys      map[string]rawEntry
	keyChain  map[string][]SourceLocation
}

// BuildProvenance builds per-job and global key source mappings from parsed raw files
// (ordered by include precedence: included files first, entry file last) and reconciles
// against GitLab's authoritative mergedYAML output.
func BuildProvenance(files []*ParsedFile, entryFile string, mergedYAML string) ([]JobSourceMap, []KeyProvenance) {
	sections := make(map[string]*rawSection)
	globalAnchors := make(map[string]struct {
		file *ParsedFile
		node *yaml.Node
	})

	for _, pf := range files {
		for name, n := range pf.Anchors {
			globalAnchors[name] = struct {
				file *ParsedFile
				node *yaml.Node
			}{file: pf, node: n}
		}
	}

	for _, pf := range files {
		baseKind := KindIncluded
		if pf.Path == entryFile {
			baseKind = KindDirect
		}
		for _, rawTopKey := range pf.TopOrder {
			valNode := pf.TopLevel[rawTopKey]
			keyNode := pf.KeyNodes[rawTopKey]
			topKey := interpolateInputs(rawTopKey, pf.Inputs)
			isGlobal := globalKeywords[topKey]
			isHidden := !isGlobal && strings.HasPrefix(topKey, ".")

			sec, exists := sections[topKey]
			loc := makeLocation(pf, keyNode, valNode, baseKind, ConfidenceExact, "")
			if !exists {
				sec = &rawSection{
					name:      topKey,
					isGlobal:  isGlobal,
					isHidden:  isHidden,
					definedAt: loc,
					keys:      make(map[string]rawEntry),
					keyChain:  make(map[string][]SourceLocation),
				}
				sections[topKey] = sec
			} else if pf.Path == entryFile {
				sec.definedAt = makeLocation(pf, keyNode, valNode, KindOverridden, ConfidenceExact, "overrides earlier include")
			}

			resolvedVal := resolveAlias(valNode)
			if isGlobal || resolvedVal == nil || resolvedVal.Kind != yaml.MappingNode {
				sec.keys[topKey] = rawEntry{file: pf, keyNode: keyNode, valNode: valNode, kind: baseKind}
				continue
			}

			// Handle YAML merge keys (<<: *anchor) before direct child keys.
			for i := 0; i+1 < len(resolvedVal.Content); i += 2 {
				ck := resolvedVal.Content[i]
				cv := resolvedVal.Content[i+1]
				if ck.Value != "<<" {
					continue
				}
				for _, target := range expandMergeTargets(cv) {
					if target.Kind == yaml.MappingNode {
						for j := 0; j+1 < len(target.Content); j += 2 {
							mk := target.Content[j]
							mv := target.Content[j+1]
							sec.keys[mk.Value] = rawEntry{file: pf, keyNode: mk, valNode: mv, kind: KindAnchor}
						}
					}
				}
			}

			for i := 0; i+1 < len(resolvedVal.Content); i += 2 {
				ck := resolvedVal.Content[i]
				cv := resolvedVal.Content[i+1]
				if ck.Value == "<<" {
					continue
				}
				if ck.Value == "extends" {
					rawExt := scalarOrList(cv)
					sec.extends = make([]string, 0, len(rawExt))
					for _, ext := range rawExt {
						sec.extends = append(sec.extends, interpolateInputs(ext, pf.Inputs))
					}
				}
				if prev, hadPrev := sec.keys[ck.Value]; hadPrev && prev.file.Path != pf.Path {
					prevLoc := makeLocation(prev.file, prev.keyNode, prev.valNode, KindOverridden, ConfidenceExact, "overridden by "+pf.Path)
					sec.keyChain[ck.Value] = append(sec.keyChain[ck.Value], prevLoc)
				}
				sec.keys[ck.Value] = rawEntry{file: pf, keyNode: ck, valNode: cv, kind: baseKind}
			}
		}
	}

	// Recursive lookup for a section key, following extends: chains with cycle guard.
	var lookupEntry func(jobName, key string, visited map[string]bool) (rawEntry, bool)
	lookupEntry = func(jobName, key string, visited map[string]bool) (rawEntry, bool) {
		if visited[jobName] {
			return rawEntry{}, false
		}
		visited[jobName] = true
		sec, ok := sections[jobName]
		if !ok {
			return rawEntry{}, false
		}
		if entry, has := sec.keys[key]; has {
			return entry, true
		}
		for i := len(sec.extends) - 1; i >= 0; i-- {
			if entry, has := lookupEntry(sec.extends[i], key, visited); has {
				return entry, true
			}
		}
		return rawEntry{}, false
	}

	// Recursive !reference [job, key1, key2, ...] resolver with cycle guard and multi-hop chain.
	var resolveReference func(refNode *yaml.Node, visited map[string]bool) (SourceLocation, []SourceLocation, bool)
	resolveReference = func(refNode *yaml.Node, visited map[string]bool) (SourceLocation, []SourceLocation, bool) {
		if refNode == nil || refNode.Tag != "!reference" || refNode.Kind != yaml.SequenceNode || len(refNode.Content) < 2 {
			return SourceLocation{}, nil, false
		}
		segs := make([]string, 0, len(refNode.Content))
		for _, c := range refNode.Content {
			segs = append(segs, c.Value)
		}
		visitKey := strings.Join(segs, ".")
		if visited[visitKey] {
			return SourceLocation{}, nil, false
		}
		visited[visitKey] = true

		targetJob := segs[0]
		targetKey := segs[1]
		entry, ok := lookupEntry(targetJob, targetKey, make(map[string]bool))
		if !ok {
			return SourceLocation{}, nil, false
		}

		// Walk optional deeper mapping segments (e.g. !reference [.tpl, variables, GO_VERSION]).
		keyNode := entry.keyNode
		valNode := entry.valNode
		for _, seg := range segs[2:] {
			resolved := resolveAlias(valNode)
			if resolved == nil || resolved.Kind != yaml.MappingNode {
				break
			}
			kN, vN := findSubkeyPair(resolved, seg)
			if kN == nil {
				break
			}
			keyNode = kN
			valNode = vN
		}

		hopLoc := makeLocation(
			entry.file,
			keyNode,
			valNode,
			KindReferenced,
			ConfidenceExact,
			"!reference ["+strings.Join(segs, ", ")+"]",
		)

		// Follow chained !reference -> !reference recursively.
		if valNode != nil && valNode.Tag == "!reference" {
			if nextOrigin, nextChain, ok := resolveReference(valNode, visited); ok {
				chain := append([]SourceLocation{hopLoc}, nextChain...)
				return nextOrigin, chain, true
			}
		}

		return hopLoc, nil, true
	}

	// Recursive extends resolver with cycle guard.
	var resolveJobKey func(jobName, key string, visited map[string]bool) (KeyProvenance, bool)
	resolveJobKey = func(jobName, key string, visited map[string]bool) (KeyProvenance, bool) {
		if visited[jobName] {
			return KeyProvenance{}, false
		}
		visited[jobName] = true
		sec, ok := sections[jobName]
		if !ok {
			return KeyProvenance{}, false
		}

		if entry, hasKey := sec.keys[key]; hasKey {
			origin := makeLocation(entry.file, entry.keyNode, entry.valNode, entry.kind, ConfidenceExact, "")
			chain := append([]SourceLocation(nil), sec.keyChain[key]...)

			if entry.valNode != nil && entry.valNode.Tag == "!reference" {
				if refOrigin, refChain, ok := resolveReference(entry.valNode, make(map[string]bool)); ok {
					chain = append([]SourceLocation{origin}, append(refChain, chain...)...)
					origin = refOrigin
				}
			} else if entry.valNode != nil && entry.valNode.Kind == yaml.AliasNode && entry.valNode.Alias != nil {
				aliasName := entry.valNode.Value
				anchorFile := entry.file
				if a, found := globalAnchors[aliasName]; found {
					anchorFile = a.file
				}
				chain = append([]SourceLocation{origin}, chain...)
				origin = makeLocation(anchorFile, entry.valNode.Alias, entry.valNode.Alias, KindAnchor, ConfidenceExact, "&"+aliasName)
			} else if nestedRefs := findAllNestedReferences(entry.valNode); len(nestedRefs) > 0 {
				seenLoc := make(map[string]bool)
				for _, refChild := range nestedRefs {
					refOrigin, refChain, ok := resolveReference(refChild, make(map[string]bool))
					if !ok {
						continue
					}
					for _, loc := range append([]SourceLocation{refOrigin}, refChain...) {
						sig := fmt.Sprintf("%s:%s:%d:%d", loc.Project, loc.File, loc.StartLine, loc.EndLine)
						if !seenLoc[sig] {
							seenLoc[sig] = true
							chain = append(chain, loc)
						}
					}
				}
			}

			return KeyProvenance{
				Key:          key,
				Origin:       origin,
				Chain:        chain,
				ValuePreview: previewNode(entry.valNode),
			}, true
		}

		// Search extends parents in reverse order (later extends entries override earlier ones).
		for i := len(sec.extends) - 1; i >= 0; i-- {
			parent := sec.extends[i]
			if kp, found := resolveJobKey(parent, key, visited); found {
				kp.Origin.Kind = KindExtended
				if kp.Origin.Detail == "" {
					kp.Origin.Detail = "extended from " + parent
				}
				kp.Chain = append(kp.Chain, SourceLocation{
					File:       sec.definedAt.File,
					Project:    sec.definedAt.Project,
					StartLine:  sec.definedAt.StartLine,
					EndLine:    sec.definedAt.EndLine,
					Kind:       KindExtended,
					Confidence: ConfidenceExact,
					Detail:     "extends: " + parent,
				})
				return kp, true
			}
		}

		return KeyProvenance{}, false
	}

	// Collect global keys.
	globalKeys := make([]KeyProvenance, 0)
	for _, kw := range []string{"stages", "default", "variables", "workflow", "image", "before_script", "after_script", "cache", "include"} {
		sec, ok := sections[kw]
		if !ok {
			continue
		}
		globalKeys = append(globalKeys, KeyProvenance{
			Key:          kw,
			Origin:       sec.definedAt,
			ValuePreview: previewSection(sec),
		})
	}

	// Reconcile against authoritative merged_yaml from GitLab CI Lint API.
	mergedDoc, _ := ParseYAMLFile("merged_yaml", "", "", mergedYAML)
	jobNames := make(map[string]bool)
	for name, sec := range sections {
		if !sec.isGlobal {
			jobNames[name] = true
		}
	}
	if mergedDoc != nil {
		for name := range mergedDoc.TopLevel {
			if !globalKeywords[name] {
				jobNames[name] = true
			}
		}
	}

	defaultSec := sections["default"]
	jobs := make([]JobSourceMap, 0, len(jobNames))
	for name := range jobNames {
		sec := sections[name]
		isHidden := strings.HasPrefix(name, ".")
		jm := JobSourceMap{
			JobName:  name,
			IsHidden: isHidden,
			Keys:     make([]KeyProvenance, 0),
		}
		if sec != nil {
			jm.DefinedAt = sec.definedAt
			jm.Extends = sec.extends
		} else {
			jm.DefinedAt = SourceLocation{
				File:       "external/unresolved",
				Kind:       KindExternal,
				Confidence: ConfidenceUnresolved,
				Detail:     "defined by template, component, or inaccessible include",
			}
		}

		keySet := make(map[string]bool)
		if sec != nil {
			for k := range sec.keys {
				keySet[k] = true
			}
		}
		var mergedJobMap map[string]*yaml.Node
		if mergedDoc != nil {
			if mNode, ok := mergedDoc.TopLevel[name]; ok && mNode != nil && mNode.Kind == yaml.MappingNode {
				mergedJobMap = mappingToMap(mNode)
				for k := range mergedJobMap {
					keySet[k] = true
				}
			}
		}

		sortedKeys := make([]string, 0, len(keySet))
		for k := range keySet {
			sortedKeys = append(sortedKeys, k)
		}
		sort.Strings(sortedKeys)

		for _, k := range sortedKeys {
			kp, found := resolveJobKey(name, k, make(map[string]bool))
			if !found {
				if defaultSec != nil {
					if defVal := findSubkey(defaultSec.keys[defaultSec.name].valNode, k); defVal != nil {
						kp = KeyProvenance{
							Key:          k,
							Origin:       makeLocation(defaultSec.keys[defaultSec.name].file, defVal, defVal, KindExtended, ConfidenceInferred, "inherited from default:"),
							ValuePreview: previewNode(defVal),
						}
						found = true
					}
				}
			}
			if !found {
				preview := ""
				if mVal, ok := mergedJobMap[k]; ok {
					preview = previewNode(mVal)
				}
				kp = KeyProvenance{
					Key: k,
					Origin: SourceLocation{
						File:       "external/unresolved",
						Kind:       KindExternal,
						Confidence: ConfidenceUnresolved,
						Detail:     "resolved by GitLab CI Lint (template, component, or remote include)",
					},
					ValuePreview: preview,
				}
			}
			if k == "stage" && kp.ValuePreview != "" {
				jm.Stage = kp.ValuePreview
			}
			jm.Keys = append(jm.Keys, kp)
		}

		jobs = append(jobs, jm)
	}

	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].IsHidden != jobs[j].IsHidden {
			return !jobs[i].IsHidden
		}
		return jobs[i].JobName < jobs[j].JobName
	})

	return jobs, globalKeys
}

func unwrapDocument(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return nil
		}
		return n.Content[0]
	}
	return n
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func indexAnchors(n *yaml.Node, out map[string]*yaml.Node) {
	if n == nil {
		return
	}
	if n.Anchor != "" {
		out[n.Anchor] = n
	}
	for _, child := range n.Content {
		indexAnchors(child, out)
	}
}

func expandMergeTargets(n *yaml.Node) []*yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		return []*yaml.Node{n.Alias}
	}
	if n.Kind == yaml.SequenceNode {
		out := make([]*yaml.Node, 0, len(n.Content))
		for _, item := range n.Content {
			if r := resolveAlias(item); r != nil {
				out = append(out, r)
			}
		}
		return out
	}
	return nil
}

func findAllNestedReferences(n *yaml.Node) []*yaml.Node {
	var out []*yaml.Node
	var walk func(*yaml.Node)
	walk = func(cur *yaml.Node) {
		if cur == nil {
			return
		}
		if cur.Tag == "!reference" {
			out = append(out, cur)
			return
		}
		for _, child := range cur.Content {
			walk(child)
		}
	}
	walk(n)
	return out
}

func findSubkeyPair(mapNode *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	mapNode = resolveAlias(mapNode)
	if mapNode == nil || mapNode.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		if mapNode.Content[i].Value == key {
			return mapNode.Content[i], mapNode.Content[i+1]
		}
	}
	return nil, nil
}

func findSubkey(mapNode *yaml.Node, key string) *yaml.Node {
	_, v := findSubkeyPair(mapNode, key)
	return v
}

func mappingToMap(n *yaml.Node) map[string]*yaml.Node {
	out := make(map[string]*yaml.Node)
	if n == nil || n.Kind != yaml.MappingNode {
		return out
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		out[n.Content[i].Value] = n.Content[i+1]
	}
	return out
}

func scalarVal(n *yaml.Node) string {
	n = resolveAlias(n)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

func scalarOrList(n *yaml.Node) []string {
	n = resolveAlias(n)
	if n == nil {
		return nil
	}
	if n.Kind == yaml.ScalarNode && strings.TrimSpace(n.Value) != "" {
		return []string{strings.TrimSpace(n.Value)}
	}
	if n.Kind == yaml.SequenceNode {
		out := make([]string, 0, len(n.Content))
		for _, item := range n.Content {
			if s := scalarVal(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func makeLocation(pf *ParsedFile, keyNode, valNode *yaml.Node, kind ResolutionKind, conf Confidence, detail string) SourceLocation {
	start := 0
	col := 0
	if keyNode != nil {
		start = keyNode.Line
		col = keyNode.Column
	} else if valNode != nil {
		start = valNode.Line
		col = valNode.Column
	}
	end := maxEndLine(valNode, start)
	if end < start {
		end = start
	}
	return SourceLocation{
		File:       pf.Path,
		Project:    pf.Project,
		StartLine:  start,
		EndLine:    end,
		Column:     col,
		Kind:       kind,
		Confidence: conf,
		Detail:     detail,
	}
}

func maxEndLine(n *yaml.Node, cur int) int {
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
		cur = maxEndLine(c, cur)
	}
	return cur
}

func previewSection(sec *rawSection) string {
	if entry, ok := sec.keys[sec.name]; ok {
		return previewNode(entry.valNode)
	}
	return ""
}

func previewNode(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	if n.Tag == "!reference" && n.Kind == yaml.SequenceNode {
		parts := make([]string, 0, len(n.Content))
		for _, c := range n.Content {
			parts = append(parts, c.Value)
		}
		return "!reference [" + strings.Join(parts, ", ") + "]"
	}
	switch n.Kind {
	case yaml.ScalarNode:
		s := strings.ReplaceAll(strings.TrimSpace(n.Value), "\n", " ↵ ")
		if len(s) > 72 {
			return s[:72] + "…"
		}
		return s
	case yaml.SequenceNode:
		return fmt.Sprintf("[%d items]", len(n.Content))
	case yaml.MappingNode:
		return fmt.Sprintf("{%d keys}", len(n.Content)/2)
	case yaml.AliasNode:
		return "*" + n.Value
	default:
		return ""
	}
}
