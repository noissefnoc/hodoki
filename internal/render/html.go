package render

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/noissefnoc/hodoki/internal/model"
)

//go:embed assets/report.html
var reportHTMLTemplate string

const reportDataPlaceholder = "__HODOKI_REPORT_JSON__"

// RenderHTML builds a 100% offline, self-contained single-file HTML review dashboard.
func RenderHTML(w io.Writer, rep model.Report) error {
	rawJSON, err := json.Marshal(rep)
	if err != nil {
		return fmt.Errorf("marshal report json: %w", err)
	}
	// Go's json.Marshal already escapes '<', '>', '&' as \u003c, \u003e, \u0026.
	// Also escape Unicode line separators for JS/script tag safety.
	safeJSON := strings.ReplaceAll(string(rawJSON), "\u2028", `\u2028`)
	safeJSON = strings.ReplaceAll(safeJSON, "\u2029", `\u2029`)

	out := strings.Replace(reportHTMLTemplate, reportDataPlaceholder, safeJSON, 1)
	_, err = io.WriteString(w, out)
	return err
}

// WriteTempHTML writes the HTML report to a stable temp file path and returns it.
func WriteTempHTML(rep model.Report) (string, error) {
	safeRepo := sanitizeFilePart(rep.RepoName)
	fp := sanitizeFilePart(rep.DiffFingerprint)
	if fp == "" {
		fp = "report"
	}
	name := fmt.Sprintf("hodoki-%s-%s.html", safeRepo, fp)
	dest := filepath.Join(os.TempDir(), name)
	if err := WriteHTMLFile(dest, rep); err != nil {
		return "", err
	}
	return dest, nil
}

// WriteHTMLFile renders the HTML report directly to filePath.
func WriteHTMLFile(filePath string, rep model.Report) error {
	var buf strings.Builder
	if err := RenderHTML(&buf, rep); err != nil {
		return err
	}
	return os.WriteFile(filePath, []byte(buf.String()), 0o600)
}

// OpenInBrowser launches the OS default browser to view a local HTML file.
func OpenInBrowser(filePath string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", filePath)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", filePath)
	default:
		cmd = exec.Command("xdg-open", filePath)
	}
	return cmd.Start()
}

func sanitizeFilePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "repo"
	}
	return out
}
