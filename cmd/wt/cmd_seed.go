// cmd_seed.go seeds linked worktrees with static files ("copy") and CoW build
// caches ("caches") one-way from the main repository checkout.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	flag "github.com/spf13/pflag"
)

var errSeedUnexpectedArgs = errors.New("unexpected arguments (usage: wt seed [<prev-head> <new-head> <branch-flag>])")

type seedHooks struct {
	probeReflink func(mainRepoRoot, wtPath string) bool
	ficlone      func(dstFd, srcFd uintptr) bool
}

func defaultSeedHooks() seedHooks {
	return seedHooks{
		probeReflink: probeReflinkSupport,
		ficlone:      tryFiclone,
	}
}

// SeedCmd returns the `wt seed` command.
func SeedCmd(git *Git, configInput LoadConfigInput, env map[string]string) *Command {
	flags := flag.NewFlagSet("seed", flag.ContinueOnError)
	flags.BoolP("help", "h", false, "Show help")

	return &Command{
		Flags: flags,
		Usage: "seed [prev-head new-head branch-flag]",
		Short: "Seed linked worktree files and CoW caches from main repo",
		Long: `Seed the current linked worktree from the main repository checkout.

Enable globally in ~/.gitconfig (Git 2.54+) to seed plain 'git worktree add':
  [hook "wt-seed"]
      event = post-checkout
      command = wt seed

Guards (exit 0 silently):
  • WT_IN_WT=1 is set (prevents double-seeding during 'wt create').
  • 3 post-checkout args where <prev-head> is not all zeros or <branch-flag> != "1".
  • Current directory is not a linked worktree (git-dir == git-common-dir).

Semantics (one-way from main checkout; always exits 0 in 3-arg hook mode):
  • copy   - always copied, skipping missing files and preserving existing ones.
  • caches - CoW-cloned via FICLONE when supported on the same filesystem
             (default: [".zig-cache", "target", "node_modules"]; skipped otherwise).

Examples:
  wt seed                                      # Seed current linked worktree
  wt -C ~/code/worktrees/my-repo/feat seed     # Seed specific linked worktree

See also: wt create, wt ls, wt info`,
		Exec: func(ctx context.Context, _ io.Reader, _, stderr io.Writer, args []string) error {
			return execSeedWithHooks(ctx, stderr, git, configInput, env, args, defaultSeedHooks())
		},
	}
}

func execSeedWithHooks(
	ctx context.Context,
	stderr io.Writer,
	git *Git,
	configInput LoadConfigInput,
	env map[string]string,
	args []string,
	hooks seedHooks,
) error {
	hookMode := len(args) == 3
	if len(args) != 0 && !hookMode {
		return errSeedUnexpectedArgs
	}

	if env[wtInWtEnvVar] == "1" {
		return nil
	}

	if hookMode && (!isNullOID(args[0]) || args[2] != "1") {
		return nil
	}

	err := seedCurrentWorktree(ctx, stderr, git, configInput, hooks)
	if err != nil && hookMode {
		if !errors.Is(err, ErrNotGitRepository) {
			fprintf(stderr, "warning: wt seed: %v\n", err)
		}

		return nil
	}

	return err
}

func seedCurrentWorktree(
	ctx context.Context,
	stderr io.Writer,
	git *Git,
	configInput LoadConfigInput,
	hooks seedHooks,
) error {
	workDir, err := filepath.Abs(configInput.WorkDirOverride)
	if err != nil {
		return fmt.Errorf("cannot get working directory: %w", err)
	}

	gitDir, gitCommonDir, err := git.GitDirs(ctx, workDir)
	if err != nil {
		return err
	}

	if sameCanonicalPath(gitDir, gitCommonDir) || filepath.Base(gitCommonDir) != gitDirName {
		return nil
	}

	mainRepoRoot := filepath.Dir(gitCommonDir)

	wtPath, err := git.RepoRoot(ctx, workDir)
	if err != nil {
		return err
	}

	cfg, err := LoadConfig(ctx, git, configInput)
	if err != nil {
		return err
	}

	return seedWorktreeWithHooks(ctx, stderr, mainRepoRoot, wtPath, cfg.Copy, cfg.Caches, hooks)
}

func isNullOID(oid string) bool {
	return (len(oid) == 40 || len(oid) == 64) && strings.Trim(oid, "0") == ""
}

func seedWorktree(
	ctx context.Context,
	stderr io.Writer,
	mainRepoRoot, wtPath string,
	copyPaths, cachePaths []string,
) error {
	return seedWorktreeWithHooks(ctx, stderr, mainRepoRoot, wtPath, copyPaths, cachePaths, defaultSeedHooks())
}

func seedWorktreeWithHooks(
	ctx context.Context,
	stderr io.Writer,
	mainRepoRoot, wtPath string,
	copyPaths, cachePaths []string,
	hooks seedHooks,
) error {
	for _, relPath := range copyPaths {
		err := copyPathReflink(ctx, mainRepoRoot, wtPath, relPath, false, true)
		if err != nil {
			return fmt.Errorf("copying configured path %q: %w", relPath, err)
		}
	}

	probed := false

	for _, rawPath := range cachePaths {
		ctxErr := ctx.Err()
		if ctxErr != nil {
			return fmt.Errorf("seeding cancelled: %w", ctxErr)
		}

		cleaned, err := prepareRelPath(mainRepoRoot, wtPath, rawPath)
		if err != nil {
			fprintf(stderr, "warning: skipping cache path %q: %v\n", rawPath, err)

			continue
		}

		srcPath := filepath.Join(mainRepoRoot, cleaned)
		dstPath := filepath.Join(wtPath, cleaned)

		if isInsidePath(srcPath, wtPath) {
			continue
		}

		srcInfo, srcErr := os.Lstat(srcPath)
		if srcErr != nil {
			if !errors.Is(srcErr, os.ErrNotExist) {
				fprintf(stderr, "warning: stat cache %q: %v\n", cleaned, srcErr)
			}

			continue
		}

		_, dstErr := os.Lstat(dstPath)
		if dstErr == nil {
			continue
		}

		if !errors.Is(dstErr, os.ErrNotExist) {
			fprintf(stderr, "warning: checking destination cache %q: %v\n", cleaned, dstErr)

			continue
		}

		mode := srcInfo.Mode()
		if !srcInfo.IsDir() && !mode.IsRegular() && mode&os.ModeSymlink == 0 {
			continue
		}

		if !probed {
			if !hooks.probeReflink(mainRepoRoot, wtPath) {
				return nil
			}

			probed = true
		}

		cloneErr := cloneCacheTree(ctx, srcPath, dstPath, wtPath, srcInfo, hooks.ficlone)
		if cloneErr != nil {
			_ = os.RemoveAll(dstPath)

			fprintf(stderr, "warning: failed to seed cache %q: %v\n", cleaned, cloneErr)
		}
	}

	return nil
}
