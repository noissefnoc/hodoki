package graph

import (
	"context"
	"errors"
	"testing"

	"github.com/noissefnoc/hodoki/internal/config"
	"github.com/noissefnoc/hodoki/internal/lang"
	"github.com/noissefnoc/hodoki/internal/model"
)

func TestResolverTSConfigAndESMAndPythonAndGo(t *testing.T) {
	files := map[string]string{
		"tsconfig.json": `{
			// JSONC comment test
			"compilerOptions": {
				"baseUrl": ".",
				"paths": {
					"@/*": ["src/*"],
				},
			}
		}`,
		"go.mod":                   "module github.com/example/demo\n\ngo 1.24\n",
		"src/core/auth.ts":         "",
		"src/core/index.ts":        "",
		"src/web/page.tsx":         "",
		"app/services/billing.py":  "",
		"app/models/__init__.py":   "",
		"app/api/routes.py":        "",
		"internal/store/store.go":  "",
		"internal/store/helper.go": "",
		"cmd/server/main.go":       "",
	}

	var list []string
	for k := range files {
		list = append(list, k)
	}
	reader := func(p string) ([]byte, error) {
		v, ok := files[p]
		if !ok {
			return nil, errors.New("not found")
		}
		return []byte(v), nil
	}

	res := NewResolver(list, reader)

	// TS paths alias `@/core/auth` -> `src/core/auth.ts`
	if got := res.Resolve("src/web/page.tsx", lang.LangTSX, lang.ImportRef{Source: "@/core/auth"}); len(got) != 1 || got[0] != "src/core/auth.ts" {
		t.Errorf("TS alias resolve failed: %v", got)
	}
	// TS ESM `.js` -> `.ts` resolution
	if got := res.Resolve("src/web/page.tsx", lang.LangTSX, lang.ImportRef{Source: "../core/auth.js", IsRelative: true}); len(got) != 1 || got[0] != "src/core/auth.ts" {
		t.Errorf("TS ESM .js->.ts resolve failed: %v", got)
	}
	// TS directory index
	if got := res.Resolve("src/web/page.tsx", lang.LangTSX, lang.ImportRef{Source: "../core", IsRelative: true}); len(got) != 1 || got[0] != "src/core/index.ts" {
		t.Errorf("TS index resolve failed: %v", got)
	}
	// Python relative import `from ..models import User`
	if got := res.Resolve("app/api/routes.py", lang.LangPython, lang.ImportRef{Source: "models", Dots: 2, IsRelative: true}); len(got) != 1 || got[0] != "app/models/__init__.py" {
		t.Errorf("Python relative resolve failed: %v", got)
	}
	// Python absolute import
	if got := res.Resolve("app/api/routes.py", lang.LangPython, lang.ImportRef{Source: "app.services.billing"}); len(got) != 1 || got[0] != "app/services/billing.py" {
		t.Errorf("Python absolute resolve failed: %v", got)
	}
	// Go module import
	if got := res.Resolve("cmd/server/main.go", lang.LangGo, lang.ImportRef{Source: "github.com/example/demo/internal/store"}); len(got) != 2 {
		t.Errorf("Go module resolve expected 2 package files, got %v", got)
	}
}

func TestBlastRadiusAvoidsSameNameExplosion(t *testing.T) {
	// Scenario:
	// - src/auth.ts defines `validate` (modified)
	// - src/api.ts imports `./auth` and calls `validate()` -> MUST be Hop 1 caller!
	// - src/server.ts imports `./api` -> MUST be Hop 2 caller!
	// - src/unrelated.ts defines and calls its OWN `validate()` WITHOUT importing `./auth` -> MUST NOT appear in callers!
	repoSources := map[string]string{
		"src/auth.ts": `
export function validate(token: string) {
  return token.length > 0;
}
`,
		"src/api.ts": `
import { validate } from "./auth";
export function handleReq(t: string) {
  return validate(t);
}
`,
		"src/server.ts": `
import { handleReq } from "./api";
export function start() {
  return handleReq("abc");
}
`,
		"src/unrelated.ts": `
function validate(x: number) { return x > 0; }
export function checkForm() { return validate(10); }
`,
	}

	var fileList []string
	for p := range repoSources {
		fileList = append(fileList, p)
	}
	reader := func(p string) ([]byte, error) {
		s, ok := repoSources[p]
		if !ok {
			return nil, errors.New("not found")
		}
		return []byte(s), nil
	}

	authFA, err := lang.ParseFile("src/auth.ts", []byte(repoSources["src/auth.ts"]))
	if err != nil {
		t.Fatal(err)
	}
	authFA.Symbols[0].Changed = true

	changed := []model.FileReport{
		{
			Path:           "src/auth.ts",
			Language:       string(lang.LangTypeScript),
			Status:         model.StatusModified,
			AddedCount:     3,
			Symbols:        authFA.Symbols,
			ChangedSymbols: authFA.Symbols,
		},
	}

	res := AnalyzeBlastRadius(
		context.Background(),
		config.Default(),
		fileList,
		reader,
		changed,
		map[string]lang.FileAnalysis{"src/auth.ts": authFA},
	)

	if len(res.Files) != 1 {
		t.Fatalf("expected 1 file report, got %d", len(res.Files))
	}
	callers := res.Files[0].Callers
	if len(callers) != 2 {
		t.Fatalf("expected exactly 2 callers (api.ts hop1, server.ts hop2), got %+v", callers)
	}
	if callers[0].File != "src/api.ts" || callers[0].Hop != 1 || callers[0].ViaSymbol != "validate" {
		t.Errorf("unexpected hop1 caller: %+v", callers[0])
	}
	if callers[1].File != "src/server.ts" || callers[1].Hop != 2 {
		t.Errorf("unexpected hop2 caller: %+v", callers[1])
	}
	for _, c := range callers {
		if c.File == "src/unrelated.ts" {
			t.Errorf("NOISE EXPLOSION: unrelated file with same symbol name 'validate' was falsely matched!")
		}
	}
	if res.TotalImpactedFiles != 2 {
		t.Errorf("expected TotalImpactedFiles=2, got %d", res.TotalImpactedFiles)
	}
	if res.Files[0].ScoreBreakdown.CallerScore == 0 {
		t.Errorf("expected non-zero CallerScore, got %+v", res.Files[0].ScoreBreakdown)
	}
}

func TestBlastRadiusInternalEdgesAndGoSamePackage(t *testing.T) {
	repoSources := map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.24\n",
		"pkg/core/types.go": `package core
type User struct { ID string }
`,
		"pkg/core/logic.go": `package core
func LoadUser() User { return User{ID: "1"} }
`,
		"cmd/app/main.go": `package main
import "example.com/app/pkg/core"
func main() { _ = core.LoadUser() }
`,
	}
	var fileList []string
	for p := range repoSources {
		fileList = append(fileList, p)
	}
	reader := func(p string) ([]byte, error) { return []byte(repoSources[p]), nil }

	typesFA, _ := lang.ParseFile("pkg/core/types.go", []byte(repoSources["pkg/core/types.go"]))
	typesFA.Symbols[0].Changed = true
	logicFA, _ := lang.ParseFile("pkg/core/logic.go", []byte(repoSources["pkg/core/logic.go"]))
	logicFA.Symbols[0].Changed = true

	changed := []model.FileReport{
		{
			Path:           "pkg/core/types.go",
			Language:       string(lang.LangGo),
			Status:         model.StatusModified,
			AddedCount:     2,
			Symbols:        typesFA.Symbols,
			ChangedSymbols: typesFA.Symbols,
		},
		{
			Path:           "pkg/core/logic.go",
			Language:       string(lang.LangGo),
			Status:         model.StatusModified,
			AddedCount:     2,
			Symbols:        logicFA.Symbols,
			ChangedSymbols: logicFA.Symbols,
		},
	}

	res := AnalyzeBlastRadius(
		context.Background(),
		config.Default(),
		fileList,
		reader,
		changed,
		map[string]lang.FileAnalysis{
			"pkg/core/types.go": typesFA,
			"pkg/core/logic.go": logicFA,
		},
	)

	// cmd/app/main.go must be detected as a caller of pkg/core/logic.go via LoadUser
	var foundMain bool
	for _, f := range res.Files {
		if f.Path == "pkg/core/logic.go" {
			for _, c := range f.Callers {
				if c.File == "cmd/app/main.go" && c.Hop == 1 {
					foundMain = true
				}
			}
		}
	}
	if !foundMain {
		t.Errorf("expected cmd/app/main.go to be detected as hop1 caller of pkg/core/logic.go: %+v", res.Files)
	}
}

func TestBlastRadiusBarrelSymbolFiltering(t *testing.T) {
	// Models FastAPI #15951:
	// - fastapi/problem_details.py adds ProblemDetails
	// - fastapi/__init__.py re-exports FastAPI and adds ProblemDetails
	// - app/uses_problem.py imports ProblemDetails from fastapi -> MUST be impacted!
	// - docs_src/tutorial.py imports ONLY FastAPI from fastapi -> MUST NOT be swept into problem_details.py or __init__.py!
	repoSources := map[string]string{
		"fastapi/problem_details.py": `
class ProblemDetails:
    pass
`,
		"fastapi/applications.py": `
class FastAPI:
    pass
`,
		"fastapi/__init__.py": `from .applications import FastAPI
from .problem_details import ProblemDetails
`,
		"app/uses_problem.py": `from fastapi import ProblemDetails
p = ProblemDetails()
`,
		"docs_src/tutorial.py": `from fastapi import FastAPI
app = FastAPI()
`,
	}

	var fileList []string
	for p := range repoSources {
		fileList = append(fileList, p)
	}
	reader := func(p string) ([]byte, error) { return []byte(repoSources[p]), nil }

	pdFA, err := lang.ParseFile("fastapi/problem_details.py", []byte(repoSources["fastapi/problem_details.py"]))
	if err != nil {
		t.Fatal(err)
	}
	pdFA.Symbols[0].Changed = true

	initFA, err := lang.ParseFile("fastapi/__init__.py", []byte(repoSources["fastapi/__init__.py"]))
	if err != nil {
		t.Fatal(err)
	}

	changed := []model.FileReport{
		{
			Path:           "fastapi/problem_details.py",
			Language:       string(lang.LangPython),
			Status:         model.StatusAdded,
			AddedCount:     3,
			Symbols:        pdFA.Symbols,
			ChangedSymbols: pdFA.Symbols,
		},
		{
			Path:       "fastapi/__init__.py",
			Language:   string(lang.LangPython),
			Status:     model.StatusModified,
			AddedCount: 1,
			Hunks: []model.DiffHunk{
				{
					NewStart: 2, NewCount: 1,
					Lines: []model.DiffLine{
						{Kind: model.LineAdded, NewLine: 2, Content: "from .problem_details import ProblemDetails"},
					},
				},
			},
		},
	}

	res := AnalyzeBlastRadius(
		context.Background(),
		config.Default(),
		fileList,
		reader,
		changed,
		map[string]lang.FileAnalysis{
			"fastapi/problem_details.py": pdFA,
			"fastapi/__init__.py":        initFA,
		},
	)

	for _, f := range res.Files {
		hasUsesProblem := false
		for _, c := range f.Callers {
			if c.File == "docs_src/tutorial.py" {
				t.Errorf("BARREL FANOUT BUG: %s falsely swept unrelated docs_src/tutorial.py into callers: %+v", f.Path, f.Callers)
			}
			if c.File == "app/uses_problem.py" {
				hasUsesProblem = true
			}
		}
		if !hasUsesProblem {
			t.Errorf("expected app/uses_problem.py to be detected as caller of %s, got %+v", f.Path, f.Callers)
		}
	}
	if res.TotalImpactedFiles != 1 {
		t.Errorf("expected exactly 1 external impacted file (app/uses_problem.py), got %d", res.TotalImpactedFiles)
	}
}

func TestBlastRadiusGoMultiFilePackageFiltering(t *testing.T) {
	// Models cli/cli:
	// - internal/config/config.go defines LoadConfig
	// - internal/config/onepassword.go defines OnePasswordStore (added/modified)
	// - cmd/a/main.go imports internal/config and ONLY uses LoadConfig -> MUST NOT be blamed for onepassword.go!
	// - cmd/b/main.go imports internal/config and uses OnePasswordStore -> MUST be detected as Hop 1 caller!
	repoSources := map[string]string{
		"go.mod": "module example.com/gh\n\ngo 1.24\n",
		"internal/config/config.go": `package config
func LoadConfig() string { return "ok" }
`,
		"internal/config/onepassword.go": `package config
type OnePasswordStore struct{}
func NewOnePasswordStore() *OnePasswordStore { return &OnePasswordStore{} }
`,
		"cmd/a/main.go": `package main
import "example.com/gh/internal/config"
func main() { _ = config.LoadConfig() }
`,
		"cmd/b/main.go": `package main
import "example.com/gh/internal/config"
func main() { _ = config.NewOnePasswordStore() }
`,
	}

	var fileList []string
	for p := range repoSources {
		fileList = append(fileList, p)
	}
	reader := func(p string) ([]byte, error) { return []byte(repoSources[p]), nil }

	opFA, err := lang.ParseFile("internal/config/onepassword.go", []byte(repoSources["internal/config/onepassword.go"]))
	if err != nil {
		t.Fatal(err)
	}
	for i := range opFA.Symbols {
		opFA.Symbols[i].Changed = true
	}

	changed := []model.FileReport{
		{
			Path:           "internal/config/onepassword.go",
			Language:       string(lang.LangGo),
			Status:         model.StatusAdded,
			AddedCount:     3,
			Symbols:        opFA.Symbols,
			ChangedSymbols: opFA.Symbols,
		},
	}

	res := AnalyzeBlastRadius(
		context.Background(),
		config.Default(),
		fileList,
		reader,
		changed,
		map[string]lang.FileAnalysis{
			"internal/config/onepassword.go": opFA,
		},
	)

	if len(res.Files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(res.Files))
	}
	callers := res.Files[0].Callers
	if len(callers) != 1 || callers[0].File != "cmd/b/main.go" {
		t.Errorf("expected only cmd/b/main.go as caller (not sibling consumer cmd/a/main.go), got %+v", callers)
	}
}

func TestBlastRadiusGoCrossPackageIgnoresUnexportedSymbols(t *testing.T) {
	// Models cli/cli:
	// - internal/config/refreshable.go changes ONLY an unexported helper `loginRefreshable`
	// - internal/config/config.go (same package) calls `loginRefreshable` -> MUST match as same-package caller!
	// - pkg/cmd/token/token_test.go imports internal/config and defines its OWN local `func loginRefreshable()`
	//   without calling any exported symbol of refreshable.go -> MUST NOT match refreshable.go!
	repoSources := map[string]string{
		"go.mod": "module example.com/gh\n\ngo 1.24\n",
		"internal/config/config.go": `package config
func RunAuth() { loginRefreshable() }
`,
		"internal/config/refreshable.go": `package config
func LoginRefreshable() { loginRefreshable() }
func loginRefreshable() {}
`,
		"pkg/cmd/token/token_test.go": `package token
import "example.com/gh/internal/config"
func loginRefreshable() { _ = config.RunAuth }
`,
	}

	var fileList []string
	for p := range repoSources {
		fileList = append(fileList, p)
	}
	reader := func(p string) ([]byte, error) { return []byte(repoSources[p]), nil }

	refFA, err := lang.ParseFile("internal/config/refreshable.go", []byte(repoSources["internal/config/refreshable.go"]))
	if err != nil {
		t.Fatal(err)
	}
	var changedSyms []model.Symbol
	for i := range refFA.Symbols {
		if refFA.Symbols[i].Name == "loginRefreshable" {
			refFA.Symbols[i].Changed = true
			changedSyms = append(changedSyms, refFA.Symbols[i])
		}
	}
	if len(changedSyms) != 1 {
		t.Fatalf("expected 1 changed unexported symbol, got %+v", changedSyms)
	}

	changed := []model.FileReport{
		{
			Path:           "internal/config/refreshable.go",
			Language:       string(lang.LangGo),
			Status:         model.StatusModified,
			AddedCount:     2,
			Symbols:        refFA.Symbols,
			ChangedSymbols: changedSyms,
		},
	}

	res := AnalyzeBlastRadius(
		context.Background(),
		config.Default(),
		fileList,
		reader,
		changed,
		map[string]lang.FileAnalysis{
			"internal/config/refreshable.go": refFA,
		},
	)

	if len(res.Files) != 1 {
		t.Fatalf("expected 1 file report, got %d", len(res.Files))
	}
	var foundSamePkg bool
	for _, c := range res.Files[0].Callers {
		if c.File == "internal/config/config.go" && c.Hop == 1 && c.ViaSymbol == "loginRefreshable" {
			foundSamePkg = true
		}
		if c.File == "pkg/cmd/token/token_test.go" && c.Hop == 1 {
			t.Errorf("UNEXPORTED CROSS-PKG LEAK: pkg/cmd/token/token_test.go falsely matched Hop 1 via unexported symbol: %+v", c)
		}
	}
	if !foundSamePkg {
		t.Errorf("expected same-package internal/config/config.go as Hop 1 caller via loginRefreshable, got %+v", res.Files[0].Callers)
	}
}
