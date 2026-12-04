package render

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/noissefnoc/hodoki/internal/model"
)

func sampleReport() model.Report {
	return model.Report{
		Version:         "0.1.0-dev",
		GeneratedAt:     time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		RepoName:        "hodoki",
		DiffLabel:       "main...HEAD",
		DiffFingerprint: "abc12345",
		DefaultView:     "risk",
		Summary: model.ReportSummary{
			FilesChanged:   1,
			TotalAdded:     5,
			TotalDeleted:   1,
			BlastScore:     42,
			SlopScore:      15,
			FindingCount:   1,
			HighCount:      1,
			ChangedSymbols: 1,
		},
		Files: []model.FileReport{
			{
				Path:         "src/auth.ts",
				Language:     "typescript",
				Status:       model.StatusModified,
				AddedCount:   5,
				DeletedCount: 1,
				BlastScore:   42,
				SlopScore:    15,
				ChangedSymbols: []model.Symbol{
					{Name: "login", Kind: model.SymbolFunction, Exported: true, Changed: true},
				},
				Hunks: []model.DiffHunk{
					{
						OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 2,
						Lines: []model.DiffLine{
							{Kind: model.LineAdded, NewLine: 1, Content: `const trap = "</script><script>alert(1)</script>";`},
						},
					},
				},
			},
		},
		Findings: []model.Finding{
			{
				RuleID:   "empty-catch",
				Severity: model.SeverityHigh,
				File:     "src/auth.ts",
				Line:     1,
				Message:  "Catch block swallows errors",
			},
		},
	}
}

func TestRenderHTMLOfflineAndScriptSafe(t *testing.T) {
	var buf bytes.Buffer
	if err := RenderHTML(&buf, sampleReport()); err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	html := buf.String()

	// Strip the standard W3C SVG XML namespace URI (never fetches over network).
	stripped := strings.ReplaceAll(html, "http://www.w3.org/2000/svg", "")

	// Strict offline guarantee: zero external HTTP(S) asset references or network calls.
	for _, forbidden := range []string{
		"http://",
		"https://",
		"fonts.googleapis.com",
		"cdn.jsdelivr.net",
		"unpkg.com",
		"@import url",
		"fetch(",
		"XMLHttpRequest",
	} {
		if strings.Contains(stripped, forbidden) {
			t.Errorf("offline guarantee violated: HTML contains %q", forbidden)
		}
	}

	// Ensure </script> in diff content is escaped and does not prematurely close the JSON script block.
	if strings.Contains(html, `"</script><script>alert(1)</script>"`) {
		t.Errorf("XSS risk: unescaped </script> found inside rendered HTML")
	}
	if !strings.Contains(html, `\u003c/script\u003e`) {
		t.Errorf("expected JSON-escaped </script> sequence")
	}
}

func TestRenderCLIAndMarkdownAndJSON(t *testing.T) {
	rep := sampleReport()

	var cliBuf bytes.Buffer
	if err := RenderCLI(&cliBuf, rep, false); err != nil {
		t.Fatalf("RenderCLI: %v", err)
	}
	if !strings.Contains(cliBuf.String(), "src/auth.ts") || !strings.Contains(cliBuf.String(), "empty-catch") {
		t.Errorf("unexpected CLI output:\n%s", cliBuf.String())
	}

	var mdBuf bytes.Buffer
	if err := RenderMarkdown(&mdBuf, rep); err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	if !strings.Contains(mdBuf.String(), "# hodoki Review Report") || !strings.Contains(mdBuf.String(), "`empty-catch`") {
		t.Errorf("unexpected Markdown output:\n%s", mdBuf.String())
	}

	var jsonBuf bytes.Buffer
	if err := RenderJSON(&jsonBuf, rep); err != nil {
		t.Fatalf("RenderJSON: %v", err)
	}
	var decoded model.Report
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON output: %v", err)
	}
	if decoded.RepoName != "hodoki" || len(decoded.Files) != 1 {
		t.Errorf("unexpected decoded report: %+v", decoded)
	}
}
