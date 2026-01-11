package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/calvinalkan/agent-task/pkg/fs"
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
func PushCmd(cfg Config, fsys fs.FS, git *Git, env map[string]string) *Command {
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

If [name] is provided, pushes that worktree. Otherwise pushes the current worktree.
The name can be the worktree name, agent ID, or numeric ID.

Performs a fetch, rebase onto the remote branch, and push with --force-with-lease.
After successful push, the worktree and local branch are removed unless --keep is used.

If the push is rejected (remote moved since fetch), the command fails and can be retried.`,
		Exec: func(ctx context.Context, _ io.Reader, _, stderr io.Writer, args []string) error {
			return execPush(ctx, stderr, cfg, fsys, git, env, flags, args)
		},
	}
}

func execPush(
	ctx context.Context,
	stderr io.Writer,
	cfg Config,
	fsys fs.FS,
	git *Git,
	env map[string]string,
	flags *flag.FlagSet,
	args []string,
) error {
	onto, _ := flags.GetString("onto")
	keep, _ := flags.GetBool("keep")
	dryRun, _ := flags.GetBool("dry-run")

	// PHASE 1: ALL CHECKS (fail fast, no side effects)

	// Get main repo root first (works from anywhere)
	mainRepoRoot, err := git.MainRepoRoot(ctx, cfg.EffectiveCwd)
	if err != nil {
		return fmt.Errorf("%w: %w", errReadingPushMetadata, err)
	}

	// Determine worktree path and info
	var wtPath string

	var info WorktreeInfo

	if len(args) > 0 {
		// Lookup worktree by name/id
		identifier := args[0]

		baseDir := resolveWorktreeBaseDir(cfg, mainRepoRoot, env)

		worktrees, findErr := findWorktreesWithPaths(fsys, baseDir)
		if findErr != nil {
			return fmt.Errorf("scanning worktrees: %w", findErr)
		}

		wt, found := findWorktreeByIdentifier(worktrees, identifier)
		if !found {
			return fmt.Errorf("%w: %s", errWorktreeNotFoundPush, identifier)
		}

		wtPath = wt.Path
		info = wt.WorktreeInfo
	} else {
		// Current worktree mode
		wtPath, err = findWorktreeRoot(fsys, cfg.EffectiveCwd)
		if err != nil {
			return errNotInWorktree
		}

		info, err = readWorktreeInfo(fsys, wtPath)
		if err != nil {
			return err
		}
	}

	// Get current branch (feature)
	featureBranch, err := git.CurrentBranch(ctx, wtPath)
	if err != nil {
		return fmt.Errorf("%w: getting current branch: %w", errReadingPushMetadata, err)
	}

	// Determine target remote/branch
	remote, targetBranch, err := resolveOntoRef(onto, info.BaseBranch)
	if err != nil {
		return fmt.Errorf("%w: %w", errValidatingPushTarget, err)
	}

	remoteRef := remote + "/" + targetBranch

	// 2. Validate remote exists
	exists, err := git.RemoteExists(ctx, wtPath, remote)
	if err != nil {
		return fmt.Errorf("%w: %w", errValidatingPushTarget, err)
	}

	if !exists {
		return fmt.Errorf("%w: '%s' %w", errValidatingPushTarget, remote, errRemoteNotExist)
	}

	// 3. Check worktree is clean
	dirty, err := git.IsDirty(ctx, wtPath)
	if err != nil {
		return fmt.Errorf("%w: %w", errCheckingPushWorktree, err)
	}

	if dirty {
		return fmt.Errorf("%w: %w (commit or stash before pushing)", errCheckingPushWorktree, errUncommittedChanges)
	}

	// Check if running from inside the worktree being pushed
	// If --keep is not set, we'd try to delete our own cwd which breaks the shell
	if !keep {
		processCwd, cwdErr := os.Getwd()
		if cwdErr == nil && isInsidePath(processCwd, wtPath) {
			return formatInsidePushError(wtPath, mainRepoRoot)
		}
	}

	// PHASE 2: FETCH AND VALIDATE REMOTE BRANCH (safe to run in dry-run)

	// 4. Fetch remote
	err = git.Fetch(ctx, wtPath, remote)
	if err != nil {
		return fmt.Errorf("%w '%s': %w", errFetchingRemote, remote, err)
	}

	// 5. Check remote branch exists (after fetch)
	exists, err = git.RefExists(ctx, wtPath, remoteRef)
	if err != nil {
		return fmt.Errorf("%w: %w", errValidatingPushTarget, err)
	}

	if !exists {
		return fmt.Errorf("%w: '%s' %w '%s'", errValidatingPushTarget, targetBranch, errRemoteBranchNotExist, remote)
	}

	// Get commit count for output
	commitCount, err := git.CommitsBetween(ctx, wtPath, remoteRef, featureBranch)
	if err != nil {
		// Non-fatal, use 0
		commitCount = 0
	}

	// Handle dry-run
	if dryRun {
		return printPushDryRun(stderr, featureBranch, remote, targetBranch, wtPath, info.Name, keep, commitCount)
	}

	// PHASE 3: EXECUTE

	// 6. Rebase onto remote branch
	err = git.Rebase(ctx, wtPath, remoteRef)
	if err != nil {
		if isConflict(err) {
			// Get conflicting files for better error message
			files, filesErr := git.ConflictingFiles(ctx, wtPath)

			// Abort rebase to leave clean state
			abortErr := git.RebaseAbort(ctx, wtPath)

			return errors.Join(
				formatConflictError(remoteRef, files),
				filesErr,
				abortErr,
			)
		}

		// Unknown error - try to abort rebase
		abortErr := git.RebaseAbort(ctx, wtPath)

		return errors.Join(
			fmt.Errorf("%w %s: %w", errRebasingOntoPush, remoteRef, err),
			abortErr,
		)
	}

	// 7. Push to remote
	err = git.PushForceWithLease(ctx, wtPath, remote, targetBranch)
	if err != nil {
		// Check if push was rejected due to remote moving
		if isPushRejected(err) {
			return fmt.Errorf("%w: %w", errPushingTo, errPushRejected)
		}

		return fmt.Errorf("%w %s/%s: %w", errPushingTo, remote, targetBranch, err)
	}

	// Print success message
	if commitCount == 0 {
		fprintln(stderr, "Already up-to-date with", remoteRef+", nothing to push")
	} else {
		fprintf(stderr, "Pushed %s to %s (%d %s)\n", featureBranch, remoteRef, commitCount, pluralize(commitCount, "commit", "commits"))
	}

	// 8. Cleanup (unless --keep)
	if keep {
		fprintln(stderr, "Worktree kept:", wtPath)

		return nil
	}

	hookRunner := NewHookRunner(fsys, mainRepoRoot, env, stderr, stderr)

	cleanupErr := CleanupWorktree(ctx, stderr, git, hookRunner, &info, wtPath, mainRepoRoot, true, true)
	if cleanupErr != nil {
		// Push succeeded but cleanup failed - warn but don't fail
		fprintln(stderr, "warning: cleanup failed:", cleanupErr)
		fprintln(stderr, "run 'wt remove", info.Name, "--with-branch' to clean up manually")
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

// insidePushError wraps the static error with detailed resolution hints for push.
type insidePushError struct {
	wtPath       string
	mainRepoRoot string
}

func (e *insidePushError) Error() string {
	var sb strings.Builder

	sb.WriteString("error: ")
	sb.WriteString(errCannotDeleteFromInside.Error())
	sb.WriteString("\n\n")
	sb.WriteString("The current directory is inside the worktree being pushed. Deleting it\n")
	sb.WriteString("would leave your shell in a broken state.\n\n")
	sb.WriteString("Either:\n")
	sb.WriteString("  1. Run with --keep to preserve the worktree after push:\n")
	sb.WriteString("       wt push --keep\n")
	sb.WriteString("     Then cleanup later from the main repo:\n")
	sb.WriteString("       cd ")
	sb.WriteString(e.mainRepoRoot)
	sb.WriteString("\n")
	sb.WriteString("       wt remove <name> --with-branch\n\n")
	sb.WriteString("  2. Or cd to the main repo first, then run:\n")
	sb.WriteString("       cd ")
	sb.WriteString(e.mainRepoRoot)
	sb.WriteString("\n")
	sb.WriteString("       wt push <name>\n")

	return sb.String()
}

func (e *insidePushError) Unwrap() error {
	return errCannotDeleteFromInside
}

func formatInsidePushError(wtPath, mainRepoRoot string) error {
	return &insidePushError{wtPath: wtPath, mainRepoRoot: mainRepoRoot}
}

// pluralize returns singular or plural form based on count.
func pluralize(count int, singular, plural string) string {
	if count == 1 {
		return singular
	}

	return plural
}
