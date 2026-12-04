package slop

import (
	"strings"
	"testing"

	"github.com/noissefnoc/hodoki/internal/config"
	"github.com/noissefnoc/hodoki/internal/model"
)

func TestHardcodedSecretAlwaysMasked(t *testing.T) {
	rawToken := "ghp_1234567890abcdefghijklmnopqrstuvwxyz1234"
	cfg := config.Default()
	in := []FileInput{
		{
			Diff: model.DiffFile{
				Path:       "src/client.ts",
				Status:     model.StatusModified,
				AddedCount: 1,
				AddedLines: map[int]bool{5: true},
				Hunks: []model.DiffHunk{
					{
						NewStart: 5,
						NewCount: 1,
						Lines: []model.DiffLine{
							{Kind: model.LineAdded, NewLine: 5, Content: `const token = "` + rawToken + `";`},
						},
					},
				},
			},
		},
	}

	res := Analyze(cfg, in)
	if len(res.AllFindings) == 0 {
		t.Fatalf("expected hardcoded-secret finding")
	}
	found := false
	for _, f := range res.AllFindings {
		if strings.Contains(f.Snippet, rawToken) || strings.Contains(f.Message, rawToken) {
			t.Fatalf("SECURITY VIOLATION: raw secret leaked into finding: %+v", f)
		}
		if f.RuleID == "hardcoded-secret" {
			found = true
			if f.Severity != model.SeverityCritical {
				t.Errorf("expected critical severity, got %s", f.Severity)
			}
			if !strings.Contains(f.Snippet, "ghp_****34") {
				t.Errorf("expected masked secret in snippet, got %q", f.Snippet)
			}
		}
	}
	if !found {
		t.Fatalf("hardcoded-secret rule not triggered")
	}
}

func TestTestWeakeningAndASTLineFiltering(t *testing.T) {
	cfg := config.Default()
	in := []FileInput{
		{
			IsTest: true,
			Diff: model.DiffFile{
				Path:         "src/auth.test.ts",
				Status:       model.StatusModified,
				AddedCount:   1,
				DeletedCount: 2,
				AddedLines:   map[int]bool{20: true},
				Hunks: []model.DiffHunk{
					{
						OldStart: 19, OldCount: 2, NewStart: 20, NewCount: 1,
						Lines: []model.DiffLine{
							{Kind: model.LineDeleted, OldLine: 19, Content: "expect(res.ok).toBe(true);"},
							{Kind: model.LineDeleted, OldLine: 20, Content: "expect(res.status).toBe(200);"},
							{Kind: model.LineAdded, NewLine: 20, Content: "expect(res).toBeDefined();"},
						},
					},
				},
			},
			ASTFindings: []model.Finding{
				// Line 5 was NOT added in this diff -> must be ignored!
				{RuleID: "as-any", Severity: model.SeverityMedium, Line: 5, Message: "old line"},
				// Line 20 WAS added -> must be included!
				{RuleID: "as-any", Severity: model.SeverityMedium, Line: 20, Message: "new line"},
			},
		},
	}

	res := Analyze(cfg, in)
	hasWeak := false
	asAnyCount := 0
	for _, f := range res.AllFindings {
		if f.RuleID == "test-weakening" {
			hasWeak = true
		}
		if f.RuleID == "as-any" {
			asAnyCount++
			if f.Line != 20 {
				t.Errorf("unexpected non-added AST finding on line %d", f.Line)
			}
		}
	}
	if !hasWeak {
		t.Errorf("expected test-weakening finding")
	}
	if asAnyCount != 1 {
		t.Errorf("expected exactly 1 filtered AST finding, got %d", asAnyCount)
	}
}

func TestUntestedBloatAndDuplicateSlopAndConfigOverrides(t *testing.T) {
	cfg := config.Default()
	cfg.Slop.UntestedBloatLines = 10
	cfg.Slop.DuplicateMinLines = 4
	cfg.Slop.DisabledRules = []string{"critical-path-touch"}
	cfg.Slop.SeverityOverride["untested-bloat"] = "high"

	dupBlock := []string{
		"const validatedPayload = sanitizeUserInput(requestBody);",
		"const normalizedRecord = transformToDomainEntity(validatedPayload);",
		"const persistedResult = await repository.saveEntity(normalizedRecord);",
		"auditLogger.recordMutation(persistedResult.id, currentActor);",
	}

	makeHunk := func(start int) model.DiffHunk {
		var lines []model.DiffLine
		for i, c := range dupBlock {
			lines = append(lines, model.DiffLine{Kind: model.LineAdded, NewLine: start + i, Content: c})
		}
		return model.DiffHunk{NewStart: start, NewCount: len(lines), Lines: lines}
	}

	in := []FileInput{
		{
			Diff: model.DiffFile{
				Path:       "src/auth/a.ts",
				Status:     model.StatusAdded,
				AddedCount: 8,
				AddedLines: map[int]bool{1: true, 2: true, 3: true, 4: true},
				Hunks:      []model.DiffHunk{makeHunk(1)},
			},
		},
		{
			Diff: model.DiffFile{
				Path:       "src/auth/b.ts",
				Status:     model.StatusAdded,
				AddedCount: 8,
				AddedLines: map[int]bool{1: true, 2: true, 3: true, 4: true},
				Hunks:      []model.DiffHunk{makeHunk(1)},
			},
		},
	}

	res := Analyze(cfg, in)
	hasBloat := false
	hasDup := false
	for _, f := range res.AllFindings {
		if f.RuleID == "critical-path-touch" {
			t.Errorf("disabled rule critical-path-touch should not be emitted")
		}
		if f.RuleID == "untested-bloat" {
			hasBloat = true
			if f.Severity != model.SeverityHigh {
				t.Errorf("expected overridden severity high, got %s", f.Severity)
			}
		}
		if f.RuleID == "duplicate-slop" {
			hasDup = true
		}
	}
	if !hasBloat {
		t.Errorf("expected untested-bloat finding")
	}
	if !hasDup {
		t.Errorf("expected duplicate-slop finding")
	}
}

func TestCriticalPathSkipsTestFiles(t *testing.T) {
	cfg := config.Default()
	res := Analyze(cfg, []FileInput{
		{
			IsTest: true,
			Diff: model.DiffFile{
				Path:       "pkg/cmd/auth/login_test.go",
				Status:     model.StatusAdded,
				AddedCount: 5,
			},
		},
		{
			IsTest: false,
			Diff: model.DiffFile{
				Path:       "pkg/cmd/auth/login.go",
				Status:     model.StatusModified,
				AddedCount: 5,
			},
		},
	})

	for _, f := range res.AllFindings {
		if f.RuleID == "critical-path-touch" && f.File == "pkg/cmd/auth/login_test.go" {
			t.Errorf("test file should not trigger critical-path-touch")
		}
	}
	if !res.CriticalFiles["pkg/cmd/auth/login.go"] {
		t.Errorf("expected production auth file to trigger critical-path-touch")
	}
}

func TestCommittedBinaryAndMergeConflictAndDuplicateNoiseFixes(t *testing.T) {
	cfg := config.Default()
	cfg.Slop.DuplicateMinLines = 4
	cfg.Slop.AssertionlessTestLines = 5

	yamlLines := []model.DiffLine{
		{Kind: model.LineAdded, NewLine: 1, Content: "template: ecoflow-stream"},
		{Kind: model.LineAdded, NewLine: 2, Content: "products:"},
		{Kind: model.LineAdded, NewLine: 3, Content: "  - brand: EcoFlow"},
		{Kind: model.LineAdded, NewLine: 4, Content: "    description: Stream Microinverter"},
		{Kind: model.LineAdded, NewLine: 5, Content: "params:"},
		{Kind: model.LineAdded, NewLine: 6, Content: "  - name: accessKey"},
	}

	goImportLines := []model.DiffLine{
		{Kind: model.LineAdded, NewLine: 1, Content: "package ecoflow"},
		{Kind: model.LineAdded, NewLine: 2, Content: "import ("},
		{Kind: model.LineAdded, NewLine: 3, Content: `	"context"`},
		{Kind: model.LineAdded, NewLine: 4, Content: `	"fmt"`},
		{Kind: model.LineAdded, NewLine: 5, Content: `	"github.com/evcc-io/evcc/api"`},
		{Kind: model.LineAdded, NewLine: 6, Content: `	"github.com/evcc-io/evcc/util"`},
		{Kind: model.LineAdded, NewLine: 7, Content: ")"},
	}

	res := Analyze(cfg, []FileInput{
		{
			// Compiled Mach-O Go test binary (like core/sapaicore.test in bifrost#1865)
			Diff:         model.DiffFile{Path: "core/sapaicore.test", Status: model.StatusAdded, IsBinary: true},
			BinaryHeader: []byte{0xcf, 0xfa, 0xed, 0xfe, 0x0c, 0x00},
			BinarySize:   29108962,
		},
		{
			// Legitimate PNG asset must NOT trigger committed-binary
			Diff:         model.DiffFile{Path: "assets/logo.png", Status: model.StatusAdded, IsBinary: true},
			BinaryHeader: []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a},
			BinarySize:   4096,
		},
		{
			// Unresolved merge conflict marker in Go file
			Diff: model.DiffFile{
				Path:       "pkg/app/run.go",
				Status:     model.StatusModified,
				AddedCount: 1,
				AddedLines: map[int]bool{12: true},
				Hunks: []model.DiffHunk{{
					NewStart: 12, NewCount: 1,
					Lines: []model.DiffLine{{Kind: model.LineAdded, NewLine: 12, Content: "<<<<<<< HEAD"}},
				}},
			},
		},
		{
			// Go example_test.go must NOT trigger assertionless-test
			IsTest: true,
			Diff: model.DiffFile{
				Path:       "clients/go/example_test.go",
				Status:     model.StatusAdded,
				AddedCount: 20,
				Hunks: []model.DiffHunk{{
					NewStart: 1, NewCount: 2,
					Lines: []model.DiffLine{
						{Kind: model.LineAdded, NewLine: 1, Content: "package sdk_test"},
						{Kind: model.LineAdded, NewLine: 2, Content: "func ExampleClient() {}"},
					},
				}},
			},
		},
		// YAML templates and Go import headers must NOT trigger duplicate-slop
		{Diff: model.DiffFile{Path: "templates/a.yaml", Status: model.StatusAdded, AddedCount: 6, Hunks: []model.DiffHunk{{NewStart: 1, NewCount: 6, Lines: yamlLines}}}},
		{Diff: model.DiffFile{Path: "templates/b.yaml", Status: model.StatusAdded, AddedCount: 6, Hunks: []model.DiffHunk{{NewStart: 1, NewCount: 6, Lines: yamlLines}}}},
		{Diff: model.DiffFile{Path: "meter/a.go", Status: model.StatusAdded, AddedCount: 7, Hunks: []model.DiffHunk{{NewStart: 1, NewCount: 7, Lines: goImportLines}}}},
		{Diff: model.DiffFile{Path: "meter/b.go", Status: model.StatusAdded, AddedCount: 7, Hunks: []model.DiffHunk{{NewStart: 1, NewCount: 7, Lines: goImportLines}}}},
	})

	var hasBin, hasConflict bool
	for _, f := range res.AllFindings {
		switch f.RuleID {
		case "committed-binary":
			if f.File == "assets/logo.png" {
				t.Errorf("PNG asset must not trigger committed-binary: %+v", f)
			}
			if f.File == "core/sapaicore.test" && f.Severity == model.SeverityHigh && strings.Contains(f.Message, "Mach-O") {
				hasBin = true
			}
		case "merge-conflict-marker":
			if f.File == "pkg/app/run.go" && f.Severity == model.SeverityCritical {
				hasConflict = true
			}
		case "assertionless-test":
			if f.File == "clients/go/example_test.go" {
				t.Errorf("Go example_test.go must not trigger assertionless-test: %+v", f)
			}
		case "duplicate-slop":
			t.Errorf("YAML templates and Go import blocks must not trigger duplicate-slop: %+v", f)
		}
	}
	if !hasBin {
		t.Errorf("expected committed-binary finding for core/sapaicore.test, got %+v", res.AllFindings)
	}
	if !hasConflict {
		t.Errorf("expected merge-conflict-marker finding for pkg/app/run.go, got %+v", res.AllFindings)
	}
}
