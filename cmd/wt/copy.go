package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// gitDirName is the standard git metadata directory/file entry name.
const gitDirName = ".git"

// Errors for CoW / reflink path copying.
var (
	errInvalidCopyPath  = errors.New("invalid copy path (must be relative and stay within repository)")
	errReservedCopyPath = errors.New("cannot copy reserved git or worktree metadata path")
	errSymlinkParent    = errors.New("cannot traverse symlinked parent directory while copying")
	errUnsupportedEntry = errors.New("unsupported special file type")
)

// validateCopyRelPath ensures relPath is a safe repository-relative path
// that does not target .git or .wt/worktree.json.
func validateCopyRelPath(relPath string) (string, error) {
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" {
		return "", fmt.Errorf("%w: %q", errInvalidCopyPath, relPath)
	}

	cleaned := filepath.Clean(trimmed)
	if !filepath.IsLocal(cleaned) {
		return "", fmt.Errorf("%w: %q", errInvalidCopyPath, relPath)
	}

	slashed := filepath.ToSlash(cleaned)
	if slashed == gitDirName || strings.HasPrefix(slashed, gitDirName+"/") || slashed == worktreeExcludePattern {
		return "", fmt.Errorf("%w: %q", errReservedCopyPath, relPath)
	}

	return cleaned, nil
}

// checkNoSymlinkParents ensures none of the intermediate parent directories of relPath under root
// are symlinks, preventing configured copy paths from traversing outside the repository or worktree.
func checkNoSymlinkParents(root, relPath string) error {
	dir := filepath.Dir(relPath)
	if dir == "." || dir == "" {
		return nil
	}

	cur := root

	for part := range strings.SplitSeq(filepath.ToSlash(dir), "/") {
		if part == "" || part == "." {
			continue
		}

		cur = filepath.Join(cur, part)

		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}

			return fmt.Errorf("checking parent directory %s: %w", part, err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", errSymlinkParent, relPath)
		}
	}

	return nil
}

// copyConfiguredPaths copies configured untracked/ignored paths from mainRepoRoot into wtPath,
// skipping paths that do not exist in mainRepoRoot and preserving any files already checked out by git.
func copyConfiguredPaths(ctx context.Context, mainRepoRoot, wtPath string, paths []string) error {
	for _, relPath := range paths {
		err := copyPathReflink(ctx, mainRepoRoot, wtPath, relPath, false, true)
		if err != nil {
			return fmt.Errorf("copying configured path %q: %w", relPath, err)
		}
	}

	return nil
}

// copyWorkingTreeReflink CoW-clones all working-tree entries (including gitignored caches)
// from srcRoot into wtPath, skipping .git, .wt/worktree.json, and any worktrees under baseDir.
func copyWorkingTreeReflink(ctx context.Context, srcRoot, wtPath, baseDir string) error {
	entries, err := os.ReadDir(srcRoot)
	if err != nil {
		return fmt.Errorf("reading source working tree: %w", err)
	}

	for _, entry := range entries {
		ctxErr := ctx.Err()
		if ctxErr != nil {
			return fmt.Errorf("copy cancelled: %w", ctxErr)
		}

		name := entry.Name()
		if name == gitDirName {
			continue
		}

		childSrc := filepath.Join(srcRoot, name)
		if isInsidePath(childSrc, wtPath) || isInsidePath(childSrc, baseDir) {
			continue
		}

		err = copyPathReflink(ctx, srcRoot, wtPath, name, false, true)
		if err != nil {
			return err
		}
	}

	return nil
}

// copySingleFileIfPresent copies srcFile to dstFile using reflinks if srcFile exists.
func copySingleFileIfPresent(srcPath, dstPath string) error {
	info, err := os.Lstat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return fmt.Errorf("stat %s: %w", srcPath, err)
	}

	if !info.Mode().IsRegular() {
		return nil
	}

	return copyRegularFileReflink(filepath.Base(dstPath), srcPath, dstPath, info.Mode().Perm(), true)
}

// copyPathReflink copies relPath from srcRoot into dstRoot using CoW reflinks when supported
// (FICLONE ioctl and Linux copy_file_range via io.Copy), falling back to regular copies while
// preserving file modes and symlinks.
func copyPathReflink(
	ctx context.Context,
	srcRoot, dstRoot, relPath string,
	overwriteExisting, skipMissing bool,
) error {
	err := ctx.Err()
	if err != nil {
		return fmt.Errorf("copy cancelled: %w", err)
	}

	cleaned, err := validateCopyRelPath(relPath)
	if err != nil {
		return err
	}

	err = checkNoSymlinkParents(srcRoot, cleaned)
	if err != nil {
		return err
	}

	err = checkNoSymlinkParents(dstRoot, cleaned)
	if err != nil {
		return err
	}

	srcPath := filepath.Join(srcRoot, cleaned)
	dstPath := filepath.Join(dstRoot, cleaned)

	info, err := os.Lstat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && skipMissing {
			return nil
		}

		return fmt.Errorf("stat %s: %w", cleaned, err)
	}

	return copyEntryReflink(ctx, srcRoot, dstRoot, cleaned, srcPath, dstPath, info, overwriteExisting)
}

func copyEntryReflink(
	ctx context.Context,
	srcRoot, dstRoot, relPath, srcPath, dstPath string,
	info os.FileInfo,
	overwriteExisting bool,
) error {
	err := ctx.Err()
	if err != nil {
		return fmt.Errorf("copy cancelled: %w", err)
	}

	if isInsidePath(srcPath, dstRoot) {
		return nil
	}

	mode := info.Mode()

	if mode&os.ModeSymlink != 0 {
		return copySymlinkEntry(relPath, srcPath, dstPath, overwriteExisting)
	}

	if info.IsDir() {
		return copyDirEntry(ctx, srcRoot, dstRoot, relPath, srcPath, dstPath, overwriteExisting)
	}

	if !mode.IsRegular() {
		return fmt.Errorf("%w: %s (%s)", errUnsupportedEntry, relPath, mode.String())
	}

	return copyRegularFileReflink(relPath, srcPath, dstPath, mode.Perm(), overwriteExisting)
}

func copySymlinkEntry(relPath, srcPath, dstPath string, overwriteExisting bool) error {
	_, dstErr := os.Lstat(dstPath)
	if dstErr == nil {
		if !overwriteExisting {
			return nil
		}

		rmErr := os.RemoveAll(dstPath)
		if rmErr != nil {
			return fmt.Errorf("removing existing destination %s: %w", relPath, rmErr)
		}
	} else if !errors.Is(dstErr, os.ErrNotExist) {
		return fmt.Errorf("checking destination %s: %w", relPath, dstErr)
	}

	mkdirErr := os.MkdirAll(filepath.Dir(dstPath), 0o750)
	if mkdirErr != nil {
		return fmt.Errorf("creating parent directory for %s: %w", relPath, mkdirErr)
	}

	target, readErr := os.Readlink(srcPath)
	if readErr != nil {
		return fmt.Errorf("reading symlink %s: %w", relPath, readErr)
	}

	linkErr := os.Symlink(target, dstPath)
	if linkErr != nil {
		return fmt.Errorf("creating symlink %s: %w", relPath, linkErr)
	}

	return nil
}

func copyDirEntry(
	ctx context.Context,
	srcRoot, dstRoot, relPath, srcPath, dstPath string,
	overwriteExisting bool,
) error {
	mkdirErr := os.MkdirAll(dstPath, 0o750)
	if mkdirErr != nil {
		return fmt.Errorf("creating directory %s: %w", relPath, mkdirErr)
	}

	entries, readErr := os.ReadDir(srcPath)
	if readErr != nil {
		return fmt.Errorf("reading directory %s: %w", relPath, readErr)
	}

	for _, entry := range entries {
		ctxErr := ctx.Err()
		if ctxErr != nil {
			return fmt.Errorf("copy cancelled: %w", ctxErr)
		}

		childRel := filepath.Join(relPath, entry.Name())
		slashed := filepath.ToSlash(childRel)

		if entry.Name() == gitDirName || slashed == worktreeExcludePattern {
			continue
		}

		childSrc := filepath.Join(srcRoot, childRel)
		childDst := filepath.Join(dstRoot, childRel)

		childInfo, statErr := os.Lstat(childSrc)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}

			return fmt.Errorf("stat %s: %w", childRel, statErr)
		}

		copyErr := copyEntryReflink(ctx, srcRoot, dstRoot, childRel, childSrc, childDst, childInfo, overwriteExisting)
		if copyErr != nil {
			return copyErr
		}
	}

	return nil
}

func copyRegularFileReflink(
	relPath, srcPath, dstPath string,
	perm os.FileMode,
	overwriteExisting bool,
) error {
	dstInfo, dstErr := os.Lstat(dstPath)
	if dstErr == nil {
		if !overwriteExisting {
			return nil
		}

		if dstInfo.IsDir() || dstInfo.Mode()&os.ModeSymlink != 0 {
			rmErr := os.RemoveAll(dstPath)
			if rmErr != nil {
				return fmt.Errorf("removing existing destination %s: %w", relPath, rmErr)
			}
		} else {
			rmErr := os.Remove(dstPath)
			if rmErr != nil {
				return fmt.Errorf("removing existing file %s: %w", relPath, rmErr)
			}
		}
	} else if !errors.Is(dstErr, os.ErrNotExist) {
		return fmt.Errorf("checking destination %s: %w", relPath, dstErr)
	}

	mkdirErr := os.MkdirAll(filepath.Dir(dstPath), 0o750)
	if mkdirErr != nil {
		return fmt.Errorf("creating parent directory for %s: %w", relPath, mkdirErr)
	}

	srcFile, openErr := os.Open(srcPath)
	if openErr != nil {
		return fmt.Errorf("opening source %s: %w", relPath, openErr)
	}

	defer func() { _ = srcFile.Close() }()

	dstFile, createErr := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if createErr != nil {
		return fmt.Errorf("creating destination %s: %w", relPath, createErr)
	}

	cloned := tryFiclone(dstFile.Fd(), srcFile.Fd())
	if !cloned {
		_, copyErr := io.Copy(dstFile, srcFile)
		if copyErr != nil {
			_ = dstFile.Close()

			return fmt.Errorf("copying data for %s: %w", relPath, copyErr)
		}
	}

	chmodErr := dstFile.Chmod(perm)
	if chmodErr != nil {
		_ = dstFile.Close()

		return fmt.Errorf("setting permissions on %s: %w", relPath, chmodErr)
	}

	closeErr := dstFile.Close()
	if closeErr != nil {
		return fmt.Errorf("closing destination %s: %w", relPath, closeErr)
	}

	return nil
}
