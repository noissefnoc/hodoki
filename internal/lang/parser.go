package lang

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	tsgo "github.com/tree-sitter/tree-sitter-go/bindings/go"
	tsjs "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	tspy "github.com/tree-sitter/tree-sitter-python/bindings/go"
	tsts "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/noissefnoc/hodoki/internal/model"
)

// LanguageID identifies a Tree-sitter grammar supported by hodoki.
type LanguageID string

const (
	LangUnknown    LanguageID = ""
	LangTypeScript LanguageID = "typescript"
	LangTSX        LanguageID = "tsx"
	LangJavaScript LanguageID = "javascript"
	LangPython     LanguageID = "python"
	LangGo         LanguageID = "go"
)

// ImportRef captures an import or re-export statement from a file's AST.
type ImportRef struct {
	Source     string
	Names      []string
	Dots       int // Python relative import dot depth (0 for absolute)
	IsRelative bool
	IsReExport bool
	Line       int
}

// IdentifierRef captures a referenced call/type/member identifier in a file.
type IdentifierRef struct {
	Name string
	Line int
}

// FileAnalysis is a pure-Go value snapshot extracted from a Tree-sitter AST.
// No C pointers or Tree-sitter nodes ever escape this package.
type FileAnalysis struct {
	Language      LanguageID
	PackageName   string
	ExportedNames []string // Populated even in ModeLight for Go multi-file package precision.
	Symbols       []model.Symbol
	Imports       []ImportRef
	Identifiers   []IdentifierRef
	ASTFindings   []model.Finding
}

// ParseMode toggles between full analysis (changed files) and fast index scan (repo files).
type ParseMode int

const (
	ModeFull  ParseMode = iota // Symbols + Imports + Identifiers + AST Findings
	ModeLight                  // Imports + Identifiers (and PackageName for Go)
)

var (
	langOnce sync.Once
	langs    map[LanguageID]*tree_sitter.Language
)

func getLanguage(id LanguageID) *tree_sitter.Language {
	langOnce.Do(func() {
		langs = map[LanguageID]*tree_sitter.Language{
			LangTypeScript: tree_sitter.NewLanguage(tsts.LanguageTypescript()),
			LangTSX:        tree_sitter.NewLanguage(tsts.LanguageTSX()),
			LangJavaScript: tree_sitter.NewLanguage(tsjs.Language()),
			LangPython:     tree_sitter.NewLanguage(tspy.Language()),
			LangGo:         tree_sitter.NewLanguage(tsgo.Language()),
		}
	})
	return langs[id]
}

// DetectLanguage maps a file path extension to a supported LanguageID.
func DetectLanguage(filePath string) LanguageID {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".ts", ".mts", ".cts":
		return LangTypeScript
	case ".tsx":
		return LangTSX
	case ".js", ".jsx", ".mjs", ".cjs":
		return LangJavaScript
	case ".py", ".pyi":
		return LangPython
	case ".go":
		return LangGo
	default:
		return LangUnknown
	}
}

// IsTestFile reports whether a repo-relative path follows common test file conventions.
func IsTestFile(filePath string) bool {
	slash := strings.ToLower(filepath.ToSlash(filePath))
	base := filepath.Base(slash)

	if strings.HasSuffix(base, "_test.go") {
		return true
	}
	if strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py") {
		return true
	}
	if strings.HasSuffix(base, "_test.py") || base == "conftest.py" {
		return true
	}
	for _, suf := range []string{
		".test.ts", ".test.tsx", ".test.js", ".test.jsx", ".test.mts", ".test.mjs",
		".spec.ts", ".spec.tsx", ".spec.js", ".spec.jsx", ".spec.mts", ".spec.mjs",
	} {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == "__tests__" || seg == "tests" || seg == "test" {
			return true
		}
	}
	return false
}

// Session owns per-goroutine Tree-sitter Parser instances for safe, zero-leak reuse.
// Callers MUST call Close() (e.g., via defer) when done with a Session.
type Session struct {
	parsers map[LanguageID]*tree_sitter.Parser
}

// NewSession creates an isolated parsing session for a single goroutine.
func NewSession() *Session {
	return &Session{
		parsers: make(map[LanguageID]*tree_sitter.Parser),
	}
}

// Close frees all C-allocated Tree-sitter parsers owned by this session.
func (s *Session) Close() {
	for id, p := range s.parsers {
		if p != nil {
			p.Close()
		}
		delete(s.parsers, id)
	}
}

func (s *Session) parserFor(id LanguageID) (*tree_sitter.Parser, error) {
	if p, ok := s.parsers[id]; ok {
		return p, nil
	}
	l := getLanguage(id)
	if l == nil {
		return nil, fmt.Errorf("unsupported language: %s", id)
	}
	p := tree_sitter.NewParser()
	if err := p.SetLanguage(l); err != nil {
		p.Close()
		return nil, fmt.Errorf("set language %s: %w", id, err)
	}
	s.parsers[id] = p
	return p, nil
}

// Analyze parses src using the grammar matching filePath and extracts pure-Go analysis data.
func (s *Session) Analyze(filePath string, src []byte, mode ParseMode) (FileAnalysis, error) {
	langID := DetectLanguage(filePath)
	if langID == LangUnknown {
		return FileAnalysis{Language: LangUnknown}, nil
	}

	parser, err := s.parserFor(langID)
	if err != nil {
		return FileAnalysis{}, err
	}

	tree := parser.Parse(src, nil)
	if tree == nil {
		return FileAnalysis{}, fmt.Errorf("tree-sitter failed to parse %s", filePath)
	}
	defer tree.Close()

	root := tree.RootNode()
	analysis := FileAnalysis{Language: langID}

	switch langID {
	case LangTypeScript, LangTSX, LangJavaScript:
		analyzeJSFamily(root, filePath, src, mode, &analysis)
	case LangPython:
		analyzePython(root, filePath, src, mode, &analysis)
	case LangGo:
		analyzeGo(root, filePath, src, mode, &analysis)
	}

	return analysis, nil
}

// ParseFile is a convenience helper for one-shot full analysis of a single file.
func ParseFile(filePath string, src []byte) (FileAnalysis, error) {
	s := NewSession()
	defer s.Close()
	return s.Analyze(filePath, src, ModeFull)
}

// MarkChangedSymbols flags symbols whose line span overlaps changed lines in the diff
// and returns the slice of changed symbols.
func MarkChangedSymbols(symbols []model.Symbol, addedLines, deletedLines map[int]bool, hunks []model.DiffHunk) []model.Symbol {
	var changed []model.Symbol
	for i := range symbols {
		sym := &symbols[i]
		if symbolOverlapsChanges(sym.StartLine, sym.EndLine, addedLines, hunks) {
			sym.Changed = true
			changed = append(changed, *sym)
		}
	}
	return changed
}

func symbolOverlapsChanges(startLine, endLine int, addedLines map[int]bool, hunks []model.DiffHunk) bool {
	for line := range addedLines {
		if line >= startLine && line <= endLine {
			return true
		}
	}
	// Also check pure-deletion hunks anchored within the symbol's new-file range.
	for _, h := range hunks {
		if h.OldCount > 0 && h.NewCount == 0 {
			anchor := h.NewStart
			if anchor >= startLine && anchor <= endLine {
				return true
			}
		}
		for _, dl := range h.Lines {
			if dl.Kind == model.LineDeleted {
				// If a deleted line sits inside a hunk whose new-line range overlaps the symbol.
				hEnd := h.NewStart + h.NewCount
				if h.NewCount == 0 {
					hEnd = h.NewStart
				}
				if h.NewStart <= endLine && hEnd >= startLine {
					return true
				}
				break
			}
		}
	}
	return false
}

// Helper utilities shared across language analyzers.

func nodeStartLine(n *tree_sitter.Node) int {
	return int(n.StartPosition().Row) + 1
}

func nodeEndLine(n *tree_sitter.Node) int {
	return int(n.EndPosition().Row) + 1
}

func nodeText(n *tree_sitter.Node, src []byte) string {
	if n == nil {
		return ""
	}
	return n.Utf8Text(src)
}

func cleanSignature(raw string, maxLen int) string {
	// Trim body starting at first '{' or ':' block delimiter on single-line summary.
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if idx := strings.IndexByte(s, '{'); idx != -1 {
		s = s[:idx]
	}
	// Collapse whitespace/newlines into single spaces.
	fields := strings.Fields(s)
	out := strings.Join(fields, " ")
	if len(out) > maxLen {
		return out[:maxLen-3] + "..."
	}
	return out
}

func stripQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '\'' && s[len(s)-1] == '\'') ||
			(s[0] == '`' && s[len(s)-1] == '`') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func firstLineSnippet(s string, maxLen int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if idx := strings.IndexByte(s, '\n'); idx != -1 {
		s = s[:idx]
	}
	if len(s) > maxLen {
		return s[:maxLen-3] + "..."
	}
	return s
}

// walkNode performs a depth-first traversal invoking fn on every node.
// Returning false skips descending into that node's children.
func walkNode(n *tree_sitter.Node, fn func(*tree_sitter.Node) bool) {
	if n == nil {
		return
	}
	if !fn(n) {
		return
	}
	count := n.ChildCount()
	for i := uint(0); i < count; i++ {
		walkNode(n.Child(i), fn)
	}
}
