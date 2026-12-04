package git

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/noissefnoc/hodoki/internal/model"
)

var hunkHeaderRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@(.*)$`)

// ParseUnifiedDiff parses standard `git diff` unified diff output into structured DiffFiles.
func ParseUnifiedDiff(raw string) []model.DiffFile {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")

	var files []model.DiffFile
	var current *model.DiffFile
	var currentHunk *model.DiffHunk
	oldLine := 0
	newLine := 0

	flushHunk := func() {
		if current != nil && currentHunk != nil {
			current.Hunks = append(current.Hunks, *currentHunk)
			currentHunk = nil
		}
	}
	flushFile := func() {
		flushHunk()
		if current != nil {
			files = append(files, *current)
			current = nil
		}
	}

	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			flushFile()
			oldP, newP := parseDiffGitHeader(line)
			current = &model.DiffFile{
				Path:         newP,
				OldPath:      oldP,
				Status:       model.StatusModified,
				AddedLines:   make(map[int]bool),
				DeletedLines: make(map[int]bool),
			}
			if oldP == newP {
				current.OldPath = ""
			}
			continue
		}

		if current == nil {
			continue
		}

		// File-level metadata headers before the first hunk.
		if currentHunk == nil {
			switch {
			case strings.HasPrefix(line, "new file mode "):
				current.Status = model.StatusAdded
				current.OldPath = ""
				continue
			case strings.HasPrefix(line, "deleted file mode "):
				current.Status = model.StatusDeleted
				continue
			case strings.HasPrefix(line, "rename from "):
				current.Status = model.StatusRenamed
				current.OldPath = unquoteGitPath(strings.TrimPrefix(line, "rename from "))
				continue
			case strings.HasPrefix(line, "rename to "):
				current.Status = model.StatusRenamed
				current.Path = unquoteGitPath(strings.TrimPrefix(line, "rename to "))
				continue
			case strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ"):
				current.IsBinary = true
				continue
			case line == "GIT binary patch":
				current.IsBinary = true
				continue
			case strings.HasPrefix(line, "--- "):
				p := strings.TrimPrefix(line, "--- ")
				if p == "/dev/null" {
					current.Status = model.StatusAdded
					current.OldPath = ""
				} else if current.Status == model.StatusDeleted {
					current.Path = stripDiffPrefix(unquoteGitPath(p))
				}
				continue
			case strings.HasPrefix(line, "+++ "):
				p := strings.TrimPrefix(line, "+++ ")
				if p == "/dev/null" {
					current.Status = model.StatusDeleted
				} else {
					current.Path = stripDiffPrefix(unquoteGitPath(p))
				}
				continue
			case strings.HasPrefix(line, "index "),
				strings.HasPrefix(line, "old mode "),
				strings.HasPrefix(line, "new mode "),
				strings.HasPrefix(line, "similarity index "),
				strings.HasPrefix(line, "dissimilarity index "),
				strings.HasPrefix(line, "copy from "),
				strings.HasPrefix(line, "copy to "):
				continue
			}
		}

		if strings.HasPrefix(line, "@@ ") {
			if m := hunkHeaderRe.FindStringSubmatch(line); m != nil {
				flushHunk()
				oldStart, _ := strconv.Atoi(m[1])
				oldCount := 1
				if m[2] != "" {
					oldCount, _ = strconv.Atoi(m[2])
				}
				newStart, _ := strconv.Atoi(m[3])
				newCount := 1
				if m[4] != "" {
					newCount, _ = strconv.Atoi(m[4])
				}
				currentHunk = &model.DiffHunk{
					OldStart: oldStart,
					OldCount: oldCount,
					NewStart: newStart,
					NewCount: newCount,
					Header:   strings.TrimSpace(m[5]),
				}
				oldLine = oldStart
				newLine = newStart
				continue
			}
		}

		if currentHunk == nil {
			continue
		}

		if line == `\ No newline at end of file` {
			continue
		}

		if len(line) == 0 {
			// Trailing newline split artifact at EOF: ignore if hunk already consumed expected lines.
			if oldLine >= currentHunk.OldStart+currentHunk.OldCount &&
				newLine >= currentHunk.NewStart+currentHunk.NewCount {
				continue
			}
			currentHunk.Lines = append(currentHunk.Lines, model.DiffLine{
				Kind:    model.LineContext,
				OldLine: oldLine,
				NewLine: newLine,
				Content: "",
			})
			oldLine++
			newLine++
			continue
		}

		switch line[0] {
		case '+':
			content := line[1:]
			currentHunk.Lines = append(currentHunk.Lines, model.DiffLine{
				Kind:    model.LineAdded,
				NewLine: newLine,
				Content: content,
			})
			current.AddedLines[newLine] = true
			current.AddedCount++
			newLine++
		case '-':
			content := line[1:]
			currentHunk.Lines = append(currentHunk.Lines, model.DiffLine{
				Kind:    model.LineDeleted,
				OldLine: oldLine,
				Content: content,
			})
			current.DeletedLines[oldLine] = true
			current.DeletedCount++
			oldLine++
		case ' ':
			content := line[1:]
			currentHunk.Lines = append(currentHunk.Lines, model.DiffLine{
				Kind:    model.LineContext,
				OldLine: oldLine,
				NewLine: newLine,
				Content: content,
			})
			oldLine++
			newLine++
		}
	}

	flushFile()
	return files
}

// parseDiffGitHeader extracts a/path and b/path from `diff --git a/... b/...`.
func parseDiffGitHeader(line string) (string, string) {
	rest := strings.TrimPrefix(line, "diff --git ")
	first, after, ok := splitGitHeaderToken(rest)
	if !ok {
		return "", ""
	}
	second, _, _ := splitGitHeaderToken(strings.TrimLeft(after, " "))
	return stripDiffPrefix(unquoteGitPath(first)), stripDiffPrefix(unquoteGitPath(second))
}

func splitGitHeaderToken(s string) (token, rest string, ok bool) {
	if len(s) == 0 {
		return "", "", false
	}
	if s[0] == '"' {
		escaped := false
		for i := 1; i < len(s); i++ {
			if escaped {
				escaped = false
				continue
			}
			if s[i] == '\\' {
				escaped = true
				continue
			}
			if s[i] == '"' {
				return s[:i+1], s[i+1:], true
			}
		}
		return s, "", true
	}
	// Handle unquoted paths including spaces by finding the ` b/` boundary if present.
	if idx := strings.Index(s, " b/"); idx != -1 && strings.HasPrefix(s, "a/") {
		return s[:idx], s[idx+1:], true
	}
	if idx := strings.IndexByte(s, ' '); idx != -1 {
		return s[:idx], s[idx+1:], true
	}
	return s, "", true
}

func unquoteGitPath(p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' {
		if unq, err := strconv.Unquote(p); err == nil {
			return unq
		}
	}
	return p
}

func stripDiffPrefix(p string) string {
	if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
		return p[2:]
	}
	return p
}

// FormatRangeLabel builds a concise human-readable label for display.
func FormatRangeLabel(base, head string) string {
	if head == "" {
		head = "HEAD"
	}
	return fmt.Sprintf("%s...%s", base, head)
}
