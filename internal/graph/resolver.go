package graph

import (
	"encoding/json"
	"path"
	"sort"
	"strings"

	"github.com/noissefnoc/hodoki/internal/lang"
)

// FileContentFunc loads repository file contents on demand (e.g., tsconfig.json, go.mod).
type FileContentFunc func(relPath string) ([]byte, error)

type tsPathRule struct {
	prefix  string
	suffix  string
	hasStar bool
	targets []string
}

// Resolver maps language-specific import references to repo-relative slash file paths.
type Resolver struct {
	repoFiles  map[string]bool
	goDirFiles map[string][]string // dir -> sorted non-test .go files
	goModPath  string
	tsBaseURL  string
	tsPaths    []tsPathRule
}

// NewResolver builds an indexed import resolver for a repository snapshot.
func NewResolver(files []string, readFile FileContentFunc) *Resolver {
	r := &Resolver{
		repoFiles:  make(map[string]bool, len(files)),
		goDirFiles: make(map[string][]string),
	}

	for _, f := range files {
		clean := path.Clean(strings.ReplaceAll(f, "\\", "/"))
		r.repoFiles[clean] = true
		if strings.HasSuffix(clean, ".go") && !strings.HasSuffix(clean, "_test.go") {
			dir := path.Dir(clean)
			r.goDirFiles[dir] = append(r.goDirFiles[dir], clean)
		}
	}
	for dir := range r.goDirFiles {
		sort.Strings(r.goDirFiles[dir])
	}

	if readFile != nil {
		r.loadGoMod(readFile)
		r.loadTSConfig(readFile)
	}
	return r
}

// Resolve returns all repo-relative target file paths referenced by imp from fromFile.
func (r *Resolver) Resolve(fromFile string, langID lang.LanguageID, imp lang.ImportRef) []string {
	switch langID {
	case lang.LangTypeScript, lang.LangTSX, lang.LangJavaScript:
		return r.resolveJS(fromFile, imp.Source)
	case lang.LangPython:
		return r.resolvePython(fromFile, imp)
	case lang.LangGo:
		return r.resolveGo(imp.Source)
	default:
		return nil
	}
}

// SameGoPackageFiles returns sibling .go files in the same directory as filePath.
func (r *Resolver) SameGoPackageFiles(filePath string) []string {
	dir := path.Dir(filePath)
	files := r.goDirFiles[dir]
	var out []string
	for _, f := range files {
		if f != filePath {
			out = append(out, f)
		}
	}
	return out
}

// IsMultiFileGoPackage reports whether filePath belongs to a Go package directory with >1 non-test .go files.
func (r *Resolver) IsMultiFileGoPackage(filePath string) bool {
	if !strings.HasSuffix(filePath, ".go") || strings.HasSuffix(filePath, "_test.go") {
		return false
	}
	return len(r.goDirFiles[path.Dir(filePath)]) > 1
}

func (r *Resolver) resolveJS(fromFile, source string) []string {
	if source == "" {
		return nil
	}

	// 1. Relative imports: ./foo, ../bar
	if strings.HasPrefix(source, ".") {
		dir := path.Dir(fromFile)
		joined := path.Clean(path.Join(dir, source))
		if resolved, ok := r.matchJSFile(joined); ok {
			return []string{resolved}
		}
		return nil
	}

	// 2. tsconfig/jsconfig paths alias match
	for _, rule := range r.tsPaths {
		var wildcard string
		matched := false
		if rule.hasStar {
			if strings.HasPrefix(source, rule.prefix) && strings.HasSuffix(source, rule.suffix) &&
				len(source) >= len(rule.prefix)+len(rule.suffix) {
				wildcard = source[len(rule.prefix) : len(source)-len(rule.suffix)]
				matched = true
			}
		} else if source == rule.prefix {
			matched = true
		}
		if !matched {
			continue
		}
		for _, target := range rule.targets {
			expanded := strings.Replace(target, "*", wildcard, 1)
			candidate := expanded
			if r.tsBaseURL != "" && r.tsBaseURL != "." {
				candidate = path.Join(r.tsBaseURL, expanded)
			}
			candidate = path.Clean(strings.TrimPrefix(candidate, "./"))
			if resolved, ok := r.matchJSFile(candidate); ok {
				return []string{resolved}
			}
		}
	}

	// 3. tsconfig baseUrl fallback (e.g. `baseUrl: "src"` -> `utils/auth` => `src/utils/auth.ts`)
	if r.tsBaseURL != "" {
		candidate := path.Clean(path.Join(r.tsBaseURL, source))
		if resolved, ok := r.matchJSFile(candidate); ok {
			return []string{resolved}
		}
	}

	return nil
}

var jsExtCandidates = []string{
	".ts", ".tsx", ".mts", ".cts",
	".js", ".jsx", ".mjs", ".cjs",
	"/index.ts", "/index.tsx", "/index.mts",
	"/index.js", "/index.jsx", "/index.mjs",
}

func (r *Resolver) matchJSFile(base string) (string, bool) {
	base = strings.TrimPrefix(path.Clean(base), "./")
	if r.repoFiles[base] {
		return base, true
	}

	// TS ESM convention: importing `./foo.js` or `./foo.mjs` when source is `./foo.ts` / `.tsx`.
	for _, jsExt := range []string{".js", ".jsx", ".mjs", ".cjs"} {
		if strings.HasSuffix(base, jsExt) {
			stem := strings.TrimSuffix(base, jsExt)
			for _, tsExt := range []string{".ts", ".tsx", ".mts", ".cts"} {
				cand := stem + tsExt
				if r.repoFiles[cand] {
					return cand, true
				}
			}
		}
	}

	for _, ext := range jsExtCandidates {
		cand := base + ext
		if r.repoFiles[cand] {
			return cand, true
		}
	}
	return "", false
}

func (r *Resolver) resolvePython(fromFile string, imp lang.ImportRef) []string {
	var results []string
	seen := make(map[string]bool)
	addIfExists := func(cand string) {
		cand = strings.TrimPrefix(path.Clean(cand), "./")
		if r.repoFiles[cand] && !seen[cand] {
			seen[cand] = true
			results = append(results, cand)
		}
	}

	tryModule := func(baseDir string, dotted string) {
		rel := strings.ReplaceAll(dotted, ".", "/")
		full := rel
		if baseDir != "" && baseDir != "." {
			if rel != "" {
				full = path.Join(baseDir, rel)
			} else {
				full = baseDir
			}
		}
		if full == "" || full == "." {
			return
		}
		addIfExists(full + ".py")
		addIfExists(full + "/__init__.py")
		// Also try `from pkg.mod import submod` where `submod` is a file under `pkg/mod/`.
		for _, name := range imp.Names {
			if name == "*" || name == "" {
				continue
			}
			addIfExists(path.Join(full, name) + ".py")
			addIfExists(path.Join(full, name, "__init__.py"))
		}
	}

	if imp.Dots > 0 {
		dir := path.Dir(fromFile)
		for i := 1; i < imp.Dots; i++ {
			if dir == "." || dir == "/" {
				break
			}
			dir = path.Dir(dir)
		}
		if imp.Source != "" {
			tryModule(dir, imp.Source)
		} else {
			// `from . import utils`
			for _, name := range imp.Names {
				if name == "*" || name == "" {
					continue
				}
				tryModule(dir, name)
			}
		}
		return results
	}

	if imp.Source == "" {
		return nil
	}
	tryModule("", imp.Source)
	if len(results) == 0 {
		tryModule("src", imp.Source)
	}
	return results
}

func (r *Resolver) resolveGo(impSource string) []string {
	if r.goModPath == "" || impSource == "" {
		return nil
	}
	if impSource == r.goModPath {
		return r.goDirFiles["."]
	}
	prefix := r.goModPath + "/"
	if !strings.HasPrefix(impSource, prefix) {
		return nil
	}
	subDir := path.Clean(strings.TrimPrefix(impSource, prefix))
	return r.goDirFiles[subDir]
}

func (r *Resolver) loadGoMod(readFile FileContentFunc) {
	if !r.repoFiles["go.mod"] {
		return
	}
	data, err := readFile("go.mod")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			mod := strings.TrimSpace(strings.TrimPrefix(line, "module "))
			mod = strings.Trim(mod, `"`)
			if idx := strings.Index(mod, "//"); idx != -1 {
				mod = strings.TrimSpace(mod[:idx])
			}
			r.goModPath = mod
			return
		}
	}
}

func (r *Resolver) loadTSConfig(readFile FileContentFunc) {
	var cfgPath string
	switch {
	case r.repoFiles["tsconfig.json"]:
		cfgPath = "tsconfig.json"
	case r.repoFiles["jsconfig.json"]:
		cfgPath = "jsconfig.json"
	default:
		return
	}
	data, err := readFile(cfgPath)
	if err != nil {
		return
	}
	cleaned := stripJSONC(string(data))
	var parsed struct {
		CompilerOptions struct {
			BaseURL string              `json:"baseUrl"`
			Paths   map[string][]string `json:"paths"`
		} `json:"compilerOptions"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return
	}
	r.tsBaseURL = strings.TrimPrefix(path.Clean(parsed.CompilerOptions.BaseURL), "./")
	if parsed.CompilerOptions.BaseURL == "" {
		r.tsBaseURL = ""
	}
	// Sort path patterns deterministically (longest prefix first).
	keys := make([]string, 0, len(parsed.CompilerOptions.Paths))
	for k := range parsed.CompilerOptions.Paths {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		targets := parsed.CompilerOptions.Paths[k]
		if len(targets) == 0 {
			continue
		}
		if idx := strings.IndexByte(k, '*'); idx != -1 {
			r.tsPaths = append(r.tsPaths, tsPathRule{
				prefix:  k[:idx],
				suffix:  k[idx+1:],
				hasStar: true,
				targets: targets,
			})
		} else {
			r.tsPaths = append(r.tsPaths, tsPathRule{
				prefix:  k,
				hasStar: false,
				targets: targets,
			})
		}
	}
}

// stripJSONC removes // comments, /* */ comments, and trailing commas while preserving strings.
func stripJSONC(src string) string {
	var out strings.Builder
	out.Grow(len(src))
	inString := false
	escaped := false

	for i := 0; i < len(src); i++ {
		ch := src[i]
		if inString {
			out.WriteByte(ch)
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		if ch == '"' {
			inString = true
			out.WriteByte(ch)
			continue
		}
		if ch == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				i += 2
				for i < len(src) && src[i] != '\n' {
					i++
				}
				if i < len(src) {
					out.WriteByte('\n')
				}
				continue
			}
			if src[i+1] == '*' {
				i += 2
				for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
					i++
				}
				i++ // skip '/'
				continue
			}
		}
		out.WriteByte(ch)
	}

	// Remove trailing commas before '}' or ']'.
	s := out.String()
	var clean strings.Builder
	clean.Grow(len(s))
	inString = false
	escaped = false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inString {
			clean.WriteByte(ch)
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		if ch == '"' {
			inString = true
			clean.WriteByte(ch)
			continue
		}
		if ch == ',' {
			j := i + 1
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r' || s[j] == '\n') {
				j++
			}
			if j < len(s) && (s[j] == '}' || s[j] == ']') {
				continue
			}
		}
		clean.WriteByte(ch)
	}
	return clean.String()
}
