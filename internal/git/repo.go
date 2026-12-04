package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/noissefnoc/hodoki/internal/model"
)

// ReadMode controls where file contents and repository file lists are read from.
type ReadMode int

const (
	ReadWorktree ReadMode = iota
	ReadIndex
	ReadRef
)

// DiffOptions captures CLI diff selection flags.
type DiffOptions struct {
	Base   string
	Head   string
	Staged bool
	Range  string
}

// DiffSpec is a resolved git diff command configuration.
type DiffSpec struct {
	DiffArgs []string
	Label    string
	ReadMode ReadMode
	HeadRef  string
}

// Sentinel errors for friendly CLI guidance.
var (
	ErrNotGitRepo = errors.New("not a git repository")
	ErrInvalidRef = errors.New("invalid git reference")
)

// RefError wraps an invalid or missing git branch/commit reference.
type RefError struct {
	Ref    string
	Detail string
}

func (e *RefError) Error() string {
	return fmt.Sprintf("invalid git reference %q: %s", e.Ref, e.Detail)
}

func (e *RefError) Unwrap() error { return ErrInvalidRef }

// Repo wraps git operations for a single repository root.
type Repo struct {
	Root string
}

// Open locates the top-level git repository containing dir.
func Open(ctx context.Context, dir string) (*Repo, error) {
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("getwd: %w", err)
		}
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("cannot access directory %q: %w", dir, err)
	}
	out, err := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotGitRepo, err)
	}
	return &Repo{Root: strings.TrimSpace(out)}, nil
}

// Name returns the directory base name of the repository root.
func (r *Repo) Name() string {
	return filepath.Base(r.Root)
}

// ResolveDiffSpec determines the exact git diff invocation and file-reading strategy.
func (r *Repo) ResolveDiffSpec(ctx context.Context, opts DiffOptions) (DiffSpec, error) {
	baseArgs := []string{"diff", "--unified=3", "--find-renames", "--no-color", "--no-ext-diff"}

	if opts.Staged {
		return DiffSpec{
			DiffArgs: append(baseArgs, "--cached"),
			Label:    "staged (--cached)",
			ReadMode: ReadIndex,
		}, nil
	}

	if opts.Range != "" {
		spec := DiffSpec{
			DiffArgs: append(baseArgs, opts.Range),
			Label:    opts.Range,
		}
		switch {
		case strings.Contains(opts.Range, "..."):
			parts := strings.SplitN(opts.Range, "...", 2)
			head := parts[1]
			if head == "" {
				head = "HEAD"
			}
			spec.ReadMode = ReadRef
			spec.HeadRef = head
		case strings.Contains(opts.Range, ".."):
			parts := strings.SplitN(opts.Range, "..", 2)
			head := parts[1]
			if head == "" {
				head = "HEAD"
			}
			spec.ReadMode = ReadRef
			spec.HeadRef = head
		default:
			// Single commit ref: `git diff <ref>` compares <ref> against the working tree.
			spec.ReadMode = ReadWorktree
		}
		return spec, nil
	}

	if opts.Base != "" || opts.Head != "" {
		base := opts.Base
		if base == "" {
			var ok bool
			base, ok = r.detectDefaultBranch(ctx)
			if !ok {
				return DiffSpec{}, &RefError{Ref: "default base branch", Detail: "could not auto-detect default branch; pass --base explicitly"}
			}
		}
		if !r.hasCommit(ctx, base) {
			return DiffSpec{}, &RefError{Ref: base, Detail: "commit or branch not found"}
		}
		head := opts.Head
		if head == "" {
			head = "HEAD"
		}
		if !r.hasCommit(ctx, head) {
			return DiffSpec{}, &RefError{Ref: head, Detail: "commit or branch not found"}
		}
		rng := fmt.Sprintf("%s...%s", base, head)
		return DiffSpec{
			DiffArgs: append(baseArgs, rng),
			Label:    rng,
			ReadMode: ReadRef,
			HeadRef:  head,
		}, nil
	}

	// No explicit options: prefer uncommitted changes against HEAD if present.
	if r.hasCommit(ctx, "HEAD") {
		wtRaw, err := runGit(ctx, r.Root, append(append([]string(nil), baseArgs...), "HEAD")...)
		if err == nil && strings.TrimSpace(wtRaw) != "" {
			return DiffSpec{
				DiffArgs: append(baseArgs, "HEAD"),
				Label:    "working tree vs HEAD",
				ReadMode: ReadWorktree,
			}, nil
		}

		// Fall back to default branch if on a feature branch.
		if defBranch, ok := r.detectDefaultBranch(ctx); ok {
			rng := fmt.Sprintf("%s...HEAD", defBranch)
			return DiffSpec{
				DiffArgs: append(baseArgs, rng),
				Label:    rng,
				ReadMode: ReadRef,
				HeadRef:  "HEAD",
			}, nil
		}

		return DiffSpec{
			DiffArgs: append(baseArgs, "HEAD"),
			Label:    "working tree vs HEAD",
			ReadMode: ReadWorktree,
		}, nil
	}

	// Repository has no commits yet: inspect staged changes.
	return DiffSpec{
		DiffArgs: append(baseArgs, "--cached"),
		Label:    "staged (unborn HEAD)",
		ReadMode: ReadIndex,
	}, nil
}

// Diff executes the resolved git diff spec and returns parsed files + a stable fingerprint.
func (r *Repo) Diff(ctx context.Context, spec DiffSpec) ([]model.DiffFile, string, error) {
	raw, err := runGit(ctx, r.Root, spec.DiffArgs...)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "unknown revision") || strings.Contains(msg, "bad revision") || strings.Contains(msg, "ambiguous argument") {
			return nil, "", &RefError{Ref: spec.Label, Detail: msg}
		}
		return nil, "", fmt.Errorf("git %s: %w", strings.Join(spec.DiffArgs, " "), err)
	}
	files := ParseUnifiedDiff(raw)
	sum := sha256.Sum256([]byte(spec.Label + "\n" + raw))
	fingerprint := hex.EncodeToString(sum[:8])
	return files, fingerprint, nil
}

// ReadFile reads a repo-relative file according to spec.ReadMode.
func (r *Repo) ReadFile(ctx context.Context, spec DiffSpec, relPath string) ([]byte, error) {
	slashPath := filepath.ToSlash(relPath)
	switch spec.ReadMode {
	case ReadIndex:
		return runGitBytes(ctx, r.Root, "show", ":"+slashPath)
	case ReadRef:
		ref := spec.HeadRef
		if ref == "" {
			ref = "HEAD"
		}
		return runGitBytes(ctx, r.Root, "show", ref+":"+slashPath)
	default:
		fullPath := filepath.Join(r.Root, filepath.FromSlash(slashPath))
		return os.ReadFile(fullPath)
	}
}

// ReadFileHead reads at most maxBytes from a repo-relative file along with its total byte size,
// avoiding buffering large binary blobs in memory.
func (r *Repo) ReadFileHead(ctx context.Context, spec DiffSpec, relPath string, maxBytes int) ([]byte, int64, error) {
	if maxBytes <= 0 {
		maxBytes = 16
	}
	slashPath := filepath.ToSlash(relPath)
	if spec.ReadMode == ReadWorktree {
		fullPath := filepath.Join(r.Root, filepath.FromSlash(slashPath))
		f, err := os.Open(fullPath)
		if err != nil {
			return nil, 0, err
		}
		defer f.Close()
		var size int64
		if info, err := f.Stat(); err == nil {
			size = info.Size()
		}
		buf, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
		return buf, size, err
	}

	var objSpec string
	if spec.ReadMode == ReadIndex {
		objSpec = ":" + slashPath
	} else {
		ref := spec.HeadRef
		if ref == "" {
			ref = "HEAD"
		}
		objSpec = ref + ":" + slashPath
	}

	var size int64
	if out, err := runGit(ctx, r.Root, "cat-file", "-s", objSpec); err == nil {
		size, _ = strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	}

	cmd := exec.CommandContext(ctx, "git", "show", objSpec)
	cmd.Dir = r.Root
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, size, err
	}
	if err := cmd.Start(); err != nil {
		return nil, size, err
	}
	buf, readErr := io.ReadAll(io.LimitReader(stdout, int64(maxBytes)))
	_ = stdout.Close()
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, size, readErr
	}
	if len(buf) == 0 && waitErr != nil {
		return nil, size, waitErr
	}
	return buf, size, nil
}

// ListFiles returns all tracked repo-relative slash paths at the spec's target state.
func (r *Repo) ListFiles(ctx context.Context, spec DiffSpec) ([]string, error) {
	var out string
	var err error
	if spec.ReadMode == ReadRef {
		ref := spec.HeadRef
		if ref == "" {
			ref = "HEAD"
		}
		out, err = runGit(ctx, r.Root, "ls-tree", "-r", "--name-only", "-z", ref)
	} else {
		out, err = runGit(ctx, r.Root, "ls-files", "-z")
	}
	if err != nil {
		return nil, fmt.Errorf("list repo files: %w", err)
	}
	if out == "" {
		return nil, nil
	}
	parts := strings.Split(out, "\x00")
	files := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			files = append(files, filepath.ToSlash(p))
		}
	}
	return files, nil
}

func (r *Repo) hasCommit(ctx context.Context, ref string) bool {
	_, err := runGit(ctx, r.Root, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

func (r *Repo) detectDefaultBranch(ctx context.Context) (string, bool) {
	if out, err := runGit(ctx, r.Root, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		b := strings.TrimSpace(out)
		if b != "" && r.hasCommit(ctx, b) {
			return b, true
		}
	}
	for _, candidate := range []string{"main", "master", "origin/main", "origin/master"} {
		if r.hasCommit(ctx, candidate) {
			return candidate, true
		}
	}
	return "", false
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	b, err := runGitBytes(ctx, dir, args...)
	return string(b), err
}

func runGitBytes(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return nil, err
		}
		return nil, errors.New(msg)
	}
	return stdout.Bytes(), nil
}
