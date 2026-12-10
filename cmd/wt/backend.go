package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Supported worktree creation backends.
const (
	backendAuto    = "auto"
	backendGit     = "git"
	backendReflink = "reflink"
	backendZFS     = "zfs"
)

// Errors for backend resolution and execution.
var (
	errInvalidBackend              = errors.New("invalid backend (valid: auto, git, reflink, zfs)")
	errReflinkNotSupported         = errors.New("reflink backend is not supported between repository and worktree base directory (filesystem lacks CoW reflinks or paths span filesystems)")
	errZFSCommandFailed            = errors.New("zfs command failed")
	errZFSNotAvailable             = errors.New("zfs CLI is not available on PATH")
	errZFSRepoNotDatasetMountpoint = errors.New("zfs backend requires repository root to be its own ZFS dataset mountpoint")
	errZFSUnexpectedListOutput     = errors.New("unexpected zfs list output")
)

// backendHooks holds filesystem probes so tests can deterministically exercise
// auto-detection and reflink materialization on non-CoW filesystems.
type backendHooks struct {
	isZFSMountpoint func(dir string) bool
	probeReflink    func(mainRepoRoot, gitCommonDir, baseDir string) bool
}

func defaultBackendHooks() backendHooks {
	return backendHooks{
		isZFSMountpoint: isZFSDatasetMountpoint,
		probeReflink:    probeReflinkSupport,
	}
}

// validateBackendMode validates a configured or CLI-provided backend name.
func validateBackendMode(mode string) error {
	switch mode {
	case "", backendAuto, backendGit, backendReflink, backendZFS:
		return nil
	default:
		return fmt.Errorf("%w: %s", errInvalidBackend, mode)
	}
}

// effectiveWorktreeBackend normalizes stored worktree metadata backend names,
// defaulting legacy entries without a backend field to "git".
func effectiveWorktreeBackend(backend string) string {
	if backend == "" {
		return backendGit
	}

	return backend
}

// zfsPlan holds the resolved ZFS datasets for a ZFS-backed worktree creation.
type zfsPlan struct {
	sourceDataset string
	baseDataset   string
}

// ZFSRunner executes ZFS dataset commands with environment isolation and optional sudo fallback.
type ZFSRunner struct {
	envMap map[string]string
	env    []string
}

// NewZFSRunner constructs a ZFSRunner using the provided environment map.
func NewZFSRunner(envMap map[string]string) *ZFSRunner {
	envSlice := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envSlice = append(envSlice, k+"="+v)
	}

	return &ZFSRunner{
		envMap: envMap,
		env:    envSlice,
	}
}

func (z *ZFSRunner) resolveBinary(name string) string {
	pathVal := z.envMap["PATH"]
	if pathVal != "" {
		for dir := range strings.SplitSeq(pathVal, string(os.PathListSeparator)) {
			if dir == "" {
				continue
			}

			candidate := filepath.Join(dir, name)

			info, err := os.Stat(candidate)
			if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				return candidate
			}
		}
	}

	resolved, err := exec.LookPath(name)
	if err != nil {
		return ""
	}

	return resolved
}

func (z *ZFSRunner) resolveSudoBinary() string {
	const nixosSudo = "/run/wrappers/bin/sudo"

	info, err := os.Stat(nixosSudo)
	if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		return nixosSudo
	}

	return z.resolveBinary("sudo")
}

// run executes a zfs subcommand, retrying via sudo on permission errors.
// When allowPrompt is false, sudo is invoked with -n so it never blocks on password input.
func (z *ZFSRunner) run(ctx context.Context, allowPrompt bool, args ...string) (string, error) {
	zfsBin := z.resolveBinary("zfs")
	if zfsBin == "" {
		return "", errZFSNotAvailable
	}

	out, err := z.execBinary(ctx, zfsBin, args...)
	if err == nil {
		return out, nil
	}

	if os.Geteuid() == 0 || !isZFSPermissionError(out, err) {
		return "", fmt.Errorf("%w: zfs %s: %w: %s", errZFSCommandFailed, strings.Join(args, " "), err, strings.TrimSpace(out))
	}

	sudoBin := z.resolveSudoBinary()
	if sudoBin == "" {
		return "", fmt.Errorf("%w: zfs %s (sudo unavailable): %w: %s", errZFSCommandFailed, strings.Join(args, " "), err, strings.TrimSpace(out))
	}

	sudoArgs := make([]string, 0, len(args)+3)
	if !allowPrompt || !IsTerminal() {
		sudoArgs = append(sudoArgs, "-n")
	}

	sudoArgs = append(sudoArgs, "--", zfsBin)
	sudoArgs = append(sudoArgs, args...)

	sudoOut, sudoErr := z.execBinary(ctx, sudoBin, sudoArgs...)
	if sudoErr != nil {
		return "", fmt.Errorf("%w: sudo zfs %s: %w: %s", errZFSCommandFailed, strings.Join(args, " "), sudoErr, strings.TrimSpace(sudoOut))
	}

	return sudoOut, nil
}

func (z *ZFSRunner) execBinary(ctx context.Context, bin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = z.env
	cmd.Err = nil

	out, err := cmd.CombinedOutput()

	return string(out), err
}

func isZFSPermissionError(output string, err error) bool {
	lower := strings.ToLower(output + " " + err.Error())

	return strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "operation not permitted") ||
		strings.Contains(lower, "must be root") ||
		strings.Contains(lower, "insufficient privileges") ||
		strings.Contains(lower, "password is required")
}

// inspectZFSPlan verifies that mainRepoRoot is the exact mountpoint of a ZFS dataset
// and resolves both the repository dataset and the dataset covering baseDir.
func (z *ZFSRunner) inspectZFSPlan(ctx context.Context, mainRepoRoot, baseDir string) (zfsPlan, error) {
	out, err := z.run(ctx, false, "list", "-H", "-o", "name,mountpoint", mainRepoRoot)
	if err != nil {
		return zfsPlan{}, err
	}

	line := strings.TrimSpace(out)
	dataset, mountpoint, ok := splitTabPair(line)

	if !ok || dataset == "" || mountpoint == "" {
		return zfsPlan{}, fmt.Errorf("%w: %q", errZFSUnexpectedListOutput, line)
	}

	cleanRepo := filepath.Clean(mainRepoRoot)
	cleanMount := filepath.Clean(mountpoint)

	if cleanMount != cleanRepo {
		return zfsPlan{}, fmt.Errorf(
			"%w: %s sits inside dataset %s (mounted at %s); create a dedicated dataset for this repo or use --backend=reflink",
			errZFSRepoNotDatasetMountpoint,
			cleanRepo,
			dataset,
			cleanMount,
		)
	}

	baseOut, err := z.run(ctx, false, "list", "-H", "-o", "name", baseDir)
	if err != nil {
		return zfsPlan{}, err
	}

	baseDataset := strings.TrimSpace(baseOut)
	if idx := strings.IndexByte(baseDataset, '\n'); idx >= 0 {
		baseDataset = strings.TrimSpace(baseDataset[:idx])
	}

	if baseDataset == "" {
		return zfsPlan{}, fmt.Errorf("%w: empty dataset for %s", errZFSUnexpectedListOutput, baseDir)
	}

	return zfsPlan{
		sourceDataset: dataset,
		baseDataset:   baseDataset,
	}, nil
}

// canMutateNonInteractively reports whether ZFS snapshot/clone mutations can run
// without prompting for a password (root, passwordless sudo -n, or zfs allow delegation).
func (z *ZFSRunner) canMutateNonInteractively(ctx context.Context, sourceDataset string) bool {
	if os.Geteuid() == 0 {
		return true
	}

	zfsBin := z.resolveBinary("zfs")
	if zfsBin == "" {
		return false
	}

	allowOut, allowErr := z.execBinary(ctx, zfsBin, "allow", sourceDataset)
	if allowErr == nil && strings.Contains(allowOut, "snapshot") && strings.Contains(allowOut, "clone") {
		return true
	}

	sudoBin := z.resolveSudoBinary()
	if sudoBin == "" {
		return false
	}

	_, sudoErr := z.execBinary(ctx, sudoBin, "-n", "--", zfsBin, "list", "-H", "-o", "name", sourceDataset)

	return sudoErr == nil
}

// destroyCloneAndSnapshot destroys a ZFS clone dataset and its backing snapshot.
func (z *ZFSRunner) destroyCloneAndSnapshot(ctx context.Context, cloneDataset, snapshotName string) error {
	var destroyCloneErr error

	if cloneDataset != "" {
		_, destroyCloneErr = z.run(ctx, true, "destroy", "-r", cloneDataset)
	}

	var destroySnapErr error

	if snapshotName != "" {
		_, destroySnapErr = z.run(ctx, true, "destroy", snapshotName)
	}

	return errors.Join(destroyCloneErr, destroySnapErr)
}

func splitTabPair(line string) (string, string, bool) {
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}

	first, second, ok := strings.Cut(line, "\t")
	if !ok {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			return fields[0], fields[1], true
		}

		return "", "", false
	}

	return strings.TrimSpace(first), strings.TrimSpace(second), true
}

func sanitizeZFSComponent(raw string) string {
	var sb strings.Builder

	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			sb.WriteRune(r)
		default:
			sb.WriteByte('_')
		}
	}

	out := strings.Trim(sb.String(), "._-")
	if out == "" {
		return "repo"
	}

	return out
}

// selectBackend resolves the requested backend ("auto", "git", "reflink", "zfs")
// into a concrete backend and optional zfsPlan using repo.baseDir as the target directory.
func selectBackend(
	ctx context.Context,
	requested string,
	zfs *ZFSRunner,
	hooks backendHooks,
	repo repoContext,
) (string, zfsPlan, error) {
	mode := requested
	if mode == "" {
		mode = backendAuto
	}

	err := validateBackendMode(mode)
	if err != nil {
		return "", zfsPlan{}, err
	}

	switch mode {
	case backendGit:
		return backendGit, zfsPlan{}, nil

	case backendReflink:
		if !hooks.probeReflink(repo.mainRepoRoot, repo.gitCommonDir, repo.baseDir) {
			return "", zfsPlan{}, errReflinkNotSupported
		}

		return backendReflink, zfsPlan{}, nil

	case backendZFS:
		plan, zfsErr := zfs.inspectZFSPlan(ctx, repo.mainRepoRoot, repo.baseDir)
		if zfsErr != nil {
			return "", zfsPlan{}, zfsErr
		}

		return backendZFS, plan, nil

	case backendAuto:
		if hooks.isZFSMountpoint(repo.mainRepoRoot) {
			plan, zfsErr := zfs.inspectZFSPlan(ctx, repo.mainRepoRoot, repo.baseDir)
			if zfsErr == nil && zfs.canMutateNonInteractively(ctx, plan.sourceDataset) {
				return backendZFS, plan, nil
			}
		}

		if hooks.probeReflink(repo.mainRepoRoot, repo.gitCommonDir, repo.baseDir) {
			return backendReflink, zfsPlan{}, nil
		}

		return backendGit, zfsPlan{}, nil

	default:
		return "", zfsPlan{}, fmt.Errorf("%w: %s", errInvalidBackend, mode)
	}
}

// reconcileClonedWorkingTree aligns a CoW-cloned worktree (reflink or zfs) with
// the requested targetRef (the checked-out branch tip), --with-changes, and --no-copy flags
// while keeping gitignored warm caches intact by default.
func reconcileClonedWorkingTree(
	ctx context.Context,
	git *Git,
	srcWorktreeRoot, mainRepoRoot, wtPath, baseDir, targetRef string,
	copyPaths []string,
	opts *createOptions,
) error {
	if opts.noCopy {
		err := git.ResetHard(ctx, wtPath, targetRef)
		if err != nil {
			return err
		}

		err = git.CleanUntracked(ctx, wtPath, true, worktreeExcludePattern)
		if err != nil {
			return err
		}

		if opts.withChanges {
			return copyUncommittedChanges(ctx, git, srcWorktreeRoot, wtPath, baseDir)
		}

		return nil
	}

	if !opts.withChanges {
		err := git.ResetHard(ctx, wtPath, targetRef)
		if err != nil {
			return err
		}

		err = git.CleanUntracked(ctx, wtPath, false, worktreeExcludePattern)
		if err != nil {
			return err
		}
	} else {
		srcHead, srcErr := git.HeadCommit(ctx, srcWorktreeRoot)
		wtHead, wtErr := git.HeadCommit(ctx, wtPath)

		if srcErr != nil || wtErr != nil || srcHead != wtHead {
			err := git.ResetHard(ctx, wtPath, targetRef)
			if err != nil {
				return err
			}

			err = git.CleanUntracked(ctx, wtPath, false, worktreeExcludePattern)
			if err != nil {
				return err
			}

			err = copyUncommittedChanges(ctx, git, srcWorktreeRoot, wtPath, baseDir)
			if err != nil {
				return err
			}
		}
	}

	if len(copyPaths) > 0 && filepath.Clean(srcWorktreeRoot) != filepath.Clean(mainRepoRoot) {
		return copyConfiguredPaths(ctx, mainRepoRoot, wtPath, copyPaths)
	}

	return nil
}

// materializeReflinkWorktree creates a linked git worktree and populates its working tree
// and warm caches via CoW reflinks.
func materializeReflinkWorktree(
	ctx context.Context,
	git *Git,
	repo repoContext,
	srcWorktreeRoot, wtPath, branch, baseBranch string,
	useExistingBranch bool,
	info *WorktreeInfo,
	lock *repoLock,
	copyPaths []string,
	opts *createOptions,
) error {
	var err error
	if useExistingBranch {
		err = git.WorktreeAddExistingNoCheckout(ctx, repo.mainRepoRoot, wtPath, branch)
	} else {
		err = git.WorktreeAddNoCheckout(ctx, repo.mainRepoRoot, wtPath, branch, baseBranch)
	}

	if err != nil {
		return err
	}

	deleteBranchOnRollback := !useExistingBranch

	err = writeWorktreeInfo(wtPath, info)
	if err != nil {
		return rollbackCreatedWorktree(
			ctx,
			nil,
			git,
			repo.mainRepoRoot,
			wtPath,
			info,
			deleteBranchOnRollback,
			fmt.Errorf("writing worktree metadata: %w", err),
		)
	}

	_ = lock.Close()

	if !opts.noCopy {
		err = copyWorkingTreeReflink(ctx, srcWorktreeRoot, wtPath, repo.baseDir)
		if err != nil {
			return rollbackCreatedWorktree(ctx, nil, git, repo.mainRepoRoot, wtPath, info, deleteBranchOnRollback, err)
		}

		srcIndex, srcIdxErr := git.GitPath(ctx, srcWorktreeRoot, "index")
		wtIndex, wtIdxErr := git.GitPath(ctx, wtPath, "index")

		if srcIdxErr == nil && wtIdxErr == nil {
			_ = copySingleFileIfPresent(srcIndex, wtIndex)
		}
	}

	err = reconcileClonedWorkingTree(
		ctx,
		git,
		srcWorktreeRoot,
		repo.mainRepoRoot,
		wtPath,
		repo.baseDir,
		branch,
		copyPaths,
		opts,
	)
	if err != nil {
		return rollbackCreatedWorktree(ctx, nil, git, repo.mainRepoRoot, wtPath, info, deleteBranchOnRollback, err)
	}

	return nil
}

// materializeZFSWorktree snapshots and clones the repository's ZFS dataset in O(1),
// mounts it at wtPath, and wires it up as a linked git worktree.
func materializeZFSWorktree(
	ctx context.Context,
	zfs *ZFSRunner,
	git *Git,
	repo repoContext,
	plan zfsPlan,
	srcWorktreeRoot, wtPath, branch, baseBranch string,
	useExistingBranch bool,
	info *WorktreeInfo,
	lock *repoLock,
	copyPaths []string,
	opts *createOptions,
	allowPrompt bool,
) error {
	repoComp := sanitizeZFSComponent(getRepoName(repo.mainRepoRoot))
	nameComp := sanitizeZFSComponent(info.Name)

	snapshotName := fmt.Sprintf("%s@wt-%s", plan.sourceDataset, nameComp)
	cloneDataset := fmt.Sprintf("%s/wt-%s/%s", plan.baseDataset, repoComp, nameComp)

	_, err := zfs.run(ctx, allowPrompt, "snapshot", snapshotName)
	if err != nil {
		return err
	}

	_, err = zfs.run(ctx, allowPrompt, "clone", "-p", "-o", "mountpoint="+wtPath, snapshotName, cloneDataset)
	if err != nil {
		_, _ = zfs.run(ctx, allowPrompt, "destroy", snapshotName)

		return err
	}

	info.ZFS = &ZFSWorktreeInfo{
		Dataset:  cloneDataset,
		Snapshot: snapshotName,
	}

	attachErr := attachClonedDirAsGitWorktree(ctx, git, repo.mainRepoRoot, wtPath, branch, baseBranch, useExistingBranch)
	if attachErr != nil {
		_ = zfs.destroyCloneAndSnapshot(ctx, cloneDataset, snapshotName)
		_ = os.RemoveAll(wtPath)

		return attachErr
	}

	deleteBranchOnRollback := !useExistingBranch

	err = writeWorktreeInfo(wtPath, info)
	if err != nil {
		return rollbackCreatedWorktree(
			ctx,
			zfs,
			git,
			repo.mainRepoRoot,
			wtPath,
			info,
			deleteBranchOnRollback,
			fmt.Errorf("writing worktree metadata: %w", err),
		)
	}

	_ = lock.Close()

	reconcileSrc := srcWorktreeRoot
	if opts.withChanges && filepath.Clean(srcWorktreeRoot) != filepath.Clean(repo.mainRepoRoot) {
		err = git.ResetHard(ctx, wtPath, branch)
		if err == nil {
			err = git.CleanUntracked(ctx, wtPath, false, worktreeExcludePattern)
		}

		if err == nil {
			err = copyUncommittedChanges(ctx, git, reconcileSrc, wtPath, repo.baseDir)
		}

		if err != nil {
			return rollbackCreatedWorktree(ctx, zfs, git, repo.mainRepoRoot, wtPath, info, deleteBranchOnRollback, err)
		}

		return nil
	}

	err = reconcileClonedWorkingTree(
		ctx,
		git,
		reconcileSrc,
		repo.mainRepoRoot,
		wtPath,
		repo.baseDir,
		branch,
		copyPaths,
		opts,
	)
	if err != nil {
		return rollbackCreatedWorktree(ctx, zfs, git, repo.mainRepoRoot, wtPath, info, deleteBranchOnRollback, err)
	}

	return nil
}

// attachClonedDirAsGitWorktree replaces the standalone cloned .git directory inside clonePath
// with a linked git worktree pointer registered in mainRepoRoot.
func attachClonedDirAsGitWorktree(
	ctx context.Context,
	git *Git,
	mainRepoRoot, clonePath, branchName, baseBranch string,
	useExistingBranch bool,
) error {
	tmpParent, err := os.MkdirTemp(filepath.Dir(clonePath), ".wt-attach-*")
	if err != nil {
		return fmt.Errorf("creating temporary attach directory: %w", err)
	}

	defer func() { _ = os.RemoveAll(tmpParent) }()

	tmpWt := filepath.Join(tmpParent, "wt")

	if useExistingBranch {
		err = git.WorktreeAddExistingNoCheckout(ctx, mainRepoRoot, tmpWt, branchName)
	} else {
		err = git.WorktreeAddNoCheckout(ctx, mainRepoRoot, tmpWt, branchName, baseBranch)
	}

	if err != nil {
		return err
	}

	cleanupTmp := func() {
		_ = os.RemoveAll(tmpWt)
		_ = git.WorktreePrune(ctx, mainRepoRoot)

		if !useExistingBranch {
			_ = git.BranchDelete(ctx, mainRepoRoot, branchName, true)
		}
	}

	wtIndex, err := git.GitPath(ctx, tmpWt, "index")
	if err != nil {
		cleanupTmp()

		return err
	}

	clonedIndex := filepath.Join(clonePath, ".git", "index")

	err = copySingleFileIfPresent(clonedIndex, wtIndex)
	if err != nil {
		cleanupTmp()

		return fmt.Errorf("copying cloned git index: %w", err)
	}

	err = os.RemoveAll(filepath.Join(clonePath, ".git"))
	if err != nil {
		cleanupTmp()

		return fmt.Errorf("removing cloned .git directory: %w", err)
	}

	// Copy the 1-line gitdir pointer file instead of renaming so attaching works
	// when clonePath is a separate filesystem mountpoint (e.g. a ZFS clone dataset),
	// where os.Rename from tmpWt on the parent dataset fails with EXDEV.
	err = writeWorktreeGitPointer(filepath.Join(tmpWt, ".git"), filepath.Join(clonePath, ".git"))
	if err != nil {
		cleanupTmp()

		return fmt.Errorf("attaching worktree .git pointer: %w", err)
	}

	_ = os.RemoveAll(tmpWt)

	err = git.WorktreeRepair(ctx, mainRepoRoot, clonePath)
	if err != nil {
		_ = git.WorktreePrune(ctx, mainRepoRoot)

		if !useExistingBranch {
			_ = git.BranchDelete(ctx, mainRepoRoot, branchName, true)
		}

		return err
	}

	return nil
}

// writeWorktreeGitPointer copies a linked worktree's .git pointer file by value
// so it succeeds across filesystem/dataset boundaries where rename(2) returns EXDEV.
func writeWorktreeGitPointer(srcGitFile, dstGitFile string) error {
	data, err := os.ReadFile(srcGitFile)
	if err != nil {
		return fmt.Errorf("reading %s: %w", srcGitFile, err)
	}

	err = os.WriteFile(dstGitFile, data, 0o600)
	if err != nil {
		return fmt.Errorf("writing %s: %w", dstGitFile, err)
	}

	return nil
}
