# `hodoki` Review Guide

A practical walkthrough for untangling large, AI-generated, or cross-cutting pull requests using `hodoki` without asking PR authors to split branches or rewrite commits.

---

## Typical 5-Minute PR Review Workflow

### 1. Launch Without Touching Your Working Tree

**Local feature branch:**
```bash
hodoki --base main --stack --open
```

**PR from a forked repository (GitHub):**
```bash
git fetch origin pull/16248/head
hodoki --base origin/HEAD --head FETCH_HEAD --stack --open
```

**Quick terminal triage before opening the browser:**
```bash
hodoki --base main --stack
```

For massive monorepos where repository-wide Blast Radius scanning is unnecessary, add `--no-graph` to analyze only changed files and AST/Slop findings in milliseconds.

---

### 2. Clear High-Signal Anti-Slop Red Flags First

Start with the **Anti-Slop Findings** banner at the top of the HTML dashboard (or CLI summary). Findings are sorted by severity (`critical` → `high` → `medium` → `low`):

1. **`critical` (`hardcoded-secret`, `merge-conflict-marker`)**: Secrets (always masked) or unresolved `<<<<<<<` / `>>>>>>>` conflict markers accidentally committed.
2. **`high` (`committed-binary`, `test-weakening`, `empty-catch`, `empty-err-branch`, `nil-context`, `unhandled-panic`, `todo-stub`, `context-leak` cancel discard, `dangerous-api`, `ts-suppress`, `mutable-default-arg`)**: Structural correctness or security issues — compiled binaries (`.test`, `.exe`, Mach-O/ELF) accidentally committed, deleted test assertions, swallowed errors, or stubs left behind.
3. **`medium` / `low` (`untested-bloat`, `assertionless-test`, `duplicate-slop`, `critical-path-touch`, `defer-in-loop`, `http-no-timeout`, `ignored-error`, `skipped-test`)**: Context-dependent smells to verify as you inspect each file.

Click any finding in the HTML dashboard to jump directly to the highlighted diff line.

---

### 3. Read in Pseudo-Stacked Order (Step 1 → Step 4)

Use `--stack` (or press `s` in the dashboard) to switch from **Risk Order** to **Stacked (1–4)** order, which groups changed files topologically from lowest dependency layer to highest:

| Step | Layer | What to Look For |
| :--- | :--- | :--- |
| **Step 1** | **Foundation, Types & Config** | Public interfaces, schemas, structs, migrations, manifests. Are the contracts clean and minimal? |
| **Step 2** | **Core Logic & Modules** | Internal helpers and domain logic depended upon by upper layers. Check error handling and edge cases. |
| **Step 3** | **Entrypoints, Routes & Integrations** | HTTP handlers, CLI commands, UI components, and barrel re-exports (`__init__.py`, `index.ts`). |
| **Step 4** | **Tests** | Verify tests actually assert behavior against Step 1–3 contracts rather than mocking away failures or skipping cases. |

Press `j` / `k` to step through files and `v` to mark each file **Viewed**. Progress is saved in `localStorage` per repository and diff fingerprint (a step's checkbox toggles all files in that step).

---

### 4. Inspect Blast Radius & the Dependency Graph

- **SVG Dependency Graph**:
  - **Blue nodes** are files modified in the PR (`Hop 0`); **orange nodes** are external callers impacted at Hop 1–3.
  - **Solid blue arrows** show internal dependencies between changed files; **dashed orange arrows** show reverse callers impacted by a changed file.
  - On large PRs (`>16` nodes), isolated files with no graph edges are hidden by default to keep the diagram readable — click **Show isolated** in the graph toolbar to reveal them.
  - Click any changed node to highlight its direct edges and jump to its diff.
- **File `Blast Score` (0–100)** & **Score Breakdown**:
  - Combines Hop 1–3 caller weights (`CallerScore`, max 60), changed exported symbols (`ExportScore`, max 20), routes (`RouteScore`, max 25), diff size (`SizeScore`, max 15), and a `1.5×` multiplier for configured critical paths.
  - Use the file card's **Callers** list (showing up to 30 top callers alongside `TotalCallers`) to confirm whether changing an exported function silently affects distant packages.

---

### 5. Collect Notes & Export to GitHub PR Markdown

1. Click `+` on any diff line (or `+ Note` in a file header) while reading.
2. Pick a review tag (**Must Fix**, **Suggestion**, **Question**, **Nit**) and write your note.
3. Click **Notes (N)** in the top bar (or press `e`) to preview and copy formatted GitHub Markdown grouped by file and line number, then paste directly into your PR review.

---

## Dashboard Keyboard Shortcuts

| Key | Action |
| :--- | :--- |
| `j` / `k` | Jump to next / previous file |
| `v` | Toggle `Viewed` on active file |
| `s` | Toggle between **Risk Order** and **Stacked (1–4)** |
| `e` | Open / export **Notes Markdown** |
| `?` | Toggle keyboard shortcut help |
| `Esc` | Close active modal |

---

## `.hodoki.toml` Tuning Recipes

Place `.hodoki.toml` at the repository root (or pass `--config <path>`):

### Monorepo / Generated-Heavy Repository
```toml
[scan]
exclude = [
  "**/vendor/**",
  "**/generated/**",
  "**/*.pb.go",
  "**/*.gen.ts",
]
max_hops = 2
max_scan_files = 4000
```

### Downgrading Rules Without Disabling Them
```toml
[slop]
critical_paths = ["auth", "billing", "migrations", ".github/workflows"]
untested_bloat_lines = 400

[slop.severity_override]
duplicate-slop = "low"
ignored-error = "low"
```

### Suppressing Specific Rules Repo-Wide
```toml
[slop]
disabled_rules = ["duplicate-slop"]
```
