package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	flag "github.com/spf13/pflag"
)

// Errors for remove command.
var (
	errWorktreeNameRequired   = errors.New("worktree name is required (usage: wt remove <name>)")
	errWorktreeNotFound       = errors.New("worktree not found")
	errWorktreeHasChanges     = errors.New("worktree has uncommitted changes (use --force to override)")
	errCheckingWorktreeStatus = errors.New("checking worktree status")
	errReadingWorktreeInfo    = errors.New("reading worktree info")
)

// RemoveCmd returns the remove command.
func RemoveCmd(cfg Config, git *Git, env map[string]string) *Command {
	flags := flag.NewFlagSet("remove", flag.ContinueOnError)
	flags.BoolP("help", "h", false, "Show help")
	flags.BoolP("force", "f", false, "Remove even if worktree has uncommitted changes")
	flags.BoolP("with-branch", "b", false, "Also delete the git branch (skips interactive prompt)")

	return &Command{
		Flags:   flags,
		Usage:   "remove <name> [flags]",
		Short:   "Remove a worktree",
		Aliases: []string{"rm"},
		Long: `Remove a worktree by name, agent ID, or numeric ID.

Removes the worktree directory and git worktree metadata (destroying its
ZFS clone dataset and backing snapshot when created with the zfs backend).
If the worktree has uncommitted changes, use --force to proceed.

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
	if len(args) == 0 {
		return errWorktreeNameRequired
	}

	force, _ := flags.GetBool("force")
	withBranch, _ := flags.GetBool("with-branch")

	repo, err := openRepoContext(ctx, cfg, git, env)
	if err != nil {
		return err
	}

	wt, err := resolveTargetWorktree(repo.baseDir, cfg.EffectiveCwd, args[:1], errWorktreeNotFound)
	if err != nil {
		if errors.Is(err, errWorktreeNotFound) {
			return err
		}

		return fmt.Errorf("%w: %w", errReadingWorktreeInfo, err)
	}

	err = checkNotInsideWorktree(wt.Path, repo.mainRepoRoot, "remove", "removed", wt.Name, false)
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
		fprintln(stderr)
		fprintf(stderr, "Branch '%s' still contains all your commits.\n", wt.Name)
		fprintf(stderr, "Also delete the branch? (y/N) ")

		deleteBranch = readYesNo(stdin)
	}

	hookRunner := NewHookRunner(repo.mainRepoRoot, env, stderr, stderr)
	zfs := NewZFSRunner(env)

	return CleanupWorktree(ctx, stderr, zfs, git, hookRunner, &wt.WorktreeInfo, wt.Path, repo.mainRepoRoot, deleteBranch, force)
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
