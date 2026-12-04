package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/noissefnoc/hodoki/internal/config"
	"github.com/noissefnoc/hodoki/internal/git"
	"github.com/noissefnoc/hodoki/internal/graph"
	"github.com/noissefnoc/hodoki/internal/lang"
	"github.com/noissefnoc/hodoki/internal/model"
	"github.com/noissefnoc/hodoki/internal/render"
	"github.com/noissefnoc/hodoki/internal/slop"
)

var appVersion = "0.1.0"

func main() {
	ctx := context.Background()
	os.Exit(Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

type cliFlags struct {
	base       string
	head       string
	staged     bool
	cached     bool
	format     string
	outPath    string
	openHTML   bool
	stackView  bool
	configPath string
	noGraph    bool
	showVer    bool
	repoDir    string
}

// Run executes the hodoki CLI with injectable I/O for clean unit testing.
func Run(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer) int {
	var opts cliFlags
	fs := flag.NewFlagSet("hodoki", flag.ContinueOnError)
	fs.SetOutput(stderr)

	fs.StringVar(&opts.base, "base", "", "Base branch or commit ref (e.g. main, origin/main)")
	fs.StringVar(&opts.head, "head", "", "Head branch or commit ref (default: HEAD)")
	fs.BoolVar(&opts.staged, "staged", false, "Analyze staged (--cached) changes only")
	fs.BoolVar(&opts.cached, "cached", false, "Alias for --staged")
	fs.StringVar(&opts.format, "format", "", "Output format: cli, md, json, html (default: cli, or html with --open)")
	fs.StringVar(&opts.outPath, "out", "", "Write output report to file path")
	fs.BoolVar(&opts.openHTML, "open", false, "Generate offline HTML report and open in browser")
	fs.BoolVar(&opts.stackView, "stack", false, "Default to pseudo-stacked review order (Step 1-4)")
	fs.StringVar(&opts.configPath, "config", "", "Path to .hodoki.toml config file")
	fs.BoolVar(&opts.noGraph, "no-graph", false, "Skip repository-wide Blast Radius scan")
	fs.BoolVar(&opts.showVer, "version", false, "Print hodoki version and exit")
	fs.BoolVar(&opts.showVer, "v", false, "Print hodoki version and exit (shorthand)")
	fs.StringVar(&opts.repoDir, "C", "", "Run as if hodoki was started in <dir>")

	fs.Usage = func() {
		fmt.Fprintf(stderr, "hodoki %s — Local PR review untangler (Go x Tree-sitter)\n\n", appVersion)
		fmt.Fprintf(stderr, "Usage:\n  hodoki [flags] [git-diff-range]\n\nExamples:\n")
		fmt.Fprintf(stderr, "  hodoki\n")
		fmt.Fprintf(stderr, "  hodoki --base main --open\n")
		fmt.Fprintf(stderr, "  hodoki --base main --head feat/big-pr --stack --open\n")
		fmt.Fprintf(stderr, "  hodoki --staged --open\n")
		fmt.Fprintf(stderr, "  hodoki HEAD~3..HEAD --format md\n\nFlags:\n")
		fs.PrintDefaults()
	}

	positional, err := parseFlagSet(fs, args)
	if err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	if opts.showVer {
		fmt.Fprintf(stdout, "hodoki %s\n", appVersion)
		return 0
	}

	if len(positional) > 1 {
		fmt.Fprintf(stderr, "Error: expected at most 1 positional git diff range argument, got %d.\n", len(positional))
		return 2
	}

	format := strings.ToLower(strings.TrimSpace(opts.format))
	if format == "" {
		if opts.openHTML {
			format = "html"
		} else {
			format = "cli"
		}
	}
	switch format {
	case "cli", "md", "markdown", "json", "html":
	default:
		fmt.Fprintf(stderr, "Error: unsupported --format %q (expected one of: cli, md, json, html).\n", format)
		return 2
	}

	repo, err := git.Open(ctx, opts.repoDir)
	if err != nil {
		printFriendlyError(stderr, err)
		return 1
	}

	cfg, err := config.Load(repo.Root, opts.configPath)
	if err != nil {
		fmt.Fprintf(stderr, "Error: failed to load configuration: %v\n", err)
		return 1
	}

	diffOpts := git.DiffOptions{
		Base:   opts.base,
		Head:   opts.head,
		Staged: opts.staged || opts.cached,
	}
	if len(positional) == 1 {
		diffOpts.Range = positional[0]
	}

	spec, err := repo.ResolveDiffSpec(ctx, diffOpts)
	if err != nil {
		printFriendlyError(stderr, err)
		return 1
	}

	diffFiles, fingerprint, err := repo.Diff(ctx, spec)
	if err != nil {
		printFriendlyError(stderr, err)
		return 1
	}

	// Filter excluded paths via .hodoki.toml
	filteredDiffs := make([]model.DiffFile, 0, len(diffFiles))
	for _, df := range diffFiles {
		if cfg.IsExcluded(df.Path) {
			continue
		}
		filteredDiffs = append(filteredDiffs, df)
	}

	// When there are no analyzable changes, guide the user clearly instead of opening an empty report
	// (unless machine-readable JSON or explicit --out file was requested).
	if len(filteredDiffs) == 0 && format != "json" && opts.outPath == "" {
		printEmptyDiffGuidance(stdout, spec, diffOpts, len(diffFiles))
		return 0
	}

	report := buildReport(ctx, repo, spec, cfg, filteredDiffs, fingerprint, opts)

	return emitReport(report, format, opts, stdout, stderr)
}

func printFriendlyError(w io.Writer, err error) {
	if errors.Is(err, git.ErrNotGitRepo) {
		fmt.Fprintln(w, "Error: current directory is not a Git repository.")
		fmt.Fprintln(w, "hodoki analyzes diffs inside a Git repository.")
		fmt.Fprintln(w, "Move into a Git repository and try again, or pass `-C <repo-dir>` to target one.")
		return
	}

	var refErr *git.RefError
	if errors.As(err, &refErr) {
		fmt.Fprintf(w, "Error: Git reference %q was not found.\n", refErr.Ref)
		fmt.Fprintln(w, "Check your local branch or commit name, or run `git fetch` and retry with e.g. `--base origin/main`.")
		return
	}

	fmt.Fprintf(w, "Error: %v\n", err)
}

func printEmptyDiffGuidance(w io.Writer, spec git.DiffSpec, opts git.DiffOptions, rawCount int) {
	if rawCount > 0 {
		fmt.Fprintf(w, "All %d changed file(s) matched exclude patterns (.hodoki.toml or defaults); nothing to analyze.\n", rawCount)
		return
	}
	switch {
	case opts.Staged:
		fmt.Fprintln(w, "No staged changes found.")
		fmt.Fprintln(w, "Hint: stage changes with `git add` and retry, or run `hodoki --base main --open` to review a branch diff.")
	case opts.Base != "" || opts.Range != "":
		fmt.Fprintf(w, "No diff found for %q.\n", spec.Label)
		fmt.Fprintln(w, "Hint: base and head may point to the same commit. Try a different `--base` / `--head`, or run `hodoki` with no flags to inspect uncommitted changes.")
	default:
		fmt.Fprintf(w, "No changes found to review (target: %s).\n", spec.Label)
		fmt.Fprintln(w, "Hint: working tree has no uncommitted changes and has no diff against the default branch. Specify a base branch with `hodoki --base <branch> --open`.")
	}
}

func buildReport(
	ctx context.Context,
	repo *git.Repo,
	spec git.DiffSpec,
	cfg config.Config,
	diffs []model.DiffFile,
	fingerprint string,
	opts cliFlags,
) model.Report {
	session := lang.NewSession()
	defer session.Close()

	slopInputs := make([]slop.FileInput, 0, len(diffs))
	analyses := make(map[string]lang.FileAnalysis, len(diffs))

	for _, df := range diffs {
		isTest := lang.IsTestFile(df.Path)
		in := slop.FileInput{
			Diff:   df,
			IsTest: isTest,
		}
		if df.IsBinary && df.Status != model.StatusDeleted {
			if header, size, err := repo.ReadFileHead(ctx, spec, df.Path, 16); err == nil {
				in.BinaryHeader = header
				in.BinarySize = size
			}
		} else if !df.IsBinary && df.Status != model.StatusDeleted && lang.DetectLanguage(df.Path) != lang.LangUnknown {
			if src, err := repo.ReadFile(ctx, spec, df.Path); err == nil {
				if fa, err := session.Analyze(df.Path, src, lang.ModeFull); err == nil {
					analyses[df.Path] = fa
					in.ASTFindings = fa.ASTFindings
				}
			}
		}
		slopInputs = append(slopInputs, in)
	}

	slopRes := slop.Analyze(cfg, slopInputs)

	files := make([]model.FileReport, 0, len(diffs))
	totalAdded := 0
	totalDeleted := 0
	totalChangedSymbols := 0

	for _, df := range diffs {
		totalAdded += df.AddedCount
		totalDeleted += df.DeletedCount

		fa := analyses[df.Path]
		changedSyms := lang.MarkChangedSymbols(fa.Symbols, df.AddedLines, df.DeletedLines, df.Hunks)
		totalChangedSymbols += len(changedSyms)

		isCrit := slopRes.CriticalFiles[df.Path]
		isTest := lang.IsTestFile(df.Path)
		score, breakdown := computeBaseRiskScore(df, changedSyms, isCrit, isTest)

		files = append(files, model.FileReport{
			Path:           df.Path,
			OldPath:        df.OldPath,
			Language:       string(fa.Language),
			Status:         df.Status,
			IsBinary:       df.IsBinary,
			IsTest:         isTest,
			IsCriticalPath: isCrit,
			AddedCount:     df.AddedCount,
			DeletedCount:   df.DeletedCount,
			Symbols:        fa.Symbols,
			ChangedSymbols: changedSyms,
			Findings:       slopRes.FileFindings[df.Path],
			SlopScore:      slopRes.FileSlopScores[df.Path],
			BlastScore:     score,
			ScoreBreakdown: breakdown,
			Hunks:          df.Hunks,
		})
	}

	var depGraph model.DependencyGraph
	var internalDeps map[string][]string
	impactedFiles := 0
	if !opts.noGraph && len(files) > 0 {
		if repoFiles, err := repo.ListFiles(ctx, spec); err == nil && len(repoFiles) > 0 {
			blastRes := graph.AnalyzeBlastRadius(
				ctx,
				cfg,
				repoFiles,
				func(relPath string) ([]byte, error) {
					return repo.ReadFile(ctx, spec, relPath)
				},
				files,
				analyses,
			)
			files = blastRes.Files
			depGraph = blastRes.Graph
			impactedFiles = blastRes.TotalImpactedFiles
			internalDeps = blastRes.InternalDependsOn
		}
	}

	// Build pseudo-stacked review steps (Step 1..4) via topological sort.
	files, steps := graph.BuildStackedSteps(files, internalDeps, &depGraph)

	sort.SliceStable(files, func(i, j int) bool {
		if files[i].BlastScore != files[j].BlastScore {
			return files[i].BlastScore > files[j].BlastScore
		}
		if files[i].SlopScore != files[j].SlopScore {
			return files[i].SlopScore > files[j].SlopScore
		}
		return files[i].Path < files[j].Path
	})

	maxBlast := 0
	for _, f := range files {
		if f.BlastScore > maxBlast {
			maxBlast = f.BlastScore
		}
	}

	summary := model.ReportSummary{
		FilesChanged:   len(files),
		TotalAdded:     totalAdded,
		TotalDeleted:   totalDeleted,
		BlastScore:     maxBlast,
		SlopScore:      slopRes.TotalSlopScore,
		FindingCount:   len(slopRes.AllFindings),
		ImpactedFiles:  impactedFiles,
		ChangedSymbols: totalChangedSymbols,
	}
	for _, f := range slopRes.AllFindings {
		switch f.Severity {
		case model.SeverityCritical:
			summary.CriticalCount++
		case model.SeverityHigh:
			summary.HighCount++
		case model.SeverityMedium:
			summary.MediumCount++
		case model.SeverityLow:
			summary.LowCount++
		}
	}

	defaultView := "risk"
	if opts.stackView {
		defaultView = "stack"
	}

	return model.Report{
		Version:         appVersion,
		GeneratedAt:     time.Now().UTC(),
		RepoName:        repo.Name(),
		DiffLabel:       spec.Label,
		DiffFingerprint: fingerprint,
		DefaultView:     defaultView,
		Summary:         summary,
		Files:           files,
		Findings:        slopRes.AllFindings,
		Graph:           depGraph,
		Steps:           steps,
	}
}

// computeBaseRiskScore calculates capped local risk factors when --no-graph is enabled.
func computeBaseRiskScore(df model.DiffFile, changed []model.Symbol, isCritical, isTest bool) (int, model.ScoreBreakdown) {
	changedLines := df.AddedCount + df.DeletedCount
	sizeScore := 0
	if changedLines > 0 {
		sizeScore = int(math.Min(15, math.Log2(float64(changedLines)+1)*2.0))
	}
	if isTest {
		return sizeScore, model.ScoreBreakdown{SizeScore: sizeScore, CriticalFactor: 1.0}
	}

	exportedCount := 0
	routeCount := 0
	for _, s := range changed {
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
	if isCritical {
		factor = 1.5
	}

	raw := int(math.Round(float64(exportScore+routeScore+sizeScore) * factor))
	if raw > 100 {
		raw = 100
	}

	return raw, model.ScoreBreakdown{
		ExportScore:    exportScore,
		RouteScore:     routeScore,
		SizeScore:      sizeScore,
		CriticalFactor: factor,
	}
}

func emitReport(rep model.Report, format string, opts cliFlags, stdout, stderr io.Writer) int {
	if format == "html" {
		if opts.outPath != "" {
			if err := render.WriteHTMLFile(opts.outPath, rep); err != nil {
				fmt.Fprintf(stderr, "Error: failed to write HTML report: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "HTML report written to %s\n", opts.outPath)
			if opts.openHTML {
				if err := render.OpenInBrowser(opts.outPath); err != nil {
					fmt.Fprintf(stderr, "Warning: failed to open browser: %v\n", err)
				}
			}
			return 0
		}

		if opts.openHTML {
			path, err := render.WriteTempHTML(rep)
			if err != nil {
				fmt.Fprintf(stderr, "Error: failed to write temporary HTML report: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "Opened HTML report: %s\n", path)
			if err := render.OpenInBrowser(path); err != nil {
				fmt.Fprintf(stderr, "Warning: failed to open browser: %v\n", err)
			}
			return 0
		}

		if err := render.RenderHTML(stdout, rep); err != nil {
			fmt.Fprintf(stderr, "Error: failed to render HTML report: %v\n", err)
			return 1
		}
		return 0
	}

	var outWriter io.Writer = stdout
	if opts.outPath != "" {
		f, err := os.Create(opts.outPath)
		if err != nil {
			fmt.Fprintf(stderr, "Error: cannot create output file %s: %v\n", opts.outPath, err)
			return 1
		}
		defer f.Close()
		outWriter = f
	}

	var err error
	switch format {
	case "json":
		err = render.RenderJSON(outWriter, rep)
	case "md", "markdown":
		err = render.RenderMarkdown(outWriter, rep)
	default:
		err = render.RenderCLI(outWriter, rep, render.ShouldUseColor(outWriter))
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: failed to render %s output: %v\n", format, err)
		return 1
	}
	return 0
}

// parseFlagSet supports interleaved positional args and flags (e.g., `hodoki HEAD~3..HEAD --open`).
func parseFlagSet(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) > 0 {
			if args[0] == "--" {
				positional = append(positional, args[1:]...)
				break
			}
			positional = append(positional, args[0])
			args = args[1:]
		}
	}
	return positional, nil
}
