package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	flag "github.com/spf13/pflag"
)

// Errors for merge command.
var (
	errReadingMergeMetadata  = errors.New("reading worktree metadata")
	errValidatingBranches    = errors.New("validating branches")
	errCheckingMergeWorktree = errors.New("checking worktree status")
	errCheckingTargetBranch  = errors.New("checking target branch")
	errRebasingOnto          = errors.New("rebasing onto")
	errMergingInto           = errors.New("merging into")
	errTargetBranchNotExist  = errors.New("branch does not exist")
	errAlreadyOnTarget       = errors.New("already on target branch, nothing to merge")
	errTargetHasChanges      = errors.New("has uncommitted changes")
	errAcquiringMergeLock    = errors.New("acquiring merge lock")
	errMergeLockTimedOut     = errors.New("timed out waiting for merge lock - another merge may be stuck")
	errWorktreeNotFoundMerge = errors.New("worktree not found")
)

const mergeLockTimeout = 30 * time.Second

// MergeCmd returns the merge command.
func MergeCmd(cfg Config, git *Git, env map[string]string) *Command {
	flags := flag.NewFlagSet("merge", flag.ContinueOnError)
	flags.BoolP("help", "h", false, "Show help")
	flags.String("into", "", "Merge into this branch instead of base_branch")
	flags.Bool("keep", false, "Keep worktree after merge (skip cleanup)")
	flags.Bool("dry-run", false, "Show what would happen without executing")

	return &Command{
		Flags: flags,
		Usage: "merge [name] [flags]",
		Short: "Merge worktree branch into base branch",
		Long: `Merge a worktree's branch into its base branch (or --into target).

If [name] is provided, merges that worktree. Otherwise merges the current worktree
(works from any subdirectory inside it). The name can be the worktree name,
agent ID, or numeric ID.

Performs a rebase onto the target branch followed by a fast-forward merge.
After successful merge, pre-delete hooks run and the worktree (including any
ZFS clone/snapshot) and branch are removed unless --keep is used.

Preconditions & safety:
  • Both the worktree and any checkout of the target branch must be clean.
  • Without --keep, refuses to run when cwd is inside the target worktree
    (run from the main repo with <name>, or pass --keep).
  • On rebase conflict, the rebase is aborted cleanly and resolution steps
    are printed to stderr.
  • Requires write access to the shared .git directory (fails fast on EROFS
    inside a worktree-scoped sandbox). Concurrent merges wait up to 30s for
    the repository merge lock.

Examples:
  wt merge --dry-run                # Preview checks and steps without mutating
  wt merge swift-fox                # Merge and clean up from main repo
  wt merge --into develop --keep    # Merge into custom branch, keep worktree

See also: wt push, wt remove, wt ls`,
		Exec: func(ctx context.Context, _ io.Reader, _, stderr io.Writer, args []string) error {
			return execMerge(ctx, stderr, cfg, git, env, flags, args)
		},
	}
}

func execMerge(
	ctx context.Context,
	stderr io.Writer,
	cfg Config,
	git *Git,
	env map[string]string,
	flags *flag.FlagSet,
	args []string,
) error {
	into, _ := flags.GetString("into")
	keep, _ := flags.GetBool("keep")
	dryRun, _ := flags.GetBool("dry-run")

	repo, err := openRepoContext(ctx, cfg, git, env)
	if err != nil {
		return fmt.Errorf("%w: %w", errReadingMergeMetadata, err)
	}

	wt, err := resolveTargetWorktree(repo.baseDir, cfg.EffectiveCwd, args, errWorktreeNotFoundMerge)
	if err != nil {
		return err
	}

	featureBranch, err := git.CurrentBranch(ctx, wt.Path)
	if err != nil {
		return fmt.Errorf("%w: getting current branch: %w", errReadingMergeMetadata, err)
	}

	targetBranch := wt.BaseBranch
	if into != "" {
		targetBranch = into
	}

	exists, err := git.BranchExists(ctx, wt.Path, targetBranch)
	if err != nil {
		return fmt.Errorf("%w: %w", errValidatingBranches, err)
	}

	if !exists {
		return fmt.Errorf("%w: '%s' %w (check branch name or use --into)", errValidatingBranches, targetBranch, errTargetBranchNotExist)
	}

	if featureBranch == targetBranch {
		return fmt.Errorf("%w: %w '%s'", errValidatingBranches, errAlreadyOnTarget, targetBranch)
	}

	dirty, err := git.IsDirty(ctx, wt.Path)
	if err != nil {
		return fmt.Errorf("%w: %w", errCheckingMergeWorktree, err)
	}

	if dirty {
		return fmt.Errorf("%w: %w (commit or stash before merging)", errCheckingMergeWorktree, errUncommittedChanges)
	}

	if !keep {
		err = checkNotInsideWorktree(wt.Path, repo.mainRepoRoot, "merge", "merged", wt.Name, true)
		if err != nil {
			return err
		}
	}

	targetWtPath, err := git.FindWorktreeForBranch(ctx, wt.Path, targetBranch)
	if err != nil {
		return fmt.Errorf("%w '%s': %w", errCheckingTargetBranch, targetBranch, err)
	}

	if targetWtPath != "" {
		targetDirty, dirtyErr := git.HasUncommittedTrackedChanges(ctx, targetWtPath)
		if dirtyErr != nil {
			return fmt.Errorf("%w '%s': %w", errCheckingTargetBranch, targetBranch, dirtyErr)
		}

		if targetDirty {
			return fmt.Errorf("%w '%s': '%s' %w (commit or stash there first)", errCheckingTargetBranch, targetBranch, targetWtPath, errTargetHasChanges)
		}
	}

	commitCount, err := git.CommitsBetween(ctx, wt.Path, targetBranch, featureBranch)
	if err != nil {
		commitCount = 0
	}

	if dryRun {
		return printDryRun(stderr, featureBranch, targetBranch, targetWtPath, repo.mainRepoRoot, wt.Path, wt.Name, commitCount, keep)
	}

	retryCmd := "wt merge"
	if len(args) > 0 {
		retryCmd = "wt merge " + args[0]
	}

	err = mergeWithLock(
		ctx,
		stderr,
		git,
		mergeLockPath(repo.gitCommonDir),
		wt.Path,
		targetWtPath,
		featureBranch,
		targetBranch,
		retryCmd,
	)
	if err != nil {
		return err
	}

	fprintln(stderr, "Merged", featureBranch, "into", targetBranch)

	if keep {
		fprintln(stderr, "Worktree kept:", wt.Path)

		return nil
	}

	hookRunner := NewHookRunner(repo.mainRepoRoot, env, stderr, stderr)
	zfs := NewZFSRunner(env)

	cleanupErr := CleanupWorktree(ctx, stderr, zfs, git, hookRunner, &wt.WorktreeInfo, wt.Path, repo.mainRepoRoot, true, true)
	if cleanupErr != nil {
		fprintln(stderr, "warning: cleanup failed:", cleanupErr)
		fprintln(stderr, "run 'wt remove", wt.Name, "--with-branch' to clean up manually")
	}

	return nil
}

func mergeWithLock(
	ctx context.Context,
	stderr io.Writer,
	git *Git,
	lockPath, wtPath, targetWtPath, featureBranch, targetBranch, retryCmd string,
) error {
	lock, err := acquireRepoLock(ctx, lockPath, mergeLockTimeout, errAcquiringMergeLock, errMergeLockTimedOut)
	if err != nil {
		return err
	}

	defer func() {
		closeErr := lock.Close()
		if closeErr != nil {
			fprintln(stderr, "warning: failed to release merge lock:", closeErr)
		}
	}()

	err = rebaseOnto(ctx, git, wtPath, targetBranch, retryCmd, errRebasingOnto)
	if err != nil {
		return err
	}

	if targetWtPath != "" {
		err = git.Merge(ctx, targetWtPath, featureBranch, true)
	} else {
		err = git.PushLocal(ctx, wtPath, featureBranch, targetBranch)
	}

	if err != nil {
		return fmt.Errorf("%w %s: %w", errMergingInto, targetBranch, err)
	}

	return nil
}

func printDryRun(
	out io.Writer,
	feature, target, targetWtPath, mainRepoRoot, wtPath, name string,
	commitCount int,
	keep bool,
) error {
	fprintln(out, "Dry run: wt merge", feature, "→", target)
	fprintln(out)
	fprintln(out, "Checks:")
	fprintln(out, "  ✓ Current worktree is clean")
	fprintf(out, "  ✓ Target branch '%s' exists\n", target)

	if targetWtPath != "" {
		fprintf(out, "  ✓ Target worktree %s is clean\n", targetWtPath)
	}

	fprintln(out)
	fprintln(out, "Would execute:")

	step := 1
	commitDesc := pluralize(commitCount, "commit", "commits")

	fprintf(out, "  %d. Rebase '%s' onto '%s' (%d %s to replay)\n", step, feature, target, commitCount, commitDesc)
	step++

	mergeLocation := mainRepoRoot
	if targetWtPath != "" {
		mergeLocation = targetWtPath
	}

	fprintf(out, "  %d. Fast-forward '%s' to '%s' (in %s)\n", step, target, feature, mergeLocation)
	step++

	if !keep {
		fprintf(out, "  %d. Run pre-delete hooks\n", step)
		step++

		fprintf(out, "  %d. Remove worktree: %s\n", step, wtPath)
		step++

		fprintf(out, "  %d. Delete branch: %s\n", step, name)
	}

	fprintln(out)
	fprintln(out, "No changes made.")

	return nil
}
