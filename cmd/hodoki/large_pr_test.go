package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noissefnoc/hodoki/internal/model"
)

func TestLargeMultiLanguagePRPerformanceAndStacking(t *testing.T) {
	dir := t.TempDir()
	runGit := initGitRepo(t, dir)

	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Base repo with existing Go/TS/Python files + .hodoki.toml
	writeFile("go.mod", "module example.com/large\n\ngo 1.24\n")
	writeFile("tsconfig.json", `{"compilerOptions":{"baseUrl":".","paths":{"@/*":["src/*"]}}}`)
	writeFile(".hodoki.toml", `
[slop]
disabled_rules = ["duplicate-slop"]
`)
	writeFile("src/external_caller.ts", `import { computeHash } from "@/core/crypto";
export function verifyHeader(v: string) { return computeHash(v); }
`)
	writeFile("src/core/crypto.ts", `export function computeHash(v: string): string { return v; }
`)
	runGit("add", ".")
	runGit("commit", "-m", "base files")

	// Branch with 32 changed files across TS, Python, Go, Config, and Tests (>1,000 lines)
	runGit("checkout", "-b", "feat/massive-ai-pr")

	// Step 1: types & config
	writeFile("src/core/types.ts", "export interface Order { id: string; amount: number; }\nexport type Currency = 'USD' | 'JPY';\n")
	writeFile("package.json", "{\"name\": \"large-demo\", \"version\": \"1.0.0\"}\n")

	// Step 2: core logic (modified existing + 14 new modules)
	writeFile("src/core/crypto.ts", `export function computeHash(v: string): string {
  try {
    return (v as any).trim();
  } catch (e) {
    console.log(e);
  }
  return v;
}
`)
	for i := 0; i < 12; i++ {
		var sb strings.Builder
		sb.WriteString("import type { Order } from './types';\n")
		sb.WriteString(fmt.Sprintf("export function processRule%d(o: Order): number {\n", i))
		for line := 0; line < 75; line++ {
			sb.WriteString(fmt.Sprintf("  const step_%d_%d = o.amount + %d;\n", i, line, line))
		}
		sb.WriteString(fmt.Sprintf("  return step_%d_74;\n}\n", i))
		writeFile(fmt.Sprintf("src/core/rule_%02d.ts", i), sb.String())
	}

	// Python modules (with mutable default arg & swallowed except)
	for i := 0; i < 6; i++ {
		var sb strings.Builder
		sb.WriteString("from .models import Item\n")
		sb.WriteString(fmt.Sprintf("def compute_py_%d(items=[]):\n", i))
		sb.WriteString("    try:\n")
		for line := 0; line < 20; line++ {
			sb.WriteString(fmt.Sprintf("        val_%d = %d\n", line, line))
		}
		sb.WriteString("        return len(items) + val_19\n")
		sb.WriteString("    except Exception:\n")
		sb.WriteString("        pass\n")
		writeFile(fmt.Sprintf("pyapp/worker_%02d.py", i), sb.String())
	}
	writeFile("pyapp/models.py", "class Item:\n    pass\n")

	// Go modules
	writeFile("pkg/billing/types.go", "package billing\ntype Invoice struct { ID string }\n")
	writeFile("pkg/billing/calc.go", "package billing\nfunc Total(inv Invoice) int {\n\treturn len(inv.ID)\n}\n")
	writeFile("cmd/billing/main.go", "package main\nimport \"example.com/large/pkg/billing\"\nfunc main() { _ = billing.Total(billing.Invoice{}) }\n")

	// Step 3: Entrypoint / routes / barrel
	writeFile("src/api/handler.ts", `import { computeHash } from '../core/crypto';
import { processRule0 } from '../core/rule_00';
export function handleOrder(req: string) {
  return processRule0({ id: computeHash(req), amount: 10 });
}
app.post('/orders', handleOrder);
`)
	writeFile("src/core/index.ts", "export * from './types';\nexport * from './crypto';\n")

	// Step 4: Tests (5 test files)
	for i := 0; i < 5; i++ {
		writeFile(fmt.Sprintf("src/core/rule_%02d.test.ts", i), fmt.Sprintf(`import { processRule%d } from './rule_%02d';
it('works %d', () => {
  expect(processRule%d({ id: '1', amount: 10 })).toBeGreaterThan(0);
});
`, i, i, i, i))
	}

	runGit("add", ".")
	runGit("commit", "-m", "massive ai generated PR")

	start := time.Now()
	var out, errBuf bytes.Buffer
	code := Run(context.Background(), []string{"--base", "main", "--stack", "--format", "json", "-C", dir}, strings.NewReader(""), &out, &errBuf)
	elapsed := time.Since(start)

	if code != 0 {
		t.Fatalf("large PR run failed (code=%d): %s", code, errBuf.String())
	}

	var rep model.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal large PR report: %v", err)
	}

	if rep.Summary.FilesChanged < 30 {
		t.Errorf("expected >= 30 changed files, got %d", rep.Summary.FilesChanged)
	}
	if rep.Summary.TotalAdded < 1000 {
		t.Errorf("expected >= 1000 added lines, got %d", rep.Summary.TotalAdded)
	}
	if rep.DefaultView != "stack" {
		t.Errorf("expected default_view=stack, got %q", rep.DefaultView)
	}
	if len(rep.Steps) != 4 {
		t.Fatalf("expected 4 stacked steps, got %d", len(rep.Steps))
	}
	for _, s := range rep.Steps {
		if len(s.Files) == 0 {
			t.Errorf("expected non-empty Step %d (%s)", s.Step, s.Title)
		}
	}
	// External caller src/external_caller.ts should be detected via @/core/crypto alias!
	if rep.Summary.ImpactedFiles < 1 {
		t.Errorf("expected at least 1 external impacted file via tsconfig alias, got %d", rep.Summary.ImpactedFiles)
	}
	// duplicate-slop was disabled in .hodoki.toml
	for _, f := range rep.Findings {
		if f.RuleID == "duplicate-slop" {
			t.Errorf("disabled rule duplicate-slop should not appear")
		}
	}
	// Performance budget: 30+ files should analyze well under 10s (typically < 0.5s)
	if elapsed > 10*time.Second {
		t.Errorf("large PR analysis too slow: %v", elapsed)
	}

	// Verify Markdown & CLI rendering in --stack mode
	for _, fm := range []string{"cli", "md"} {
		out.Reset()
		errBuf.Reset()
		code = Run(context.Background(), []string{"--base", "main", "--stack", "--format", fm, "-C", dir}, strings.NewReader(""), &out, &errBuf)
		if code != 0 {
			t.Fatalf("format %s failed: %s", fm, errBuf.String())
		}
		if !strings.Contains(out.String(), "Step 1") || !strings.Contains(out.String(), "Step 4") {
			t.Errorf("format %s missing stacked steps:\n%s", fm, out.String())
		}
	}
}
