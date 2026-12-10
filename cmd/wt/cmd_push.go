package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	flag "github.com/spf13/pflag"
)

// Errors for push command.
var (
	errReadingPushMetadata  = errors.New("reading worktree metadata")
	errValidatingPushTarget = errors.New("validating push target")
	errCheckingPushWorktree = errors.New("checking worktree status")
	errFetchingRemote       = errors.New("fetching remote")
	errRebasingOntoPush     = errors.New("rebasing onto")
	errPushingTo            = errors.New("pushing to")
	errRemoteNotExist       = errors.New("remote does not exist")
	errRemoteBranchNotExist = errors.New("branch does not exist on remote")
	errInvalidOntoFormat    = errors.New("invalid format, expected remote/branch")
	errEmptyRemoteName      = errors.New("remote name cannot be empty")
	errEmptyBranchName      = errors.New("branch name cannot be empty")
	errPushRejected         = errors.New("push rejected, remote has changed since fetch (retry may help)")
	errWorktreeNotFoundPush = errors.New("worktree not found")
)

// PushCmd returns the push command.
func PushCmd(cfg Config, git *Git, env map[string]string) *Command {
	flags := flag.NewFlagSet("push", flag.ContinueOnError)
	flags.BoolP("help", "h", false, "Show help")
	flags.String("onto", "", "Target remote/branch (default: origin/<base_branch>)")
	flags.Bool("keep", false, "Keep worktree after push (skip cleanup)")
	flags.Bool("dry-run", false, "Show what would happen without executing")

	return &Command{
		Flags: flags,
		Usage: "push [name] [flags]",
		Short: "Push worktree branch to remote",
		Long: `Push a worktree's branch to a remote branch.

If [name] is provided, pushes that worktree. Otherwise pushes the current worktree
(works from any subdirectory inside it). The name can be the worktree name,
agent ID, or numeric ID.

Performs a fetch, rebase onto the remote branch, and push with --force-with-lease.
After successful push, pre-delete hooks run and the worktree (including any
ZFS clone/snapshot) and local branch are removed unless --keep is used.

Preconditions & safety:
  • The worktree must be clean, and the remote and target branch must exist.
  • Without --keep, refuses to run when cwd is inside the target worktree
    (run from the main repo with <name>, or pass --keep).
  • On rebase conflict, the rebase is aborted cleanly. If the push is rejected
    because the remote moved since fetch, the command fails and can be retried.

Examples:
  wt push --dry-run                       # Preview fetch, rebase, and push steps
  wt push swift-fox                       # Push to origin/<base_branch> and clean up
  wt push --onto upstream/main --keep     # Push to custom remote/branch, keep worktree

See also: wt merge, wt remove, wt ls`,
		Exec: func(ctx context.Context, _ io.Reader, _, stderr io.Writer, args []string) error {
			return execPush(ctx, stderr, cfg, git, env, flags, args)
		},
	}
}

func execPush(
	ctx context.Context,
	stderr io.Writer,
	cfg Config,
	git *Git,
	env map[string]string,
	flags *flag.FlagSet,
	args []string,
) error {
	onto, _ := flags.GetString("onto")
	keep, _ := flags.GetBool("keep")
	dryRun, _ := flags.GetBool("dry-run")

	repo, err := openRepoContext(ctx, cfg, git, env)
	if err != nil {
		return fmt.Errorf("%w: %w", errReadingPushMetadata, err)
	}

	wt, err := resolveTargetWorktree(repo.baseDir, cfg.EffectiveCwd, args, errWorktreeNotFoundPush)
	if err != nil {
		return err
	}

	featureBranch, err := git.CurrentBranch(ctx, wt.Path)
	if err != nil {
		return fmt.Errorf("%w: getting current branch: %w", errReadingPushMetadata, err)
	}

	remote, targetBranch, err := resolveOntoRef(onto, wt.BaseBranch)
	if err != nil {
		return fmt.Errorf("%w: %w", errValidatingPushTarget, err)
	}

	remoteRef := remote + "/" + targetBranch

	exists, err := git.RemoteExists(ctx, wt.Path, remote)
	if err != nil {
		return fmt.Errorf("%w: %w", errValidatingPushTarget, err)
	}

	if !exists {
		return fmt.Errorf("%w: '%s' %w", errValidatingPushTarget, remote, errRemoteNotExist)
	}

	dirty, err := git.IsDirty(ctx, wt.Path)
	if err != nil {
		return fmt.Errorf("%w: %w", errCheckingPushWorktree, err)
	}

	if dirty {
		return fmt.Errorf("%w: %w (commit or stash before pushing)", errCheckingPushWorktree, errUncommittedChanges)
	}

	if !keep {
		err = checkNotInsideWorktree(wt.Path, repo.mainRepoRoot, "push", "pushed", wt.Name, true)
		if err != nil {
			return err
		}
	}

	err = git.Fetch(ctx, wt.Path, remote)
	if err != nil {
		return fmt.Errorf("%w '%s': %w", errFetchingRemote, remote, err)
	}

	exists, err = git.RefExists(ctx, wt.Path, remoteRef)
	if err != nil {
		return fmt.Errorf("%w: %w", errValidatingPushTarget, err)
	}

	if !exists {
		return fmt.Errorf("%w: '%s' %w '%s'", errValidatingPushTarget, targetBranch, errRemoteBranchNotExist, remote)
	}

	commitCount, err := git.CommitsBetween(ctx, wt.Path, remoteRef, featureBranch)
	if err != nil {
		commitCount = 0
	}

	if dryRun {
		return printPushDryRun(stderr, featureBranch, remote, targetBranch, wt.Path, wt.Name, keep, commitCount)
	}

	retryCmd := "wt push"
	if len(args) > 0 {
		retryCmd = "wt push " + args[0]
	}

	err = rebaseOnto(ctx, git, wt.Path, remoteRef, retryCmd, errRebasingOntoPush)
	if err != nil {
		return err
	}

	err = git.PushForceWithLease(ctx, wt.Path, remote, targetBranch)
	if err != nil {
		if isPushRejected(err) {
			return fmt.Errorf("%w: %w", errPushingTo, errPushRejected)
		}

		return fmt.Errorf("%w %s/%s: %w", errPushingTo, remote, targetBranch, err)
	}

	if commitCount == 0 {
		fprintln(stderr, "Already up-to-date with", remoteRef+", nothing to push")
	} else {
		fprintf(stderr, "Pushed %s to %s (%d %s)\n", featureBranch, remoteRef, commitCount, pluralize(commitCount, "commit", "commits"))
	}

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

// resolveOntoRef parses the --onto flag or returns default origin/<baseBranch>.
func resolveOntoRef(onto, baseBranch string) (string, string, error) {
	if onto == "" {
		return "origin", baseBranch, nil
	}

	return parseOntoRef(onto)
}

// parseOntoRef parses "remote/branch" into separate parts.
func parseOntoRef(onto string) (string, string, error) {
	if onto == "" {
		return "", "", errInvalidOntoFormat
	}

	remote, branch, ok := strings.Cut(onto, "/")
	if !ok {
		return "", "", fmt.Errorf("%w: '%s'", errInvalidOntoFormat, onto)
	}

	if remote == "" {
		return "", "", errEmptyRemoteName
	}

	if branch == "" {
		return "", "", errEmptyBranchName
	}

	return remote, branch, nil
}

// isPushRejected checks if the error indicates a push rejection due to remote changes.
func isPushRejected(err error) bool {
	msg := err.Error()

	return strings.Contains(msg, "stale info") ||
		strings.Contains(msg, "failed to push") ||
		strings.Contains(msg, "rejected") ||
		strings.Contains(msg, "non-fast-forward")
}

func printPushDryRun(
	out io.Writer,
	feature, remote, targetBranch, wtPath, name string,
	keep bool,
	commitCount int,
) error {
	remoteRef := remote + "/" + targetBranch

	fprintln(out, "Dry run: wt push", feature, "→", remoteRef)
	fprintln(out)
	fprintln(out, "Checks:")
	fprintln(out, "  ✓ Worktree is clean")
	fprintf(out, "  ✓ Remote '%s' exists\n", remote)
	fprintf(out, "  ✓ Branch '%s' exists on remote\n", targetBranch)

	if commitCount == 0 {
		fprintln(out, "  ✓ Already up-to-date (nothing to push)")
	} else {
		fprintf(out, "  → %d %s to push\n", commitCount, pluralize(commitCount, "commit", "commits"))
	}

	fprintln(out)
	fprintln(out, "Would execute:")

	step := 1

	fprintf(out, "  %d. Rebase '%s' onto '%s'\n", step, feature, remoteRef)
	step++

	fprintf(out, "  %d. Push to '%s' (--force-with-lease)\n", step, remoteRef)
	step++

	if !keep {
		fprintf(out, "  %d. Run pre-delete hooks\n", step)
		step++

		fprintf(out, "  %d. Remove worktree: %s\n", step, wtPath)
		step++

		fprintf(out, "  %d. Delete local branch: %s\n", step, name)
	}

	fprintln(out)
	fprintln(out, "No changes made.")

	return nil
}
