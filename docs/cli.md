# `hodoki` CLI Reference

Complete command-line reference, diff resolution rules, and practical recipes (including reviewing PRs from forked repositories without checking them out).

---

## Synopsis

```bash
hodoki [flags] [git-diff-range]
```

Flags and the optional positional `[git-diff-range]` argument can appear in any order (trailing flags such as `hodoki HEAD~3..HEAD --open` are supported).

---

## Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `--base <ref>` | *(auto)* | Base branch or commit ref. Compares `<base>...<head>` (3-dot merge-base diff, matching GitHub PR diffs). When omitted with `--head`, auto-detects the default branch. |
| `--head <ref>` | `HEAD` | Head branch or commit ref used with `--base`. Any valid Git ref works (branch, tag, SHA, `FETCH_HEAD`). |
| `--staged`, `--cached` | `false` | Analyze staged changes in the Git index only. |
| `--open` | `false` | Write a self-contained offline HTML dashboard to a temp file and open it in the default browser. Implies `--format html` unless `--format` is set. |
| `--stack` | `false` | Default to Pseudo-Stacked review order (Step 1–4) in CLI, Markdown, and HTML output. |
| `--format <fmt>` | `cli` | Output format: `cli`, `md` (or `markdown`), `json`, `html`. Defaults to `html` when `--open` is passed. |
| `--out <path>` | *(stdout)* | Write output to `<path>` instead of stdout (or temp file when paired with `--open`). |
| `--config <path>` | *(auto)* | Explicit path to a `.hodoki.toml` config file. When omitted, `<repo-root>/.hodoki.toml` is loaded if present. |
| `--no-graph` | `false` | Skip repository-wide Blast Radius scanning (faster on massive monorepos; still runs AST outlines, Anti-Slop, and Step 1–4 classification). |
| `-C <dir>` | *(cwd)* | Run as if `hodoki` was started in `<dir>`. |
| `--version`, `-v` | `false` | Print version and exit. |
| `-h`, `--help` | `false` | Print usage help and exit. |

---

## Diff Resolution Precedence

`hodoki` selects the diff range and file-reading strategy using the following order:

1. **`--staged` / `--cached`**: Runs `git diff --cached` and reads files from the Git index (`git show :<path>`).
2. **Positional `<range>`** (e.g., `HEAD~3..HEAD`, `main...feat/x`): Runs `git diff <range>`. For `A..B` / `A...B`, reads files from revision `B` via `git show`; for a single ref (e.g., `HEAD~1`), reads from the working tree.
3. **`--base <base>` / `--head <head>`**: Runs `git diff <base>...<head>` (`<head>` defaults to `HEAD`; if only `--head` is given, `<base>` auto-detects the repository's default branch) and reads files directly from `<head>` via `git show` / `git ls-tree` — **no checkout required**.
4. **No diff flags specified**:
   - If the working tree has uncommitted changes against `HEAD`, analyzes `git diff HEAD`.
   - Otherwise, auto-detects the default branch (`origin/HEAD` → `main` → `master` → `origin/main` → `origin/master`) and analyzes `<default>...HEAD`.
   - On a brand-new repository with no commits yet, inspects staged changes (`git diff --cached`).

---

## Recipes

### 1. Review a PR from a Fork Repository (No Checkout Needed)

GitHub exposes every pull request — including PRs opened from forks — on the upstream repository under the read-only ref `refs/pull/<PR_NUMBER>/head`. Because `hodoki` reads target revisions via `git show`, you can inspect a fork PR without switching branches or touching your working tree:

```bash
# Fetch the fork PR commit into FETCH_HEAD (working tree stays untouched)
git fetch origin pull/16248/head

# Compare against the upstream default branch (works for both main and master)
hodoki --base origin/HEAD --head FETCH_HEAD --stack --open
```

Notes:
- If `origin/HEAD` is not configured in your local clone, pass `--base origin/main` or `--base origin/master` explicitly (or set it once with `git remote set-head origin -a`).
- If you want to keep a named local ref to revisit the PR later (or preserve `localStorage` review progress across multiple fetches):
  ```bash
  git fetch origin pull/16248/head:pr-16248
  hodoki --base origin/HEAD --head pr-16248 --stack --open
  ```

### 2. Review a Local or Fetched Feature Branch

```bash
# Risk / Blast Radius priority order
hodoki --base main --open

# Pseudo-Stacked order (Step 1: Types/Config -> Step 2: Core -> Step 3: Routes/UI -> Step 4: Tests)
hodoki --base main --stack --open

# Review another branch without checking it out
hodoki --base main --head origin/feat/big-refactor --stack --open
```

### 3. Review Staged Changes or Commit Ranges

```bash
# Staged changes only
hodoki --staged --open

# Last 3 commits
hodoki HEAD~3..HEAD --open
```

### 4. Export Reports for Scripts, Notes, or Archiving

```bash
# Markdown checklist (suitable for PR notes)
hodoki --base main --stack --format md

# Machine-readable JSON report
hodoki --base main --format json --out report.json

# Standalone offline HTML file at a specific path
hodoki --base main --format html --out review.html

# Analyze another repository directory from anywhere
hodoki -C /path/to/repo --base origin/HEAD --head FETCH_HEAD --open
```

---

## Output Formats & Environment Variables

- `cli`: Human-readable terminal summary with ANSI colors when stdout is a TTY. Set `NO_COLOR=1` to disable ANSI color codes.
- `md` / `markdown`: Structured Markdown summary with Anti-Slop table and file review checklist (`- [ ]`).
- `json`: Full structured `model.Report` JSON (emitted even when diff has 0 files for automation compatibility).
- `html`: Single-file offline dashboard bundled via `//go:embed`. Contains zero external fonts, CDN scripts, or network calls.

---

## Exit Codes

| Code | Meaning |
| :--- | :--- |
| `0` | Success (including when no diff changes are found; prints a helpful hint for CLI/`--open`). |
| `1` | Runtime error (not inside a Git repository, missing/invalid Git ref, unreadable config, I/O error). |
| `2` | Invalid CLI usage (unknown flag, unsupported `--format`, extra positional arguments). |

---

## Planned CLI Extensions (Roadmap)

The following flags are planned for future releases while keeping default `hodoki` usage 100% offline:

- **`--pr <number>` (with optional `--remote <name>`)**: Convenience wrapper that fetches `refs/pull/<number>/head` via local `git fetch` and runs `hodoki` directly against the fetched head without requiring `gh` CLI or manual fetch commands.
- **Unified diff `stdin` support**: Piping diff streams (e.g., `gh pr diff 123 | hodoki`) for lightweight AST/Slop-only triage when a full local clone is unavailable.
