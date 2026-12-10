package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// Static errors for git operations.
var (
	ErrNotGitRepository  = errors.New("not a git repository (use -C to specify repo path)")
	ErrInvalidBranchName = errors.New("invalid branch name")
	ErrGitWorktreeAdd    = errors.New("creating worktree")
	ErrGitWorktreeRemove = errors.New("removing worktree")
	ErrGitWorktreePrune  = errors.New("pruning worktree metadata")
	ErrGitWorktreeList   = errors.New("listing worktrees")
	ErrGitBranchDelete   = errors.New("deleting branch")
	ErrGitCurrentBranch  = errors.New("getting current branch")
	ErrGitStatusCheck    = errors.New("checking git status")
	ErrGitRebase         = errors.New("rebase failed")
	ErrGitRebaseAbort    = errors.New("aborting rebase")
	ErrGitMerge          = errors.New("merge failed")
	ErrGitPushLocal      = errors.New("updating local branch")
	ErrGitDiff           = errors.New("getting diff")
	ErrGitBranchCheck    = errors.New("checking branch")
	ErrGitConflictCheck  = errors.New("checking conflicts")
	ErrGitCommitCount    = errors.New("counting commits")
	ErrGitFetch          = errors.New("fetching from remote")
	ErrGitPush           = errors.New("pushing to remote")
	ErrGitRemoteCheck    = errors.New("checking remote")
	ErrGitRefCheck       = errors.New("checking ref")
	ErrGitWorktreeRepair = errors.New("repairing worktree")
	ErrGitPathLookup     = errors.New("resolving git path")
	ErrGitHeadCommit     = errors.New("resolving HEAD commit")
	ErrGitResetHard      = errors.New("resetting worktree")
	ErrGitClean          = errors.New("cleaning untracked files")
)

// Git provides git operations with explicit environment control.
// This allows isolation in tests by passing a controlled environment.
type Git struct {
	env []string
}

// NewGit creates a Git instance with the given environment.
// In production, pass the result of os.Environ().
// In tests, pass nil or empty slice for isolation.
func NewGit(env []string) *Git {
	return &Git{env: env}
}

// RepoRoot returns the repository root directory.
// Returns error if not in a git repository.
func (g *Git) RepoRoot(ctx context.Context, cwd string) (string, error) {
	cmd := g.newCmdInDir(ctx, cwd, "rev-parse", "--show-toplevel")

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotGitRepository, err)
	}

	return strings.TrimSpace(string(out)), nil
}

// GitCommonDir returns the absolute path to the shared .git directory.
// For a regular repo, this is .git/. For a worktree, this returns
// the main repository's .git directory, ensuring all worktrees
// share the same lock files.
func (g *Git) GitCommonDir(ctx context.Context, cwd string) (string, error) {
	cmd := g.newCmdInDir(ctx, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotGitRepository, err)
	}

	return strings.TrimSpace(string(out)), nil
}

// MainRepoRoot returns the root directory of the main repository.
// For a regular repo, this is the same as RepoRoot. For a worktree,
// this returns the main repository's root (not the worktree's root).
// This ensures all worktrees resolve to the same base directory.
func (g *Git) MainRepoRoot(ctx context.Context, cwd string) (string, error) {
	gitDir, err := g.GitCommonDir(ctx, cwd)
	if err != nil {
		return "", err
	}

	// gitDir is /path/to/repo/.git, so parent is the repo root
	return filepath.Dir(gitDir), nil
}

// CurrentBranch returns the current branch name.
func (g *Git) CurrentBranch(ctx context.Context, cwd string) (string, error) {
	cmd := g.newCmdInDir(ctx, cwd, "branch", "--show-current")

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrGitCurrentBranch, err)
	}

	return strings.TrimSpace(string(out)), nil
}

// IsDirty returns true if the worktree has any uncommitted changes,
// including modified tracked files and untracked files.
// Use this for checking before deleting a worktree (user might lose work).
func (g *Git) IsDirty(ctx context.Context, path string) (bool, error) {
	cmd := g.newCmdInDir(ctx, path, "status", "--porcelain")

	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrGitStatusCheck, err)
	}

	return len(out) > 0, nil
}

// HasUncommittedTrackedChanges returns true if the worktree has uncommitted
// changes to tracked files (staged or unstaged modifications).
// Untracked files are ignored since they don't affect branch operations like merges.
// Use this for checking if a worktree is safe to merge into.
func (g *Git) HasUncommittedTrackedChanges(ctx context.Context, path string) (bool, error) {
	// Use -uno to exclude untracked files from the status
	cmd := g.newCmdInDir(ctx, path, "status", "--porcelain", "-uno")

	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrGitStatusCheck, err)
	}

	return len(out) > 0, nil
}

// WorktreeAdd creates a new worktree with a new branch.
func (g *Git) WorktreeAdd(ctx context.Context, repoRoot, wtPath, branch, baseBranch string) error {
	cmd := g.newCmdInDir(ctx, repoRoot, "worktree", "add", "-b", branch, "--", wtPath, baseBranch)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitWorktreeAdd, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// WorktreeAddExisting creates a linked worktree checking out an existing branch.
func (g *Git) WorktreeAddExisting(ctx context.Context, repoRoot, wtPath, branch string) error {
	cmd := g.newCmdInDir(ctx, repoRoot, "worktree", "add", "--", wtPath, branch)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitWorktreeAdd, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// WorktreeAddNoCheckout creates a linked worktree and branch without populating tracked files.
func (g *Git) WorktreeAddNoCheckout(ctx context.Context, repoRoot, wtPath, branch, baseBranch string) error {
	cmd := g.newCmdInDir(ctx, repoRoot, "worktree", "add", "--no-checkout", "-b", branch, "--", wtPath, baseBranch)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitWorktreeAdd, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// WorktreeAddExistingNoCheckout creates a linked worktree for an existing branch without populating tracked files.
func (g *Git) WorktreeAddExistingNoCheckout(ctx context.Context, repoRoot, wtPath, branch string) error {
	cmd := g.newCmdInDir(ctx, repoRoot, "worktree", "add", "--no-checkout", "--", wtPath, branch)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitWorktreeAdd, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// ValidateBranchName checks whether branch is a valid git branch name.
func (g *Git) ValidateBranchName(ctx context.Context, dir, branch string) error {
	trimmed := strings.TrimSpace(branch)
	if trimmed == "" || trimmed != branch || strings.HasPrefix(branch, "-") {
		return fmt.Errorf("%w: %q", ErrInvalidBranchName, branch)
	}

	cmd := g.newCmdInDir(ctx, dir, "check-ref-format", "--branch", branch)

	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%w %q: %s", ErrInvalidBranchName, branch, msg)
		}

		return fmt.Errorf("%w: %q", ErrInvalidBranchName, branch)
	}

	return nil
}

// WorktreeRepair updates git worktree back-references after moving a worktree .git pointer file.
func (g *Git) WorktreeRepair(ctx context.Context, repoRoot, wtPath string) error {
	cmd := g.newCmdInDir(ctx, repoRoot, "worktree", "repair", "--", wtPath)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitWorktreeRepair, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// GitPath resolves a path inside the worktree's git directory (for example, "index").
func (g *Git) GitPath(ctx context.Context, dir, rel string) (string, error) {
	cmd := g.newCmdInDir(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", rel)

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrGitPathLookup, err)
	}

	return strings.TrimSpace(string(out)), nil
}

// HeadCommit returns the commit hash of HEAD in dir.
func (g *Git) HeadCommit(ctx context.Context, dir string) (string, error) {
	cmd := g.newCmdInDir(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrGitHeadCommit, err)
	}

	return strings.TrimSpace(string(out)), nil
}

// ResetHard resets the index and tracked working tree in dir to rev.
func (g *Git) ResetHard(ctx context.Context, dir, rev string) error {
	cmd := g.newCmdInDir(ctx, dir, "reset", "--hard", rev, "--")

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitResetHard, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// CleanUntracked removes untracked files and directories in dir.
// When includeIgnored is false, .gitignored build caches are preserved.
func (g *Git) CleanUntracked(ctx context.Context, dir string, includeIgnored bool, excludePatterns ...string) error {
	modeFlag := "-fd"
	if includeIgnored {
		modeFlag = "-fdx"
	}

	args := make([]string, 0, 2+len(excludePatterns)*2)
	args = append(args, "clean", modeFlag)

	for _, pat := range excludePatterns {
		args = append(args, "-e", pat)
	}

	cmd := g.newCmdInDir(ctx, dir, args...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitClean, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// WorktreeRemove removes a worktree.
func (g *Git) WorktreeRemove(ctx context.Context, repoRoot, wtPath string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}

	args = append(args, "--", wtPath)

	cmd := g.newCmdInDir(ctx, repoRoot, args...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitWorktreeRemove, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// WorktreePrune prunes stale worktree metadata.
func (g *Git) WorktreePrune(ctx context.Context, repoRoot string) error {
	cmd := g.newCmdInDir(ctx, repoRoot, "worktree", "prune")

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitWorktreePrune, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// BranchDelete deletes a branch.
func (g *Git) BranchDelete(ctx context.Context, repoRoot, branch string, force bool) error {
	flag := "-d"
	if force {
		flag = "-D"
	}

	cmd := g.newCmdInDir(ctx, repoRoot, "branch", flag, "--", branch)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitBranchDelete, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// gitWorktreeEntry represents one entry from `git worktree list --porcelain`.
type gitWorktreeEntry struct {
	Path   string
	Branch string
}

// ListWorktreeEntries returns the path and checked-out branch (if any) of every worktree for repoRoot.
func (g *Git) ListWorktreeEntries(ctx context.Context, repoRoot string) ([]gitWorktreeEntry, error) {
	cmd := g.newCmdInDir(ctx, repoRoot, "worktree", "list", "--porcelain")

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrGitWorktreeList, err)
	}

	var entries []gitWorktreeEntry

	current := -1

	for line := range strings.SplitSeq(string(out), "\n") {
		if after, ok := strings.CutPrefix(line, "worktree "); ok {
			entries = append(entries, gitWorktreeEntry{Path: after})
			current = len(entries) - 1
		} else if after, ok := strings.CutPrefix(line, "branch refs/heads/"); ok && current >= 0 {
			entries[current].Branch = after
		}
	}

	return entries, nil
}

// WorktreeList returns paths of all worktrees for the repo.
func (g *Git) WorktreeList(ctx context.Context, repoRoot string) ([]string, error) {
	entries, err := g.ListWorktreeEntries(ctx, repoRoot)
	if err != nil {
		return nil, err
	}

	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		paths = append(paths, entry.Path)
	}

	return paths, nil
}

// ChangedFiles returns all uncommitted files: staged, unstaged, and untracked.
// Untracked files respect .gitignore.
// Returns relative paths from the repository root.
func (g *Git) ChangedFiles(ctx context.Context, cwd string) ([]string, error) {
	files := make(map[string]struct{})

	// Get staged and unstaged changes compared to HEAD
	cmd := g.newCmdInDir(ctx, cwd, "diff", "--name-only", "HEAD")

	out, err := cmd.Output()
	if err != nil {
		// HEAD might not exist (initial commit), try without HEAD
		cmd = g.newCmdInDir(ctx, cwd, "diff", "--name-only")

		out, err = cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrGitDiff, err)
		}
	}

	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files[line] = struct{}{}
		}
	}

	// Get staged files (in case some are only staged, not yet in HEAD)
	cmd = g.newCmdInDir(ctx, cwd, "diff", "--cached", "--name-only")

	out, err = cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrGitDiff, err)
	}

	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files[line] = struct{}{}
		}
	}

	// Get untracked files (respecting .gitignore)
	cmd = g.newCmdInDir(ctx, cwd, "ls-files", "--others", "--exclude-standard")

	out, err = cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrGitDiff, err)
	}

	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files[line] = struct{}{}
		}
	}

	result := make([]string, 0, len(files))
	for f := range files {
		result = append(result, f)
	}

	return result, nil
}

// BranchExists checks if a branch exists.
func (g *Git) BranchExists(ctx context.Context, dir, branch string) (bool, error) {
	cmd := g.newCmdInDir(ctx, dir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)

	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// Exit code 1 means branch doesn't exist
			return false, nil
		}

		return false, fmt.Errorf("%w: %w", ErrGitBranchCheck, err)
	}

	return true, nil
}

// FindWorktreeForBranch returns the worktree path that has the given branch checked out.
// Returns empty string if the branch is not checked out in any worktree.
func (g *Git) FindWorktreeForBranch(ctx context.Context, dir, branch string) (string, error) {
	cmd := g.newCmdInDir(ctx, dir, "worktree", "list", "--porcelain")

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrGitWorktreeList, err)
	}

	// Parse porcelain output: blocks separated by blank lines
	// Each block has:
	//   worktree <path>
	//   HEAD <sha>
	//   branch refs/heads/<branch>
	var currentPath string

	for line := range strings.SplitSeq(string(out), "\n") {
		if after, ok := strings.CutPrefix(line, "worktree "); ok {
			currentPath = after
		} else if after, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
			if after == branch {
				return currentPath, nil
			}
		}
	}

	return "", nil
}

// Rebase rebases the current branch onto the target branch.
func (g *Git) Rebase(ctx context.Context, dir, target string) error {
	cmd := g.newCmdInDir(ctx, dir, "rebase", target)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitRebase, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// RebaseAbort aborts an in-progress rebase.
func (g *Git) RebaseAbort(ctx context.Context, dir string) error {
	cmd := g.newCmdInDir(ctx, dir, "rebase", "--abort")

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitRebaseAbort, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// ConflictingFiles returns the list of files with merge conflicts.
func (g *Git) ConflictingFiles(ctx context.Context, dir string) ([]string, error) {
	cmd := g.newCmdInDir(ctx, dir, "diff", "--name-only", "--diff-filter=U")

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrGitConflictCheck, err)
	}

	var files []string

	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files = append(files, line)
		}
	}

	return files, nil
}

// Merge merges a branch into the current branch.
// If ffOnly is true, only fast-forward merges are allowed.
func (g *Git) Merge(ctx context.Context, dir, branch string, ffOnly bool) error {
	args := []string{"merge", branch}
	if ffOnly {
		args = append(args, "--ff-only")
	}

	cmd := g.newCmdInDir(ctx, dir, args...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitMerge, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// PushLocal updates a local branch to match another branch using "git push . src:dst".
// This is a safe, atomic way to fast-forward a branch that isn't checked out.
// Fails if not fast-forward (target moved), which triggers retry logic.
// This is purely local - no network calls, no remote interaction.
func (g *Git) PushLocal(ctx context.Context, dir, sourceBranch, targetBranch string) error {
	refspec := sourceBranch + ":" + targetBranch
	cmd := g.newCmdInDir(ctx, dir, "push", ".", refspec)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitPushLocal, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// CommitsBetween returns the number of commits on branch that are not on target.
func (g *Git) CommitsBetween(ctx context.Context, dir, target, branch string) (int, error) {
	cmd := g.newCmdInDir(ctx, dir, "rev-list", "--count", target+".."+branch)

	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrGitCommitCount, err)
	}

	var count int

	_, err = fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &count)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrGitCommitCount, err)
	}

	return count, nil
}

// Fetch fetches from a remote.
func (g *Git) Fetch(ctx context.Context, dir, remote string) error {
	cmd := g.newCmdInDir(ctx, dir, "fetch", remote)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitFetch, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// PushForceWithLease pushes the current HEAD to a remote branch using --force-with-lease.
// This is safe for pushing rebased branches: it fails if the remote branch has moved
// since the last fetch, preventing accidental overwrites.
func (g *Git) PushForceWithLease(ctx context.Context, dir, remote, branch string) error {
	refspec := "HEAD:" + branch
	cmd := g.newCmdInDir(ctx, dir, "push", "--force-with-lease", remote, refspec)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrGitPush, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// RemoteExists checks if a remote exists.
func (g *Git) RemoteExists(ctx context.Context, dir, remote string) (bool, error) {
	cmd := g.newCmdInDir(ctx, dir, "remote", "get-url", remote)

	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// Exit code non-zero means remote doesn't exist
			return false, nil
		}

		return false, fmt.Errorf("%w: %w", ErrGitRemoteCheck, err)
	}

	return true, nil
}

// RefExists checks if a ref exists (e.g., origin/main, refs/heads/foo).
func (g *Git) RefExists(ctx context.Context, dir, ref string) (bool, error) {
	cmd := g.newCmdInDir(ctx, dir, "rev-parse", "--verify", "--quiet", ref)

	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// Exit code non-zero means ref doesn't exist
			return false, nil
		}

		return false, fmt.Errorf("%w: %w", ErrGitRefCheck, err)
	}

	return true, nil
}

// newCmdInDir creates an exec.Cmd for git with the configured environment,
// context, and working directory. Using cmd.Dir instead of -C flag ensures
// child processes spawned by git inherit the correct working directory.
func (g *Git) newCmdInDir(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = g.env
	cmd.Err = nil // Clear exec.ErrDot - use git from PATH, not ./git in current dir

	return cmd
}
