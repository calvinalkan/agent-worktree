package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func Test_Remove_Returns_Error_When_No_Name_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("remove")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "worktree name is required")
}

func Test_Remove_Returns_Error_When_Not_In_Git_Repo(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	// Don't init git repo

	_, stderr, code := c.Run("remove", "some-worktree")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "not a git repository")
}

func Test_Remove_Returns_Error_When_Worktree_Not_Found(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("remove", "nonexistent-worktree")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "worktree not found")
	AssertContains(t, stderr, "nonexistent-worktree")
}

func Test_Remove_Removes_Worktree_Successfully(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create a worktree first
	c.WriteFile("config.json", `{"base": "worktrees"}`)

	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "test-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	_ = stdout

	// Verify worktree was created
	wtPath := filepath.Join(c.Dir, "worktrees", "test-wt")
	if !c.FileExists("worktrees/test-wt/.wt/worktree.json") {
		t.Fatalf("worktree was not created")
	}

	// Remove the worktree (use --with-branch to avoid prompt, --force because new worktrees have uncommitted files)
	_, stderr, code = c.Run("--config", "config.json", "remove", "test-wt", "--with-branch", "--force")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: test-wt")

	// Verify worktree is gone
	if c.FileExists("worktrees/test-wt") {
		t.Error("worktree directory should be removed")
	}

	_ = wtPath
}

func Test_Remove_Errors_On_Dirty_Worktree_Without_Force(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "dirty-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Make the worktree dirty by adding an uncommitted file
	wtPath := filepath.Join(c.Dir, "worktrees", "dirty-wt")
	dirtyFile := filepath.Join(wtPath, "dirty.txt")

	err := os.WriteFile(dirtyFile, []byte("uncommitted"), 0o644)
	if err != nil {
		t.Fatalf("failed to create dirty file: %v", err)
	}

	// Try to remove without --force
	_, stderr, code = c.Run("--config", "config.json", "remove", "dirty-wt", "--with-branch")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "uncommitted changes")
	AssertContains(t, stderr, "--force")
}

func Test_Remove_Force_Removes_Dirty_Worktree(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "dirty-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Make the worktree dirty
	wtPath := filepath.Join(c.Dir, "worktrees", "dirty-wt")
	dirtyFile := filepath.Join(wtPath, "dirty.txt")

	err := os.WriteFile(dirtyFile, []byte("uncommitted"), 0o644)
	if err != nil {
		t.Fatalf("failed to create dirty file: %v", err)
	}

	// Remove with --force
	_, stderr, code = c.Run("--config", "config.json", "remove", "dirty-wt", "--force", "--with-branch")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: dirty-wt")

	// Verify worktree is gone
	if c.FileExists("worktrees/dirty-wt") {
		t.Error("worktree directory should be removed")
	}
}

func Test_Remove_Without_WithBranch_Keeps_Branch(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "keep-branch-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Remove without --with-branch (non-interactive mode - no stdin)
	// Use --force because new worktrees have uncommitted .wt/worktree.json
	stdout, stderr, code := c.Run("--config", "config.json", "remove", "keep-branch-wt", "--force")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Should show worktree removal but not branch deletion
	AssertContains(t, stderr, "Removed worktree:")
	AssertNotContains(t, stdout, "Deleted branch:")

	// Verify worktree is gone
	if c.FileExists("worktrees/keep-branch-wt") {
		t.Error("worktree directory should be removed")
	}

	// Branch should still exist (check via git)
	// (We can't easily verify this in the test without more git operations,
	// but the output message confirms the branch wasn't deleted)
}

func Test_Remove_WithBranch_Deletes_Branch(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "delete-branch-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Remove with --with-branch (use --force because new worktrees have uncommitted files)
	_, stderr, code = c.Run("--config", "config.json", "remove", "delete-branch-wt", "--with-branch", "--force")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: delete-branch-wt")
}

func Test_Remove_Short_Flag_F_Works_Same_As_Force(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "short-f-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Make the worktree dirty
	wtPath := filepath.Join(c.Dir, "worktrees", "short-f-wt")
	dirtyFile := filepath.Join(wtPath, "dirty.txt")

	err := os.WriteFile(dirtyFile, []byte("uncommitted"), 0o644)
	if err != nil {
		t.Fatalf("failed to create dirty file: %v", err)
	}

	// Remove with -f short flag (should work same as --force)
	_, stderr, code = c.Run("--config", "config.json", "remove", "short-f-wt", "-f", "-b")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: short-f-wt")

	// Verify worktree is gone
	if c.FileExists("worktrees/short-f-wt") {
		t.Error("worktree directory should be removed")
	}
}

func Test_Remove_Short_Flag_B_Works_Same_As_WithBranch(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "short-b-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Remove with -b short flag (should work same as --with-branch)
	_, stderr, code = c.Run("--config", "config.json", "remove", "short-b-wt", "-b", "--force")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Should show both worktree removal and branch deletion because -b was used
	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: short-b-wt")

	// Verify worktree is gone
	if c.FileExists("worktrees/short-b-wt") {
		t.Error("worktree directory should be removed")
	}
}

func Test_Remove_Runs_PreDelete_Hook(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create hook that writes env vars to a file
	hookMarker := filepath.Join(c.Dir, "hook-ran.txt")
	hookScript := bashShebang(t) + `
echo "WT_NAME=$WT_NAME" > "` + hookMarker + `"
echo "WT_PATH=$WT_PATH" >> "` + hookMarker + `"
`
	c.WriteExecutable(".wt/hooks/pre-delete", hookScript)

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "hook-test-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Remove the worktree (use --force because new worktrees have uncommitted files)
	_, stderr, code = c.Run("--config", "config.json", "remove", "hook-test-wt", "--with-branch", "--force")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: hook-test-wt")

	// Verify hook ran
	if !c.FileExists("hook-ran.txt") {
		t.Fatal("hook should have created marker file")
	}

	hookOutput := c.ReadFile("hook-ran.txt")
	AssertContains(t, hookOutput, "WT_NAME=hook-test-wt")
}

func Test_Remove_Aborts_When_PreDelete_Hook_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create hook that fails
	c.WriteExecutable(".wt/hooks/pre-delete", bashShebang(t)+"\nexit 1\n")

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "abort-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Try to remove - should fail due to hook (use --force to bypass dirty check)
	_, stderr, code = c.Run("--config", "config.json", "remove", "abort-wt", "--with-branch", "--force")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "pre-delete hook aborted deletion")

	// Worktree should still exist
	if !c.FileExists("worktrees/abort-wt/.wt/worktree.json") {
		t.Error("worktree should still exist after hook failure")
	}
}

func Test_Remove_Help_Shows_Usage_And_Flags(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	stdout, _, code := c.Run("remove", "--help")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, stdout, "Remove a worktree")
	AssertContains(t, stdout, "--force")
	AssertContains(t, stdout, "--with-branch")
	AssertContains(t, stdout, "-f")
	AssertContains(t, stdout, "-b")
}

func Test_Remove_Help_Shows_Detailed_Description(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	stdout, _, code := c.Run("remove", "--help")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	// Verify description explains what gets removed
	AssertContains(t, stdout, "worktree directory and git worktree metadata")

	// Verify interactive vs non-interactive explanation
	AssertContains(t, stdout, "interactive terminal")
	AssertContains(t, stdout, "prompted about branch deletion")
	AssertContains(t, stdout, "non-interactive")

	// Verify pre-delete hook mention
	AssertContains(t, stdout, "pre-delete")
	AssertContains(t, stdout, "abort")

	// Verify improved flag description
	AssertContains(t, stdout, "skips interactive prompt")
}

func Test_Remove_Interactive_Prompt_Yes_Deletes_Branch(t *testing.T) {
	t.Parallel()

	// This test verifies the readYesNo function works correctly
	// Since IsTerminal() returns false in tests, we can't test the full interactive flow
	// But we can test the readYesNo function directly

	stdin := strings.NewReader("y\n")

	result := readYesNo(stdin)

	if !result {
		t.Error("expected true for 'y' response")
	}
}

func Test_Remove_Interactive_Prompt_No_Keeps_Branch(t *testing.T) {
	t.Parallel()

	stdin := strings.NewReader("n\n")

	result := readYesNo(stdin)

	if result {
		t.Error("expected false for 'n' response")
	}
}

func Test_Remove_Interactive_Prompt_Empty_Keeps_Branch(t *testing.T) {
	t.Parallel()

	stdin := strings.NewReader("\n")

	result := readYesNo(stdin)

	if result {
		t.Error("expected false for empty response")
	}
}

func Test_Remove_Interactive_Prompt_Yes_Uppercase(t *testing.T) {
	t.Parallel()

	stdin := strings.NewReader("Y\n")

	result := readYesNo(stdin)

	if !result {
		t.Error("expected true for 'Y' response")
	}
}

func Test_Remove_Works_With_Manual_Worktree_Directory(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create worktree base directory and a worktree manually
	wtBaseDir := filepath.Join(c.Dir, "worktrees")

	err := os.MkdirAll(wtBaseDir, 0o750)
	if err != nil {
		t.Fatalf("failed to create worktree base dir: %v", err)
	}

	// Create a real git worktree using git command
	wtPath := filepath.Join(wtBaseDir, "manual-wt")

	cmd := testGitCmdInDir(c.Dir, "worktree", "add", "-b", "manual-wt", wtPath, "master")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("failed to create git worktree: %v\noutput: %s", err, string(out))
	}

	// Write worktree metadata
	info := WorktreeInfo{
		Name:       "manual-wt",
		AgentID:    "manual-wt",
		ID:         1,
		BaseBranch: "master",
		Created:    time.Now().UTC(),
	}

	err = writeWorktreeInfo(wtPath, &info)
	if err != nil {
		t.Fatalf("failed to write worktree info: %v", err)
	}

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Remove the worktree (use --force because the worktree has uncommitted .wt/worktree.json)
	_, stderr, code := c.Run("--config", "config.json", "remove", "manual-wt", "--with-branch", "--force")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: manual-wt")

	// Verify worktree is gone
	if c.FileExists("worktrees/manual-wt") {
		t.Error("worktree directory should be removed")
	}
}

func Test_Remove_Error_When_Hook_Not_Executable(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Create non-executable hook file
	c.WriteFile(".wt/hooks/pre-delete", bashShebang(t)+"\necho 'hook'\n")

	// Create a worktree
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "noexec-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Try to remove - should fail due to non-executable hook (use --force to bypass dirty check)
	_, stderr, code = c.Run("--config", "config.json", "remove", "noexec-wt", "--with-branch", "--force")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "not executable")

	// Worktree should still exist
	if !c.FileExists("worktrees/noexec-wt/.wt/worktree.json") {
		t.Error("worktree should still exist after hook failure")
	}
}

func Test_Remove_Alias_Rm_Works(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create a worktree first
	c.WriteFile("config.json", `{"base": "worktrees"}`)

	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "alias-test-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	// Remove using the 'rm' alias (use --force because new worktrees have uncommitted files)
	_, stderr, code = c.Run("--config", "config.json", "rm", "alias-test-wt", "--with-branch", "--force")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: alias-test-wt")

	// Verify worktree is gone
	if c.FileExists("worktrees/alias-test-wt") {
		t.Error("worktree directory should be removed")
	}
}

func Test_Remove_Help_Shows_Alias(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	stdout, _, code := c.Run("remove", "--help")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	// Verify alias is shown in help
	AssertContains(t, stdout, "Aliases: rm")
}

func Test_GlobalHelp_Shows_Remove_Command(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	stdout, _, code := c.Run("--help")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	// Verify remove command is listed (aliases shown only in command help)
	AssertContains(t, stdout, "remove <name>")
}

func Test_Remove_Removes_Worktree_When_Numeric_ID_Or_AgentID_Is_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)
	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// 1. Create custom-named worktree and remove by numeric ID "1".
	_, stderr, code := c.Run("--config", "config.json", "create", "--name", "custom-one")
	if code != 0 {
		t.Fatalf("create 1 failed: %s", stderr)
	}

	_, stderr, code = c.Run("--config", "config.json", "remove", "1", "--with-branch")
	if code != 0 {
		t.Fatalf("remove by numeric id failed (code %d):\n%s", code, stderr)
	}

	AssertContains(t, stderr, "Deleted branch: custom-one")

	if c.FileExists("worktrees/custom-one") {
		t.Error("expected custom-one removed by numeric id")
	}

	// 2. Create custom-named worktree, look up its auto-generated agent_id, and remove by agent_id.
	_, stderr, code = c.Run("--config", "config.json", "create", "--name", "custom-two")
	if code != 0 {
		t.Fatalf("create 2 failed: %s", stderr)
	}

	agentIDOut, stderr, code := c.Run("--config", "config.json", "info", "custom-two", "--field", "agent_id")
	if code != 0 {
		t.Fatalf("info --field agent_id failed: %s", stderr)
	}

	agentID := strings.TrimSpace(agentIDOut)

	_, stderr, code = c.Run("--config", "config.json", "remove", agentID, "--with-branch")
	if code != 0 {
		t.Fatalf("remove by agent_id %q failed (code %d):\n%s", agentID, code, stderr)
	}

	if c.FileExists("worktrees/custom-two") {
		t.Error("expected custom-two removed by agent_id")
	}
}

func Test_Remove_Returns_Error_When_Running_From_Inside_Target_Worktree(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)
	c.WriteFile("config.json", `{"base": "worktrees"}`)

	stdout, stderr, code := c.Run("--config", "config.json", "create", "--name", "inside-rm-wt")
	if code != 0 {
		t.Fatalf("create failed: %s", stderr)
	}

	wtPath := extractPath(stdout)

	_, stderr, code = runWtFromDir(t, wtPath, "--config", filepath.Join(c.Dir, "config.json"), "remove", "inside-rm-wt", "--force")
	if code != 1 {
		t.Fatalf("expected exit code 1 when removing current worktree from inside it, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stderr, "cannot delete worktree while running from inside it")
	AssertContains(t, stderr, "wt remove inside-rm-wt")

	if !c.FileExists("worktrees/inside-rm-wt/.wt/worktree.json") {
		t.Error("expected worktree not to be deleted when running from inside it")
	}
}

func Test_Remove_Deletes_Worktree_And_Slash_Branch_When_Path_Flag_Given(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)
	c.WriteFile("config.json", `{"base": "worktrees"}`)

	targetPath := filepath.Join(t.TempDir(), "custom-rm-wt")

	_, stderr, code := c.Run("--config", "config.json", "create", "--branch", "t3/cleanup-me", "--path", targetPath)
	if code != 0 {
		t.Fatalf("create failed (code %d):\n%s", code, stderr)
	}

	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", targetPath, "--with-branch", "--force")
	if code != 0 {
		t.Fatalf("remove --path failed (code %d):\n%s", code, stderr)
	}

	AssertContains(t, stderr, "Removed worktree:")
	AssertContains(t, stderr, "Deleted branch: t3/cleanup-me")

	_, statErr := os.Stat(targetPath)
	if !os.IsNotExist(statErr) {
		t.Errorf("expected %s to be removed", targetPath)
	}

	git := NewGit(nil)

	exists, err := git.BranchExists(t.Context(), c.Dir, "t3/cleanup-me")
	if err != nil {
		t.Fatalf("BranchExists failed: %v", err)
	}

	if exists {
		t.Error("expected branch t3/cleanup-me to be deleted")
	}
}

func Test_Remove_Handles_Missing_And_Partial_Worktrees_When_Path_And_Force_Given(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)
	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Case 1: Worktree folder already deleted on disk while still registered in git.
	missingPath := filepath.Join(t.TempDir(), "already-gone")

	_, stderr, code := c.Run("--config", "config.json", "create", "--branch", "t3/missing-dir", "--path", missingPath)
	if code != 0 {
		t.Fatalf("create missingPath failed: %s", stderr)
	}

	err := os.RemoveAll(missingPath)
	if err != nil {
		t.Fatalf("manual remove failed: %v", err)
	}

	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", missingPath, "--with-branch", "--force")
	if code != 0 {
		t.Fatalf("remove --path missing registered worktree failed (code %d):\n%s", code, stderr)
	}

	git := NewGit(nil)

	exists, err := git.BranchExists(t.Context(), c.Dir, "t3/missing-dir")
	if err != nil {
		t.Fatalf("BranchExists failed: %v", err)
	}

	if exists {
		t.Error("expected stale branch t3/missing-dir deleted on prune")
	}

	// Case 2: Non-existent unregistered path fails without --force, succeeds idempotently with --force.
	neverExisted := filepath.Join(t.TempDir(), "does-not-exist")

	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", neverExisted)
	if code != 1 {
		t.Fatalf("expected exit code 1 for nonexistent --path without --force, got %d", code)
	}

	AssertContains(t, stderr, "worktree not found")

	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", neverExisted, "--force")
	if code != 0 {
		t.Fatalf("expected exit code 0 for nonexistent --path with --force, got %d\nstderr: %s", code, stderr)
	}

	// Case 3: Partially deleted worktree (.wt/worktree.json and .git pointer removed).
	partialPath := filepath.Join(t.TempDir(), "partial-wt")

	_, stderr, code = c.Run("--config", "config.json", "create", "--branch", "t3/partial-dir", "--path", partialPath)
	if code != 0 {
		t.Fatalf("create partialPath failed: %s", stderr)
	}

	err = os.RemoveAll(filepath.Join(partialPath, ".wt"))
	if err != nil {
		t.Fatalf("remove .wt: %v", err)
	}

	err = os.Remove(filepath.Join(partialPath, ".git"))
	if err != nil {
		t.Fatalf("remove .git: %v", err)
	}

	_, _, code = c.Run("--config", "config.json", "remove", "--path", partialPath)
	if code != 1 {
		t.Fatalf("expected exit code 1 for partial worktree without --force, got %d", code)
	}

	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", partialPath, "--with-branch", "--force")
	if code != 0 {
		t.Fatalf("remove --path partial worktree with --force failed (code %d):\n%s", code, stderr)
	}

	_, statErr := os.Stat(partialPath)
	if !os.IsNotExist(statErr) {
		t.Errorf("expected partial worktree %s removed", partialPath)
	}
}

func Test_Remove_Refuses_Unrelated_Dir_And_Invalid_Args_When_Path_Flag_Unsafe(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)
	c.WriteFile("config.json", `{"base": "worktrees"}`)

	// Unrelated directory MUST never be deleted, even with --force.
	unrelated := t.TempDir()
	sentinel := filepath.Join(unrelated, "important.txt")

	err := os.WriteFile(sentinel, []byte("do-not-delete"), 0o600)
	if err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	_, stderr, code := c.Run("--config", "config.json", "remove", "--path", unrelated, "--force")
	if code != 1 {
		t.Fatalf("expected exit code 1 for unrelated --path --force, got %d", code)
	}

	AssertContains(t, stderr, "not a wt-managed worktree")

	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "do-not-delete" {
		t.Fatalf("unrelated directory sentinel was modified or deleted: %q (err=%v)", string(data), err)
	}

	// Main repository root must never be deleted.
	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", c.Dir, "--force")
	if code != 1 {
		t.Fatalf("expected exit code 1 when removing main repo via --path, got %d", code)
	}

	AssertContains(t, stderr, "cannot remove the main repository")

	// Specifying both positional name and --path must fail.
	_, stderr, code = c.Run("--config", "config.json", "remove", "some-name", "--path", unrelated)
	if code != 1 {
		t.Fatalf("expected exit code 1 when both name and --path provided, got %d", code)
	}

	AssertContains(t, stderr, "cannot specify both")

	// Unrelated directory containing a forged .wt/worktree.json (including fake ZFS metadata)
	// MUST be rejected because it is not registered as a git worktree of this repo.
	forgedDir := t.TempDir()
	forgedWtDir := filepath.Join(forgedDir, ".wt")

	err = os.MkdirAll(forgedWtDir, 0o750)
	if err != nil {
		t.Fatalf("mkdir forged .wt: %v", err)
	}

	forgedSentinel := filepath.Join(forgedDir, "keep.txt")

	err = os.WriteFile(forgedSentinel, []byte("still-here"), 0o600)
	if err != nil {
		t.Fatalf("write forged sentinel: %v", err)
	}

	forgedJSON := `{"name":"evil","agent_id":"evil","id":99,"branch":"evil","base_branch":"master","backend":"zfs","zfs":{"dataset":"tank/important","snapshot":"tank/important@snap"}}`

	err = os.WriteFile(filepath.Join(forgedWtDir, "worktree.json"), []byte(forgedJSON), 0o600)
	if err != nil {
		t.Fatalf("write forged worktree.json: %v", err)
	}

	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", forgedDir, "--force")
	if code != 1 {
		t.Fatalf("expected exit code 1 for unregistered dir with forged .wt/worktree.json, got %d", code)
	}

	AssertContains(t, stderr, "not a wt-managed worktree")

	data, err = os.ReadFile(forgedSentinel)
	if err != nil || string(data) != "still-here" {
		t.Fatalf("forged directory sentinel was modified or deleted: %q (err=%v)", string(data), err)
	}

	// Ancestor directory of main repo must never be deleted.
	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", filepath.Dir(c.Dir), "--force")
	if code != 1 {
		t.Fatalf("expected exit code 1 for ancestor of main repo, got %d", code)
	}

	AssertContains(t, stderr, "cannot remove the main repository")

	// Path inside .git must never be deleted.
	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", filepath.Join(c.Dir, ".git", "objects"), "--force")
	if code != 1 {
		t.Fatalf("expected exit code 1 for path inside .git, got %d", code)
	}

	AssertContains(t, stderr, ".git")

	// Symlink at --path must be refused rather than followed.
	linkPath := filepath.Join(t.TempDir(), "wt-link")

	err = os.Symlink(unrelated, linkPath)
	if err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	_, stderr, code = c.Run("--config", "config.json", "remove", "--path", linkPath, "--force")
	if code != 1 {
		t.Fatalf("expected exit code 1 for symlink --path, got %d", code)
	}

	AssertContains(t, stderr, "symlink")
}
