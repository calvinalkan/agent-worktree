package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	flag "github.com/spf13/pflag"
)

// Errors for create command.
var (
	// ErrNameAlreadyInUse is returned when the requested worktree name is already in use.
	ErrNameAlreadyInUse = errors.New("name already in use (use wt list to see worktrees)")

	errSwitchAndJSONMutuallyExclusive = errors.New("cannot use --switch and --json together")
	errAcquiringCreateLock            = errors.New("acquiring create lock")
	errCreateLockTimedOut             = errors.New("another wt process may be running")
	errBranchAlreadyCheckedOut        = errors.New("branch is already checked out in another worktree")
)

// createLockTimeout is the maximum time to wait for the create lock.
// We only hold the lock during ID/name generation and metadata write, not during copies or hooks.
const createLockTimeout = 5 * time.Second

// worktreeExcludePattern is the pattern added to .git/info/exclude
// to prevent .wt/worktree.json from being tracked.
const worktreeExcludePattern = ".wt/worktree.json"

type createOptions struct {
	customName   string
	customBranch string
	customPath   string
	fromBranch   string
	backend      string
	withChanges  bool
	noCopy       bool
	jsonOutput   bool
	switchOutput bool
}

// CreateCmd returns the create command.
func CreateCmd(cfg Config, git *Git, env map[string]string) *Command {
	flags := flag.NewFlagSet("create", flag.ContinueOnError)
	flags.BoolP("help", "h", false, "Show help")
	flags.StringP("name", "n", "", "Worktree and branch name (default: auto-generated)")
	flags.String("branch", "", "Git branch to create or check out (default: same as name; supports '/')")
	flags.String("path", "", "Directory path for the worktree (default: <base>/<repo>/<name>)")
	flags.StringP("from-branch", "b", "", "Branch to base off (default: current branch)")
	flags.String("backend", "", "Worktree backend: auto, git, reflink, zfs (default: config or auto)")
	flags.Bool("with-changes", false, "Copy staged, unstaged, and untracked files to new worktree")
	flags.Bool("no-copy", false, "Skip copying untracked/ignored caches from repository")
	flags.Bool("json", false, "Output as JSON")
	flags.BoolP("switch", "s", false, "Output only the path (for use with cd)")

	return &Command{
		Flags:   flags,
		Usage:   "create [flags]",
		Short:   "Create a new worktree",
		Aliases: []string{"new"},
		Long: `Create a new worktree with auto-generated name and unique ID.

A git branch is created with the same name as the worktree. The worktree
directory is created at <base>/<repo>/<name>, where base is configured
in .wt/config.json or ~/.config/wt/config.json.

Use --branch to override the git branch independently of the worktree name
(including slash-separated names like feat/auth); if the branch already exists
and is not checked out elsewhere, it is checked out idempotently without
resetting its commits. Use --path to materialize the worktree at an explicit
directory path (non-existent or empty directory).

Backends (--backend or "backend" in config.json, default "auto"):
  • auto     - picks zfs (if repo is a ZFS dataset mountpoint with non-interactive
               privileges), else reflink (OpenZFS block cloning, Btrfs, XFS),
               else git
  • reflink  - CoW-clones working tree and warm caches without sudo or datasets
  • zfs      - O(1) ZFS dataset snapshot + clone attached as a linked git worktree
  • git      - standard git worktree add (+ configured "copy" paths)

Config (.wt/config.json or ~/.config/wt/config.json):
  • base     - root directory for worktrees (default: "~/code/worktrees")
  • backend  - default backend: auto, git, reflink, or zfs
  • copy     - repo-relative paths copied into new worktrees (e.g. [".env", "node_modules"])

Metadata is written to .wt/worktree.json inside the new worktree.
If .wt/hooks/post-create exists and is executable, it runs in WT_PATH with
WT_ID, WT_AGENT_ID, WT_NAME, WT_PATH, WT_BASE_BRANCH, and WT_REPO_ROOT.
Hook output goes to stderr so --json/--switch stdout stays clean; a non-zero
exit rolls back the worktree (and newly created branch). --json and --switch
are mutually exclusive.

JSON output (--json):
  {"name", "agent_id", "id", "path", "branch", "from", "backend"}

Examples:
  wt create --json                                   # Create and parse path/id
  wt create --name feat-auth --from-branch main      # Custom name + base branch
  wt create --branch feat/auth --path /tmp/wt-auth   # Custom branch + explicit path
  wt create --with-changes --backend reflink         # Carry uncommitted changes
  wt create --no-copy -s                             # Skip warm caches, print path

See also: wt ls, wt info, wt merge, wt remove`,
		Exec: func(ctx context.Context, _ io.Reader, stdout, stderr io.Writer, _ []string) error {
			opts := createOptions{}
			opts.customName, _ = flags.GetString("name")
			opts.customBranch, _ = flags.GetString("branch")
			opts.customPath, _ = flags.GetString("path")
			opts.fromBranch, _ = flags.GetString("from-branch")
			opts.backend, _ = flags.GetString("backend")
			opts.withChanges, _ = flags.GetBool("with-changes")
			opts.noCopy, _ = flags.GetBool("no-copy")
			opts.jsonOutput, _ = flags.GetBool("json")
			opts.switchOutput, _ = flags.GetBool("switch")

			if opts.jsonOutput && opts.switchOutput {
				return errSwitchAndJSONMutuallyExclusive
			}

			return execCreate(ctx, stdout, stderr, cfg, git, env, &opts)
		},
	}
}

// ensureWorktreeExcluded adds .wt/worktree.json to .git/info/exclude if not present.
// Returns a warning message if the operation fails, or empty string on success.
func ensureWorktreeExcluded(gitCommonDir string) string {
	excludePath := filepath.Join(gitCommonDir, "info", "exclude")

	content, err := os.ReadFile(excludePath)
	if err != nil {
		return fmt.Sprintf("warning: could not read %s: %v\nPlease add '%s' to your .gitignore manually.",
			excludePath, err, worktreeExcludePattern)
	}

	lines := strings.SplitSeq(string(content), "\n")
	for line := range lines {
		if strings.TrimSpace(line) == worktreeExcludePattern {
			return ""
		}
	}

	newContent := string(content)
	if newContent != "" && !strings.HasSuffix(newContent, "\n") {
		newContent += "\n"
	}

	newContent += worktreeExcludePattern + "\n"

	err = os.WriteFile(excludePath, []byte(newContent), 0o600)
	if err != nil {
		return fmt.Sprintf("warning: could not update %s: %v\nPlease add '%s' to your .gitignore manually.",
			excludePath, err, worktreeExcludePattern)
	}

	return ""
}

func execCreate(
	ctx context.Context,
	stdout, stderr io.Writer,
	cfg Config,
	git *Git,
	env map[string]string,
	opts *createOptions,
) error {
	return execCreateWithHooks(ctx, stdout, stderr, cfg, git, env, opts, defaultBackendHooks())
}

func execCreateWithHooks(
	ctx context.Context,
	stdout, stderr io.Writer,
	cfg Config,
	git *Git,
	env map[string]string,
	opts *createOptions,
	hooks backendHooks,
) error {
	if opts.customName != "" {
		err := validateWorktreeName(opts.customName)
		if err != nil {
			return err
		}
	}

	requestedBackend := opts.backend
	if requestedBackend == "" {
		requestedBackend = cfg.Backend
	}

	if requestedBackend == "" {
		requestedBackend = backendAuto
	}

	err := validateBackendMode(requestedBackend)
	if err != nil {
		return err
	}

	repo, err := openRepoContext(ctx, cfg, git, env)
	if err != nil {
		return err
	}

	srcWorktreeRoot, err := git.RepoRoot(ctx, cfg.EffectiveCwd)
	if err != nil {
		return err
	}

	var customWtPath string
	if opts.customPath != "" {
		customWtPath, err = resolveCustomWorktreePath(opts.customPath, cfg.EffectiveCwd, env)
		if err != nil {
			return err
		}

		err = validateCustomCreatePath(customWtPath, repo.mainRepoRoot, repo.gitCommonDir)
		if err != nil {
			return err
		}
	}

	useExistingBranch := false

	if opts.customBranch != "" {
		err = git.ValidateBranchName(ctx, repo.mainRepoRoot, opts.customBranch)
		if err != nil {
			return err
		}

		exists, existsErr := git.BranchExists(ctx, repo.mainRepoRoot, opts.customBranch)
		if existsErr != nil {
			return existsErr
		}

		if exists {
			checkedOutPath, findErr := git.FindWorktreeForBranch(ctx, repo.mainRepoRoot, opts.customBranch)
			if findErr != nil {
				return findErr
			}

			if checkedOutPath != "" {
				return fmt.Errorf("%w: %s (%s)", errBranchAlreadyCheckedOut, opts.customBranch, checkedOutPath)
			}

			useExistingBranch = true
		}
	}

	if warning := ensureWorktreeExcluded(repo.gitCommonDir); warning != "" {
		fprintln(stderr, warning)
	}

	baseBranch := opts.fromBranch
	if baseBranch != "" {
		if strings.TrimSpace(baseBranch) != baseBranch || strings.HasPrefix(baseBranch, "-") {
			return fmt.Errorf("%w: %q", ErrInvalidBranchName, baseBranch)
		}
	}

	if baseBranch == "" {
		currentBranch, branchErr := git.CurrentBranch(ctx, cfg.EffectiveCwd)

		switch {
		case branchErr != nil && !useExistingBranch:
			return fmt.Errorf("getting current branch (use --from-branch if in detached HEAD): %w", branchErr)
		case branchErr != nil || currentBranch == "":
			if !useExistingBranch {
				return fmt.Errorf("getting current branch (use --from-branch if in detached HEAD): %w", ErrGitCurrentBranch)
			}

			baseBranch = opts.customBranch
		default:
			baseBranch = currentBranch
		}
	}

	targetParentDir := repo.baseDir
	if customWtPath != "" {
		targetParentDir = filepath.Dir(customWtPath)
	}

	err = os.MkdirAll(targetParentDir, 0o750)
	if err != nil {
		return fmt.Errorf("cannot create target directory: %w", err)
	}

	zfs := NewZFSRunner(env)

	probeRepo := repo
	probeRepo.baseDir = targetParentDir

	resolvedBackend, zfsInfo, err := selectBackend(ctx, requestedBackend, zfs, hooks, probeRepo)
	if err != nil {
		return err
	}

	lock, err := acquireRepoLock(
		ctx,
		worktreeLockPath(repo.gitCommonDir),
		createLockTimeout,
		errAcquiringCreateLock,
		errCreateLockTimedOut,
	)
	if err != nil {
		return err
	}

	defer func() { _ = lock.Close() }()

	existingWithPaths, err := findRepoWorktreesWithPaths(ctx, git, repo)
	if err != nil {
		return fmt.Errorf("scanning existing worktrees: %w", err)
	}

	existing := make([]WorktreeInfo, 0, len(existingWithPaths))
	nextID := 1

	for i := range existingWithPaths {
		wt := existingWithPaths[i].WorktreeInfo
		existing = append(existing, wt)

		if wt.ID >= nextID {
			nextID = wt.ID + 1
		}
	}

	existingNames := getExistingNames(existing)

	agentID, err := generateAgentID(existingNames)
	if err != nil {
		return err
	}

	name := opts.customName
	if name == "" {
		name = agentID
	}

	if slices.Contains(existingNames, name) {
		return fmt.Errorf("%w: %s", ErrNameAlreadyInUse, name)
	}

	wtPath := customWtPath
	if wtPath == "" {
		wtPath = resolveWorktreePath(cfg, repo.mainRepoRoot, name, env)
	}

	branch := opts.customBranch
	if branch == "" {
		branch = name
	}

	info := &WorktreeInfo{
		Name:       name,
		AgentID:    agentID,
		ID:         nextID,
		Branch:     branch,
		BaseBranch: baseBranch,
		Backend:    resolvedBackend,
		Created:    time.Now().UTC(),
	}

	err = materializeWorktreeByBackend(
		ctx,
		zfs,
		git,
		hooks,
		repo,
		zfsInfo,
		requestedBackend,
		targetParentDir,
		srcWorktreeRoot,
		wtPath,
		branch,
		baseBranch,
		useExistingBranch,
		info,
		lock,
		cfg.Copy,
		opts,
	)
	if err != nil {
		return err
	}

	// Route hook stdout and stderr to stderr so machine-parseable stdout
	// (--json and --switch) stays clean.
	hookRunner := NewHookRunner(repo.mainRepoRoot, env, stderr, stderr)

	err = hookRunner.RunPostCreate(ctx, info, wtPath)
	if err != nil {
		return rollbackCreatedWorktree(
			ctx,
			zfs,
			git,
			repo.mainRepoRoot,
			wtPath,
			info,
			!useExistingBranch,
			fmt.Errorf("post-create hook failed (check hook output above): %w", err),
		)
	}

	if opts.switchOutput {
		fprintln(stdout, wtPath)

		return nil
	}

	if opts.jsonOutput {
		return outputCreateJSON(stdout, info, wtPath)
	}

	fprintln(stderr, "Created worktree:")
	fprintf(stdout, "  name:        %s\n", name)
	fprintf(stdout, "  agent_id:    %s\n", agentID)
	fprintf(stdout, "  id:          %d\n", nextID)
	fprintf(stdout, "  path:        %s\n", wtPath)
	fprintf(stdout, "  branch:      %s\n", branch)
	fprintf(stdout, "  from:        %s\n", baseBranch)
	fprintf(stdout, "  backend:     %s\n", info.Backend)

	return nil
}

func materializeWorktreeByBackend(
	ctx context.Context,
	zfs *ZFSRunner,
	git *Git,
	hooks backendHooks,
	repo repoContext,
	zfsInfo zfsPlan,
	requestedBackend, targetParentDir, srcWorktreeRoot, wtPath, branch, baseBranch string,
	useExistingBranch bool,
	info *WorktreeInfo,
	lock *repoLock,
	copyPaths []string,
	opts *createOptions,
) error {
	switch info.Backend {
	case backendZFS:
		allowPrompt := requestedBackend == backendZFS

		err := materializeZFSWorktree(
			ctx,
			zfs,
			git,
			repo,
			zfsInfo,
			srcWorktreeRoot,
			wtPath,
			branch,
			baseBranch,
			useExistingBranch,
			info,
			lock,
			copyPaths,
			opts,
			allowPrompt,
		)
		if err == nil {
			return nil
		}

		// In auto mode, if zfs snapshot/clone fails due to privilege/sandbox limits
		// before attaching git metadata, degrade cleanly to reflink or git.
		if requestedBackend == backendAuto && info.ZFS == nil && isZFSPermissionError(err.Error(), err) {
			if hooks.probeReflink(repo.mainRepoRoot, repo.gitCommonDir, targetParentDir) {
				info.Backend = backendReflink

				return materializeReflinkWorktree(ctx, git, repo, srcWorktreeRoot, wtPath, branch, baseBranch, useExistingBranch, info, lock, copyPaths, opts)
			}

			info.Backend = backendGit

			return materializeGitWorktree(ctx, git, repo, srcWorktreeRoot, wtPath, branch, baseBranch, useExistingBranch, info, lock, copyPaths, opts)
		}

		return err

	case backendReflink:
		return materializeReflinkWorktree(ctx, git, repo, srcWorktreeRoot, wtPath, branch, baseBranch, useExistingBranch, info, lock, copyPaths, opts)

	default:
		info.Backend = backendGit

		return materializeGitWorktree(ctx, git, repo, srcWorktreeRoot, wtPath, branch, baseBranch, useExistingBranch, info, lock, copyPaths, opts)
	}
}

func materializeGitWorktree(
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
		err = git.WorktreeAddExisting(ctx, repo.mainRepoRoot, wtPath, branch)
	} else {
		err = git.WorktreeAdd(ctx, repo.mainRepoRoot, wtPath, branch, baseBranch)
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

	if !opts.noCopy && len(copyPaths) > 0 {
		err = copyConfiguredPaths(ctx, repo.mainRepoRoot, wtPath, copyPaths)
		if err != nil {
			return rollbackCreatedWorktree(ctx, nil, git, repo.mainRepoRoot, wtPath, info, deleteBranchOnRollback, err)
		}
	}

	if opts.withChanges {
		err = copyUncommittedChanges(ctx, git, srcWorktreeRoot, wtPath, repo.baseDir)
		if err != nil {
			return rollbackCreatedWorktree(
				ctx,
				nil,
				git,
				repo.mainRepoRoot,
				wtPath,
				info,
				deleteBranchOnRollback,
				fmt.Errorf("copying uncommitted changes: %w", err),
			)
		}
	}

	return nil
}

// copyUncommittedChanges copies staged, unstaged, and untracked files from srcRoot to dstDir,
// preserving file modes and symlinks and using CoW reflinks when supported.
func copyUncommittedChanges(ctx context.Context, git *Git, srcRoot, dstDir, baseDir string) error {
	files, err := git.ChangedFiles(ctx, srcRoot)
	if err != nil {
		return fmt.Errorf("getting changed files: %w", err)
	}

	for _, relPath := range files {
		srcPath := filepath.Join(srcRoot, relPath)
		if isInsidePath(srcPath, baseDir) || isInsidePath(srcPath, dstDir) {
			continue
		}

		info, statErr := os.Lstat(srcPath)
		if statErr != nil || info.IsDir() {
			// Deleted files or nested git repositories/worktrees reported as directory gitlinks.
			continue
		}

		err = copyPathReflink(ctx, srcRoot, dstDir, relPath, true, true)
		if err != nil {
			return err
		}
	}

	return nil
}

// jsonCreateOutput is the JSON output format for the create command.
type jsonCreateOutput struct {
	Name    string `json:"name"`
	AgentID string `json:"agent_id"`
	ID      int    `json:"id"`
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	From    string `json:"from"`
	Backend string `json:"backend"`
}

func outputCreateJSON(output io.Writer, info *WorktreeInfo, path string) error {
	result := jsonCreateOutput{
		Name:    info.Name,
		AgentID: info.AgentID,
		ID:      info.ID,
		Path:    path,
		Branch:  effectiveWorktreeBranch(info),
		From:    info.BaseBranch,
		Backend: effectiveWorktreeBackend(info.Backend),
	}

	enc := json.NewEncoder(output)
	enc.SetIndent("", "  ")

	encodeErr := enc.Encode(result)
	if encodeErr != nil {
		return fmt.Errorf("encoding JSON: %w", encodeErr)
	}

	return nil
}
