package graph

import (
	"testing"

	"github.com/noissefnoc/hodoki/internal/model"
)

func TestBuildStackedStepsHonoLikePR(t *testing.T) {
	files := []model.FileReport{
		{
			Path:       "src/adapter/types.ts",
			BlastScore: 67,
			ChangedSymbols: []model.Symbol{
				{Name: "SocketInfo", Kind: model.SymbolInterface, Exported: true},
				{Name: "SocketBindings", Kind: model.SymbolType, Exported: true},
			},
		},
		{
			Path:       "src/adapter/http.ts",
			BlastScore: 55,
			ChangedSymbols: []model.Symbol{
				{Name: "BufferedReader", Kind: model.SymbolClass, Exported: true},
			},
		},
		{
			Path:       "src/adapter/conninfo.ts",
			BlastScore: 28,
			ChangedSymbols: []model.Symbol{
				{Name: "getConnInfo", Kind: model.SymbolFunction, Exported: true},
			},
		},
		{
			Path:       "src/adapter/handler.ts",
			BlastScore: 36,
			ChangedSymbols: []model.Symbol{
				{Name: "serveSocket", Kind: model.SymbolFunction, Exported: true},
			},
		},
		{
			Path:       "src/adapter/index.ts",
			BlastScore: 10,
		},
		{
			Path:       "src/adapter/handler.test.ts",
			IsTest:     true,
			BlastScore: 15,
		},
		{
			Path:       "package.json",
			BlastScore: 13,
		},
	}

	internalDeps := map[string][]string{
		"src/adapter/conninfo.ts":     {"src/adapter/types.ts"},
		"src/adapter/handler.ts":      {"src/adapter/types.ts", "src/adapter/http.ts"},
		"src/adapter/index.ts":        {"src/adapter/types.ts", "src/adapter/conninfo.ts", "src/adapter/handler.ts"},
		"src/adapter/handler.test.ts": {"src/adapter/types.ts", "src/adapter/handler.ts"},
	}

	depGraph := &model.DependencyGraph{
		Nodes: []model.GraphNode{
			{ID: "src/adapter/types.ts", Changed: true},
			{ID: "src/adapter/handler.ts", Changed: true},
		},
	}

	stackedFiles, steps := BuildStackedSteps(files, internalDeps, depGraph)
	if depGraph.HasCycle {
		t.Errorf("expected no cycle")
	}
	if len(steps) != 4 {
		t.Fatalf("expected 4 steps, got %d", len(steps))
	}

	byPath := make(map[string]model.FileReport)
	for _, f := range stackedFiles {
		byPath[f.Path] = f
	}

	assertStep := func(path string, want int) {
		t.Helper()
		if got := byPath[path].StackStep; got != want {
			t.Errorf("%s: expected Step %d, got Step %d", path, want, got)
		}
	}

	assertStep("src/adapter/types.ts", 1)
	assertStep("package.json", 1)
	assertStep("src/adapter/http.ts", 2)
	assertStep("src/adapter/conninfo.ts", 2)
	assertStep("src/adapter/handler.ts", 3)
	assertStep("src/adapter/index.ts", 3)
	assertStep("src/adapter/handler.test.ts", 4)

	// Verify Python __init__.py classifies into Step 3 (entrypoint/barrel)
	pyFiles, _ := BuildStackedSteps([]model.FileReport{
		{Path: "fastapi/__init__.py", BlastScore: 40},
		{Path: "fastapi/problem_details.py", BlastScore: 50},
	}, map[string][]string{
		"fastapi/__init__.py": {"fastapi/problem_details.py"},
	}, nil)
	for _, f := range pyFiles {
		if f.Path == "fastapi/__init__.py" && f.StackStep != 3 {
			t.Errorf("expected fastapi/__init__.py in Step 3, got Step %d", f.StackStep)
		}
	}

	// Topological order check: types.ts < http.ts/conninfo.ts < handler.ts < index.ts
	if byPath["src/adapter/types.ts"].TopoRank >= byPath["src/adapter/handler.ts"].TopoRank {
		t.Errorf("expected types.ts before handler.ts in topo order (%d vs %d)",
			byPath["src/adapter/types.ts"].TopoRank, byPath["src/adapter/handler.ts"].TopoRank)
	}
	if byPath["src/adapter/handler.ts"].TopoRank >= byPath["src/adapter/index.ts"].TopoRank {
		t.Errorf("expected handler.ts before index.ts in topo order (%d vs %d)",
			byPath["src/adapter/handler.ts"].TopoRank, byPath["src/adapter/index.ts"].TopoRank)
	}
}

func TestBuildStackedStepsHandlesCyclesDeterministically(t *testing.T) {
	files := []model.FileReport{
		{Path: "a.ts", BlastScore: 30, ChangedSymbols: []model.Symbol{{Name: "fnA", Kind: model.SymbolFunction}}},
		{Path: "b.ts", BlastScore: 50, ChangedSymbols: []model.Symbol{{Name: "fnB", Kind: model.SymbolFunction}}},
		{Path: "c.ts", BlastScore: 10, ChangedSymbols: []model.Symbol{{Name: "fnC", Kind: model.SymbolFunction}}},
	}
	// a <-> b cycle, c depends on b
	deps := map[string][]string{
		"a.ts": {"b.ts"},
		"b.ts": {"a.ts"},
		"c.ts": {"b.ts"},
	}

	depGraph := &model.DependencyGraph{}
	stacked, steps := BuildStackedSteps(files, deps, depGraph)
	if !depGraph.HasCycle {
		t.Errorf("expected HasCycle=true")
	}
	if len(stacked) != 3 {
		t.Fatalf("expected all 3 files preserved despite cycle, got %d", len(stacked))
	}
	totalInSteps := 0
	for _, s := range steps {
		totalInSteps += len(s.Files)
	}
	if totalInSteps != 3 {
		t.Errorf("expected all 3 files assigned to steps, got %d", totalInSteps)
	}
}
