package graph

import (
	"path"
	"sort"
	"strings"

	"github.com/noissefnoc/hodoki/internal/model"
)

type stepMeta struct {
	step        int
	title       string
	description string
}

var stackStepDefs = []stepMeta{
	{
		step:        1,
		title:       "Foundation, Types & Config",
		description: "Schemas, interfaces, types, manifests, and shared contracts.",
	},
	{
		step:        2,
		title:       "Core Logic & Modules",
		description: "Underlying domain logic and internal modules depended upon by upper layers.",
	},
	{
		step:        3,
		title:       "Entrypoints, Routes & Integrations",
		description: "API routes, handlers, UI components, barrel exports, and top-level callers.",
	},
	{
		step:        4,
		title:       "Tests",
		description: "Unit and integration tests validating the behavior.",
	},
}

// BuildStackedSteps topologically orders changed files using internal dependencies
// and classifies them into logical review layers (Step 1..4).
func BuildStackedSteps(
	files []model.FileReport,
	internalDependsOn map[string][]string,
	depGraph *model.DependencyGraph,
) ([]model.FileReport, []model.StackStep) {
	if len(files) == 0 {
		return files, nil
	}

	out := make([]model.FileReport, len(files))
	copy(out, files)

	fileIdx := make(map[string]int, len(out))
	for i := range out {
		fileIdx[out[i].Path] = i
	}

	// Build DAG edges: if A depends on B (`B` in internalDependsOn[A]), B must be read before A (B -> A).
	inDegree := make(map[string]int, len(out))
	dependents := make(map[string][]string, len(out))
	prodDependsOnCount := make(map[string]int, len(out))
	prodDependedByCount := make(map[string]int, len(out))

	for _, f := range out {
		inDegree[f.Path] = 0
	}

	for aPath, deps := range internalDependsOn {
		ai, okA := fileIdx[aPath]
		if !okA {
			continue
		}
		seen := make(map[string]bool)
		for _, bPath := range deps {
			bi, okB := fileIdx[bPath]
			if !okB || aPath == bPath || seen[bPath] {
				continue
			}
			seen[bPath] = true
			dependents[bPath] = append(dependents[bPath], aPath)
			inDegree[aPath]++

			if !out[ai].IsTest && !out[bi].IsTest {
				prodDependsOnCount[aPath]++
				prodDependedByCount[bPath]++
			}
		}
	}

	// Kahn's topological sort with deterministic tie-breaking (higher BlastScore first, then path asc).
	topoOrder := make([]string, 0, len(out))
	visited := make(map[string]bool, len(out))
	hasCycle := false

	pickReady := func() []string {
		var ready []string
		for _, f := range out {
			if !visited[f.Path] && inDegree[f.Path] == 0 {
				ready = append(ready, f.Path)
			}
		}
		sort.Slice(ready, func(i, j int) bool {
			fi := out[fileIdx[ready[i]]]
			fj := out[fileIdx[ready[j]]]
			if fi.BlastScore != fj.BlastScore {
				return fi.BlastScore > fj.BlastScore
			}
			return fi.Path < fj.Path
		})
		return ready
	}

	for len(topoOrder) < len(out) {
		ready := pickReady()
		if len(ready) == 0 {
			// Cycle detected: break deterministically by smallest remaining inDegree, then highest BlastScore.
			hasCycle = true
			var remaining []string
			for _, f := range out {
				if !visited[f.Path] {
					remaining = append(remaining, f.Path)
				}
			}
			sort.Slice(remaining, func(i, j int) bool {
				di, dj := inDegree[remaining[i]], inDegree[remaining[j]]
				if di != dj {
					return di < dj
				}
				fi, fj := out[fileIdx[remaining[i]]], out[fileIdx[remaining[j]]]
				if fi.BlastScore != fj.BlastScore {
					return fi.BlastScore > fj.BlastScore
				}
				return fi.Path < fj.Path
			})
			ready = []string{remaining[0]}
		}

		cur := ready[0]
		visited[cur] = true
		topoOrder = append(topoOrder, cur)
		for _, dep := range dependents[cur] {
			if !visited[dep] && inDegree[dep] > 0 {
				inDegree[dep]--
			}
		}
	}

	rankMap := make(map[string]int, len(topoOrder))
	for i, p := range topoOrder {
		rankMap[p] = i + 1
	}

	// Classify each file into Step 1..4.
	stepBuckets := make(map[int][]string, 4)
	stepLabelMap := make(map[int]string, 4)
	for _, d := range stackStepDefs {
		stepLabelMap[d.step] = d.title
	}

	for i := range out {
		f := &out[i]
		f.TopoRank = rankMap[f.Path]
		step := classifyStackStep(*f, prodDependsOnCount[f.Path], prodDependedByCount[f.Path])
		f.StackStep = step
		f.StackStepLabel = stepLabelMap[step]
		stepBuckets[step] = append(stepBuckets[step], f.Path)
	}

	// Sort files inside each step by TopoRank asc, BlastScore desc, Path asc.
	steps := make([]model.StackStep, 0, len(stackStepDefs))
	for _, def := range stackStepDefs {
		bucket := stepBuckets[def.step]
		sort.Slice(bucket, func(i, j int) bool {
			fi := out[fileIdx[bucket[i]]]
			fj := out[fileIdx[bucket[j]]]
			if fi.TopoRank != fj.TopoRank {
				return fi.TopoRank < fj.TopoRank
			}
			if fi.BlastScore != fj.BlastScore {
				return fi.BlastScore > fj.BlastScore
			}
			return fi.Path < fj.Path
		})
		steps = append(steps, model.StackStep{
			Step:        def.step,
			Title:       def.title,
			Description: def.description,
			Files:       bucket,
		})
	}

	// Annotate graph nodes with StackStep & cycle status.
	if depGraph != nil {
		depGraph.HasCycle = hasCycle
		for i := range depGraph.Nodes {
			if idx, ok := fileIdx[depGraph.Nodes[i].ID]; ok {
				depGraph.Nodes[i].StackStep = out[idx].StackStep
			}
		}
	}

	return out, steps
}

func classifyStackStep(f model.FileReport, prodDeps, prodDependedBy int) int {
	// Step 4: Tests always come last.
	if f.IsTest {
		return 4
	}

	// Step 1: Config, manifests, schemas, migrations, or pure type/interface/enum files.
	if isFoundationOrConfigFile(f.Path) || isPureContractFile(f) {
		return 1
	}

	// Step 3: Entrypoints, routes, UI components, barrel index files, or top-level integrators.
	if hasRouteSymbol(f) || isUIOrEntrypointFile(f.Path) {
		return 3
	}
	if prodDeps > 0 && prodDependedBy == 0 {
		return 3
	}

	// Step 2: Core logic and lower-level modules.
	return 2
}

func isFoundationOrConfigFile(filePath string) bool {
	lower := strings.ToLower(filePath)
	base := path.Base(lower)
	ext := path.Ext(lower)

	switch base {
	case "package.json", "jsr.json", "tsconfig.json", "jsconfig.json",
		"go.mod", "go.sum", "pyproject.toml", "setup.py", "setup.cfg",
		"requirements.txt", "makefile", "dockerfile", ".hodoki.toml":
		return true
	}

	switch ext {
	case ".sql", ".prisma", ".proto", ".graphql", ".gql",
		".toml", ".yaml", ".yml", ".json", ".ini", ".cfg", ".env", ".tf":
		return true
	}

	if strings.Contains(lower, "migration") || strings.Contains(lower, ".github/workflows/") {
		return true
	}

	stem := strings.TrimSuffix(base, ext)
	switch stem {
	case "types", "type", "schema", "schemas", "models", "model", "constants", "consts", "config":
		return true
	}
	return strings.HasSuffix(stem, ".d") // TypeScript .d.ts declaration files
}

func isPureContractFile(f model.FileReport) bool {
	syms := f.ChangedSymbols
	if len(syms) == 0 {
		syms = f.Symbols
	}
	if len(syms) == 0 {
		return false
	}
	for _, s := range syms {
		switch s.Kind {
		case model.SymbolInterface, model.SymbolType, model.SymbolEnum:
		default:
			return false
		}
	}
	return true
}

func hasRouteSymbol(f model.FileReport) bool {
	for _, s := range f.ChangedSymbols {
		if s.Kind == model.SymbolRoute {
			return true
		}
	}
	for _, s := range f.Symbols {
		if s.Kind == model.SymbolRoute {
			return true
		}
	}
	return false
}

func isUIOrEntrypointFile(filePath string) bool {
	lower := strings.ToLower(filePath)
	base := path.Base(lower)
	ext := path.Ext(lower)

	if ext == ".tsx" || ext == ".jsx" {
		return true
	}
	if strings.HasPrefix(lower, "cmd/") || strings.Contains(lower, "/cmd/") {
		return true
	}

	stem := strings.TrimSuffix(base, ext)
	switch stem {
	case "index", "__init__", "main", "app", "server", "cli", "handler", "handlers", "router", "routes", "endpoint", "endpoints":
		return true
	}
	return false
}
