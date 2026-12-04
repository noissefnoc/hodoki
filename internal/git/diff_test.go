package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/noissefnoc/hodoki/internal/model"
)

func TestParseUnifiedDiff(t *testing.T) {
	raw := `diff --git a/src/auth.ts b/src/auth.ts
index 1111111..2222222 100644
--- a/src/auth.ts
+++ b/src/auth.ts
@@ -10,4 +10,6 @@ export function login(user: string) {
   if (!user) {
-    return false;
+    throw new Error("missing");
   }
+  const token = sign(user);
+  return token;
 }
diff --git a/src/new_file.py b/src/new_file.py
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/src/new_file.py
@@ -0,0 +1,3 @@
+def hello():
+    return "world"
+
diff --git a/old_name.go b/new_name.go
similarity index 90%
rename from old_name.go
rename to new_name.go
index 4444444..5555555 100644
--- a/old_name.go
+++ b/new_name.go
@@ -1,2 +1,2 @@
 package main
-// old
+// new
diff --git a/assets/logo.png b/assets/logo.png
new file mode 100644
index 0000000..6666666
Binary files /dev/null and b/assets/logo.png differ
diff --git a/removed.ts b/removed.ts
deleted file mode 100644
index 7777777..0000000
--- a/removed.ts
+++ /dev/null
@@ -1,2 +0,0 @@
-export const dead = 1;
-export const gone = 2;
`

	files := ParseUnifiedDiff(raw)
	if len(files) != 5 {
		t.Fatalf("expected 5 diff files, got %d", len(files))
	}

	// 1. Modified file
	f0 := files[0]
	if f0.Path != "src/auth.ts" || f0.Status != model.StatusModified {
		t.Errorf("unexpected f0: %+v", f0)
	}
	if f0.AddedCount != 3 || f0.DeletedCount != 1 {
		t.Errorf("expected +3/-1, got +%d/-%d", f0.AddedCount, f0.DeletedCount)
	}
	if !f0.AddedLines[11] || !f0.AddedLines[13] || !f0.AddedLines[14] {
		t.Errorf("unexpected added line numbers: %+v", f0.AddedLines)
	}
	if !f0.DeletedLines[11] {
		t.Errorf("expected old line 11 in DeletedLines: %+v", f0.DeletedLines)
	}

	// 2. Added file
	if files[1].Status != model.StatusAdded || files[1].AddedCount != 3 {
		t.Errorf("unexpected added file: %+v", files[1])
	}

	// 3. Renamed file
	if files[2].Status != model.StatusRenamed || files[2].OldPath != "old_name.go" || files[2].Path != "new_name.go" {
		t.Errorf("unexpected renamed file: %+v", files[2])
	}

	// 4. Binary file
	if !files[3].IsBinary || files[3].Status != model.StatusAdded {
		t.Errorf("unexpected binary file: %+v", files[3])
	}

	// 5. Deleted file
	if files[4].Status != model.StatusDeleted || files[4].DeletedCount != 2 || files[4].Path != "removed.ts" {
		t.Errorf("unexpected deleted file: %+v", files[4])
	}
}

func TestRepoIntegration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Tester",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Tester",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "app.go")
	run("commit", "-m", "initial")

	// Create feature branch with a committed change
	run("checkout", "-b", "feat/demo")
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package main\nfunc main() { println(\"hi\") }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "app.go")
	run("commit", "-m", "update main")

	// Switch back to main and compare main...feat/demo without checking out feat/demo!
	run("checkout", "main")

	repo, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	spec, err := repo.ResolveDiffSpec(ctx, DiffOptions{Base: "main", Head: "feat/demo"})
	if err != nil {
		t.Fatalf("ResolveDiffSpec: %v", err)
	}
	if spec.ReadMode != ReadRef || spec.HeadRef != "feat/demo" {
		t.Fatalf("unexpected spec: %+v", spec)
	}

	diffs, fp, err := repo.Diff(ctx, spec)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if fp == "" || len(diffs) != 1 || diffs[0].Path != "app.go" {
		t.Fatalf("unexpected diff result: fp=%q files=%+v", fp, diffs)
	}

	// Verify ReadFile reads from feat/demo ref, not main working tree.
	content, err := repo.ReadFile(ctx, spec, "app.go")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(content) != "package main\nfunc main() { println(\"hi\") }\n" {
		t.Errorf("expected feat/demo content, got %q", string(content))
	}

	listed, err := repo.ListFiles(ctx, spec)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(listed) != 1 || listed[0] != "app.go" {
		t.Errorf("unexpected listed files: %v", listed)
	}

	// --head without --base must auto-detect default base branch (main)
	headOnlySpec, err := repo.ResolveDiffSpec(ctx, DiffOptions{Head: "feat/demo"})
	if err != nil {
		t.Fatalf("ResolveDiffSpec head-only: %v", err)
	}
	if headOnlySpec.ReadMode != ReadRef || headOnlySpec.HeadRef != "feat/demo" || headOnlySpec.Label != "main...feat/demo" {
		t.Errorf("unexpected head-only spec: %+v", headOnlySpec)
	}

	// Non-existent ref must wrap ErrInvalidRef
	if _, err := repo.ResolveDiffSpec(ctx, DiffOptions{Base: "nonexistent-branch"}); err == nil {
		t.Errorf("expected error for nonexistent branch")
	}
}

func TestOpenOutsideGitRepo(t *testing.T) {
	dir := t.TempDir()
	_, err := Open(context.Background(), dir)
	if err == nil {
		t.Fatalf("expected error outside git repo")
	}
}
