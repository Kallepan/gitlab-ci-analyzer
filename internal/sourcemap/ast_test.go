package sourcemap

import (
	"testing"
)

func TestBuildProvenance_IncludeExtendsAnchorReferenceAndExternal(t *testing.T) {
	includedYAML := `.go-template:
  image: golang:1.27-alpine
  before_script:
    - go env

test:unit:
  extends: .go-template
  stage: test
  script:
    - go test ./...
`

	entryYAML := `include:
  - local: .gitlab/ci/test.yml
  - template: Auto-DevOps.gitlab-ci.yml

.shared_rules: &shared_rules
  rules:
    - if: '$CI_PIPELINE_SOURCE == "push"'

stages:
  - test

default:
  tags:
    - docker

test:integration:
  extends: .go-template
  stage: test
  before_script: !reference [.go-template, before_script]
  script:
    - go test -tags=integration ./...

.anchored_job:
  <<: *shared_rules
  script:
    - echo anchored
`

	mergedYAML := `stages:
  - test
test:unit:
  image: golang:1.27-alpine
  stage: test
  tags:
    - docker
  script:
    - go test ./...
test:integration:
  image: golang:1.27-alpine
  stage: test
  before_script:
    - go env
  script:
    - go test -tags=integration ./...
external:dast:
  stage: test
  script:
    - echo from-template
`

	pfInc, err := ParseYAMLFile(".gitlab/ci/test.yml", "", "abc1234", includedYAML)
	if err != nil {
		t.Fatal(err)
	}
	pfEntry, err := ParseYAMLFile(".gitlab-ci.yml", "", "abc1234", entryYAML)
	if err != nil {
		t.Fatal(err)
	}

	includes := ExtractIncludes(pfEntry)
	if len(includes) != 2 || includes[0].Type != "local" || includes[1].Type != "template" {
		t.Fatalf("unexpected includes: %+v", includes)
	}

	jobs, globalKeys := BuildProvenance([]*ParsedFile{pfInc, pfEntry}, ".gitlab-ci.yml", mergedYAML)
	if len(globalKeys) == 0 {
		t.Fatalf("expected global keys")
	}

	byName := make(map[string]JobSourceMap)
	for _, j := range jobs {
		byName[j.JobName] = j
	}

	findKey := func(jobName, key string) KeyProvenance {
		t.Helper()
		j, ok := byName[jobName]
		if !ok {
			t.Fatalf("missing job %q", jobName)
		}
		for _, kp := range j.Keys {
			if kp.Key == key {
				return kp
			}
		}
		t.Fatalf("job %q missing key %q", jobName, key)
		return KeyProvenance{}
	}

	// Extended key traces back to .go-template in included file.
	unitImage := findKey("test:unit", "image")
	if unitImage.Origin.File != ".gitlab/ci/test.yml" || unitImage.Origin.Kind != KindExtended || unitImage.Origin.StartLine != 2 {
		t.Fatalf("unexpected test:unit.image origin: %+v", unitImage)
	}

	// default: inherited key mapped as inferred.
	unitTags := findKey("test:unit", "tags")
	if unitTags.Origin.Kind != KindExtended || unitTags.Origin.Confidence != ConfidenceInferred {
		t.Fatalf("unexpected test:unit.tags origin: %+v", unitTags)
	}

	// !reference traces back to .go-template.before_script in included file.
	intBefore := findKey("test:integration", "before_script")
	if intBefore.Origin.File != ".gitlab/ci/test.yml" || intBefore.Origin.Kind != KindReferenced || intBefore.Origin.StartLine != 3 {
		t.Fatalf("unexpected test:integration.before_script origin: %+v", intBefore)
	}

	// External job from template is gracefully annotated as external/unresolved.
	extJob, ok := byName["external:dast"]
	if !ok || extJob.DefinedAt.Kind != KindExternal || extJob.DefinedAt.Confidence != ConfidenceUnresolved {
		t.Fatalf("expected external/unresolved job, got %+v", extJob)
	}

	// YAML merge key <<: *shared_rules mapped as anchor.
	ancRules := findKey(".anchored_job", "rules")
	if ancRules.Origin.Kind != KindAnchor {
		t.Fatalf("expected anchor kind for merged key, got %+v", ancRules)
	}
}

func TestBuildProvenance_NestedReferencesAndMultiDocComponent(t *testing.T) {
	componentYAML := `spec:
  inputs:
    job_prefix:
      default: default
    go_version:
      default: "1.27"
---
.root:
  variables:
    GO_VERSION: "1.27.4"
  script:
    - echo "root step"

.parent_base:
  after_script:
    - echo "from parent"

.mid:
  extends: .parent_base
  script: !reference [.root, script]

"$[[ inputs.job_prefix ]]:build":
  stage: build
  variables:
    GV: !reference [.root, variables, GO_VERSION]
  script:
    - !reference [.mid, script]
    - !reference [.mid, after_script]
    - echo "done"
`

	entryYAML := `include:
  - component: $CI_SERVER_FQDN/org/ci/components/go-build@~latest
    inputs:
      job_prefix: api

stages:
  - build
`

	mergedYAML := `stages:
  - build
api:build:
  stage: build
  variables:
    GV: "1.27.4"
  script:
    - echo "root step"
    - echo "from parent"
    - echo "done"
`

	pfEntry, err := ParseYAMLFile(".gitlab-ci.yml", "", "abc", entryYAML)
	if err != nil {
		t.Fatal(err)
	}
	incs := ExtractIncludes(pfEntry)
	if len(incs) != 1 || incs[0].Type != "component" || incs[0].Inputs["job_prefix"] != "api" {
		t.Fatalf("unexpected component include: %+v", incs)
	}

	pfComp, err := ParseYAMLFileWithInputs("templates/go-build.yml", "org/ci/components", "2.4.0", componentYAML, incs[0].Inputs)
	if err != nil {
		t.Fatal(err)
	}

	jobs, _ := BuildProvenance([]*ParsedFile{pfComp, pfEntry}, ".gitlab-ci.yml", mergedYAML)
	var apiJob *JobSourceMap
	for i := range jobs {
		if jobs[i].JobName == "api:build" {
			apiJob = &jobs[i]
			break
		}
	}
	if apiJob == nil {
		t.Fatalf("expected parameterized job api:build to map back to component, got %+v", jobs)
	}
	if apiJob.DefinedAt.File != "templates/go-build.yml" || apiJob.DefinedAt.Project != "org/ci/components" {
		t.Fatalf("unexpected DefinedAt: %+v", apiJob.DefinedAt)
	}

	findKey := func(key string) KeyProvenance {
		t.Helper()
		for _, k := range apiJob.Keys {
			if k.Key == key {
				return k
			}
		}
		t.Fatalf("api:build missing key %q", key)
		return KeyProvenance{}
	}

	// Multiple !reference items inside script: sequence should capture BOTH
	// multi-hop (.mid -> .root) and extends-backed (.mid -> .parent_base) targets in chain.
	script := findKey("script")
	hasRoot, hasMid, hasParent := false, false, false
	for _, loc := range script.Chain {
		if loc.Detail == "!reference [.root, script]" && loc.StartLine == 11 {
			hasRoot = true
		}
		if loc.Detail == "!reference [.mid, script]" {
			hasMid = true
		}
		if loc.Detail == "!reference [.mid, after_script]" && loc.StartLine == 15 {
			hasParent = true
		}
	}
	if !hasRoot || !hasMid || !hasParent {
		t.Fatalf("expected full nested !reference chain (root=%v mid=%v parent=%v), got %+v", hasRoot, hasMid, hasParent, script.Chain)
	}

	// 3-segment !reference [.root, variables, GO_VERSION] points to exact GO_VERSION line (line 10).
	vars := findKey("variables")
	foundThreeSeg := false
	for _, loc := range vars.Chain {
		if loc.Detail == "!reference [.root, variables, GO_VERSION]" && loc.StartLine == 10 {
			foundThreeSeg = true
		}
	}
	if !foundThreeSeg {
		t.Fatalf("expected 3-segment !reference to GO_VERSION line 10, got %+v", vars.Chain)
	}
}
