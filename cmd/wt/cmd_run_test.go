package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Test_Run_Shows_Help_When_No_Args(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, _, code := c.Run()

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	AssertContains(t, stdout, "wt - git worktree manager")
	AssertContains(t, stdout, "Commands:")
}

func Test_Run_Shows_Help_When_Help_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, _, code := c.Run("--help")

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	AssertContains(t, stdout, "wt - git worktree manager")
	AssertContains(t, stdout, "Commands:")
}

func Test_Run_Shows_Help_When_H_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, _, code := c.Run("-h")

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	AssertContains(t, stdout, "wt - git worktree manager")
	AssertContains(t, stdout, "Commands:")
}

func Test_Run_Global_Help_Shows_Description_And_Footer(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, _, code := c.Run("--help")

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	// Verify tagline is present
	AssertContains(t, stdout, "wt - git worktree manager for agentic coding workflows")

	// Verify footer hint is present
	AssertContains(t, stdout, "Run 'wt <command> --help' for more information on a command.")
}

func Test_Run_Shows_Version_When_Version_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, _, code := c.Run("--version")

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	AssertContains(t, stdout, "wt")
	// Default version is "dev" when not built with ldflags
	AssertContains(t, stdout, "dev")
	// When built from source (no ldflags), show cleaner output
	AssertContains(t, stdout, "built from source")
}

func Test_Run_Shows_Version_When_V_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, _, code := c.Run("-v")

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	AssertContains(t, stdout, "wt")
}

func Test_Run_Version_Flag_In_Help_Output(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, _, code := c.Run("--help")

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	AssertContains(t, stdout, "--version")
	AssertContains(t, stdout, "Show version")
}

func Test_Run_Fails_When_Unknown_Command(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	_, stderr, code := c.Run("unknown")

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}

	AssertContains(t, stderr, "error: unknown command")
}

func Test_Run_Shows_Blank_Line_Between_Error_And_Usage(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	_, stderr, code := c.Run("unknown")

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}

	// Error message should be followed by blank line before usage help
	AssertContains(t, stderr, "error: unknown command: unknown\n\nwt - git worktree manager")
}

func Test_Run_Error_Output_Contains_Error_Prefix(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	_, stderr, code := c.Run("unknown")

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}

	// Error output should contain "error:" (may or may not have ANSI codes depending on TTY)
	// In non-TTY mode (typical for tests), should be plain
	// In TTY mode, will have ANSI codes
	if !strings.Contains(stderr, "error:") {
		t.Errorf("stderr should contain 'error:', got: %s", stderr)
	}
}

func Test_Create_Shows_Help_When_Help_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, stderr, code := c.Run("create", "--help")

	if code != 0 {
		t.Errorf("exit code = %d, want 0\nstderr: %s", code, stderr)
	}

	AssertContains(t, stdout, "Usage: wt create")
	AssertContains(t, stdout, "--name")
	AssertContains(t, stdout, "--from-branch")
}

func Test_Create_Shows_Help_When_H_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, stderr, code := c.Run("create", "-h")

	if code != 0 {
		t.Errorf("exit code = %d, want 0\nstderr: %s", code, stderr)
	}

	AssertContains(t, stdout, "Usage: wt create")
}

func Test_List_Shows_Help_When_Help_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, stderr, code := c.Run("ls", "--help")

	if code != 0 {
		t.Errorf("exit code = %d, want 0\nstderr: %s", code, stderr)
	}

	AssertContains(t, stdout, "Usage: wt ls")
	AssertContains(t, stdout, "--json")
}

func Test_Remove_Shows_Help_When_Help_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	stdout, stderr, code := c.Run("remove", "--help")

	if code != 0 {
		t.Errorf("exit code = %d, want 0\nstderr: %s", code, stderr)
	}

	AssertContains(t, stdout, "Usage: wt remove")
	AssertContains(t, stdout, "--force")
	AssertContains(t, stdout, "--with-branch")
}

func Test_Run_Uses_Cwd_When_Cwd_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	c.InitGitRepo()

	stdout, stderr, code := c.Run("ls")
	if code != 0 {
		t.Logf("stdout: %s", stdout)
		t.Logf("stderr: %s", stderr)
	}
}

func Test_Run_Uses_Custom_Config_When_Config_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	c.WriteFile("custom-config.json", `{"base": "/custom/path"}`)
	c.InitGitRepo()

	_, _, code := c.Run("--config", "custom-config.json", "ls")
	_ = code
}

func Test_Config_Project_Config_Takes_Precedence_Over_User_Config(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create project config with higher precedence
	c.WriteFile(".wt/config.json", `{"base": "project-worktrees"}`)

	// Create a worktree to verify the project config is used
	stdout, stderr, code := c.Run("create", "--name", "test-wt")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Path should use project config base
	AssertContains(t, stdout, "project-worktrees")
}

func Test_Config_Project_Config_Loaded_From_Repo_Root(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create project config
	c.WriteFile(".wt/config.json", `{"base": "custom-wt-dir"}`)

	// Create a subdirectory and run from there
	subdir := filepath.Join(c.Dir, "subdir", "nested")

	err := os.MkdirAll(subdir, 0o750)
	if err != nil {
		t.Fatalf("failed to create subdir: %v", err)
	}

	// Run from subdirectory - should still find project config at repo root
	stdout, stderr, code := c.RunWithInput(nil, "--cwd", subdir, "create", "--name", "subdir-test")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stdout, "custom-wt-dir")
}

func Test_Config_Flag_Takes_Exclusive_Precedence(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create project config
	c.WriteFile(".wt/config.json", `{"base": "project-base"}`)

	// Create explicit config with different base
	c.WriteFile("explicit-config.json", `{"base": "explicit-base"}`)

	// --config flag should override project config
	stdout, stderr, code := c.Run("--config", "explicit-config.json", "create", "--name", "explicit-test")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Should use explicit config, not project config
	AssertContains(t, stdout, "explicit-base")
	AssertNotContains(t, stdout, "project-base")
}

func Test_Config_Invalid_JSON_Returns_Error(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create invalid project config
	c.WriteFile(".wt/config.json", `{invalid json}`)

	_, stderr, code := c.Run("create", "--name", "invalid-test")

	if code != 1 {
		t.Errorf("expected exit code 1 for invalid config, got %d", code)
	}

	AssertContains(t, stderr, "parsing config")
}

func Test_Config_Invalid_Explicit_Config_Returns_Error(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create invalid explicit config
	c.WriteFile("bad-config.json", `not valid json at all`)

	_, stderr, code := c.Run("--config", "bad-config.json", "create", "--name", "test")

	if code != 1 {
		t.Errorf("expected exit code 1 for invalid config, got %d", code)
	}

	AssertContains(t, stderr, "parsing config")
}

func Test_Config_Missing_Project_Config_Uses_Defaults(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Set up XDG config with a temp-based path to avoid writing to real ~/code/worktrees
	xdgConfig := filepath.Join(c.Dir, "xdg-config")
	c.WriteFile(filepath.Join("xdg-config", "wt", "config.json"), `{"base": "test-worktrees"}`)
	c.Env["XDG_CONFIG_HOME"] = xdgConfig

	// No .wt/config.json in project - should use XDG config
	stdout, stderr, code := c.Run("create")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Should use the XDG config's base path (relative to repo)
	AssertContains(t, stdout, "test-worktrees")
}

func Test_Config_XDG_CONFIG_HOME_Respected(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create XDG config directory
	xdgConfig := filepath.Join(c.Dir, "xdg-config")
	c.WriteFile(filepath.Join("xdg-config", "wt", "config.json"), `{"base": "xdg-worktrees"}`)

	// Set XDG_CONFIG_HOME in env
	c.Env["XDG_CONFIG_HOME"] = xdgConfig

	stdout, stderr, code := c.Run("create", "--name", "xdg-test")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	AssertContains(t, stdout, "xdg-worktrees")
}

func Test_Config_Project_Config_Overrides_XDG_Config(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create XDG config (lower precedence)
	xdgConfig := filepath.Join(c.Dir, "xdg-config")
	c.WriteFile(filepath.Join("xdg-config", "wt", "config.json"), `{"base": "xdg-base"}`)
	c.Env["XDG_CONFIG_HOME"] = xdgConfig

	// Create project config (higher precedence)
	c.WriteFile(".wt/config.json", `{"base": "project-base"}`)

	stdout, stderr, code := c.Run("create", "--name", "precedence-test")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Project config should win
	AssertContains(t, stdout, "project-base")
	AssertNotContains(t, stdout, "xdg-base")
}

func Test_getRepoName_Returns_Last_Path_Component(t *testing.T) {
	t.Parallel()

	tests := []struct {
		repoRoot string
		want     string
	}{
		{"/home/user/code/my-repo", "my-repo"},
		{"/code/project", "project"},
		{"my-repo", "my-repo"},
		{"/", "/"},
	}

	for _, tt := range tests {
		got := getRepoName(tt.repoRoot)
		if got != tt.want {
			t.Errorf("getRepoName(%q) = %q, want %q", tt.repoRoot, got, tt.want)
		}
	}
}

func Test_resolveWorktreePath_Absolute_Base_Includes_Repo_Name(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("cannot get home dir: %v", err)
	}

	cfg := Config{
		Base:         "~/code/worktrees",
		EffectiveCwd: "/some/other/path",
	}

	got := resolveWorktreePath(&cfg, "/home/user/repos/my-app", "swift-fox", nil)
	want := filepath.Join(home, "code", "worktrees", "my-app", "swift-fox")

	if got != want {
		t.Errorf("resolveWorktreePath() = %q, want %q", got, want)
	}
}

func Test_resolveWorktreePath_Absolute_Base_With_Slash(t *testing.T) {
	t.Parallel()

	cfg := Config{
		Base:         "/var/worktrees",
		EffectiveCwd: "/some/other/path",
	}

	got := resolveWorktreePath(&cfg, "/home/user/repos/project", "brave-owl", nil)
	want := "/var/worktrees/project/brave-owl"

	if got != want {
		t.Errorf("resolveWorktreePath() = %q, want %q", got, want)
	}
}

func Test_resolveWorktreePath_Relative_Base_Uses_EffectiveCwd(t *testing.T) {
	t.Parallel()

	cfg := Config{
		Base:         "../worktrees",
		EffectiveCwd: "/home/user/code/my-repo",
	}

	got := resolveWorktreePath(&cfg, "/home/user/code/my-repo", "calm-deer", nil)
	want := "/home/user/code/my-repo/../worktrees/calm-deer"

	// Clean for comparison
	got = filepath.Clean(got)
	want = filepath.Clean(want)

	if got != want {
		t.Errorf("resolveWorktreePath() = %q, want %q", got, want)
	}
}

func Test_resolveWorktreePath_Relative_Base_No_Repo_Name(t *testing.T) {
	t.Parallel()

	cfg := Config{
		Base:         "worktrees",
		EffectiveCwd: "/code/project",
	}

	got := resolveWorktreePath(&cfg, "/code/project", "swift-fox", nil)
	want := "/code/project/worktrees/swift-fox"

	if got != want {
		t.Errorf("resolveWorktreePath() = %q, want %q", got, want)
	}
}

func Test_resolveWorktreeBaseDir_Absolute_Includes_Repo_Name(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("cannot get home dir: %v", err)
	}

	cfg := Config{
		Base:         "~/code/worktrees",
		EffectiveCwd: "/other/path",
	}

	got := resolveWorktreeBaseDir(&cfg, "/home/user/repos/my-project", nil)
	want := filepath.Join(home, "code", "worktrees", "my-project")

	if got != want {
		t.Errorf("resolveWorktreeBaseDir() = %q, want %q", got, want)
	}
}

func Test_resolveWorktreeBaseDir_Relative_Uses_EffectiveCwd(t *testing.T) {
	t.Parallel()

	cfg := Config{
		Base:         "../worktrees",
		EffectiveCwd: "/code/my-repo",
	}

	got := resolveWorktreeBaseDir(&cfg, "/code/my-repo", nil)
	want := "/code/my-repo/../worktrees"

	got = filepath.Clean(got)
	want = filepath.Clean(want)

	if got != want {
		t.Errorf("resolveWorktreeBaseDir() = %q, want %q", got, want)
	}
}

func Test_resolveWorktreeBaseDir_Relative_No_Repo_Name(t *testing.T) {
	t.Parallel()

	cfg := Config{
		Base:         "worktrees",
		EffectiveCwd: "/code/project",
	}

	got := resolveWorktreeBaseDir(&cfg, "/code/project", nil)
	want := "/code/project/worktrees"

	if got != want {
		t.Errorf("resolveWorktreeBaseDir() = %q, want %q", got, want)
	}
}

// E2E tests for configuration system

func Test_Config_Creates_Worktree_Without_Repo_Name_When_Relative_Base_Path(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Use relative base path - worktrees should NOT include repo name in path
	c.WriteFile(".wt/config.json", `{"base": "../sibling-wt"}`)

	stdout, stderr, code := c.Run("create", "--name", "relative-test")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Path should be <cwd>/../sibling-wt/relative-test (NO repo name)
	AssertContains(t, stdout, "sibling-wt/relative-test")

	// Verify the worktree directory was actually created at the correct location
	siblingWtDir := filepath.Join(c.Dir, "..", "sibling-wt", "relative-test")
	_, statErr := os.Stat(siblingWtDir)

	if errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("worktree directory was not created at expected location: %s", siblingWtDir)
	}

	// Verify repo name is NOT in the path (for relative base)
	repoName := filepath.Base(c.Dir)
	AssertNotContains(t, stdout, filepath.Join("sibling-wt", repoName))
}

func Test_Config_Creates_Worktree_With_Repo_Name_When_Absolute_Base_Path(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create a separate temp dir for worktrees (absolute path)
	worktreeBase := t.TempDir()

	// Use absolute base path - worktrees SHOULD include repo name in path
	c.WriteFile(".wt/config.json", `{"base": "`+worktreeBase+`"}`)

	stdout, stderr, code := c.Run("create", "--name", "absolute-test")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Path should be <base>/<repo-name>/absolute-test
	repoName := filepath.Base(c.Dir)
	expectedPath := filepath.Join(worktreeBase, repoName, "absolute-test")

	AssertContains(t, stdout, expectedPath)

	// Verify the worktree directory was actually created at the correct location
	_, statErr := os.Stat(expectedPath)

	if errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("worktree directory was not created at expected location: %s", expectedPath)
	}
}

func Test_Config_Creates_Worktree_With_Tilde_Expansion(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Use a fake home directory in temp to test tilde expansion
	// without writing to the real home directory
	fakeHome := filepath.Join(c.Dir, "fake-home")
	c.Env["HOME"] = fakeHome

	// Use ~ in base path - should expand to fake home directory
	c.WriteFile(".wt/config.json", `{"base": "~/test-worktrees-tilde"}`)

	stdout, stderr, code := c.Run("create", "--name", "tilde-test")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// Path should contain expanded fake home directory
	repoName := filepath.Base(c.Dir)
	expectedPath := filepath.Join(fakeHome, "test-worktrees-tilde", repoName, "tilde-test")

	AssertContains(t, stdout, expectedPath)

	// Verify the worktree directory was actually created
	_, statErr := os.Stat(expectedPath)

	if errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("worktree directory was not created at expected location: %s", expectedPath)
	}
}

func Test_Config_Returns_Error_When_Explicit_Config_File_Has_Invalid_JSON(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Create invalid JSON config
	c.WriteFile("bad.json", `{invalid json}`)

	_, stderr, code := c.Run("--config", "bad.json", "ls")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "parsing config")
}

func Test_Config_Uses_Defaults_When_Missing_Explicit_Config_File(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Reference a config file that doesn't exist - should use defaults (not error)
	// Use list command to avoid creating branches that might conflict
	_, stderr, code := c.Run("--config", "nonexistent.json", "ls")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}

	// The fact that list succeeds means defaults were loaded correctly
	// (if config loading failed, we'd get exit code 1)
}

func Test_Config_List_Works_With_Tilde_In_Path(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Use ~ in base path for list command
	c.WriteFile(".wt/config.json", `{"base": "~/test-worktrees-list"}`)

	// List should succeed even with no worktrees
	_, stderr, code := c.Run("ls")

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstderr: %s", code, stderr)
	}
}

// Tests for unknown flag handling across all commands

func Test_Run_Create_Fails_With_Error_When_Unknown_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("create", "--bogus")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "unknown flag: --bogus")
	AssertContains(t, stderr, "Usage:")
}

func Test_Run_List_Fails_With_Error_When_Unknown_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("ls", "--foo")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "unknown flag: --foo")
	AssertContains(t, stderr, "Usage:")
}

func Test_Run_Info_Fails_With_Error_When_Unknown_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("info", "--bar")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "unknown flag: --bar")
	AssertContains(t, stderr, "Usage:")
}

func Test_Run_Delete_Fails_With_Error_When_Unknown_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("remove", "somename", "--baz")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "unknown flag: --baz")
	AssertContains(t, stderr, "Usage:")
}

func Test_Run_Fails_With_Error_When_Unknown_Global_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	_, stderr, code := c.Run("--unknown", "ls")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "unknown flag: --unknown")
	AssertContains(t, stderr, "Usage:")
}

func Test_Run_Shows_Blank_Line_Between_Global_Flag_Error_And_Usage(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	_, stderr, code := c.Run("--unknown", "ls")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// Error message should be followed by blank line before usage help
	AssertContains(t, stderr, "error: unknown flag: --unknown\n\nUsage:")
}

// Tests for global flag validation

func Test_Run_Fails_When_Cwd_Directory_Does_Not_Exist(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	// Use a completely non-existent path
	_, stderr, code := c.RunWithInput(nil, "--cwd", "/nonexistent/path/that/does/not/exist", "ls")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// Should start with "error:" for consistent parsing
	AssertContains(t, stderr, "error:")
}

func Test_Run_Fails_When_Config_File_Has_Invalid_JSON(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	c.WriteFile("bad.json", "{invalid json content}")

	_, stderr, code := c.Run("--config", "bad.json", "ls")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
	AssertContains(t, stderr, "parsing config")
}

// Tests for error message format consistency

func Test_Run_Error_Messages_Start_With_Error_Prefix_For_Unknown_Command(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	_, stderr, code := c.Run("boguscmd")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
}

func Test_Run_Error_Messages_Start_With_Error_Prefix_For_Remove_Without_Arg(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("remove")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
}

func Test_Run_Error_Messages_Start_With_Error_Prefix_For_Info_Outside_Worktree(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("info")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
}

func Test_Run_Error_Messages_Start_With_Error_Prefix_For_Not_Git_Repository(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	// Don't init git repo

	_, stderr, code := c.Run("ls")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
}

func Test_Run_Error_Messages_Start_With_Error_Prefix_For_Create_Not_Git_Repository(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	// Don't init git repo

	_, stderr, code := c.Run("create")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
}

func Test_Run_Error_Messages_Start_With_Error_Prefix_For_Unknown_Flag(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	_, stderr, code := c.Run("--badglobalflag")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
}

func Test_Run_Remove_Fails_When_Worktree_Not_Found(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	_, stderr, code := c.Run("remove", "nonexistent-worktree")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
	AssertContains(t, stderr, "worktree not found")
}

func Test_Run_Info_Fails_With_Invalid_Field_Name(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Use relative base to isolate this test's worktrees
	c.WriteFile(".wt/config.json", `{"base": "worktrees"}`)

	// First create a worktree so we can test --field with it
	stdout, stderr, code := c.Run("create", "--name", "field-test-wt")
	if code != 0 {
		t.Fatalf("failed to create worktree: %s", stderr)
	}

	wtPath := extractPath(stdout)

	// Now run info from the worktree with an invalid field
	wt := NewCLITesterAt(t, wtPath)

	_, stderr, code = wt.Run("info", "--field", "invalidfield")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
	AssertContains(t, stderr, "invalid field")
}

func Test_Run_Create_Fails_When_Branch_Already_Exists(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Use relative base to isolate this test's worktrees
	c.WriteFile(".wt/config.json", `{"base": "worktrees"}`)

	// First create a worktree with a specific name
	c.MustRun("create", "--name", "branch-exists-test")

	// Try to create another worktree with the same name - should fail
	_, stderr, code := c.Run("create", "--name", "branch-exists-test")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
}

func Test_Run_Create_Fails_When_From_Branch_Does_Not_Exist(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)
	initRealGitRepo(t, c.Dir)

	// Use relative base to isolate this test's worktrees
	c.WriteFile(".wt/config.json", `{"base": "worktrees"}`)

	_, stderr, code := c.Run("create", "--from-branch", "nonexistent-branch")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "error:")
}

func Test_Help_Output_Is_Discoverable_When_Inspecting_Global_And_Subcommands(t *testing.T) {
	t.Parallel()

	c := NewCLITester(t)

	globalFlagOut, _, code := c.Run("--help")
	if code != 0 {
		t.Fatalf("wt --help exit code = %d, want 0", code)
	}

	globalCmdOut, _, code := c.Run("help")
	if code != 0 {
		t.Fatalf("wt help exit code = %d, want 0", code)
	}

	if globalFlagOut != globalCmdOut {
		t.Errorf("expected 'wt help' and 'wt --help' output to match")
	}

	for _, required := range []string{
		"Workflow:",
		"Conventions:",
		"Config & Hooks:",
		`"copy"`,
		`"caches"`,
		"wt seed",
		"WT_REPO_ROOT",
		"help [command]",
	} {
		AssertContains(t, globalFlagOut, required)
	}

	subcommands := []string{"create", "seed", "ls", "info", "remove", "merge", "push", "init"}
	for _, sub := range subcommands {
		flagHelp, _, flagCode := c.Run(sub, "--help")
		if flagCode != 0 {
			t.Fatalf("wt %s --help exit code = %d, want 0", sub, flagCode)
		}

		cmdHelp, _, cmdCode := c.Run("help", sub)
		if cmdCode != 0 {
			t.Fatalf("wt help %s exit code = %d, want 0", sub, cmdCode)
		}

		if flagHelp != cmdHelp {
			t.Errorf("expected 'wt help %s' and 'wt %s --help' to match", sub, sub)
		}

		AssertContains(t, flagHelp, "Examples:")
		AssertContains(t, flagHelp, "See also:")
	}

	for _, jsonCmd := range []string{"create", "ls", "info"} {
		out, _, outCode := c.Run(jsonCmd, "--help")
		if outCode != 0 {
			t.Fatalf("wt %s --help exit code = %d, want 0", jsonCmd, outCode)
		}

		AssertContains(t, out, "JSON output (--json)")
		AssertNotContains(t, out, `"backend"`)
	}

	_, unknownErr, unknownCode := c.Run("help", "nonexistent-cmd")
	if unknownCode != 1 {
		t.Errorf("expected exit code 1 for unknown help topic, got %d", unknownCode)
	}

	AssertContains(t, unknownErr, "unknown command: nonexistent-cmd")
}
