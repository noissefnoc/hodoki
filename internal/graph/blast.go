package graph

import (
	"context"
	"math"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/noissefnoc/hodoki/internal/config"
	"github.com/noissefnoc/hodoki/internal/lang"
	"github.com/noissefnoc/hodoki/internal/model"
)

// genericSymbolBlacklist prevents Tier-3 fallback matching on overly common names.
var genericSymbolBlacklist = map[string]bool{
	"create": true, "update": true, "delete": true, "remove": true, "insert": true,
	"select": true, "validate": true, "handle": true, "handler": true, "render": true,
	"format": true, "parse": true, "config": true, "default": true, "helper": true,
	"service": true, "client": true, "server": true, "router": true, "logger": true,
	"result": true, "status": true, "response": true, "request": true, "context": true,
	"execute": true, "process": true, "resolve": true, "normalize": true, "convert": true,
	"string": true, "number": true, "boolean": true, "object": true, "options": true,
}

type indexedFile struct {
	path        string
	langID      lang.LanguageID
	packageName string
	isTest      bool
	imports     []lang.ImportRef
	identSet    map[string]bool
	exportedSet map[string]bool
}

type depLink struct {
	file       string
	names      map[string]bool
	wildcard   bool
	isReExport bool
}

type extEdgeKey struct {
	from, to string
}

// BlastResult holds enriched per-file Blast Radius metrics, the visualization graph,
// and changed-file internal dependencies for Phase 3 topological stacking.
type BlastResult struct {
	Files              []model.FileReport
	Graph              model.DependencyGraph
	TotalImpactedFiles int
	// InternalDependsOn maps changedFile -> list of changedFiles it imports (for topological sort).
	InternalDependsOn map[string][]string
}

// AnalyzeBlastRadius scans repository files in parallel, resolves imports, runs 1..max_hops
// reverse-dependency BFS, computes calibrated BlastScores, and builds the dependency graph.
func AnalyzeBlastRadius(
	ctx context.Context,
	cfg config.Config,
	repoFiles []string,
	readFile FileContentFunc,
	changedFiles []model.FileReport,
	changedAnalyses map[string]lang.FileAnalysis,
) BlastResult {
	resolver := NewResolver(repoFiles, readFile)

	changedSet := make(map[string]bool, len(changedFiles))
	for _, f := range changedFiles {
		changedSet[f.Path] = true
	}

	// Build candidate list for parallel light indexing (excluding already-analyzed changed files).
	var toScan []string
	for _, rp := range repoFiles {
		clean := path.Clean(strings.ReplaceAll(rp, "\\", "/"))
		if changedSet[clean] {
			continue
		}
		if cfg.IsExcluded(clean) {
			continue
		}
		if lang.DetectLanguage(clean) == lang.LangUnknown {
			continue
		}
		toScan = append(toScan, clean)
		if len(toScan) >= cfg.Scan.MaxScanFiles {
			break
		}
	}

	index := make(map[string]*indexedFile, len(changedFiles)+len(toScan))
	for _, cf := range changedFiles {
		fa, ok := changedAnalyses[cf.Path]
		if !ok {
			continue
		}
		index[cf.Path] = toIndexedFile(cf.Path, cf.IsTest, fa)
	}

	// Parallel worker pool: each worker owns an isolated Tree-sitter Session.
	if len(toScan) > 0 && readFile != nil {
		workers := cfg.EffectiveWorkers()
		if workers > len(toScan) {
			workers = len(toScan)
		}
		jobs := make(chan string, len(toScan))
		for _, p := range toScan {
			jobs <- p
		}
		close(jobs)

		var mu sync.Mutex
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				session := lang.NewSession()
				defer session.Close()

				for p := range jobs {
					if ctx.Err() != nil {
						return
					}
					src, err := readFile(p)
					if err != nil {
						continue
					}
					fa, err := session.Analyze(p, src, lang.ModeLight)
					if err != nil {
						continue
					}
					idx := toIndexedFile(p, lang.IsTestFile(p), fa)
					mu.Lock()
					index[p] = idx
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	}

	// Build forward & reverse import maps across all indexed files.
	forwardImports := make(map[string][]depLink, len(index))
	reverseImports := make(map[string][]depLink, len(index))

	for fromPath, idx := range index {
		for _, imp := range idx.imports {
			targets := resolver.Resolve(fromPath, idx.langID, imp)
			if len(targets) == 0 {
				continue
			}
			nameSet := make(map[string]bool, len(imp.Names))
			wildcard := false
			for _, nm := range imp.Names {
				if nm == "*" {
					wildcard = true
				} else if nm != "" {
					nameSet[nm] = true
				}
			}
			for _, target := range targets {
				if target == fromPath {
					continue
				}
				forwardImports[fromPath] = append(forwardImports[fromPath], depLink{
					file:       target,
					names:      nameSet,
					wildcard:   wildcard,
					isReExport: imp.IsReExport,
				})
				reverseImports[target] = append(reverseImports[target], depLink{
					file:       fromPath,
					names:      nameSet,
					wildcard:   wildcard,
					isReExport: imp.IsReExport,
				})
			}
		}
	}

	// Record changed-file internal dependencies (`A imports B` -> internalDependsOn[A] contains B).
	internalDependsOn := make(map[string][]string, len(changedFiles))
	internalEdgeSeen := make(map[string]bool)
	var graphEdges []model.GraphEdge

	for _, cf := range changedFiles {
		seenDep := make(map[string]bool)
		cfIdx := index[cf.Path]
		for _, link := range forwardImports[cf.Path] {
			if !changedSet[link.file] || seenDep[link.file] {
				continue
			}
			// For Go multi-file packages, only add an internal edge to files whose exported symbols
			// are actually referenced by cf (prevents connecting every file in a shared Go package).
			if resolver.IsMultiFileGoPackage(link.file) {
				targetIdx := index[link.file]
				if targetIdx != nil && len(targetIdx.exportedSet) > 0 && cfIdx != nil {
					if matchAnyIdent(targetIdx.exportedSet, cfIdx.identSet) == "" {
						continue
					}
				}
			}
			seenDep[link.file] = true
			internalDependsOn[cf.Path] = append(internalDependsOn[cf.Path], link.file)

			// Graph edge flows from dependency (link.file) -> dependent (cf.Path) so impact & read order flow left-to-right.
			edgeKey := link.file + "->" + cf.Path
			if !internalEdgeSeen[edgeKey] {
				internalEdgeSeen[edgeKey] = true
				kind := "import"
				if link.isReExport {
					kind = "reexport"
				}
				graphEdges = append(graphEdges, model.GraphEdge{
					From:     link.file,
					To:       cf.Path,
					Kind:     kind,
					Weight:   1.0,
					Internal: true,
				})
			}
		}
		sort.Strings(internalDependsOn[cf.Path])
	}

	// Per-changed-file Blast Radius BFS (1..max_hops).
	maxHops := cfg.Scan.MaxHops
	if maxHops < 1 {
		maxHops = 3
	}

	enriched := make([]model.FileReport, len(changedFiles))
	copy(enriched, changedFiles)

	globalImpacted := make(map[string]int) // external file -> min hop from any changed file
	extEdges := make(map[extEdgeKey]model.GraphEdge)

	for i := range enriched {
		cf := &enriched[i]
		callers, discoveredEdges := computeFileBlast(cf, index, resolver, reverseImports, changedSet, maxHops)

		score, breakdown := computeCalibratedBlastScore(*cf, callers)
		cf.BlastScore = score
		cf.ScoreBreakdown = breakdown
		cf.TotalCallers = len(callers)

		// Cap stored callers per file to keep HTML/JSON reports lean on hub files (e.g. FastAPI).
		const maxStoredCallers = 30
		if len(callers) > maxStoredCallers {
			cf.Callers = callers[:maxStoredCallers]
		} else {
			cf.Callers = callers
		}

		for _, c := range callers {
			if !changedSet[c.File] {
				if prev, ok := globalImpacted[c.File]; !ok || c.Hop < prev {
					globalImpacted[c.File] = c.Hop
				}
			}
		}
		for _, e := range discoveredEdges {
			k := extEdgeKey{from: e.From, to: e.To}
			if prev, ok := extEdges[k]; !ok || e.Weight > prev.Weight {
				extEdges[k] = e
			}
		}
	}

	// Build visualization DependencyGraph (all changed nodes + top external impacted nodes capped for readability).
	depGraph := buildVisualizationGraph(enriched, globalImpacted, graphEdges, extEdges, 40)

	return BlastResult{
		Files:              enriched,
		Graph:              depGraph,
		TotalImpactedFiles: len(globalImpacted),
		InternalDependsOn:  internalDependsOn,
	}
}

func computeFileBlast(
	cf *model.FileReport,
	index map[string]*indexedFile,
	resolver *Resolver,
	reverseImports map[string][]depLink,
	changedSet map[string]bool,
	maxHops int,
) ([]model.CallerRef, []model.GraphEdge) {
	if cf.IsBinary || cf.IsTest {
		return nil, nil
	}

	changedSyms := make(map[string]bool, len(cf.ChangedSymbols))
	exportedChangedSyms := make(map[string]bool, len(cf.ChangedSymbols))
	var fallbackSyms []string
	for _, s := range cf.ChangedSymbols {
		if s.Kind == model.SymbolRoute || s.Kind == model.SymbolTest {
			continue
		}
		changedSyms[s.Name] = true
		if s.Exported {
			exportedChangedSyms[s.Name] = true
		}
		lower := strings.ToLower(s.Name)
		if s.Exported && len(s.Name) >= 6 && !genericSymbolBlacklist[lower] {
			fallbackSyms = append(fallbackSyms, s.Name)
		}
	}

	// For barrel files (__init__.py, index.ts, etc.) that primarily re-export symbols,
	// collect names introduced on added diff lines so we only match callers referencing those symbols.
	isSelfBarrel := isBarrelFile(cf.Path)
	if isSelfBarrel && len(changedSyms) == 0 {
		if selfIdx := index[cf.Path]; selfIdx != nil {
			addedLines := collectAddedLines(cf.Hunks)
			for _, imp := range selfIdx.imports {
				if len(addedLines) > 0 && !addedLines[imp.Line] {
					continue
				}
				for _, nm := range imp.Names {
					if nm != "" && nm != "*" {
						changedSyms[nm] = true
					}
				}
			}
		}
	}

	type queueItem struct {
		file      string
		hop       int
		weight    float64
		viaSymbol string
		reasons   []string
	}

	visited := map[string]int{cf.Path: 0}
	callerMap := make(map[string]model.CallerRef)
	var queue []queueItem
	var edges []model.GraphEdge

	enqueue := func(from, to string, hop int, weight float64, kind, via string, reasons []string) {
		if to == cf.Path {
			return
		}
		if idx, ok := index[to]; ok && idx.isTest {
			weight *= 0.25
			reasons = append(append([]string(nil), reasons...), "test")
		}
		if prevHop, seen := visited[to]; seen && prevHop <= hop {
			if existing, ok := callerMap[to]; ok && weight > existing.Weight {
				existing.Weight = weight
				if via != "" && existing.ViaSymbol == "" {
					existing.ViaSymbol = via
				}
				callerMap[to] = existing
			}
			return
		}
		visited[to] = hop
		callerMap[to] = model.CallerRef{
			File:      to,
			Hop:       hop,
			Weight:    round2(weight),
			ViaSymbol: via,
			Reasons:   reasons,
		}
		if !changedSet[to] {
			edges = append(edges, model.GraphEdge{
				From:     from,
				To:       to,
				Kind:     kind,
				Weight:   round2(weight),
				Symbol:   via,
				Internal: false,
			})
		}
		if hop < maxHops {
			queue = append(queue, queueItem{file: to, hop: hop, weight: weight, viaSymbol: via, reasons: reasons})
		}
	}

	// Hop 1: Direct importers (Tier 1 & Tier 2)
	// In Go, visibility is compiler-enforced across package boundaries, so external
	// importers can only reference exported symbols (unexported symbols stay same-package).
	isMultiFileGo := cf.Language == string(lang.LangGo) && resolver.IsMultiFileGoPackage(cf.Path)
	importMatchSyms := changedSyms
	if cf.Language == string(lang.LangGo) {
		importMatchSyms = exportedChangedSyms
	}
	selfIdx := index[cf.Path]
	for _, link := range reverseImports[cf.Path] {
		callerIdx := index[link.file]
		matchedSym := matchSymbol(importMatchSyms, link, callerIdx)
		// When the changed file itself is a barrel (e.g. __init__.py / index.ts) with identified
		// changed symbols, require callers to actually reference one of those symbols (or wildcard import)
		// so unrelated consumers of other exports in the barrel are not swept in.
		if isSelfBarrel && len(changedSyms) > 0 && matchedSym == "" && !link.wildcard {
			continue
		}
		// In Go, imports are directory-scoped. When a package directory has multiple .go files,
		// require the importer to reference either a changed symbol or an exported symbol of THIS file
		// so changes in one file (e.g. internal/config/onepassword.go) do not falsely blame callers of sibling files.
		if isMultiFileGo && matchedSym == "" {
			if selfIdx != nil && len(selfIdx.exportedSet) > 0 {
				if callerIdx == nil || matchAnyIdent(selfIdx.exportedSet, callerIdx.identSet) == "" {
					continue
				}
			} else if len(changedSyms) > 0 {
				continue
			}
		}
		switch {
		case matchedSym != "":
			kind := "import"
			w := 1.0
			if link.isReExport {
				kind = "reexport"
				w = 0.85
			}
			enqueue(cf.Path, link.file, 1, w, kind, matchedSym, []string{kind + ":" + matchedSym})
		case link.isReExport:
			enqueue(cf.Path, link.file, 1, 0.7, "reexport", "", []string{"reexport"})
		default:
			enqueue(cf.Path, link.file, 1, 0.6, "import", "", []string{"import"})
		}
	}

	// Hop 1 (Go): Same-package sibling files referencing changed symbols
	if cf.Language == string(lang.LangGo) {
		for _, sib := range resolver.SameGoPackageFiles(cf.Path) {
			sibIdx := index[sib]
			if sibIdx == nil {
				continue
			}
			if sym := matchAnyIdent(changedSyms, sibIdx.identSet); sym != "" {
				enqueue(cf.Path, sib, 1, 0.6, "package", sym, []string{"same-package:" + sym})
			}
		}
	}

	// Tier 3 low-weight fallback ONLY when zero import/package callers were found
	if len(callerMap) == 0 && len(fallbackSyms) > 0 {
		sort.Strings(fallbackSyms)
		fallbackCount := 0
		candPaths := make([]string, 0, len(index))
		for p := range index {
			candPaths = append(candPaths, p)
		}
		sort.Strings(candPaths)

		for _, p := range candPaths {
			if p == cf.Path || fallbackCount >= 5 {
				continue
			}
			cand := index[p]
			if cand == nil || cand.isTest || string(cand.langID) != cf.Language {
				continue
			}
			for _, sym := range fallbackSyms {
				if cand.identSet[sym] {
					enqueue(cf.Path, p, 1, 0.15, "fallback", sym, []string{"fallback-name:" + sym})
					fallbackCount++
					break
				}
			}
		}
	}

	// Hop 2..maxHops BFS expansion along reverse imports
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		nextHop := cur.hop + 1
		if nextHop > maxHops {
			continue
		}
		curIsBarrel := isBarrelFile(cur.file)
		curIsMultiGo := resolver.IsMultiFileGoPackage(cur.file)
		curIdx := index[cur.file]
		for _, link := range reverseImports[cur.file] {
			via := cur.viaSymbol
			callerIdx := index[link.file]
			if curIsBarrel {
				// Crossing a barrel (__init__.py / index.ts) must match the propagated symbol
				// (or changed symbols / wildcard) to avoid fanning out to every unrelated user of the package.
				if via != "" {
					if !link.wildcard && !link.names[via] && (callerIdx == nil || !callerIdx.identSet[via]) {
						continue
					}
				} else if len(changedSyms) > 0 {
					matched := matchSymbol(changedSyms, link, callerIdx)
					if !link.wildcard && matched == "" {
						continue
					}
					via = matched
				}
			} else if curIsMultiGo && curIdx != nil && len(curIdx.exportedSet) > 0 {
				// Crossing a multi-file Go package (e.g. api/http_client.go) requires the caller
				// to reference at least one exported symbol defined in cur.file.
				if callerIdx == nil {
					continue
				}
				matched := matchAnyIdent(curIdx.exportedSet, callerIdx.identSet)
				if matched == "" {
					continue
				}
				via = matched
			}
			nextWeight := cur.weight * 0.6
			if link.isReExport {
				nextWeight = cur.weight * 0.8
			}
			kind := "import"
			if link.isReExport {
				kind = "reexport"
			}
			enqueue(cur.file, link.file, nextHop, nextWeight, kind, via, []string{kind})
		}
	}

	callers := make([]model.CallerRef, 0, len(callerMap))
	for _, c := range callerMap {
		callers = append(callers, c)
	}
	sort.Slice(callers, func(i, j int) bool {
		if callers[i].Hop != callers[j].Hop {
			return callers[i].Hop < callers[j].Hop
		}
		if callers[i].Weight != callers[j].Weight {
			return callers[i].Weight > callers[j].Weight
		}
		return callers[i].File < callers[j].File
	})

	return callers, edges
}

// computeCalibratedBlastScore balances caller blast impact (primary) with capped local risk factors.
func computeCalibratedBlastScore(cf model.FileReport, callers []model.CallerRef) (int, model.ScoreBreakdown) {
	changedLines := cf.AddedCount + cf.DeletedCount
	sizeScore := 0
	if changedLines > 0 {
		sizeScore = int(math.Min(15, math.Log2(float64(changedLines)+1)*2.0))
	}

	// Test files are not called by production code and do not expose API surfaces.
	if cf.IsTest {
		return sizeScore, model.ScoreBreakdown{
			SizeScore:      sizeScore,
			CriticalFactor: 1.0,
		}
	}

	hop1W, hop2W, hop3W := 0.0, 0.0, 0.0
	for _, c := range callers {
		switch c.Hop {
		case 1:
			hop1W += c.Weight
		case 2:
			hop2W += c.Weight
		default:
			hop3W += c.Weight
		}
	}
	callerScore := int(math.Round(hop1W*12.0 + hop2W*5.0 + hop3W*2.0))
	if callerScore > 60 {
		callerScore = 60
	}

	exportedCount := 0
	routeCount := 0
	for _, s := range cf.ChangedSymbols {
		if s.Exported {
			exportedCount++
		}
		if s.Kind == model.SymbolRoute {
			routeCount++
		}
	}

	exportScore := exportedCount * 4
	if exportScore > 20 {
		exportScore = 20
	}
	routeScore := routeCount * 10
	if routeScore > 25 {
		routeScore = 25
	}

	factor := 1.0
	if cf.IsCriticalPath {
		factor = 1.5
	}

	total := int(math.Round(float64(callerScore+exportScore+routeScore+sizeScore) * factor))
	if total > 100 {
		total = 100
	}

	return total, model.ScoreBreakdown{
		CallerScore:    callerScore,
		ExportScore:    exportScore,
		RouteScore:     routeScore,
		SizeScore:      sizeScore,
		CriticalFactor: factor,
	}
}

func buildVisualizationGraph(
	changed []model.FileReport,
	globalImpacted map[string]int,
	internalEdges []model.GraphEdge,
	extEdges map[extEdgeKey]model.GraphEdge,
	maxExternalNodes int,
) model.DependencyGraph {
	nodes := make([]model.GraphNode, 0, len(changed)+len(globalImpacted))
	included := make(map[string]bool, len(changed)+maxExternalNodes)

	for _, f := range changed {
		included[f.Path] = true
		nodes = append(nodes, model.GraphNode{
			ID:         f.Path,
			Label:      path.Base(f.Path),
			Changed:    true,
			Hop:        0,
			BlastScore: f.BlastScore,
			SlopCount:  len(f.Findings),
			StackStep:  f.StackStep,
		})
	}

	type extCandidate struct {
		path string
		hop  int
	}
	cands := make([]extCandidate, 0, len(globalImpacted))
	for p, h := range globalImpacted {
		cands = append(cands, extCandidate{path: p, hop: h})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].hop != cands[j].hop {
			return cands[i].hop < cands[j].hop
		}
		return cands[i].path < cands[j].path
	})
	if len(cands) > maxExternalNodes {
		cands = cands[:maxExternalNodes]
	}
	for _, c := range cands {
		included[c.path] = true
		nodes = append(nodes, model.GraphNode{
			ID:      c.path,
			Label:   path.Base(c.path),
			Changed: false,
			Hop:     c.hop,
		})
	}

	edges := append([]model.GraphEdge(nil), internalEdges...)
	extList := make([]model.GraphEdge, 0, len(extEdges))
	for _, e := range extEdges {
		if included[e.From] && included[e.To] {
			extList = append(extList, e)
		}
	}
	sort.Slice(extList, func(i, j int) bool {
		if extList[i].From != extList[j].From {
			return extList[i].From < extList[j].From
		}
		return extList[i].To < extList[j].To
	})
	edges = append(edges, extList...)

	return model.DependencyGraph{
		Nodes: nodes,
		Edges: edges,
	}
}

func toIndexedFile(filePath string, isTest bool, fa lang.FileAnalysis) *indexedFile {
	identSet := make(map[string]bool, len(fa.Identifiers))
	for _, id := range fa.Identifiers {
		identSet[id.Name] = true
	}
	exportedSet := make(map[string]bool, len(fa.ExportedNames))
	for _, name := range fa.ExportedNames {
		exportedSet[name] = true
	}
	return &indexedFile{
		path:        filePath,
		langID:      fa.Language,
		packageName: fa.PackageName,
		isTest:      isTest,
		imports:     fa.Imports,
		identSet:    identSet,
		exportedSet: exportedSet,
	}
}

func matchSymbol(changedSyms map[string]bool, link depLink, callerIdx *indexedFile) string {
	if len(changedSyms) == 0 {
		return ""
	}
	// Deterministic sorted check
	syms := make([]string, 0, len(changedSyms))
	for s := range changedSyms {
		syms = append(syms, s)
	}
	sort.Strings(syms)

	for _, sym := range syms {
		if link.names[sym] {
			return sym
		}
	}
	if callerIdx != nil {
		for _, sym := range syms {
			if callerIdx.identSet[sym] {
				return sym
			}
		}
	}
	return ""
}

func matchAnyIdent(changedSyms, identSet map[string]bool) string {
	syms := make([]string, 0, len(changedSyms))
	for s := range changedSyms {
		syms = append(syms, s)
	}
	sort.Strings(syms)
	for _, s := range syms {
		if identSet[s] {
			return s
		}
	}
	return ""
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func isBarrelFile(filePath string) bool {
	base := strings.ToLower(path.Base(filePath))
	switch base {
	case "__init__.py", "index.ts", "index.tsx", "index.js", "index.jsx", "index.mts", "index.mjs", "index.cjs", "index.cts":
		return true
	default:
		return false
	}
}

func collectAddedLines(hunks []model.DiffHunk) map[int]bool {
	out := make(map[int]bool)
	for _, h := range hunks {
		for _, l := range h.Lines {
			if l.Kind == model.LineAdded && l.NewLine > 0 {
				out[l.NewLine] = true
			}
		}
	}
	return out
}
