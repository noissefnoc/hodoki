package slop

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/noissefnoc/hodoki/internal/config"
	"github.com/noissefnoc/hodoki/internal/model"
)

var assertionRe = regexp.MustCompile(`(?:\bexpect\s*\(|\bassert(?:Equal|NotEqual|True|False|Raises|In|Is|AlmostEqual)?\b|\bself\.assert|\bt\.(?:Error|Errorf|Fatal|Fatalf|Fail|FailNow)\b|\brequire\.)`)

// FileInput bundles a diff file with its AST findings and metadata for Slop analysis.
type FileInput struct {
	Diff         model.DiffFile
	IsTest       bool
	ASTFindings  []model.Finding
	BinaryHeader []byte
	BinarySize   int64
}

// Result contains the filtered, scored Anti-Slop output across the PR.
type Result struct {
	AllFindings    []model.Finding
	FileFindings   map[string][]model.Finding
	FileSlopScores map[string]int
	CriticalFiles  map[string]bool
	TotalSlopScore int
}

// Analyze evaluates all Diff-based and AST-based Anti-Slop rules, applying config overrides.
func Analyze(cfg config.Config, inputs []FileInput) Result {
	res := Result{
		FileFindings:   make(map[string][]model.Finding),
		FileSlopScores: make(map[string]int),
		CriticalFiles:  make(map[string]bool),
	}

	addFinding := func(f model.Finding) {
		if cfg.IsRuleDisabled(f.RuleID) {
			return
		}
		f.Severity = cfg.EffectiveSeverity(f.RuleID, f.Severity)
		res.AllFindings = append(res.AllFindings, f)
		if f.File != "" {
			res.FileFindings[f.File] = append(res.FileFindings[f.File], f)
		}
	}

	prodAddedTotal := 0
	testChangedCount := 0

	for _, in := range inputs {
		df := in.Diff
		if in.IsTest {
			testChangedCount++
		} else if !df.IsBinary {
			prodAddedTotal += df.AddedCount
		}

		// 1. Critical path check (production files only; adding tests in critical dirs is desirable)
		if !in.IsTest && cfg.IsCriticalPath(df.Path) {
			res.CriticalFiles[df.Path] = true
			addFinding(model.Finding{
				RuleID:   "critical-path-touch",
				Severity: model.SeverityMedium,
				File:     df.Path,
				Message:  "Touches a critical path defined in configuration",
			})
		}

		// 1b. Accidentally committed compiled binaries or build/OS artifacts
		if df.IsBinary && df.Status != model.StatusDeleted {
			if artifactKind, ok := detectCommittedBinaryArtifact(df.Path, in.BinaryHeader); ok {
				msg := fmt.Sprintf("Unexpected %s committed to repository", artifactKind)
				if in.BinarySize > 0 {
					msg = fmt.Sprintf("%s (%s)", msg, formatByteSize(in.BinarySize))
				}
				addFinding(model.Finding{
					RuleID:   "committed-binary",
					Severity: model.SeverityHigh,
					File:     df.Path,
					Message:  msg,
				})
			}
		}

		// 2. Hardcoded secrets (strictly masked) & unresolved merge conflict markers (added lines only)
		isDoc := isDocLikeFile(df.Path)
		for _, h := range df.Hunks {
			for _, l := range h.Lines {
				if l.Kind != model.LineAdded {
					continue
				}
				if kind, masked, ok := detectSecret(l.Content); ok {
					addFinding(model.Finding{
						RuleID:   "hardcoded-secret",
						Severity: model.SeverityCritical,
						File:     df.Path,
						Line:     l.NewLine,
						Message:  fmt.Sprintf("Potential hardcoded %s detected (value masked)", kind),
						Snippet:  masked,
					})
				}
				if !isDoc && (strings.HasPrefix(l.Content, "<<<<<<< ") || strings.HasPrefix(l.Content, ">>>>>>> ") || l.Content == "<<<<<<<") {
					addFinding(model.Finding{
						RuleID:   "merge-conflict-marker",
						Severity: model.SeverityCritical,
						File:     df.Path,
						Line:     l.NewLine,
						Message:  "Unresolved Git merge conflict marker committed",
						Snippet:  strings.TrimSpace(l.Content),
					})
				}
			}
		}

		// 3. Test weakening & assertionless test
		if in.IsTest && !df.IsBinary && df.Status != model.StatusDeleted {
			addedAssert := 0
			deletedAssert := 0
			for _, h := range df.Hunks {
				for _, l := range h.Lines {
					switch l.Kind {
					case model.LineAdded:
						if assertionRe.MatchString(l.Content) {
							addedAssert++
						}
					case model.LineDeleted:
						if assertionRe.MatchString(l.Content) {
							deletedAssert++
						}
					}
				}
			}
			if deletedAssert > addedAssert {
				addFinding(model.Finding{
					RuleID:   "test-weakening",
					Severity: model.SeverityHigh,
					File:     df.Path,
					Message:  fmt.Sprintf("Test assertions decreased (-%d removed vs +%d added)", deletedAssert, addedAssert),
				})
			} else if df.AddedCount >= cfg.Slop.AssertionlessTestLines && addedAssert == 0 && !isGoExampleTestFile(df) {
				addFinding(model.Finding{
					RuleID:   "assertionless-test",
					Severity: model.SeverityMedium,
					File:     df.Path,
					Message:  fmt.Sprintf("Added +%d lines in test file with 0 new assertions", df.AddedCount),
				})
			}
		}

		// 4. AST findings filtered strictly to newly added lines
		seenAST := make(map[string]bool)
		for _, af := range in.ASTFindings {
			if af.Line > 0 && !df.AddedLines[af.Line] {
				continue
			}
			key := fmt.Sprintf("%s@%d:%s", af.RuleID, af.Line, af.Message)
			if seenAST[key] {
				continue
			}
			seenAST[key] = true
			af.File = df.Path
			addFinding(af)
		}
	}

	// 5. Untested bloat (PR-level)
	if prodAddedTotal > cfg.Slop.UntestedBloatLines && testChangedCount == 0 {
		addFinding(model.Finding{
			RuleID:   "untested-bloat",
			Severity: model.SeverityMedium,
			Message:  fmt.Sprintf("Added +%d production lines across the PR with 0 test file changes", prodAddedTotal),
		})
	}

	// 6. Duplicate copy-paste slop across added lines in the PR
	for _, dfFinding := range detectDuplicateSlop(inputs, cfg.Slop.DuplicateMinLines) {
		addFinding(dfFinding)
	}

	// Sort all findings deterministically by severity desc, file asc, line asc.
	sortFindings(res.AllFindings)
	for path, list := range res.FileFindings {
		sortFindings(list)
		res.FileFindings[path] = list
		res.FileSlopScores[path] = computeSlopScore(list)
	}
	res.TotalSlopScore = computeSlopScore(res.AllFindings)

	return res
}

type normLine struct {
	file string
	line int
	text string
}

type dupLocation struct {
	file string
	line int
}

func detectDuplicateSlop(inputs []FileInput, minLines int) []model.Finding {
	if minLines < 2 {
		minLines = 6
	}

	occurrences := make(map[string][]dupLocation)
	sampleSnippet := make(map[string]string)

	for _, in := range inputs {
		if in.Diff.IsBinary || !isDuplicateCheckCodeFile(in.Diff.Path) {
			continue
		}
		isGo := strings.HasSuffix(strings.ToLower(in.Diff.Path), ".go")
		var added []normLine
		for _, h := range in.Diff.Hunks {
			for _, l := range h.Lines {
				if l.Kind != model.LineAdded {
					continue
				}
				norm := normalizeCodeLine(l.Content, isGo)
				if norm == "" {
					continue
				}
				added = append(added, normLine{
					file: in.Diff.Path,
					line: l.NewLine,
					text: norm,
				})
			}
		}
		if len(added) < minLines {
			continue
		}
		for i := 0; i <= len(added)-minLines; i++ {
			var b strings.Builder
			for j := 0; j < minLines; j++ {
				if j > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(added[i+j].text)
			}
			block := b.String()
			if len(block) < minLines*12 {
				// Skip trivially short boilerplate blocks.
				continue
			}
			sum := sha256.Sum256([]byte(block))
			key := hex.EncodeToString(sum[:12])
			occurrences[key] = append(occurrences[key], dupLocation{
				file: added[i].file,
				line: added[i].line,
			})
			if _, ok := sampleSnippet[key]; !ok {
				sampleSnippet[key] = added[i].text
			}
		}
	}

	type dupCandidate struct {
		file      string
		line      int
		firstFile string
		firstLine int
		snippet   string
	}
	var cands []dupCandidate

	// Sort hashes for deterministic output.
	keys := make([]string, 0, len(occurrences))
	for k, locs := range occurrences {
		if len(locs) >= 2 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	for _, k := range keys {
		locs := occurrences[k]
		first := locs[0]
		for _, dup := range locs[1:] {
			// Skip if same file and overlapping window.
			if dup.file == first.file && absInt(dup.line-first.line) < minLines {
				continue
			}
			snippet := sampleSnippet[k]
			if len(snippet) > 100 {
				snippet = snippet[:97] + "..."
			}
			cands = append(cands, dupCandidate{
				file:      dup.file,
				line:      dup.line,
				firstFile: first.file,
				firstLine: first.line,
				snippet:   snippet,
			})
			break
		}
	}

	// Sort by (file, line) so adjacent overlapping sliding windows collapse reliably
	// without bucket-boundary double-reporting, and cap per-file spam to 5 distinct regions.
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].file != cands[j].file {
			return cands[i].file < cands[j].file
		}
		if cands[i].line != cands[j].line {
			return cands[i].line < cands[j].line
		}
		if cands[i].firstFile != cands[j].firstFile {
			return cands[i].firstFile < cands[j].firstFile
		}
		return cands[i].firstLine < cands[j].firstLine
	})

	const maxDupPerFile = 5
	lastLine := make(map[string]int)
	fileIdx := make(map[string][]int) // file -> indices into findings
	extraCount := make(map[string]int)
	var findings []model.Finding

	for _, c := range cands {
		if prev, ok := lastLine[c.file]; ok && c.line-prev < minLines*2 {
			continue
		}
		lastLine[c.file] = c.line
		if len(fileIdx[c.file]) >= maxDupPerFile {
			extraCount[c.file]++
			continue
		}
		fileIdx[c.file] = append(fileIdx[c.file], len(findings))
		findings = append(findings, model.Finding{
			RuleID:   "duplicate-slop",
			Severity: model.SeverityMedium,
			File:     c.file,
			Line:     c.line,
			Message:  fmt.Sprintf("Duplicated %d+ line block also added at %s:%d", minLines, c.firstFile, c.firstLine),
			Snippet:  c.snippet,
		})
	}
	for file, extra := range extraCount {
		idxs := fileIdx[file]
		if len(idxs) > 0 {
			last := idxs[len(idxs)-1]
			findings[last].Message = fmt.Sprintf("%s (+%d more duplicated regions in this file)", findings[last].Message, extra)
		}
	}

	return findings
}

func normalizeCodeLine(s string, isGo bool) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	// Ignore pure braces/brackets/comments/imports.
	switch t {
	case "{", "}", "};", ");", "),", "(", ")", "[", "]", "],", "else {", "} else {":
		return ""
	}
	if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
		return ""
	}
	if strings.HasPrefix(t, "import ") || strings.HasPrefix(t, "from ") || strings.HasPrefix(t, "import(") || t == "import (" {
		return ""
	}
	if isGo {
		if strings.HasPrefix(t, "package ") || isGoImportSpecLine(t) {
			return ""
		}
	}
	return strings.Join(strings.Fields(t), " ")
}

func isGoImportSpecLine(trimmed string) bool {
	if strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) && strings.Count(trimmed, `"`) == 2 {
		return true
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 2 && strings.HasPrefix(fields[1], `"`) && strings.HasSuffix(fields[1], `"`) && strings.Count(fields[1], `"`) == 2 {
		switch fields[0] {
		case "return", "case", "const", "var", "type", "go", "defer", "default":
			return false
		default:
			return true
		}
	}
	return false
}

func isDuplicateCheckCodeFile(filePath string) bool {
	ext := strings.ToLower(path.Ext(filePath))
	switch ext {
	case ".md", ".mdx", ".rst", ".txt", ".adoc",
		".yaml", ".yml", ".json", ".jsonc", ".toml", ".xml", ".csv", ".lock",
		".svg", ".html", ".htm", ".css", ".scss", ".less":
		return false
	default:
		return true
	}
}

func isDocLikeFile(filePath string) bool {
	ext := strings.ToLower(path.Ext(filePath))
	switch ext {
	case ".md", ".mdx", ".rst", ".txt", ".adoc":
		return true
	default:
		return false
	}
}

func isGoExampleTestFile(df model.DiffFile) bool {
	lower := strings.ToLower(df.Path)
	if !strings.HasSuffix(lower, "_test.go") {
		return false
	}
	base := path.Base(lower)
	if base == "example_test.go" || strings.HasSuffix(base, "_example_test.go") {
		return true
	}
	hasExample := false
	hasTest := false
	for _, h := range df.Hunks {
		for _, l := range h.Lines {
			if l.Kind != model.LineAdded {
				continue
			}
			t := strings.TrimSpace(l.Content)
			if strings.HasPrefix(t, "func Example") {
				hasExample = true
			}
			if strings.HasPrefix(t, "func Test") {
				hasTest = true
			}
		}
	}
	return hasExample && !hasTest
}

func detectCommittedBinaryArtifact(filePath string, header []byte) (string, bool) {
	if len(header) >= 4 {
		// ELF executable/shared object
		if header[0] == 0x7f && header[1] == 'E' && header[2] == 'L' && header[3] == 'F' {
			return "compiled ELF executable", true
		}
		// Mach-O 32/64-bit executable
		if (header[0] == 0xfe && header[1] == 0xed && header[2] == 0xfa && (header[3] == 0xce || header[3] == 0xcf)) ||
			((header[0] == 0xce || header[0] == 0xcf) && header[1] == 0xfa && header[2] == 0xed && header[3] == 0xfe) {
			return "compiled Mach-O executable", true
		}
		// Mach-O Universal / Java class magic (0xCAFEBABE)
		if header[0] == 0xca && header[1] == 0xfe && header[2] == 0xba && header[3] == 0xbe {
			return "compiled Mach-O/Java binary", true
		}
		// Windows PE executable
		if header[0] == 'M' && header[1] == 'Z' && header[2] == 0x90 && header[3] == 0x00 {
			return "compiled PE executable", true
		}
	}

	base := strings.ToLower(path.Base(filePath))
	if base == ".ds_store" || base == "thumbs.db" {
		return "OS metadata artifact", true
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".test":
		return "compiled Go test binary (.test)", true
	case ".exe", ".dll", ".so", ".dylib", ".a", ".o", ".obj", ".out":
		return "compiled binary artifact", true
	case ".pyc", ".pyo", ".class", ".jar", ".war":
		return "compiled bytecode artifact", true
	default:
		return "", false
	}
}

func formatByteSize(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func computeSlopScore(findings []model.Finding) int {
	total := 0
	for _, f := range findings {
		total += model.SeverityWeight(f.Severity)
	}
	if total > 100 {
		return 100
	}
	return total
}

func sortFindings(findings []model.Finding) {
	sort.SliceStable(findings, func(i, j int) bool {
		ri := model.SeverityRank(findings[i].Severity)
		rj := model.SeverityRank(findings[j].Severity)
		if ri != rj {
			return ri > rj
		}
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].RuleID < findings[j].RuleID
	})
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
