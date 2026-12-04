package model

import "time"

// FileStatus represents how a file changed in the diff.
type FileStatus string

const (
	StatusAdded    FileStatus = "added"
	StatusModified FileStatus = "modified"
	StatusDeleted  FileStatus = "deleted"
	StatusRenamed  FileStatus = "renamed"
)

// DiffLineKind distinguishes context, added, and deleted lines within a hunk.
type DiffLineKind string

const (
	LineContext DiffLineKind = "context"
	LineAdded   DiffLineKind = "added"
	LineDeleted DiffLineKind = "deleted"
)

// DiffLine is a single line inside a unified diff hunk.
type DiffLine struct {
	Kind    DiffLineKind `json:"kind"`
	OldLine int          `json:"old_line,omitempty"`
	NewLine int          `json:"new_line,omitempty"`
	Content string       `json:"content"`
}

// DiffHunk is a contiguous region of changes in a file.
type DiffHunk struct {
	OldStart int        `json:"old_start"`
	OldCount int        `json:"old_count"`
	NewStart int        `json:"new_start"`
	NewCount int        `json:"new_count"`
	Header   string     `json:"header,omitempty"`
	Lines    []DiffLine `json:"lines"`
}

// DiffFile is the parsed diff representation of a single changed file.
type DiffFile struct {
	Path         string       `json:"path"`
	OldPath      string       `json:"old_path,omitempty"`
	Status       FileStatus   `json:"status"`
	IsBinary     bool         `json:"is_binary,omitempty"`
	AddedCount   int          `json:"added_count"`
	DeletedCount int          `json:"deleted_count"`
	Hunks        []DiffHunk   `json:"hunks,omitempty"`
	AddedLines   map[int]bool `json:"-"`
	DeletedLines map[int]bool `json:"-"`
}

// SymbolKind classifies extracted AST symbols.
type SymbolKind string

const (
	SymbolFunction  SymbolKind = "function"
	SymbolMethod    SymbolKind = "method"
	SymbolClass     SymbolKind = "class"
	SymbolInterface SymbolKind = "interface"
	SymbolType      SymbolKind = "type"
	SymbolEnum      SymbolKind = "enum"
	SymbolRoute     SymbolKind = "route"
	SymbolTest      SymbolKind = "test"
)

// Symbol is an extracted code outline element from a file's AST.
type Symbol struct {
	Name      string     `json:"name"`
	Kind      SymbolKind `json:"kind"`
	Signature string     `json:"signature"`
	StartLine int        `json:"start_line"`
	EndLine   int        `json:"end_line"`
	Exported  bool       `json:"exported"`
	Parent    string     `json:"parent,omitempty"`
	Changed   bool       `json:"changed"`
}

// Severity represents the impact level of an Anti-Slop finding.
type Severity string

const (
	SeverityCritical Severity = "critical"
	SeverityHigh     Severity = "high"
	SeverityMedium   Severity = "medium"
	SeverityLow      Severity = "low"
	SeverityInfo     Severity = "info"
)

// SeverityRank returns an integer for descending severity sorting (higher = more severe).
func SeverityRank(s Severity) int {
	switch s {
	case SeverityCritical:
		return 5
	case SeverityHigh:
		return 4
	case SeverityMedium:
		return 3
	case SeverityLow:
		return 2
	case SeverityInfo:
		return 1
	default:
		return 0
	}
}

// SeverityWeight returns the Slop score contribution of a severity level.
func SeverityWeight(s Severity) int {
	switch s {
	case SeverityCritical:
		return 25
	case SeverityHigh:
		return 15
	case SeverityMedium:
		return 8
	case SeverityLow:
		return 3
	case SeverityInfo:
		return 1
	default:
		return 0
	}
}

// Finding represents a single Anti-Slop detection.
type Finding struct {
	RuleID   string   `json:"rule_id"`
	Severity Severity `json:"severity"`
	File     string   `json:"file"`
	Line     int      `json:"line,omitempty"`
	Message  string   `json:"message"`
	Snippet  string   `json:"snippet,omitempty"` // Secrets must always be masked before storage.
}

// CallerRef represents an impacted caller file discovered via Blast Radius BFS.
type CallerRef struct {
	File      string   `json:"file"`
	Hop       int      `json:"hop"`
	Weight    float64  `json:"weight"`
	ViaSymbol string   `json:"via_symbol,omitempty"`
	Reasons   []string `json:"reasons,omitempty"`
}

// ScoreBreakdown explains why a file received its BlastScore.
type ScoreBreakdown struct {
	CallerScore    int     `json:"caller_score"`
	ExportScore    int     `json:"export_score"`
	RouteScore     int     `json:"route_score"`
	SizeScore      int     `json:"size_score"`
	CriticalFactor float64 `json:"critical_factor"`
}

// FileReport is the complete analysis of a single changed file in the PR.
type FileReport struct {
	Path            string         `json:"path"`
	OldPath         string         `json:"old_path,omitempty"`
	Language        string         `json:"language,omitempty"`
	Status          FileStatus     `json:"status"`
	IsBinary        bool           `json:"is_binary,omitempty"`
	IsTest          bool           `json:"is_test,omitempty"`
	IsCriticalPath  bool           `json:"is_critical_path,omitempty"`
	AddedCount      int            `json:"added_count"`
	DeletedCount    int            `json:"deleted_count"`
	Symbols         []Symbol       `json:"symbols,omitempty"`
	ChangedSymbols  []Symbol       `json:"changed_symbols,omitempty"`
	Findings        []Finding      `json:"findings,omitempty"`
	SlopScore       int            `json:"slop_score"`
	BlastScore      int            `json:"blast_score"`
	ScoreBreakdown  ScoreBreakdown `json:"score_breakdown"`
	Callers         []CallerRef    `json:"callers,omitempty"`
	TotalCallers    int            `json:"total_callers,omitempty"`
	StackStep       int            `json:"stack_step,omitempty"` // 1..4
	StackStepLabel  string         `json:"stack_step_label,omitempty"`
	TopoRank        int            `json:"topo_rank,omitempty"`
	Hunks           []DiffHunk     `json:"hunks,omitempty"`
}

// GraphNode is a node in the dependency / blast radius visualization graph.
type GraphNode struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Changed    bool   `json:"changed"`
	Hop        int    `json:"hop"`
	BlastScore int    `json:"blast_score,omitempty"`
	SlopCount  int    `json:"slop_count,omitempty"`
	StackStep  int    `json:"stack_step,omitempty"`
}

// GraphEdge is a directed edge in the dependency / blast radius graph.
type GraphEdge struct {
	From     string  `json:"from"`
	To       string  `json:"to"`
	Kind     string  `json:"kind"` // "import", "reexport", "package", "fallback"
	Weight   float64 `json:"weight"`
	Symbol   string  `json:"symbol,omitempty"`
	Internal bool    `json:"internal,omitempty"` // Both ends are changed files.
}

// DependencyGraph holds nodes and edges for SVG rendering and analysis.
type DependencyGraph struct {
	Nodes    []GraphNode `json:"nodes,omitempty"`
	Edges    []GraphEdge `json:"edges,omitempty"`
	HasCycle bool        `json:"has_cycle,omitempty"`
}

// StackStep groups changed files into a logical review stage (Step 1..4).
type StackStep struct {
	Step        int      `json:"step"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Files       []string `json:"files"`
}

// ReportSummary holds aggregate metrics for the HUD and CLI header.
type ReportSummary struct {
	FilesChanged   int `json:"files_changed"`
	TotalAdded     int `json:"total_added"`
	TotalDeleted   int `json:"total_deleted"`
	BlastScore     int `json:"blast_score"`
	SlopScore      int `json:"slop_score"`
	FindingCount   int `json:"finding_count"`
	CriticalCount  int `json:"critical_count"`
	HighCount      int `json:"high_count"`
	MediumCount    int `json:"medium_count"`
	LowCount       int `json:"low_count"`
	ImpactedFiles  int `json:"impacted_files"`
	ChangedSymbols int `json:"changed_symbols"`
}

// Report is the top-level output structure rendered by CLI, Markdown, JSON, and HTML.
type Report struct {
	Version         string          `json:"version"`
	GeneratedAt     time.Time       `json:"generated_at"`
	RepoName        string          `json:"repo_name"`
	DiffLabel       string          `json:"diff_label"`
	DiffFingerprint string          `json:"diff_fingerprint"`
	DefaultView     string          `json:"default_view"` // "risk" or "stack"
	Summary         ReportSummary   `json:"summary"`
	Files           []FileReport    `json:"files"`
	Findings        []Finding       `json:"findings"`
	Graph           DependencyGraph `json:"graph"`
	Steps           []StackStep     `json:"steps,omitempty"`
}
