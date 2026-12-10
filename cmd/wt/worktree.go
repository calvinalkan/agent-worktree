package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Shared worktree domain errors.
var (
	// ErrNotWtWorktree indicates the directory is not a wt-managed worktree.
	ErrNotWtWorktree = errors.New("not a wt-managed worktree (run from a worktree created with 'wt create')")

	errNotInWorktree            = errors.New("this is a regular branch, not a worktree (use wt list to find worktrees)")
	errInvalidWorktreeName      = errors.New("invalid worktree name (must be a single directory name without '/' or '..')")
	errInvalidWorktreePath      = errors.New("invalid worktree path")
	errWorktreePathExists       = errors.New("target path already exists and is not empty")
	errPathInsideGitDir         = errors.New("worktree path cannot be inside .git directory")
	errPathOverlapsRepo         = errors.New("worktree path cannot be the repository root or an ancestor of it")
	errUncommittedChanges       = errors.New("uncommitted changes")
	errCannotDeleteFromInside   = errors.New("cannot delete worktree while running from inside it")
	errReadOnlyGitDir           = errors.New("git directory is read-only (run worktree lifecycle commands outside a worktree-scoped sandbox)")
	errRemovingWorktreeFailed   = errors.New("removing worktree")
	errPreDeleteHookAbortDelete = errors.New("pre-delete hook aborted deletion (hook exited non-zero)")
	errMergeConflict            = errors.New("conflict during rebase")
)

// ZFSWorktreeInfo stores dataset metadata for worktrees backed by ZFS clones.
type ZFSWorktreeInfo struct {
	Dataset  string `json:"dataset"`
	Snapshot string `json:"snapshot"`
}

// WorktreeInfo holds metadata for a wt-managed worktree.
// Stored in .wt/worktree.json within each worktree.
type WorktreeInfo struct {
	Name       string           `json:"name"`
	AgentID    string           `json:"agent_id"`
	ID         int              `json:"id"`
	Branch     string           `json:"branch,omitempty"`
	BaseBranch string           `json:"base_branch"`
	Backend    string           `json:"backend,omitempty"`
	ZFS        *ZFSWorktreeInfo `json:"zfs,omitempty"`
	Created    time.Time        `json:"created"`
}

// effectiveWorktreeBranch returns the branch stored in info, falling back to Name
// for legacy metadata files created before the branch field existed.
func effectiveWorktreeBranch(info *WorktreeInfo) string {
	if info == nil {
		return ""
	}

	if info.Branch != "" {
		return info.Branch
	}

	return info.Name
}

// WorktreeWithPath combines WorktreeInfo with its filesystem path.
type WorktreeWithPath struct {
	WorktreeInfo

	Path string `json:"path"`
}

// repoContext holds resolved repository-wide paths shared by commands.
type repoContext struct {
	mainRepoRoot string
	gitCommonDir string
	baseDir      string
}

// openRepoContext resolves the main repository root, shared git directory,
// and worktree base directory for the current invocation.
func openRepoContext(ctx context.Context, cfg Config, git *Git, env map[string]string) (repoContext, error) {
	mainRepoRoot, err := git.MainRepoRoot(ctx, cfg.EffectiveCwd)
	if err != nil {
		return repoContext{}, err
	}

	gitCommonDir, err := git.GitCommonDir(ctx, cfg.EffectiveCwd)
	if err != nil {
		return repoContext{}, fmt.Errorf("cannot determine git directory: %w", err)
	}

	baseDir := resolveWorktreeBaseDir(cfg, mainRepoRoot, env)

	return repoContext{
		mainRepoRoot: mainRepoRoot,
		gitCommonDir: gitCommonDir,
		baseDir:      baseDir,
	}, nil
}

// validateWorktreeName ensures a custom worktree name is a single safe directory name.
func validateWorktreeName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed != name {
		return fmt.Errorf("%w: %q", errInvalidWorktreeName, name)
	}

	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) || !filepath.IsLocal(name) {
		return fmt.Errorf("%w: %q", errInvalidWorktreeName, name)
	}

	return nil
}

// resolveCustomWorktreePath normalizes an explicit --path value into an absolute clean path.
func resolveCustomWorktreePath(rawPath, effectiveCwd string, env map[string]string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || trimmed != rawPath {
		return "", fmt.Errorf("%w: %q", errInvalidWorktreePath, rawPath)
	}

	expanded := ExpandPath(trimmed, env)
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(effectiveCwd, expanded)
	}

	cleaned := filepath.Clean(expanded)
	if cleaned == string(filepath.Separator) || cleaned == "." || cleaned == "" {
		return "", fmt.Errorf("%w: %q", errInvalidWorktreePath, rawPath)
	}

	return cleaned, nil
}

// canonicalPath resolves symlinks along the existing portion of path for reliable comparisons.
func canonicalPath(path string) string {
	cleaned := filepath.Clean(path)

	resolved, err := filepath.EvalSymlinks(cleaned)
	if err == nil {
		return filepath.Clean(resolved)
	}

	// Walk up until an existing ancestor is found, then re-append the non-existent tail.
	dir := cleaned

	var tail []string

	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return cleaned
		}

		tail = append(tail, filepath.Base(dir))
		dir = parent

		resolvedParent, parentErr := filepath.EvalSymlinks(dir)
		if parentErr == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolvedParent)

			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}

			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

// sameCanonicalPath reports whether two paths refer to the same filesystem location.
func sameCanonicalPath(a, b string) bool {
	return canonicalPath(a) == canonicalPath(b)
}

// validateCustomCreatePath verifies that an explicit --path target is safe for worktree creation.
// Allows a non-existent path or an existing empty directory.
func validateCustomCreatePath(wtPath, mainRepoRoot, gitCommonDir string) error {
	canonTarget := canonicalPath(wtPath)
	canonRepo := canonicalPath(mainRepoRoot)
	canonGit := canonicalPath(gitCommonDir)

	if isInsidePath(canonRepo, canonTarget) {
		return fmt.Errorf("%w: %s", errPathOverlapsRepo, wtPath)
	}

	if isInsidePath(canonTarget, canonGit) {
		return fmt.Errorf("%w: %s", errPathInsideGitDir, wtPath)
	}

	stat, err := os.Lstat(wtPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return fmt.Errorf("checking target path %s: %w", wtPath, err)
	}

	if !stat.IsDir() {
		return fmt.Errorf("%w: %s", errWorktreePathExists, wtPath)
	}

	entries, err := os.ReadDir(wtPath)
	if err != nil {
		return fmt.Errorf("reading target directory %s: %w", wtPath, err)
	}

	if len(entries) > 0 {
		return fmt.Errorf("%w: %s", errWorktreePathExists, wtPath)
	}

	return nil
}

// getRepoName extracts the repository name from the root path.
// Returns the last path component (directory name).
func getRepoName(repoRoot string) string {
	return filepath.Base(repoRoot)
}

// resolveWorktreePath computes the full path for a new worktree.
//
// If base is absolute (starts with / or ~):
//
//	<base>/<repo-name>/<worktree-name>
//
// If base is relative:
//
//	<main-repo-root>/<base>/<worktree-name>
func resolveWorktreePath(cfg Config, mainRepoRoot, worktreeName string, env map[string]string) string {
	base := ExpandPath(cfg.Base, env)

	if IsAbsolutePath(cfg.Base) {
		repoName := getRepoName(mainRepoRoot)

		return filepath.Join(base, repoName, worktreeName)
	}

	return filepath.Join(mainRepoRoot, base, worktreeName)
}

// resolveWorktreeBaseDir returns the directory containing worktrees for a repo.
func resolveWorktreeBaseDir(cfg Config, mainRepoRoot string, env map[string]string) string {
	base := ExpandPath(cfg.Base, env)

	if IsAbsolutePath(cfg.Base) {
		repoName := getRepoName(mainRepoRoot)

		return filepath.Join(base, repoName)
	}

	return filepath.Join(mainRepoRoot, base)
}

// writeWorktreeInfo writes metadata to .wt/worktree.json in the worktree.
func writeWorktreeInfo(wtPath string, info *WorktreeInfo) error {
	wtDir := filepath.Join(wtPath, ".wt")

	mkdirErr := os.MkdirAll(wtDir, 0o750)
	if mkdirErr != nil {
		return fmt.Errorf("creating .wt directory: %w", mkdirErr)
	}

	data, marshalErr := json.MarshalIndent(info, "", "  ")
	if marshalErr != nil {
		return fmt.Errorf("marshaling worktree info: %w", marshalErr)
	}

	infoPath := filepath.Join(wtDir, "worktree.json")

	file, createErr := os.OpenFile(infoPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if createErr != nil {
		return fmt.Errorf("creating worktree.json: %w", createErr)
	}

	_, writeErr := file.Write(data)
	if writeErr != nil {
		_ = file.Close()

		return fmt.Errorf("writing worktree.json: %w", writeErr)
	}

	syncErr := file.Sync()
	if syncErr != nil {
		_ = file.Close()

		return fmt.Errorf("syncing worktree.json: %w", syncErr)
	}

	closeErr := file.Close()
	if closeErr != nil {
		return fmt.Errorf("closing worktree.json: %w", closeErr)
	}

	return nil
}

// readWorktreeInfo reads metadata from .wt/worktree.json in the worktree.
// Returns ErrNotWtWorktree if the file doesn't exist.
func readWorktreeInfo(wtPath string) (WorktreeInfo, error) {
	infoPath := filepath.Join(wtPath, ".wt", "worktree.json")

	data, readErr := os.ReadFile(infoPath)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return WorktreeInfo{}, ErrNotWtWorktree
		}

		return WorktreeInfo{}, fmt.Errorf("reading worktree.json: %w", readErr)
	}

	var info WorktreeInfo

	unmarshalErr := json.Unmarshal(data, &info)
	if unmarshalErr != nil {
		return WorktreeInfo{}, fmt.Errorf("parsing worktree.json: %w", unmarshalErr)
	}

	return info, nil
}

// findWorktreesWithPaths scans baseDir for wt-managed worktrees and returns them with paths.
func findWorktreesWithPaths(baseDir string) ([]WorktreeWithPath, error) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("reading worktree directory: %w", err)
	}

	result := make([]WorktreeWithPath, 0, len(entries))

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		wtPath := filepath.Join(baseDir, entry.Name())

		info, readErr := readWorktreeInfo(wtPath)
		if readErr != nil {
			continue
		}

		result = append(result, WorktreeWithPath{
			WorktreeInfo: info,
			Path:         wtPath,
		})
	}

	return result, nil
}

// findWorktrees scans searchDir for wt-managed worktrees and returns their metadata.
func findWorktrees(searchDir string) ([]WorktreeInfo, error) {
	withPaths, err := findWorktreesWithPaths(searchDir)
	if err != nil {
		return nil, err
	}

	worktrees := make([]WorktreeInfo, 0, len(withPaths))
	for i := range withPaths {
		worktrees = append(worktrees, withPaths[i].WorktreeInfo)
	}

	return worktrees, nil
}

// findWorktreeByIdentifier searches worktrees by numeric id, name, or agent_id.
func findWorktreeByIdentifier(worktrees []WorktreeWithPath, identifier string) (WorktreeWithPath, bool) {
	id, err := strconv.Atoi(identifier)
	if err == nil {
		for i := range worktrees {
			if worktrees[i].ID == id {
				return worktrees[i], true
			}
		}
	}

	for i := range worktrees {
		if worktrees[i].Name == identifier || worktrees[i].AgentID == identifier {
			return worktrees[i], true
		}
	}

	return WorktreeWithPath{}, false
}

// findWorktreeRoot walks up from startDir looking for .wt/worktree.json.
func findWorktreeRoot(startDir string) (string, error) {
	dir := startDir

	for {
		infoPath := filepath.Join(dir, ".wt", "worktree.json")

		_, err := os.Stat(infoPath)
		if err == nil {
			return dir, nil
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errNotInWorktree
		}

		dir = parent
	}
}

// findRepoWorktreesWithPaths discovers wt-managed worktrees in repo.baseDir as well as
// any linked worktrees registered with git outside repo.baseDir (created via --path).
func findRepoWorktreesWithPaths(ctx context.Context, git *Git, repo repoContext) ([]WorktreeWithPath, error) {
	baseWorktrees, err := findWorktreesWithPaths(repo.baseDir)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(baseWorktrees)+1)
	seen[canonicalPath(repo.mainRepoRoot)] = true

	for i := range baseWorktrees {
		seen[canonicalPath(baseWorktrees[i].Path)] = true
	}

	result := baseWorktrees

	gitPaths, gitErr := git.WorktreeList(ctx, repo.mainRepoRoot)
	if gitErr == nil {
		for _, wtPath := range gitPaths {
			canon := canonicalPath(wtPath)
			if seen[canon] {
				continue
			}

			info, readErr := readWorktreeInfo(wtPath)
			if readErr != nil {
				continue
			}

			seen[canon] = true

			result = append(result, WorktreeWithPath{
				WorktreeInfo: info,
				Path:         wtPath,
			})
		}
	}

	return result, nil
}

// resolveTargetWorktree resolves either an explicit identifier (name, agent_id, or numeric id)
// or the worktree containing effectiveCwd when no positional identifier was given.
func resolveTargetWorktree(
	ctx context.Context,
	git *Git,
	repo repoContext,
	effectiveCwd string,
	args []string,
	notFoundErr error,
) (WorktreeWithPath, error) {
	if len(args) > 0 {
		identifier := args[0]

		worktrees, findErr := findRepoWorktreesWithPaths(ctx, git, repo)
		if findErr != nil {
			return WorktreeWithPath{}, fmt.Errorf("scanning worktrees: %w", findErr)
		}

		wt, found := findWorktreeByIdentifier(worktrees, identifier)
		if !found {
			if validateWorktreeName(identifier) == nil {
				directPath := filepath.Join(repo.baseDir, identifier)

				_, readErr := readWorktreeInfo(directPath)
				if readErr != nil && !errors.Is(readErr, ErrNotWtWorktree) {
					return WorktreeWithPath{}, readErr
				}
			}

			return WorktreeWithPath{}, fmt.Errorf("%w: %s", notFoundErr, identifier)
		}

		return wt, nil
	}

	wtPath, err := findWorktreeRoot(effectiveCwd)
	if err != nil {
		return WorktreeWithPath{}, err
	}

	info, err := readWorktreeInfo(wtPath)
	if err != nil {
		return WorktreeWithPath{}, err
	}

	return WorktreeWithPath{
		WorktreeInfo: info,
		Path:         wtPath,
	}, nil
}

// worktreeLockPath returns the lock file path for worktree creation and ID allocation.
func worktreeLockPath(gitCommonDir string) string {
	return filepath.Join(gitCommonDir, "wt.lock")
}

// mergeLockPath returns the lock file path for branch merge operations.
func mergeLockPath(gitCommonDir string) string {
	return filepath.Join(gitCommonDir, "wt-merge.lock")
}

// isInsidePath checks if child is inside (or equal to) parent directory.
func isInsidePath(child, parent string) bool {
	child = filepath.Clean(child)
	parent = filepath.Clean(parent)

	if child == parent {
		return true
	}

	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}

	return !strings.HasPrefix(rel, "..")
}

// insideWorktreeDeleteError explains how to safely run a worktree-deleting command
// when the user's current shell directory is inside that worktree.
type insideWorktreeDeleteError struct {
	cmdName      string
	action       string
	wtName       string
	mainRepoRoot string
	supportsKeep bool
}

func (e *insideWorktreeDeleteError) Error() string {
	var sb strings.Builder

	sb.WriteString(errCannotDeleteFromInside.Error())
	sb.WriteString("\n\n")
	sb.WriteString("The current directory is inside the worktree being ")
	sb.WriteString(e.action)
	sb.WriteString(". Deleting it\n")
	sb.WriteString("would leave your shell in a broken state.\n\n")

	if e.supportsKeep {
		sb.WriteString("Either:\n")
		sb.WriteString("  1. Run with --keep to preserve the worktree after ")
		sb.WriteString(e.cmdName)
		sb.WriteString(":\n")
		sb.WriteString("       wt ")
		sb.WriteString(e.cmdName)
		sb.WriteString(" --keep\n")
		sb.WriteString("     Then cleanup later from the main repo:\n")
		sb.WriteString("       cd ")
		sb.WriteString(e.mainRepoRoot)
		sb.WriteString("\n")
		sb.WriteString("       wt remove ")
		sb.WriteString(e.wtName)
		sb.WriteString(" --with-branch\n\n")
		sb.WriteString("  2. Or cd to the main repo first, then run:\n")
		sb.WriteString("       cd ")
		sb.WriteString(e.mainRepoRoot)
		sb.WriteString("\n")
		sb.WriteString("       wt ")
		sb.WriteString(e.cmdName)
		sb.WriteString(" ")
		sb.WriteString(e.wtName)
	} else {
		sb.WriteString("Change directory to the main repo first, then run:\n")
		sb.WriteString("  cd ")
		sb.WriteString(e.mainRepoRoot)
		sb.WriteString("\n")
		sb.WriteString("  wt ")
		sb.WriteString(e.cmdName)
		sb.WriteString(" ")
		sb.WriteString(e.wtName)
	}

	return sb.String()
}

func (e *insideWorktreeDeleteError) Unwrap() error {
	return errCannotDeleteFromInside
}

// checkNotInsideWorktree prevents deleting a worktree while the OS process cwd is inside it.
func checkNotInsideWorktree(wtPath, mainRepoRoot, cmdName, action, wtName string, supportsKeep bool) error {
	processCwd, cwdErr := os.Getwd()
	if cwdErr == nil && isInsidePath(canonicalPath(processCwd), canonicalPath(wtPath)) {
		return &insideWorktreeDeleteError{
			cmdName:      cmdName,
			action:       action,
			wtName:       wtName,
			mainRepoRoot: mainRepoRoot,
			supportsKeep: supportsKeep,
		}
	}

	return nil
}

// isConflict reports whether a git rebase error indicates merge conflicts.
func isConflict(err error) bool {
	msg := err.Error()

	return strings.Contains(msg, "CONFLICT") ||
		strings.Contains(msg, "conflict") ||
		strings.Contains(msg, "could not apply") ||
		strings.Contains(msg, "Merge conflict")
}

// conflictError wraps conflict information with accurate post-abort resolution hints.
type conflictError struct {
	opErr    error
	target   string
	retryCmd string
	files    []string
}

func (e *conflictError) Error() string {
	var sb strings.Builder

	sb.WriteString(e.opErr.Error())
	sb.WriteString(" ")
	sb.WriteString(e.target)
	sb.WriteString(": ")
	sb.WriteString(errMergeConflict.Error())

	if len(e.files) > 0 {
		sb.WriteString(" in ")
		sb.WriteString(strings.Join(e.files, ", "))
	}

	sb.WriteString("\n\nThe rebase was aborted to leave the worktree clean. To resolve:\n")
	sb.WriteString("  1. git rebase ")
	sb.WriteString(e.target)
	sb.WriteString("\n")
	sb.WriteString("  2. Fix conflicts manually and git add <fixed-files>\n")
	sb.WriteString("  3. git rebase --continue\n")
	sb.WriteString("  4. Run ")
	sb.WriteString(e.retryCmd)
	sb.WriteString(" again")

	return sb.String()
}

func (e *conflictError) Unwrap() error {
	return errMergeConflict
}

// rebaseOnto rebases wtPath onto targetRef and aborts cleanly on conflict or failure.
func rebaseOnto(ctx context.Context, git *Git, wtPath, targetRef, retryCmd string, opErr error) error {
	err := git.Rebase(ctx, wtPath, targetRef)
	if err == nil {
		return nil
	}

	if isConflict(err) {
		files, filesErr := git.ConflictingFiles(ctx, wtPath)
		abortErr := git.RebaseAbort(ctx, wtPath)

		return errors.Join(
			&conflictError{
				opErr:    opErr,
				target:   targetRef,
				retryCmd: retryCmd,
				files:    files,
			},
			filesErr,
			abortErr,
		)
	}

	abortErr := git.RebaseAbort(ctx, wtPath)

	return errors.Join(
		fmt.Errorf("%w %s: %w", opErr, targetRef, err),
		abortErr,
	)
}

// rollbackCreatedWorktree removes a newly created worktree (and optionally its branch)
// after a setup failure. Pre-existing branches checked out via --branch are preserved.
func rollbackCreatedWorktree(
	ctx context.Context,
	zfs *ZFSRunner,
	git *Git,
	mainRepoRoot, wtPath string,
	info *WorktreeInfo,
	deleteBranch bool,
	cause error,
) error {
	var rmErr error

	if info != nil && info.Backend == backendZFS && info.ZFS != nil && zfs != nil {
		zfsErr := zfs.destroyCloneAndSnapshot(ctx, info.ZFS.Dataset, info.ZFS.Snapshot)
		_ = os.RemoveAll(wtPath)
		pruneErr := git.WorktreePrune(ctx, mainRepoRoot)
		rmErr = errors.Join(zfsErr, pruneErr)
	} else {
		rmErr = git.WorktreeRemove(ctx, mainRepoRoot, wtPath, true)
	}

	var brErr error

	if deleteBranch {
		branch := effectiveWorktreeBranch(info)
		if branch != "" {
			brErr = git.BranchDelete(ctx, mainRepoRoot, branch, true)
		}
	}

	return errors.Join(cause, rmErr, brErr)
}

// CleanupWorktree runs pre-delete hooks, removes the worktree (using ZFS dataset teardown
// when created with the zfs backend), optionally deletes its branch, and prunes metadata.
func CleanupWorktree(
	ctx context.Context,
	stderr io.Writer,
	zfs *ZFSRunner,
	git *Git,
	hookRunner *HookRunner,
	info *WorktreeInfo,
	wtPath, mainRepoRoot string,
	deleteBranch, force bool,
) error {
	err := hookRunner.RunPreDelete(ctx, info, wtPath)
	if err != nil {
		return fmt.Errorf("%w: %w", errPreDeleteHookAbortDelete, err)
	}

	branchToDelete := effectiveWorktreeBranch(info)

	if deleteBranch {
		currentBranch, branchLookupErr := git.CurrentBranch(ctx, wtPath)
		if branchLookupErr == nil && currentBranch != "" {
			branchToDelete = currentBranch
		}
	}

	var pruneErr error

	if info.Backend == backendZFS && info.ZFS != nil && zfs != nil {
		err = zfs.destroyCloneAndSnapshot(ctx, info.ZFS.Dataset, info.ZFS.Snapshot)
		if err != nil {
			return fmt.Errorf("%w: %w", errRemovingWorktreeFailed, err)
		}

		_ = os.RemoveAll(wtPath)
		fprintln(stderr, "Removed worktree:", wtPath)

		pruneErr = git.WorktreePrune(ctx, mainRepoRoot)
	} else {
		err = git.WorktreeRemove(ctx, mainRepoRoot, wtPath, force)
		if err != nil {
			return fmt.Errorf("%w: %w", errRemovingWorktreeFailed, err)
		}

		fprintln(stderr, "Removed worktree:", wtPath)

		pruneErr = git.WorktreePrune(ctx, mainRepoRoot)
	}

	var branchErr error

	branchDeleted := false

	if deleteBranch {
		branchErr = git.BranchDelete(ctx, mainRepoRoot, branchToDelete, force)
		if branchErr == nil {
			branchDeleted = true
		}
	}

	if branchDeleted {
		fprintln(stderr, "Deleted branch:", branchToDelete)
	}

	return errors.Join(branchErr, pruneErr)
}

// pluralize returns singular or plural form based on count.
func pluralize(count int, singular, plural string) string {
	if count == 1 {
		return singular
	}

	return plural
}
