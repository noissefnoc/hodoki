package render

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/noissefnoc/hodoki/internal/model"
)

// RenderJSON writes the report as indented JSON.
func RenderJSON(w io.Writer, rep model.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

// RenderMarkdown writes a structured Markdown review summary suitable for PR notes.
func RenderMarkdown(w io.Writer, rep model.Report) error {
	var b strings.Builder

	fmt.Fprintf(&b, "# hodoki Review Report — `%s` (%s)\n\n", rep.RepoName, rep.DiffLabel)
	b.WriteString("| Metric | Value |\n| :--- | :--- |\n")
	fmt.Fprintf(&b, "| Files Changed | %d |\n", rep.Summary.FilesChanged)
	fmt.Fprintf(&b, "| Diff Size | `+%d / -%d` |\n", rep.Summary.TotalAdded, rep.Summary.TotalDeleted)
	fmt.Fprintf(&b, "| Changed Symbols | %d |\n", rep.Summary.ChangedSymbols)
	fmt.Fprintf(&b, "| Blast Score | **%d / 100** (Impacted files: %d) |\n", rep.Summary.BlastScore, rep.Summary.ImpactedFiles)
	fmt.Fprintf(&b, "| Slop Score | **%d / 100** (%d findings) |\n\n", rep.Summary.SlopScore, rep.Summary.FindingCount)

	if len(rep.Findings) > 0 {
		b.WriteString("## Anti-Slop Findings\n\n")
		b.WriteString("| Severity | Rule | Location | Message |\n| :--- | :--- | :--- | :--- |\n")
		for _, f := range rep.Findings {
			loc := f.File
			if loc == "" {
				loc = "(PR-wide)"
			} else if f.Line > 0 {
				loc = fmt.Sprintf("`%s:%d`", f.File, f.Line)
			} else {
				loc = fmt.Sprintf("`%s`", f.File)
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s |\n",
				strings.ToUpper(string(f.Severity)), f.RuleID, loc, escapeMD(f.Message))
		}
		b.WriteString("\n")
	}

	if rep.DefaultView == "stack" && len(rep.Steps) > 0 {
		fileMap := indexFiles(rep.Files)
		b.WriteString("## Review Order (Pseudo-Stacked)\n\n")
		for _, step := range rep.Steps {
			if len(step.Files) == 0 {
				continue
			}
			fmt.Fprintf(&b, "### Step %d: %s\n\n", step.Step, step.Title)
			for _, fp := range step.Files {
				fr := fileMap[fp]
				writeMarkdownFileLine(&b, fr)
			}
			b.WriteString("\n")
		}
	} else {
		b.WriteString("## Review Order (Risk / Blast Priority)\n\n")
		for _, fr := range rep.Files {
			writeMarkdownFileLine(&b, fr)
		}
		b.WriteString("\n")
	}

	_, err := io.WriteString(w, b.String())
	return err
}

func writeMarkdownFileLine(b *strings.Builder, fr model.FileReport) {
	var tags []string
	if fr.BlastScore > 0 {
		tags = append(tags, fmt.Sprintf("blast:%d", fr.BlastScore))
	}
	if len(fr.Findings) > 0 {
		tags = append(tags, fmt.Sprintf("slop:%d", len(fr.Findings)))
	}
	callerCount := fr.TotalCallers
	if len(fr.Callers) > callerCount {
		callerCount = len(fr.Callers)
	}
	if callerCount > 0 {
		tags = append(tags, fmt.Sprintf("callers:%d", callerCount))
	}
	tagStr := ""
	if len(tags) > 0 {
		tagStr = " [" + strings.Join(tags, ", ") + "]"
	}
	fmt.Fprintf(b, "- [ ] `%s` (`+%d/-%d`)%s\n", fr.Path, fr.AddedCount, fr.DeletedCount, tagStr)
	if len(fr.ChangedSymbols) > 0 {
		names := make([]string, 0, len(fr.ChangedSymbols))
		for i, s := range fr.ChangedSymbols {
			if i >= 6 {
				names = append(names, fmt.Sprintf("+%d more", len(fr.ChangedSymbols)-6))
				break
			}
			names = append(names, "`"+s.Name+"`")
		}
		fmt.Fprintf(b, "  - Changed symbols: %s\n", strings.Join(names, ", "))
	}
}

// RenderCLI writes a compact, readable terminal summary with optional ANSI color.
func RenderCLI(w io.Writer, rep model.Report, useColor bool) error {
	c := newPalette(useColor)
	var b strings.Builder

	fmt.Fprintf(&b, "%s %s (%s)\n", c.bold("hodoki"), c.cyan(rep.RepoName), rep.DiffLabel)
	fmt.Fprintf(&b, "  Files: %d  |  Lines: %s / %s  |  Symbols: %d\n",
		rep.Summary.FilesChanged,
		c.green(fmt.Sprintf("+%d", rep.Summary.TotalAdded)),
		c.red(fmt.Sprintf("-%d", rep.Summary.TotalDeleted)),
		rep.Summary.ChangedSymbols,
	)
	fmt.Fprintf(&b, "  Blast Score: %s/100 (impacted: %d)  |  Slop Score: %s/100 (%d findings)\n\n",
		c.score(rep.Summary.BlastScore),
		rep.Summary.ImpactedFiles,
		c.score(rep.Summary.SlopScore),
		rep.Summary.FindingCount,
	)

	if len(rep.Findings) > 0 {
		fmt.Fprintf(&b, "%s\n", c.bold("Anti-Slop Findings:"))
		for _, f := range rep.Findings {
			loc := "(PR-wide)"
			if f.File != "" {
				if f.Line > 0 {
					loc = fmt.Sprintf("%s:%d", f.File, f.Line)
				} else {
					loc = f.File
				}
			}
			fmt.Fprintf(&b, "  %s %-20s %s — %s\n",
				c.sev(f.Severity),
				f.RuleID,
				c.dim(loc),
				f.Message,
			)
		}
		b.WriteString("\n")
	}

	if rep.DefaultView == "stack" && len(rep.Steps) > 0 {
		fileMap := indexFiles(rep.Files)
		fmt.Fprintf(&b, "%s\n", c.bold("Review Order (Pseudo-Stacked):"))
		for _, step := range rep.Steps {
			if len(step.Files) == 0 {
				continue
			}
			fmt.Fprintf(&b, "\n  %s %s\n", c.cyan(fmt.Sprintf("[Step %d]", step.Step)), c.bold(step.Title))
			for _, fp := range step.Files {
				writeCLIFileLine(&b, fileMap[fp], c)
			}
		}
	} else {
		fmt.Fprintf(&b, "%s\n", c.bold("Review Order (Risk Priority):"))
		for _, fr := range rep.Files {
			writeCLIFileLine(&b, fr, c)
		}
	}

	_, err := io.WriteString(w, b.String())
	return err
}

func writeCLIFileLine(b *strings.Builder, fr model.FileReport, c palette) {
	badge := fmt.Sprintf("blast:%2d", fr.BlastScore)
	if len(fr.Findings) > 0 {
		badge += fmt.Sprintf(" slop:%d", len(fr.Findings))
	}
	callerCount := fr.TotalCallers
	if len(fr.Callers) > callerCount {
		callerCount = len(fr.Callers)
	}
	if callerCount > 0 {
		badge += fmt.Sprintf(" callers:%d", callerCount)
	}
	fmt.Fprintf(b, "  • %-45s %s/%s  (%s)\n",
		fr.Path,
		c.green(fmt.Sprintf("+%d", fr.AddedCount)),
		c.red(fmt.Sprintf("-%d", fr.DeletedCount)),
		c.dim(badge),
	)
	if len(fr.ChangedSymbols) > 0 {
		names := make([]string, 0, len(fr.ChangedSymbols))
		for i, s := range fr.ChangedSymbols {
			if i >= 5 {
				names = append(names, fmt.Sprintf("+%d more", len(fr.ChangedSymbols)-5))
				break
			}
			names = append(names, s.Name)
		}
		fmt.Fprintf(b, "      %s %s\n", c.dim("outline:"), strings.Join(names, ", "))
	}
}

// ShouldUseColor inspects NO_COLOR and TTY status of w.
func ShouldUseColor(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

type palette struct {
	on bool
}

func newPalette(on bool) palette { return palette{on: on} }

func (p palette) wrap(code, s string) string {
	if !p.on {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (p palette) bold(s string) string  { return p.wrap("1", s) }
func (p palette) dim(s string) string   { return p.wrap("2", s) }
func (p palette) red(s string) string   { return p.wrap("31", s) }
func (p palette) green(s string) string { return p.wrap("32", s) }
func (p palette) yellow(s string) string {
	return p.wrap("33", s)
}
func (p palette) cyan(s string) string { return p.wrap("36", s) }

func (p palette) score(v int) string {
	s := fmt.Sprintf("%d", v)
	switch {
	case v >= 60:
		return p.red(s)
	case v >= 25:
		return p.yellow(s)
	default:
		return p.green(s)
	}
}

func (p palette) sev(sev model.Severity) string {
	tag := fmt.Sprintf("[%-8s]", strings.ToUpper(string(sev)))
	switch sev {
	case model.SeverityCritical, model.SeverityHigh:
		return p.red(tag)
	case model.SeverityMedium:
		return p.yellow(tag)
	default:
		return p.cyan(tag)
	}
}

func escapeMD(s string) string {
	return strings.ReplaceAll(s, "|", `\|`)
}

func indexFiles(files []model.FileReport) map[string]model.FileReport {
	m := make(map[string]model.FileReport, len(files))
	for _, f := range files {
		m[f.Path] = f
	}
	return m
}
