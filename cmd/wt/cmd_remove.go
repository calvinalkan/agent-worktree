package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	flag "github.com/spf13/pflag"
)

// Errors for remove command.
var (
	errWorktreeNameRequired       = errors.New("worktree name is required (usage: wt remove <name> or wt remove --path <dir>)")
	errRemoveNameAndPathExclusive = errors.New("cannot specify both a worktree name and --path")
	errCannotRemoveMainRepo       = errors.New("cannot remove the main repository directory")
	errWorktreePathSymlink        = errors.New("refusing to remove symlink path")
	errWorktreeNotFound           = errors.New("worktree not found")
	errWorktreeHasChanges         = errors.New("worktree has uncommitted changes (use --force to override)")
	errCheckingWorktreeStatus     = errors.New("checking worktree status")
	errReadingWorktreeInfo        = errors.New("reading worktree info")
)

// RemoveCmd returns the remove command.
func RemoveCmd(cfg Config, git *Git, env map[string]string) *Command {
	flags := flag.NewFlagSet("remove", flag.ContinueOnError)
	flags.BoolP("help", "h", false, "Show help")
	flags.String("path", "", "Remove worktree at this directory path")
	flags.BoolP("force", "f", false, "Remove even if worktree has uncommitted changes")
	flags.BoolP("with-branch", "b", false, "Also delete the git branch (skips interactive prompt)")

	return &Command{
		Flags:   flags,
		Usage:   "remove [name] [flags]",
		Short:   "Remove a worktree",
		Aliases: []string{"rm"},
		Long: `Remove a worktree by name, agent ID, numeric ID, or --path.

Removes the worktree directory and git worktree metadata (destroying its
ZFS clone dataset and backing snapshot when created with the zfs backend).
If the worktree has uncommitted changes, use --force to proceed.

With --path <dir>, targets the worktree at that directory (including worktrees
created outside the configured base directory). Combined with --force, handles
partially missing directories or already-removed paths idempotently while
refusing to delete unrelated directories not registered as git worktrees.

Refuses to delete a worktree when the current process directory is inside it;
run from the main repository or another directory instead.

In an interactive terminal, you will be prompted about branch deletion.
In non-interactive mode (scripts/pipes), the branch is kept unless
--with-branch is specified.

If .wt/hooks/pre-delete exists and is executable, it runs in WT_PATH with
WT_ID, WT_AGENT_ID, WT_NAME, WT_PATH, WT_BASE_BRANCH, and WT_REPO_ROOT
before deletion and can abort the operation by exiting non-zero.

Examples:
  wt remove swift-fox --with-branch          # Remove clean worktree + branch
  wt remove 3 --force --with-branch          # Force-remove dirty worktree by ID
  wt remove --path /tmp/wt-auth --force      # Remove worktree by explicit path
  wt rm feat-auth                            # Remove worktree, keep branch

See also: wt ls, wt merge, wt push`,
		Exec: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args []string) error {
			return execRemove(ctx, stdin, stdout, stderr, cfg, git, env, flags, args)
		},
	}
}

func execRemove(
	ctx context.Context,
	stdin io.Reader,
	_, stderr io.Writer,
	cfg Config,
	git *Git,
	env map[string]string,
	flags *flag.FlagSet,
	args []string,
) error {
	targetPath, _ := flags.GetString("path")
	force, _ := flags.GetBool("force")
	withBranch, _ := flags.GetBool("with-branch")

	if targetPath != "" && len(args) > 0 {
		return errRemoveNameAndPathExclusive
	}

	if targetPath == "" && len(args) == 0 {
		return errWorktreeNameRequired
	}

	repo, err := openRepoContext(ctx, cfg, git, env)
	if err != nil {
		return err
	}

	if targetPath != "" {
		return execRemoveByPath(ctx, stdin, stderr, cfg, git, env, repo, targetPath, force, withBranch)
	}

	wt, err := resolveTargetWorktree(ctx, git, repo, cfg.EffectiveCwd, args[:1], errWorktreeNotFound)
	if err != nil {
		if errors.Is(err, errWorktreeNotFound) {
			return err
		}

		return fmt.Errorf("%w: %w", errReadingWorktreeInfo, err)
	}

	return removeResolvedWorktree(ctx, stdin, stderr, git, env, repo, &wt, force, withBranch)
}

func execRemoveByPath(
	ctx context.Context,
	stdin io.Reader,
	stderr io.Writer,
	cfg Config,
	git *Git,
	env map[string]string,
	repo repoContext,
	rawPath string,
	force, withBranch bool,
) error {
	resolvedPath, err := resolveCustomWorktreePath(rawPath, cfg.EffectiveCwd, env)
	if err != nil {
		return err
	}

	canonTarget := canonicalPath(resolvedPath)
	canonRepo := canonicalPath(repo.mainRepoRoot)
	canonGit := canonicalPath(repo.gitCommonDir)

	if isInsidePath(canonRepo, canonTarget) {
		return fmt.Errorf("%w: %s", errCannotRemoveMainRepo, resolvedPath)
	}

	if isInsidePath(canonTarget, canonGit) {
		return fmt.Errorf("%w: %s", errPathInsideGitDir, resolvedPath)
	}

	stat, statErr := os.Lstat(resolvedPath)
	if statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("checking worktree path %s: %w", resolvedPath, statErr)
		}

		return removeMissingWorktreeByPath(ctx, stderr, git, repo.mainRepoRoot, resolvedPath, force, withBranch)
	}

	if stat.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", errWorktreePathSymlink, resolvedPath)
	}

	err = checkNotInsideWorktree(resolvedPath, repo.mainRepoRoot, "remove", "removed", filepath.Base(resolvedPath), false)
	if err != nil {
		return err
	}

	_, registered, entryErr := findGitWorktreeEntry(ctx, git, repo.mainRepoRoot, resolvedPath)
	if entryErr != nil {
		return entryErr
	}

	if !registered {
		return ErrNotWtWorktree
	}

	info, infoErr := readWorktreeInfo(resolvedPath)
	if infoErr == nil {
		wt := WorktreeWithPath{
			WorktreeInfo: info,
			Path:         resolvedPath,
		}

		return removeResolvedWorktree(ctx, stdin, stderr, git, env, repo, &wt, force, withBranch)
	}

	if !errors.Is(infoErr, ErrNotWtWorktree) {
		return fmt.Errorf("%w: %w", errReadingWorktreeInfo, infoErr)
	}

	return removePartialWorktreeByPath(ctx, stderr, git, repo.mainRepoRoot, resolvedPath, force, withBranch)
}

func removeResolvedWorktree(
	ctx context.Context,
	stdin io.Reader,
	stderr io.Writer,
	git *Git,
	env map[string]string,
	repo repoContext,
	wt *WorktreeWithPath,
	force, withBranch bool,
) error {
	err := checkNotInsideWorktree(wt.Path, repo.mainRepoRoot, "remove", "removed", wt.Name, false)
	if err != nil {
		return err
	}

	if !force {
		dirty, dirtyErr := git.IsDirty(ctx, wt.Path)
		if dirtyErr != nil {
			return fmt.Errorf("%w: %w", errCheckingWorktreeStatus, dirtyErr)
		}

		if dirty {
			return errWorktreeHasChanges
		}
	}

	deleteBranch := withBranch

	if !withBranch && stdin != nil && IsTerminal() {
		branchName := effectiveWorktreeBranch(&wt.WorktreeInfo)

		currentBranch, branchErr := git.CurrentBranch(ctx, wt.Path)
		if branchErr == nil && currentBranch != "" {
			branchName = currentBranch
		}

		fprintln(stderr)
		fprintf(stderr, "Branch '%s' still contains all your commits.\n", branchName)
		fprintf(stderr, "Also delete the branch? (y/N) ")

		deleteBranch = readYesNo(stdin)
	}

	hookRunner := NewHookRunner(repo.mainRepoRoot, env, stderr, stderr)
	zfs := NewZFSRunner(env)

	return CleanupWorktree(ctx, stderr, zfs, git, hookRunner, &wt.WorktreeInfo, wt.Path, repo.mainRepoRoot, deleteBranch, force)
}

func findGitWorktreeEntry(ctx context.Context, git *Git, mainRepoRoot, targetPath string) (gitWorktreeEntry, bool, error) {
	entries, err := git.ListWorktreeEntries(ctx, mainRepoRoot)
	if err != nil {
		return gitWorktreeEntry{}, false, err
	}

	for _, entry := range entries {
		if sameCanonicalPath(entry.Path, targetPath) {
			return entry, true, nil
		}
	}

	return gitWorktreeEntry{}, false, nil
}

func removeMissingWorktreeByPath(
	ctx context.Context,
	stderr io.Writer,
	git *Git,
	mainRepoRoot, resolvedPath string,
	force, withBranch bool,
) error {
	entry, found, err := findGitWorktreeEntry(ctx, git, mainRepoRoot, resolvedPath)
	if err != nil {
		return err
	}

	if !found {
		if !force {
			return fmt.Errorf("%w: %s", errWorktreeNotFound, resolvedPath)
		}

		return git.WorktreePrune(ctx, mainRepoRoot)
	}

	pruneErr := git.WorktreePrune(ctx, mainRepoRoot)
	if pruneErr == nil {
		fprintln(stderr, "Removed worktree:", resolvedPath)
	}

	var branchErr error

	if withBranch && entry.Branch != "" {
		branchErr = git.BranchDelete(ctx, mainRepoRoot, entry.Branch, force)
		if branchErr == nil {
			fprintln(stderr, "Deleted branch:", entry.Branch)
		}
	}

	return errors.Join(pruneErr, branchErr)
}

func removePartialWorktreeByPath(
	ctx context.Context,
	stderr io.Writer,
	git *Git,
	mainRepoRoot, resolvedPath string,
	force, withBranch bool,
) error {
	entry, found, err := findGitWorktreeEntry(ctx, git, mainRepoRoot, resolvedPath)
	if err != nil {
		return err
	}

	if !found {
		return ErrNotWtWorktree
	}

	if !force {
		return ErrNotWtWorktree
	}

	rmErr := git.WorktreeRemove(ctx, mainRepoRoot, resolvedPath, true)
	if rmErr != nil {
		// If the linked .git file inside the partially removed folder is already gone,
		// git worktree remove fails; clean up the registered directory and prune metadata.
		removeAllErr := os.RemoveAll(resolvedPath)
		if removeAllErr != nil {
			return fmt.Errorf("%w: %w", errRemovingWorktreeFailed, errors.Join(rmErr, removeAllErr))
		}
	}

	fprintln(stderr, "Removed worktree:", resolvedPath)

	pruneErr := git.WorktreePrune(ctx, mainRepoRoot)

	var branchErr error

	if withBranch && entry.Branch != "" {
		branchErr = git.BranchDelete(ctx, mainRepoRoot, entry.Branch, true)
		if branchErr == nil {
			fprintln(stderr, "Deleted branch:", entry.Branch)
		}
	}

	return errors.Join(branchErr, pruneErr)
}

// readYesNo reads a yes/no response from stdin.
// Returns true for 'y' or 'Y', false otherwise.
func readYesNo(stdin io.Reader) bool {
	reader := bufio.NewReader(stdin)

	response, err := reader.ReadString('\n')
	if err != nil {
		return false
	}

	return strings.EqualFold(strings.TrimSpace(response), "y")
}
