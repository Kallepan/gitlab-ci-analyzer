package sourcemap

// ResolutionKind classifies how a resolved YAML key obtained its value.
type ResolutionKind string

const (
	KindDirect     ResolutionKind = "direct"
	KindIncluded   ResolutionKind = "included"
	KindExtended   ResolutionKind = "extended"
	KindAnchor     ResolutionKind = "anchor"
	KindReferenced ResolutionKind = "referenced"
	KindOverridden ResolutionKind = "overridden"
	KindExternal   ResolutionKind = "external"
)

// Confidence expresses how precisely a key was mapped back to raw repo lines.
type Confidence string

const (
	ConfidenceExact      Confidence = "exact"
	ConfidenceInferred   Confidence = "inferred"
	ConfidenceUnresolved Confidence = "unresolved"
)

// SourceLocation identifies a file and line span in a GitLab repository.
type SourceLocation struct {
	File       string         `json:"file"`
	Project    string         `json:"project,omitempty"`
	StartLine  int            `json:"startLine"`
	EndLine    int            `json:"endLine"`
	Column     int            `json:"column,omitempty"`
	Kind       ResolutionKind `json:"kind"`
	Confidence Confidence     `json:"confidence"`
	Detail     string         `json:"detail,omitempty"`
}

// IncludeNode records an include directive discovered in raw CI YAML files.
type IncludeNode struct {
	Type     string            `json:"type"`
	Location string            `json:"location"`
	Project  string            `json:"project,omitempty"`
	Ref      string            `json:"ref,omitempty"`
	File     string            `json:"file,omitempty"`
	Inputs   map[string]string `json:"inputs,omitempty"`
	Resolved bool              `json:"resolved"`
	Error    string            `json:"error,omitempty"`
	FromFile string            `json:"fromFile"`
	Line     int               `json:"line"`
}

// KeyProvenance maps a single resolved key back to its origin and override/reference chain.
type KeyProvenance struct {
	Key          string           `json:"key"`
	Origin       SourceLocation   `json:"origin"`
	Chain        []SourceLocation `json:"chain,omitempty"`
	ValuePreview string           `json:"valuePreview,omitempty"`
}

// JobSourceMap summarizes provenance for a single job or hidden template.
type JobSourceMap struct {
	JobName   string          `json:"jobName"`
	Stage     string          `json:"stage,omitempty"`
	IsHidden  bool            `json:"isHidden"`
	DefinedAt SourceLocation  `json:"definedAt"`
	Extends   []string        `json:"extends,omitempty"`
	Keys      []KeyProvenance `json:"keys"`
}

// RawFileView returns a fetched raw repository file for the split-pane UI viewer.
type RawFileView struct {
	Path      string `json:"path"`
	Project   string `json:"project,omitempty"`
	Ref       string `json:"ref,omitempty"`
	LineCount int    `json:"lineCount"`
	Content   string `json:"content"`
}

// SourceMapReport is the API response for GET /api/v1/projects/{id}/sourcemap.
type SourceMapReport struct {
	ProjectID  int64           `json:"projectID"`
	Ref        string          `json:"ref"`
	CommitSHA  string          `json:"commitSHA"`
	EntryFile  string          `json:"entryFile"`
	Valid      bool            `json:"valid"`
	Errors     []string        `json:"errors"`
	Warnings   []string        `json:"warnings"`
	MergedYAML string          `json:"mergedYAML"`
	FromCache  bool            `json:"fromCache"`
	Includes   []IncludeNode   `json:"includes"`
	Files      []RawFileView   `json:"files"`
	Jobs       []JobSourceMap  `json:"jobs"`
	GlobalKeys []KeyProvenance `json:"globalKeys"`
}
