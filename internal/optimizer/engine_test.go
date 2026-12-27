package optimizer

import (
	"context"
	"strings"
	"testing"

	"gitlab-ci-analyzer/internal/sourcemap"
	"gitlab-ci-analyzer/internal/xray"
)

func TestEngine_AllDeterministicRules(t *testing.T) {
	fileA := `stages:
  - build
  - test

build-app:
  stage: build
  image: golang:latest
  script:
    - go mod download
    - go build ./cmd/app
  artifacts:
    paths:
      - bin/

unit-test:
  stage: test
  image: golang:1.27.4-alpine
  dependencies:
    - build-app
  cache:
    key: go-mod
    paths:
      - .cache/
  script:
    - echo "setting up env"
    - go test -race ./...
    - go vet ./...

lint-check:
  stage: test
  image: golang:1.27.4-alpine
  script:
    - echo "setting up env"
    - go test -race ./...
    - go vet ./...
`

	fileB := `security-test:
  stage: test
  image: golang:1.27.4-alpine
  script:
    - echo "setting up env"
    - go test -race ./...
    - go vet ./...

near-dup-test:
  stage: test
  image: golang:1.27.4-alpine
  script:
    - echo "setting up env"
    - go test -race ./...
    - go test -short ./...
`

	pfA, err := sourcemap.ParseYAMLFile(".gitlab-ci.yml", "", "abc", fileA)
	if err != nil {
		t.Fatal(err)
	}
	pfB, err := sourcemap.ParseYAMLFile(".gitlab/ci/extra.yml", "", "abc", fileB)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := sourcemap.ParseYAMLFile("merged_yaml", "", "abc", fileA+"\n"+fileB)
	if err != nil {
		t.Fatal(err)
	}

	xr := &xray.PipelineXRay{
		Jobs: []xray.JobBreakdown{
			{
				Name:            "build-app",
				Stage:           "build",
				DurationSeconds: 50,
				TotalSeconds:    50,
				Phases: []xray.PhaseSummary{
					{Category: xray.CategoryPrepare, DurationSeconds: 20},
					{Category: xray.CategorySources, DurationSeconds: 10},
					{Category: xray.CategoryScript, DurationSeconds: 20},
				},
			},
			{
				Name:            "unit-test",
				Stage:           "test",
				DurationSeconds: 30,
				TotalSeconds:    30,
				Phases: []xray.PhaseSummary{
					{Category: xray.CategoryCacheArchive, DurationSeconds: 6},
					{Category: xray.CategoryScript, DurationSeconds: 24},
				},
			},
		},
	}

	engine := NewEngine()
	rep, err := engine.Analyze(context.Background(), AnalysisInput{
		ProjectID: 42,
		Ref:       "main",
		CommitSHA: "abc",
		Files:     []*sourcemap.ParsedFile{pfA, pfB},
		MergedDoc: merged,
		XRay:      xr,
	}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DeterministicOnly || rep.AdvisorEnabled {
		t.Fatalf("expected deterministic-only engine with advisor disabled")
	}

	rules := make(map[string]Finding)
	for _, f := range rep.Findings {
		if _, exists := rules[f.RuleID]; !exists {
			rules[f.RuleID] = f
		}
	}

	// Exact cross-file DRY finding must NOT recommend YAML anchors across files.
	dry, ok := rules["DRY-001"]
	if !ok {
		t.Fatalf("expected DRY-001 finding, got %+v", rep.Findings)
	}
	if !strings.Contains(dry.Recommendation, "!reference") || !strings.Contains(dry.Recommendation, "multiple files") {
		t.Fatalf("expected cross-file recommendation without anchors, got %q", dry.Recommendation)
	}
	if _, ok := rules["DRY-002"]; !ok {
		t.Fatalf("expected DRY-002 near-duplicate finding, got %+v", rep.Findings)
	}
	if _, ok := rules["DAG-001"]; !ok {
		t.Fatalf("expected DAG-001 finding, got %+v", rep.Findings)
	}
	if _, ok := rules["CI-IMG-001"]; !ok {
		t.Fatalf("expected CI-IMG-001 finding, got %+v", rep.Findings)
	}
	if _, ok := rules["CI-ART-001"]; !ok {
		t.Fatalf("expected CI-ART-001 finding, got %+v", rep.Findings)
	}
	cacheFinding, ok := rules["CI-CACHE-001"]
	if !ok || cacheFinding.EstimatedSecondsSaved != 6 {
		t.Fatalf("expected CI-CACHE-001 with 6s X-Ray savings, got %+v", cacheFinding)
	}
	if _, ok := rules["CI-XRAY-001"]; !ok {
		t.Fatalf("expected CI-XRAY-001 overhead finding, got %+v", rep.Findings)
	}
}
