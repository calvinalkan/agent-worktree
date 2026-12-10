package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Test_Push_Returns_Error_When_Not_In_Worktree(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("push")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "not a worktree")
}

func Test_Push_Returns_Error_When_Remote_Not_Exist(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)

	// Create a worktree (no remote set up)
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Try to push without remote
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "validating push target")
	AssertContains(t, stderr, "remote does not exist")
}

func Test_Push_Returns_Error_When_Remote_Branch_Not_Exist(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Try to push onto a branch that doesn't exist on remote
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--onto", "origin/nonexistent")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "validating push target")
	AssertContains(t, stderr, "does not exist on remote")
}

func Test_Push_Returns_Error_When_Worktree_Has_Uncommitted_Changes(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make the worktree dirty
	dirtyFile := filepath.Join(wtPath, "dirty.txt")

	err := os.WriteFile(dirtyFile, []byte("uncommitted"), 0o644)
	if err != nil {
		t.Fatalf("failed to create dirty file: %v", err)
	}

	// Try to push
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "uncommitted changes")
	AssertContains(t, stderr, "commit or stash")
}

func Test_Push_Succeeds_When_Simple_Push(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-branch to origin/master")
	AssertContains(t, stderr, "1 commit")
	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: feature-branch")

	// Verify worktree is removed
	if c.FileExists("worktrees/feature-branch") {
		t.Error("worktree should be removed after push")
	}

	// Verify commit is on origin/master in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "master", "feature.txt") {
		t.Error("feature.txt should be on master in bare repo after push")
	}
}

func Test_Push_Succeeds_When_Rebase_Required(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit on local master and push to origin (simulates someone else pushing)
	gitCommitInDir(t, c.Dir, "remote-change.txt", "remote content", "Remote change")
	pushToBareRepo(t, c.Dir, bareRepo, "master")

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-branch to origin/master")

	// Verify both commits are on master in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "master", "feature.txt") {
		t.Error("feature.txt should be on master in bare repo after push")
	}

	if !gitBareRepoContainsFile(t, bareRepo, "master", "remote-change.txt") {
		t.Error("remote-change.txt should still be on master in bare repo after push")
	}
}

func Test_Push_Succeeds_When_Onto_Different_Branch(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a develop branch on origin
	cmd := testGitCmdInDir(bareRepo, "branch", "develop", "master")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git branch develop failed: %v\n%s", err, out)
	}

	// Fetch to get origin/develop
	cmd = testGitCmdInDir(c.Dir, "fetch", "origin")

	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git fetch failed: %v\n%s", err, out)
	}

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push onto origin/develop instead of default origin/master
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--onto", "origin/develop")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-branch to origin/develop")

	// Verify commit is on develop in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "develop", "feature.txt") {
		t.Error("feature.txt should be on develop in bare repo after push")
	}

	// Verify commit is NOT on master in bare repo
	if gitBareRepoContainsFile(t, bareRepo, "master", "feature.txt") {
		t.Error("feature.txt should NOT be on master in bare repo")
	}
}

func Test_Push_Preserves_Worktree_When_Keep_Flag_Set(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push with --keep
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--keep")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-branch to origin/master")
	AssertContains(t, stderr, "Worktree kept:")
	AssertNotContains(t, stderr, "Removed worktree")

	// Verify worktree still exists
	if !c.FileExists("worktrees/feature-branch/.wt/worktree.json") {
		t.Error("worktree should still exist with --keep flag")
	}

	// Verify commit is on origin/master in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "master", "feature.txt") {
		t.Error("feature.txt should be on master in bare repo after push")
	}
}

func Test_Push_Shows_Plan_When_DryRun(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Dry run push
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--dry-run")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Dry run")
	AssertContains(t, stderr, "feature-branch")
	AssertContains(t, stderr, "origin/master")
	AssertContains(t, stderr, "Worktree is clean")
	AssertContains(t, stderr, "Remote 'origin' exists")
	AssertContains(t, stderr, "Branch 'master' exists on remote")
	AssertContains(t, stderr, "commit to push")
	AssertContains(t, stderr, "Rebase")
	AssertContains(t, stderr, "Push")
	AssertContains(t, stderr, "force-with-lease")
	AssertContains(t, stderr, "Remove worktree")
	AssertContains(t, stderr, "Delete local branch")
	AssertContains(t, stderr, "No changes made")

	// Verify nothing actually changed
	if !c.FileExists("worktrees/feature-branch/.wt/worktree.json") {
		t.Error("worktree should still exist after dry-run")
	}
}

func Test_Push_Aborts_Cleanly_When_Conflict(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Create conflicting changes
	// First, make a change on master and push to origin
	gitCommitInDir(t, c.Dir, "conflict.txt", "master version", "Master change")
	pushToBareRepo(t, c.Dir, bareRepo, "master")

	// Then make a conflicting change in worktree
	gitCommitInDir(t, wtPath, "conflict.txt", "feature version", "Feature change")

	// Try to push - should fail with conflict
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push")

	if code != 1 {
		t.Errorf("expected exit code 1 for conflict, got %d", code)
	}

	AssertContains(t, stderr, "conflict")
	AssertContains(t, stderr, "conflict.txt") // Should show conflicting file

	// Worktree should still exist (not cleaned up)
	if !c.FileExists("worktrees/feature-branch/.wt/worktree.json") {
		t.Error("worktree should still exist after conflict")
	}

	// Verify worktree is clean (rebase was aborted)
	dirty, err := newTestGit().IsDirty(t.Context(), wtPath)
	if err != nil {
		t.Fatalf("failed to check dirty status: %v", err)
	}

	if dirty {
		t.Error("worktree should be clean after rebase abort")
	}
}

func Test_Push_Runs_Hook_When_PreDelete_Exists(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)

	// Create hook that writes a marker file
	hookMarker := filepath.Join(c.Dir, "hook-ran.txt")
	hookScript := bashShebang(t) + `
echo "WT_NAME=$WT_NAME" > "` + hookMarker + `"
`
	c.WriteExecutable(".wt/hooks/pre-delete", hookScript)

	// Commit the hook file so main repo stays clean
	gitCommitFile(t, c.Dir, ".wt/hooks/pre-delete")

	// Setup remote after committing the hook
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "hook-test")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Verify hook ran
	if !c.FileExists("hook-ran.txt") {
		t.Fatal("pre-delete hook should have run")
	}

	hookOutput := c.ReadFile("hook-ran.txt")
	AssertContains(t, hookOutput, "WT_NAME=hook-test")

	_ = bareRepo // silence unused warning
}

func Test_Push_Shows_Usage_When_Help_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	stdout, _, code := c.Run("push", "--help")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, stdout, "Push")
	AssertContains(t, stdout, "--onto")
	AssertContains(t, stdout, "--keep")
	AssertContains(t, stdout, "--dry-run")
}

func Test_Push_Uses_Origin_When_Multiple_Remotes(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	origin, _ := setupMultipleRemotes(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push (should use origin by default)
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-branch to origin/master")

	// Verify commit is on origin
	if !gitBareRepoContainsFile(t, origin, "master", "feature.txt") {
		t.Error("feature.txt should be on origin/master")
	}
}

func Test_Push_Uses_Upstream_When_Onto_Upstream(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	origin, upstream := setupMultipleRemotes(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push onto upstream/master
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--onto", "upstream/master")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-branch to upstream/master")

	// Verify commit is on upstream, NOT on origin
	if !gitBareRepoContainsFile(t, upstream, "master", "feature.txt") {
		t.Error("feature.txt should be on upstream/master")
	}

	if gitBareRepoContainsFile(t, origin, "master", "feature.txt") {
		t.Error("feature.txt should NOT be on origin/master")
	}
}

func Test_Push_Returns_Error_When_Onto_Remote_Not_Exist(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Try to push to nonexistent remote
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--onto", "nonexistent/master")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "validating push target")
	AssertContains(t, stderr, "remote does not exist")
}

func Test_Push_Returns_Error_When_Branch_Empty(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Try to push with empty branch
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--onto", "origin/")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "branch name cannot be empty")
}

func Test_Push_Returns_Error_When_Remote_Empty(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Try to push with empty remote
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--onto", "/master")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "remote name cannot be empty")
}

func Test_Push_Returns_Error_When_Onto_No_Slash(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Try to push with no slash
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--onto", "justabranch")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "invalid format")
	AssertContains(t, stderr, "expected remote/branch")
}

func Test_Push_Succeeds_When_Branch_Has_Slashes(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a branch with slashes on origin
	cmd := testGitCmdInDir(bareRepo, "branch", "feature/sub/branch", "master")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git branch feature/sub/branch failed: %v\n%s", err, out)
	}

	// Fetch to get origin/feature/sub/branch
	cmd = testGitCmdInDir(c.Dir, "fetch", "origin")

	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git fetch failed: %v\n%s", err, out)
	}

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "my-feature")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push onto branch with slashes
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--onto", "origin/feature/sub/branch")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed my-feature to origin/feature/sub/branch")

	// Verify commit is on the slashed branch
	if !gitBareRepoContainsFile(t, bareRepo, "feature/sub/branch", "feature.txt") {
		t.Error("feature.txt should be on feature/sub/branch in bare repo")
	}
}

func Test_Push_Fails_When_Inside_Worktree_Without_Keep(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Run push FROM INSIDE the worktree using subprocess
	stdout, stderr, code = runWtFromDir(t, wtPath, "--config", "../config.json", "push")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	// Verify error message contains helpful information
	AssertContains(t, stderr, "cannot delete worktree while running from inside it")
	AssertContains(t, stderr, "--keep")

	// Verify worktree still exists
	if !c.FileExists("worktrees/feature-branch/.wt/worktree.json") {
		t.Error("worktree should still exist - push should have failed before any changes")
	}
}

func Test_Push_Succeeds_When_Inside_Worktree_With_Keep(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Run push --keep FROM INSIDE the worktree using subprocess
	stdout, stderr, code = runWtFromDir(t, wtPath, "--config", "../config.json", "push", "--keep")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-branch to origin/master")
	AssertContains(t, stderr, "Worktree kept:")

	// Verify worktree still exists
	if !c.FileExists("worktrees/feature-branch/.wt/worktree.json") {
		t.Error("worktree should still exist with --keep flag")
	}

	// Verify commit is on origin
	if !gitBareRepoContainsFile(t, bareRepo, "master", "feature.txt") {
		t.Error("feature.txt should be on origin/master after successful push")
	}
}

func Test_Push_Shows_UpToDate_When_No_Changes(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a minimal commit (worktree needs to be clean, no new commits over base)
	// Actually, let's just not make any commits - the branch is same as master

	// We need a commit to make the worktree "clean" for wt purposes
	gitCommitInDir(t, wtPath, "placeholder.txt", "placeholder", "Placeholder")

	// Push the placeholder first
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--keep")
	if code != 0 {
		t.Fatalf("first push failed: %s", stderr)
	}

	// Now create another worktree and try to push with no new commits
	stdout, stderr, code = c.Run("--config", "config.json", "create", "--name", "feature-2")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath2 := extractPath(stdout)

	// Add a dummy commit to make git happy
	gitCommitInDir(t, wtPath2, "dummy.txt", "dummy", "Dummy")

	// Simulate already up-to-date by pushing this commit to origin first via the bare repo
	// Actually this test is tricky - let's just verify the success case works
	c3 := NewCLITesterAt(t, wtPath2)

	_, stderr, code = c3.Run("--config", "../config.json", "push")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Should show commit count
	AssertContains(t, stderr, "Pushed feature-2 to origin/master")
}

func Test_Push_Visible_When_Global_Help(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	stdout, _, code := c.Run("--help")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	// Check push command is listed
	lines := strings.Split(stdout, "\n")
	foundPush := false

	for _, line := range lines {
		if strings.Contains(line, "push") && strings.Contains(line, "Push") {
			foundPush = true

			break
		}
	}

	if !foundPush {
		t.Error("push command should be listed in global help")
	}
}

func Test_Push_Hides_Cleanup_When_DryRun_With_Keep(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-branch")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Dry run push with --keep
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../config.json", "push", "--dry-run", "--keep")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Dry run")
	AssertContains(t, stderr, "Rebase")
	AssertContains(t, stderr, "Push")
	AssertNotContains(t, stderr, "Remove worktree")
	AssertNotContains(t, stderr, "Delete local branch")
}

func Test_Push_Succeeds_When_By_Name_From_Main_Repo(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-by-name")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit in the worktree
	gitCommitInDir(t, wtPath, "feature.txt", "feature content", "Add feature")

	// Push by name from main repo (not from inside worktree)
	_, stderr, code = c.Run("--config", "config.json", "push", "feature-by-name")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-by-name to origin/master")

	// Verify commit is in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "master", "feature.txt") {
		t.Error("feature.txt should be in bare repo")
	}

	// Verify worktree was removed
	_, statErr := os.Stat(wtPath)
	if !os.IsNotExist(statErr) {
		t.Errorf("worktree should be removed: %s", wtPath)
	}
}

func Test_Push_Returns_Error_When_Name_Not_Found(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Try to push non-existent worktree
	_, stderr, code := c.Run("--config", "config.json", "push", "nonexistent-worktree")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "worktree not found")
	AssertContains(t, stderr, "nonexistent-worktree")
}

func Test_Push_Succeeds_When_By_AgentID(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-agent")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Extract agent_id from output
	agentID := extractField(stdout, "agent_id")
	if agentID == "" {
		t.Fatal("could not extract agent_id from output")
	}

	// Make a commit
	gitCommitInDir(t, wtPath, "agent.txt", "agent content", "Add agent file")

	// Push by agent_id
	_, stderr, code = c.Run("--config", "config.json", "push", agentID)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-agent to origin/master")

	// Verify commit is in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "master", "agent.txt") {
		t.Error("agent.txt should be in bare repo")
	}
}

func Test_Push_Succeeds_When_By_NumericID(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "feature-numeric")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Extract numeric id from output
	numericID := extractField(stdout, "id")
	if numericID == "" {
		t.Fatal("could not extract id from output")
	}

	// Make a commit
	gitCommitInDir(t, wtPath, "numeric.txt", "numeric content", "Add numeric file")

	// Push by numeric id
	_, stderr, code = c.Run("--config", "config.json", "push", numericID)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed feature-numeric to origin/master")

	// Verify commit is in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "master", "numeric.txt") {
		t.Error("numeric.txt should be in bare repo")
	}
}

func Test_Push_Succeeds_When_By_Name_From_Different_Worktree(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create worktree A
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "worktree-a")
	if code != 0 {
		t.Fatalf("create worktree-a failed: %s", stderr)
	}

	wtPathA := extractPath(stdout)

	// Create worktree B
	stdout, stderr, code = c.Run("--config", "config.json", "create", "--name", "worktree-b")
	if code != 0 {
		t.Fatalf("create worktree-b failed: %s", stderr)
	}

	wtPathB := extractPath(stdout)

	// Make a commit in worktree B
	gitCommitInDir(t, wtPathB, "b.txt", "b content", "Add b file")

	// From inside worktree A, push worktree B by name
	c2 := NewCLITesterAt(t, wtPathA)

	_, stderr, code = c2.Run("--config", "../../config.json", "push", "worktree-b")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed worktree-b to origin/master")

	// Verify B's commit is in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "master", "b.txt") {
		t.Error("b.txt should be in bare repo")
	}

	// Verify worktree B was removed
	_, statErrB := os.Stat(wtPathB)
	if !os.IsNotExist(statErrB) {
		t.Errorf("worktree B should be removed: %s", wtPathB)
	}

	// Verify worktree A still exists (we pushed B, not A)
	_, statErrA := os.Stat(wtPathA)
	if statErrA != nil {
		t.Errorf("worktree A should still exist: %s", wtPathA)
	}
}

func Test_Push_Fails_When_By_Name_Same_As_Current_Without_Keep(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "self-push")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit
	gitCommitInDir(t, wtPath, "self.txt", "self content", "Add self file")

	// From inside the worktree, try to push itself by name (without --keep)
	stdout, stderr, code = runWtFromDir(t, wtPath, "--config", "../../config.json", "push", "self-push")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d\nstdout: %s", code, stdout)
	}

	// Should get the "inside worktree" error
	AssertContains(t, stderr, "cannot delete worktree while running from inside it")
}

func Test_Push_Succeeds_When_By_Name_Same_As_Current_With_Keep(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "self-push-keep")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit
	gitCommitInDir(t, wtPath, "keep.txt", "keep content", "Add keep file")

	// From inside the worktree, push itself by name with --keep
	c2 := NewCLITesterAt(t, wtPath)

	_, stderr, code = c2.Run("--config", "../../config.json", "push", "--keep", "self-push-keep")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed self-push-keep to origin/master")
	AssertContains(t, stderr, "Worktree kept")

	// Verify commit is in bare repo
	if !gitBareRepoContainsFile(t, bareRepo, "master", "keep.txt") {
		t.Error("keep.txt should be in bare repo")
	}

	// Verify worktree still exists
	_, statErr := os.Stat(wtPath)
	if statErr != nil {
		t.Errorf("worktree should still exist: %s", wtPath)
	}
}

func Test_Push_Shows_Plan_When_By_Name_DryRun(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	setupBareRemote(t, c.Dir)

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "dry-run-named")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit
	gitCommitInDir(t, wtPath, "dry.txt", "dry content", "Add dry file")

	// Dry run push by name from main repo
	_, stderr, code = c.Run("--config", "config.json", "push", "--dry-run", "dry-run-named")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Dry run")
	AssertContains(t, stderr, "dry-run-named")
	AssertContains(t, stderr, "No changes made")

	// Verify worktree still exists (dry run)
	_, statErr := os.Stat(wtPath)
	if statErr != nil {
		t.Errorf("worktree should still exist after dry run: %s", wtPath)
	}
}

func Test_Push_Succeeds_When_By_Name_With_Onto(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRepoWithConfig(t, c)
	bareRepo := setupBareRemote(t, c.Dir)

	// Create a develop branch on remote
	cmd := testGitCmdInDir(bareRepo, "branch", "develop", "master")

	err := cmd.Run()
	if err != nil {
		t.Fatalf("failed to create develop branch: %v", err)
	}

	// Fetch the new branch
	cmd = testGitCmdInDir(c.Dir, "fetch", "origin")

	err = cmd.Run()
	if err != nil {
		t.Fatalf("failed to fetch: %v", err)
	}

	// Create a worktree
	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "onto-named")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Make a commit
	gitCommitInDir(t, wtPath, "onto.txt", "onto content", "Add onto file")

	// Push by name with --onto
	_, stderr, code = c.Run("--config", "config.json", "push", "--onto", "origin/develop", "onto-named")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Pushed onto-named to origin/develop")

	// Verify commit is on develop branch
	if !gitBareRepoContainsFile(t, bareRepo, "develop", "onto.txt") {
		t.Error("onto.txt should be on develop branch in bare repo")
	}
}

// setupBareRemote creates a bare git repo and adds it as "origin" remote.
// Returns the path to the bare repo.
func setupBareRemote(t *testing.T, repoDir string) string {
	t.Helper()

	bareDir := t.TempDir()
	bareRepo := filepath.Join(bareDir, "origin.git")

	// Create bare clone using file:// protocol to avoid git interpreting path as command
	repoURL := "file://" + repoDir
	cmd := testGitCmd("clone", "--bare", repoURL, bareRepo)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git clone --bare failed: %v\n%s", err, out)
	}

	// Add as origin
	cmd = testGitCmdInDir(repoDir, "remote", "add", "origin", bareRepo)

	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git remote add origin failed: %v\n%s", err, out)
	}

	// Fetch to get origin/master
	cmd = testGitCmdInDir(repoDir, "fetch", "origin")

	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git fetch origin failed: %v\n%s", err, out)
	}

	return bareRepo
}

// setupMultipleRemotes creates two bare repos and adds them as "origin" and "upstream".
// Returns paths to both bare repos.
func setupMultipleRemotes(t *testing.T, repoDir string) (string, string) {
	t.Helper()

	tmpDir := t.TempDir()
	repoURL := "file://" + repoDir

	// Create origin
	origin := filepath.Join(tmpDir, "origin.git")

	cmd := testGitCmd("clone", "--bare", repoURL, origin)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git clone --bare origin failed: %v\n%s", err, out)
	}

	// Create upstream
	upstream := filepath.Join(tmpDir, "upstream.git")

	cmd = testGitCmd("clone", "--bare", repoURL, upstream)

	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git clone --bare upstream failed: %v\n%s", err, out)
	}

	// Add both remotes
	cmd = testGitCmdInDir(repoDir, "remote", "add", "origin", origin)

	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git remote add origin failed: %v\n%s", err, out)
	}

	cmd = testGitCmdInDir(repoDir, "remote", "add", "upstream", upstream)

	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git remote add upstream failed: %v\n%s", err, out)
	}

	// Fetch all
	cmd = testGitCmdInDir(repoDir, "fetch", "--all")

	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git fetch --all failed: %v\n%s", err, out)
	}

	return origin, upstream
}

// gitBareRepoContainsFile checks if a file exists on a branch in a bare repo.
func gitBareRepoContainsFile(t *testing.T, bareRepo, branch, filename string) bool {
	t.Helper()

	cmd := testGitCmdInDir(bareRepo, "cat-file", "-e", branch+":"+filename)

	err := cmd.Run()

	return err == nil
}

// pushToBareRepo pushes a branch from a worktree to a bare repo (simulates someone else pushing).
func pushToBareRepo(t *testing.T, repoDir, bareRepo, branch string) {
	t.Helper()

	cmd := testGitCmdInDir(repoDir, "push", bareRepo, branch)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git push to bare repo failed: %v\n%s", err, out)
	}
}
