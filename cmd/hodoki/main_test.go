package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noissefnoc/hodoki/internal/model"
)

func TestRunVersionAndTrailingFlags(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := Run(context.Background(), []string{"--version"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr: %s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "hodoki ") {
		t.Errorf("unexpected version output: %q", out.String())
	}
}

func TestFriendlyGuidanceErrors(t *testing.T) {
	// 1. Outside a git repository
	nonRepo := t.TempDir()
	var out, errBuf bytes.Buffer
	code := Run(context.Background(), []string{"-C", nonRepo}, strings.NewReader(""), &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 outside git repo, got %d", code)
	}
	if !strings.Contains(errBuf.String(), "not a Git repository") || strings.Contains(errBuf.String(), "fatal:") {
		t.Errorf("expected friendly English non-git guidance without raw fatal error, got: %s", errBuf.String())
	}

	// 2. Same branch / zero diff & invalid ref
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)

	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"--base", "main", "-C", repoDir}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0 for empty diff, got %d (stderr: %s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "No diff found") {
		t.Errorf("expected English empty diff guidance, got: %s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"--base", "does-not-exist", "-C", repoDir}, strings.NewReader(""), &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 for missing branch, got %d", code)
	}
	if !strings.Contains(errBuf.String(), "was not found") || strings.Contains(errBuf.String(), "fatal:") {
		t.Errorf("expected friendly English invalid-ref guidance, got: %s", errBuf.String())
	}
}

func TestRunEndToEndWithBlastRadiusOnTempRepo(t *testing.T) {
	dir := t.TempDir()
	runGit := initGitRepo(t, dir)

	// Add multi-file TS codebase where api.ts -> service.ts
	if err := os.WriteFile(filepath.Join(dir, "service.ts"), []byte("export function ping() { return 'pong'; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "api.ts"), []byte("import { ping } from './service';\nexport function route() { return ping(); }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "service.ts", "api.ts")
	runGit("commit", "-m", "add service and api")

	runGit("checkout", "-b", "feat/slop-demo")
	updated := `export function ping() {
  try {
    return ("pong" as any).trim();
  } catch (e) {
    console.log(e);
  }
}
`
	if err := os.WriteFile(filepath.Join(dir, "service.ts"), []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "service.ts")
	runGit("commit", "-m", "modify ping with slop")

	// Test trailing flags with positional range (`main...HEAD --format json -C <dir>`)
	var out, errBuf bytes.Buffer
	code := Run(context.Background(), []string{"main...HEAD", "--format", "json", "-C", dir}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("Run json failed with code %d: %s", code, errBuf.String())
	}

	var rep model.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, out.String())
	}
	if rep.Summary.FilesChanged != 1 {
		t.Errorf("expected 1 changed file, got %d", rep.Summary.FilesChanged)
	}
	if rep.Summary.ImpactedFiles != 1 {
		t.Errorf("expected 1 impacted external file (api.ts), got %d", rep.Summary.ImpactedFiles)
	}
	if len(rep.Files[0].Callers) != 1 || rep.Files[0].Callers[0].File != "api.ts" {
		t.Errorf("expected api.ts caller, got %+v", rep.Files[0].Callers)
	}
	if len(rep.Graph.Nodes) < 2 || len(rep.Graph.Edges) < 1 {
		t.Errorf("expected dependency graph nodes & edges, got %+v", rep.Graph)
	}
	if rep.Summary.FindingCount < 2 {
		t.Errorf("expected at least 2 findings (as-any + empty-catch), got %+v", rep.Findings)
	}

	// Test HTML file generation
	htmlOut := filepath.Join(dir, "out.html")
	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"--base", "main", "--format", "html", "--out", htmlOut, "-C", dir}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("Run html failed with code %d: %s", code, errBuf.String())
	}
	htmlBytes, err := os.ReadFile(htmlOut)
	if err != nil {
		t.Fatalf("read html: %v", err)
	}
	if !strings.Contains(string(htmlBytes), "hodoki-data") || !strings.Contains(string(htmlBytes), "api.ts") {
		t.Errorf("generated html missing expected content")
	}
}

func initGitRepo(t *testing.T, dir string) func(args ...string) {
	t.Helper()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Tester",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Tester",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial")
	return runGit
}
