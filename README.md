# `hodoki` (解き)

**Untangle massive AI-generated pull requests locally — zero external calls, single Go binary powered by Tree-sitter.**

`hodoki` helps reviewers dissect large, disorganized PRs (`+1,000 lines / 30 files`) on their own machine without forcing PR authors to split branches or rewrite commit history. It parses code with official Tree-sitter grammars, computes import-aware Blast Radius, detects deterministic Anti-Slop patterns, and orders files either by **Risk / Blast Priority** or **Pseudo-Stacked Review Steps (Step 1–4)**.

---

## Core Guarantees

- **100% Local & Offline**: Zero LLM API calls, zero telemetry, zero external fonts/CDN scripts in generated HTML reports.
- **Minimal Auditable Dependencies**: Built with Go standard library plus only 6 pinned third-party modules (`go-tree-sitter`, 4 official language grammars, and `BurntSushi/toml`).
- **Secret Masking**: Detected hardcoded tokens/keys are always masked before reaching CLI, JSON, Markdown, or HTML output.
- **No Checkout Required**: Comparing `--base main --head origin/feat/big-pr` reads target revisions directly via `git show` / `git ls-tree`.

---

## Supported Languages

- **TypeScript / TSX / JavaScript** (`.ts`, `.tsx`, `.mts`, `.cts`, `.js`, `.jsx`, `.mjs`, `.cjs`) — supports relative paths, ESM `.js` → `.ts`, barrel `index` files, and `tsconfig.json` / `jsconfig.json` (`baseUrl` & `paths`).
- **Python** (`.py`, `.pyi`) — supports relative dot imports, absolute module paths, and `src/` layouts.
- **Go** (`.go`) — supports `go.mod` module resolution and same-package symbol references.

---

## Installation & Build

Requires Go and a C compiler (`CGO_ENABLED=1` for `go-tree-sitter`).

```bash
# Install directly with go
CGO_ENABLED=1 go install github.com/noissefnoc/hodoki/cmd/hodoki@v0.1.0

# Or build from source with mise (recommended)
mise run build
# Output: ./bin/hodoki

# Or build directly with go
CGO_ENABLED=1 go build -o bin/hodoki ./cmd/hodoki
```

---

## Usage

```bash
# Default: uncommitted changes vs HEAD, or diff against default branch (CLI summary)
hodoki

# Open offline HTML review dashboard for a PR branch
hodoki --base main --open

# Start in Pseudo-Stacked order (Step 1: Types/Config -> Step 2: Core -> Step 3: Routes/UI -> Step 4: Tests)
hodoki --base main --stack --open

# Review a PR from a forked repository without checking it out
git fetch origin pull/16248/head
hodoki --base origin/HEAD --head FETCH_HEAD --stack --open

# Output Markdown / JSON / standalone HTML file
hodoki --base main --format md
hodoki --base main --format json
hodoki --base main --format html --out review.html
```

For typical PR review workflows (triage order, Step 1–4 walkthrough, Blast Radius reading, and Markdown note export), see [docs/guide.md](./docs/guide.md). For full flag reference, fork PR recipes, exit codes, and planned CLI options (such as `--pr`), see [docs/cli.md](./docs/cli.md).

---

## Interactive HTML Dashboard Features

- **Mode Switch**: Toggle between **Risk Order** (Blast Score descending) and **Stacked (1–4)** (topologically sorted layers).
- **Interactive SVG Dependency Graph**: Visualizes internal PR dependencies (solid blue) and external Blast Radius Hop 1–3 callers (dashed orange). Click any node to highlight relationships and jump to its diff.
- **Persistent `Viewed` State**: Per-file and per-step `Viewed` checkboxes stored in `localStorage` keyed by repository and diff fingerprint.
- **Line & File Review Notes**: Click `+` on any diff line (or `+ Note` in a file header) to record tagged comments (`Must Fix`, `Suggestion`, `Question`, `Nit`), then click **Notes (N)** to copy formatted GitHub PR Markdown.
- **Keyboard Shortcuts**: `j` / `k` (next/prev file), `v` (toggle Viewed), `s` (toggle Risk/Stacked), `e` (export Notes Markdown), `?` (help).

---

## Anti-Slop Rules

AST-based rules only flag code on **newly added lines** to avoid legacy-code noise.

| Category | Rule ID | Default Severity | Description |
| :--- | :--- | :--- | :--- |
| Cross-language | `hardcoded-secret` | `critical` | API keys, tokens, private keys (always masked in output). |
| Cross-language | `merge-conflict-marker` | `critical` | Unresolved Git merge conflict markers (`<<<<<<<` / `>>>>>>>`) in code files. |
| Cross-language | `committed-binary` | `high` | Compiled executables (ELF, Mach-O, PE, `.test`, `.exe`, `.so`) or OS artifacts committed. |
| Cross-language | `test-weakening` | `high` | More assertions deleted than added in a test file. |
| Cross-language | `assertionless-test` | `medium` | Large test addition with zero new assertions (excluding Go `Example*` files). |
| Cross-language | `untested-bloat` | `medium` | Large production addition (`>250` lines) with zero test changes. |
| Cross-language | `duplicate-slop` | `medium` | Copy-pasted added code blocks (`6+` normalized lines) duplicated in the PR. |
| Cross-language | `critical-path-touch` | `medium` | Production changes in configured sensitive areas (`auth`, `payment`, `migration`, CI, etc.). |
| TS / JS | `as-any` | `medium` / `low` | Type escape hatches (`as any`, `: any`). |
| TS / JS | `ts-suppress` | `high` | `@ts-ignore`, `@ts-expect-error`, `@ts-nocheck`, `eslint-disable`. |
| TS / JS | `empty-catch` | `high` / `medium` | Empty/trivial `catch` blocks or `.catch(() => {})`. |
| TS / JS | `skipped-test` | `high` | `.skip` / `.only` introduced in tests. |
| TS / JS | `dangerous-api` | `high` | `dangerouslySetInnerHTML`, `eval`, `new Function`, `rejectUnauthorized: false`. |
| Python | `swallowed-except` | `high` | Bare `except:` or `except` blocks with only `pass` / `...` / `return None`. |
| Python | `mutable-default-arg` | `high` | Mutable default arguments (`[]`, `{}`, `set`). |
| Python | `py-suppress` | `medium` | `# type: ignore`, `# noqa`. |
| Python | `dangerous-api` | `high` | `subprocess.*(shell=True)`, `requests.*(verify=False)`, `eval`, `exec`. |
| Python | `skipped-test` | `high` | `@pytest.mark.skip`, `@unittest.skip`. |
| Go | `empty-err-branch` | `high` | Empty `if err != nil {}` or `if err != nil { _ = err }` error swallowing. |
| Go | `unhandled-panic` | `high` | Direct `panic(...)` in production code (excluding `main`, `init`, `Must*`). |
| Go | `nil-context` | `high` | Passing explicit `nil` to `*WithContext` / `context.With*`. |
| Go | `todo-stub` | `high` | Unimplemented stub `panic("not implemented")` / `errors.New("TODO...")`. |
| Go | `dangerous-api` | `high` | `InsecureSkipVerify: true`, `template.HTML/JS/URL`, dynamic `exec.Command("sh", "-c", ...)`. |
| Go | `context-leak` | `high` / `medium` / `low` | Discarded cancel func (`ctx, _ := context.WithTimeout(...)`), `context.Background()` inside a `context.Context`-taking function, or `context.TODO()`. |
| Go | `defer-in-loop` | `medium` | `defer` inside a `for` loop (excluding closures and immediate `return` branches). |
| Go | `http-no-timeout` | `medium` | `http.Get`/`Post`/`DefaultClient` or `http.Client{}` without `Timeout`. |
| Go | `ignored-error` | `medium` / `low` | `//nolint`, `_ = fn()`, or production `x, _ := fn()` return discards (excluding idiomatic `Body.Close()` / `strings.Cut`). |
| Go | `skipped-test` | `medium` / `low` | Unconditional `t.Skip` (`medium`) or guarded `if ... { t.Skipf(...) }` (`low`). |

---

## Configuration (`.hodoki.toml`)

Place an optional `.hodoki.toml` at your repository root to customize exclusions, thresholds, and rule behavior:

```toml
[scan]
exclude = [
  "**/node_modules/**",
  "**/dist/**",
  "**/*.generated.*",
]
max_hops = 3
max_scan_files = 5000
workers = 0 # 0 = runtime.NumCPU()

[slop]
disabled_rules = ["duplicate-slop"]
untested_bloat_lines = 250
assertionless_test_lines = 15
duplicate_min_lines = 6
critical_paths = [
  "auth",
  "payment",
  "migration",
  ".github/workflows",
]

[slop.severity_override]
as-any = "low"
```

---

## Development

```bash
mise run vet      # CGO_ENABLED=1 go vet ./...
mise run test     # CGO_ENABLED=1 go test -race -cover -v ./...
mise run build    # CGO_ENABLED=1 go build -o bin/hodoki ./cmd/hodoki
```
