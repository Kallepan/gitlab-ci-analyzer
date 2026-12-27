package sourcemap

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"gitlab-ci-analyzer/internal/gitlab"
	"gitlab-ci-analyzer/internal/storage"
)

const (
	defaultEntryFile = ".gitlab-ci.yml"
	maxIncludeFiles  = 50
	maxIncludeDepth  = 8
)

// Service combines GitLab's authoritative project-scoped CI Lint API with
// local yaml.v3 AST provenance mapping (ADR-0004).
type Service struct {
	client *gitlab.Client
	store  *storage.Store
}

// NewService constructs a Config Source Mapping service.
func NewService(client *gitlab.Client, store *storage.Store) *Service {
	return &Service{client: client, store: store}
}

// Analyze resolves the CI configuration for projectID at ref/commitSHA and maps
// merged keys back to origin raw repository files and line ranges.
func (s *Service) Analyze(
	ctx context.Context,
	projectID int64,
	ref string,
	commitSHA string,
	entryFile string,
	forceRefresh bool,
) (*SourceMapReport, error) {
	entry := strings.TrimPrefix(strings.TrimSpace(entryFile), "/")
	if entry == "" {
		entry = defaultEntryFile
	}
	targetRef := strings.TrimSpace(ref)
	sha := strings.TrimSpace(commitSHA)
	if targetRef == "" {
		targetRef = sha
	}
	if targetRef == "" {
		targetRef = "HEAD"
	}

	entryBytes, entryCached, err := s.client.GetRawRepositoryFile(ctx, projectID, entry, targetRef, sha, forceRefresh)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", entry, err)
	}

	lintRes, lintCached, err := s.client.LintProjectCI(ctx, projectID, gitlab.CILintRequest{
		Content:           string(entryBytes),
		DryRun:            false,
		IncludeMergedYAML: true,
		Ref:               targetRef,
	}, sha, forceRefresh)
	if err != nil {
		return nil, fmt.Errorf("ci lint: %w", err)
	}

	allIncludes := make([]IncludeNode, 0)
	parsedOrdered := make([]*ParsedFile, 0)
	rawViews := make([]RawFileView, 0)
	visited := make(map[string]bool)

	var visit func(project, filePath, fileRef string, content []byte, inputs map[string]string, depth int)
	visit = func(project, filePath, fileRef string, content []byte, inputs map[string]string, depth int) {
		key := project + ":" + filePath
		if visited[key] || len(parsedOrdered) >= maxIncludeFiles || depth > maxIncludeDepth {
			return
		}
		visited[key] = true

		text := string(content)
		pf, parseErr := ParseYAMLFileWithInputs(filePath, project, fileRef, text, inputs)
		if parseErr != nil {
			allIncludes = append(allIncludes, IncludeNode{
				Type:     "local",
				Location: filePath,
				Project:  project,
				Ref:      fileRef,
				File:     filePath,
				Resolved: false,
				Error:    parseErr.Error(),
				FromFile: filePath,
			})
			return
		}

		// Recurse into included files FIRST so GitLab precedence order holds:
		// earlier included files -> declaring file (later overrides win).
		for _, inc := range ExtractIncludes(pf) {
			switch inc.Type {
			case "local":
				if depth+1 > maxIncludeDepth || len(parsedOrdered) >= maxIncludeFiles {
					inc.Resolved = false
					inc.Error = "Include depth or file limit reached"
					allIncludes = append(allIncludes, inc)
					continue
				}
				var childBytes []byte
				var fetchErr error
				if project == "" {
					childBytes, _, fetchErr = s.client.GetRawRepositoryFile(ctx, projectID, inc.File, targetRef, sha, forceRefresh)
				} else {
					childBytes, fetchErr = s.client.GetRawRepositoryFileByProjectPath(ctx, project, inc.File, fileRef)
				}
				if fetchErr != nil {
					inc.Resolved = false
					inc.Error = "Unreachable include: " + fetchErr.Error()
					allIncludes = append(allIncludes, inc)
					continue
				}
				inc.Resolved = true
				allIncludes = append(allIncludes, inc)
				visit(project, inc.File, fileRef, childBytes, nil, depth+1)

			case "project":
				if depth+1 > maxIncludeDepth || len(parsedOrdered) >= maxIncludeFiles {
					inc.Resolved = false
					inc.Error = "Include depth or file limit reached"
					allIncludes = append(allIncludes, inc)
					continue
				}
				childRef := inc.Ref
				if childRef == "" {
					childRef = "HEAD"
				}
				childBytes, fetchErr := s.client.GetRawRepositoryFileByProjectPath(ctx, inc.Project, inc.File, childRef)
				if fetchErr != nil {
					inc.Resolved = false
					inc.Error = "Cross-project include inaccessible: " + fetchErr.Error()
					allIncludes = append(allIncludes, inc)
					continue
				}
				inc.Resolved = true
				allIncludes = append(allIncludes, inc)
				visit(inc.Project, inc.File, childRef, childBytes, nil, depth+1)

			case "component":
				if depth+1 > maxIncludeDepth || len(parsedOrdered) >= maxIncludeFiles {
					inc.Resolved = false
					inc.Error = "Include depth or file limit reached"
					allIncludes = append(allIncludes, inc)
					continue
				}
				compProj, compName, compVer, sameInst, reason := parseComponentAddress(inc.Location, s.client.BaseURL())
				if !sameInst {
					inc.Resolved = false
					inc.Error = reason
					allIncludes = append(allIncludes, inc)
					continue
				}
				resolvedRef, refErr := s.client.ResolveComponentRef(ctx, compProj, compVer)
				if refErr != nil {
					inc.Resolved = false
					inc.Error = "Failed to resolve component version: " + refErr.Error()
					allIncludes = append(allIncludes, inc)
					continue
				}
				tmplPath, compBytes, fetchErr := s.client.GetComponentTemplate(ctx, compProj, compName, resolvedRef)
				if fetchErr != nil {
					inc.Resolved = false
					inc.Error = "Catalog component inaccessible: " + fetchErr.Error()
					allIncludes = append(allIncludes, inc)
					continue
				}
				inc.Project = compProj
				inc.Ref = resolvedRef
				inc.File = tmplPath
				inc.Resolved = true
				allIncludes = append(allIncludes, inc)
				visit(compProj, tmplPath, resolvedRef, compBytes, inc.Inputs, depth+1)

			default:
				inc.Resolved = false
				allIncludes = append(allIncludes, inc)
			}
		}

		parsedOrdered = append(parsedOrdered, pf)
		rawViews = append(rawViews, RawFileView{
			Path:      filePath,
			Project:   project,
			Ref:       fileRef,
			LineCount: countLines(text),
			Content:   text,
		})
	}

	visit("", entry, targetRef, entryBytes, nil, 0)

	jobs, globalKeys := BuildProvenance(parsedOrdered, entry, lintRes.MergedYAML)

	return &SourceMapReport{
		ProjectID:  projectID,
		Ref:        targetRef,
		CommitSHA:  sha,
		EntryFile:  entry,
		Valid:      lintRes.Valid,
		Errors:     lintRes.Errors,
		Warnings:   lintRes.Warnings,
		MergedYAML: lintRes.MergedYAML,
		FromCache:  entryCached && lintCached,
		Includes:   allIncludes,
		Files:      rawViews,
		Jobs:       jobs,
		GlobalKeys: globalKeys,
	}, nil
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n") + 1
	if strings.HasSuffix(s, "\n") {
		n--
	}
	return n
}

// parseComponentAddress parses a GitLab CI/CD catalog component address such as:
//
//	$CI_SERVER_FQDN/group/subgroup/repo/component@~latest
//	gitlab.corp.internal/org/ci/go-build@1.2
//
// Returns sameInstance=false for foreign hosts to preserve strict zero-telemetry / air-gap posture.
func parseComponentAddress(raw, gitlabBaseURL string) (projectPath, componentName, version string, sameInstance bool, errReason string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", "", false, "Empty component reference"
	}

	atIdx := strings.LastIndexByte(trimmed, '@')
	if atIdx <= 0 || atIdx == len(trimmed)-1 {
		return "", "", "", false, "Component reference missing @version"
	}
	pathPart := trimmed[:atIdx]
	version = strings.TrimSpace(trimmed[atIdx+1:])

	slashIdx := strings.IndexByte(pathPart, '/')
	if slashIdx <= 0 || slashIdx == len(pathPart)-1 {
		return "", "", "", false, "Invalid component path"
	}
	host := pathPart[:slashIdx]
	rest := strings.Trim(pathPart[slashIdx+1:], "/")

	switch host {
	case "$CI_SERVER_FQDN", "${CI_SERVER_FQDN}", "$CI_SERVER_HOST", "${CI_SERVER_HOST}":
		sameInstance = true
	default:
		u, err := url.Parse(gitlabBaseURL)
		if err == nil && (strings.EqualFold(host, u.Host) || strings.EqualFold(host, u.Hostname())) {
			sameInstance = true
		}
	}
	if !sameInstance {
		return "", "", "", false, "External GitLab host component (not fetched in air-gap safe mode)"
	}

	lastSlash := strings.LastIndexByte(rest, '/')
	if lastSlash <= 0 || lastSlash == len(rest)-1 {
		return "", "", "", false, "Invalid component project/name format"
	}
	projectPath = rest[:lastSlash]
	componentName = rest[lastSlash+1:]
	return projectPath, componentName, version, true, ""
}
