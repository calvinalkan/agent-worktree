package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const (
	// gitDirName is the standard git metadata directory/file entry name.
	gitDirName = ".git"

	// cacheSmallFileMaxBytes is the maximum file size (128 KiB) eligible for an
	// io.Copy fallback when tryFiclone returns false on a CoW filesystem (such as
	// OpenZFS feature@embedded_data inline blocks like Zig's ~80-byte manifests).
	cacheSmallFileMaxBytes = 128 * 1024

	// cacheWorkerCountMax caps concurrent file-cloning goroutines per cache entry.
	cacheWorkerCountMax = 8
)

var (
	errInvalidCopyPath      = errors.New("invalid copy path (must be relative and stay within repository)")
	errReservedCopyPath     = errors.New("cannot copy reserved git or worktree metadata path")
	errSymlinkParent        = errors.New("cannot traverse symlinked parent directory while copying")
	errEscapingCacheSymlink = errors.New("cache symlink escapes cache directory")
	errCacheReflinkFailed   = errors.New("reflink clone failed for large cache file")
)

type fileJob struct {
	src string
	dst string
}

// prepareRelPath validates that relPath is a safe repository-relative path
// (not .git or .wt/worktree.json) with no symlinked intermediate directories.
func prepareRelPath(srcRoot, dstRoot, relPath string) (string, error) {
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

	err := checkNoSymlinkParents(srcRoot, cleaned)
	if err != nil {
		return "", err
	}

	err = checkNoSymlinkParents(dstRoot, cleaned)
	if err != nil {
		return "", err
	}

	return cleaned, nil
}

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

// copyPathReflink copies relPath from srcRoot into dstRoot using FICLONE when
// supported and falling back to io.Copy, preserving file modes and symlinks
// while skipping special files (sockets, FIFOs, devices).
func copyPathReflink(
	ctx context.Context,
	srcRoot, dstRoot, relPath string,
	overwriteExisting, skipMissing bool,
) error {
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return fmt.Errorf("copy cancelled: %w", ctxErr)
	}

	cleaned, err := prepareRelPath(srcRoot, dstRoot, relPath)
	if err != nil {
		return err
	}

	srcPath := filepath.Join(srcRoot, cleaned)

	_, err = os.Lstat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && skipMissing {
			return nil
		}

		return fmt.Errorf("stat %s: %w", cleaned, err)
	}

	walkErr := filepath.WalkDir(srcPath, func(path string, entry iofs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return fmt.Errorf("copy cancelled: %w", ctx.Err())
		}

		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path != srcPath {
				return nil
			}

			return err
		}

		if isInsidePath(path, dstRoot) {
			if entry.IsDir() {
				return iofs.SkipDir
			}

			return nil
		}

		rel, relErr := filepath.Rel(srcRoot, path)
		if relErr != nil {
			return fmt.Errorf("resolving path %s: %w", path, relErr)
		}

		slashed := filepath.ToSlash(rel)
		if path != srcPath && (entry.Name() == gitDirName || slashed == worktreeExcludePattern) {
			if entry.IsDir() {
				return iofs.SkipDir
			}

			return nil
		}

		target := filepath.Join(dstRoot, rel)

		switch {
		case entry.Type()&os.ModeSymlink != 0:
			return copySymlink(path, target, overwriteExisting)
		case entry.IsDir():
			return os.MkdirAll(target, 0o750)
		case entry.Type().IsRegular():
			skip, prepErr := prepareDestination(target, overwriteExisting)
			if prepErr != nil || skip {
				return prepErr
			}

			return cloneRegularFile(path, target, tryFiclone, -1)
		default:
			return nil
		}
	})
	if walkErr != nil {
		return fmt.Errorf("copying %s: %w", cleaned, walkErr)
	}

	return nil
}

// cloneCacheTree CoW-clones a cache file or directory from src to dst using a
// bounded worker pool, skipping special files and transient build paths and
// rejecting symlinks that escape src.
func cloneCacheTree(
	ctx context.Context,
	src, dst, wtPath string,
	info os.FileInfo,
	ficlone func(dstFd, srcFd uintptr) bool,
) error {
	mode := info.Mode()

	if mode&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", errEscapingCacheSymlink, src)
	}

	if mode.IsRegular() {
		if isTransientCachePath(src) {
			return nil
		}

		err := os.MkdirAll(filepath.Dir(dst), 0o750)
		if err != nil {
			return fmt.Errorf("creating parent directory for %s: %w", dst, err)
		}

		return cloneRegularFile(src, dst, ficlone, cacheSmallFileMaxBytes)
	}

	if !info.IsDir() {
		return nil
	}

	cacheRoot, err := os.OpenRoot(src)
	if err != nil {
		return fmt.Errorf("opening cache root %s: %w", src, err)
	}

	defer func() { _ = cacheRoot.Close() }()

	workCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	workerCount := max(1, min(runtime.GOMAXPROCS(0), cacheWorkerCountMax))
	jobs := make(chan fileJob, workerCount*4)

	var wg sync.WaitGroup

	for range workerCount {
		wg.Go(func() {
			for job := range jobs {
				if workCtx.Err() != nil {
					continue
				}

				cloneErr := cloneRegularFile(job.src, job.dst, ficlone, cacheSmallFileMaxBytes)
				if cloneErr != nil {
					cancel(cloneErr)
				}
			}
		})
	}

	walkErr := filepath.WalkDir(src, func(path string, entry iofs.DirEntry, err error) error {
		if workCtx.Err() != nil {
			return context.Cause(workCtx)
		}

		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path != src {
				return nil
			}

			return err
		}

		if path == wtPath || isTransientCachePath(path) {
			if entry.IsDir() {
				return iofs.SkipDir
			}

			return nil
		}

		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			return fmt.Errorf("resolving cache path %s: %w", path, relErr)
		}

		target := filepath.Join(dst, rel)

		switch {
		case entry.IsDir():
			return os.MkdirAll(target, 0o750)
		case entry.Type()&os.ModeSymlink != 0:
			return cloneCacheSymlink(cacheRoot, src, path, target)
		case entry.Type().IsRegular():
			select {
			case jobs <- fileJob{src: path, dst: target}:
			case <-workCtx.Done():
				return context.Cause(workCtx)
			}
		}

		return nil
	})

	close(jobs)
	// Wait for all workers to finish before any caller rollback calls os.RemoveAll.
	wg.Wait()

	if walkErr != nil {
		return fmt.Errorf("cloning cache %s: %w", src, walkErr)
	}

	cause := context.Cause(workCtx)
	if cause != nil {
		return fmt.Errorf("cloning cache %s: %w", src, cause)
	}

	return nil
}

func isTransientCachePath(path string) bool {
	padded := "/" + filepath.ToSlash(filepath.Clean(path)) + "/"

	return strings.Contains(padded, "/.zig-cache/tmp/") || strings.Contains(padded, "/target/.cargo-lock/")
}

func prepareDestination(dstPath string, overwrite bool) (bool, error) {
	_, err := os.Lstat(dstPath)
	if err == nil {
		if !overwrite {
			return true, nil
		}

		rmErr := os.RemoveAll(dstPath)
		if rmErr != nil {
			return false, fmt.Errorf("removing existing destination %s: %w", dstPath, rmErr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("checking destination %s: %w", dstPath, err)
	}

	mkdirErr := os.MkdirAll(filepath.Dir(dstPath), 0o750)
	if mkdirErr != nil {
		return false, fmt.Errorf("creating parent directory for %s: %w", dstPath, mkdirErr)
	}

	return false, nil
}

func copySymlink(srcPath, dstPath string, overwrite bool) error {
	skip, err := prepareDestination(dstPath, overwrite)
	if err != nil || skip {
		return err
	}

	target, err := os.Readlink(srcPath)
	if err != nil {
		return fmt.Errorf("reading symlink %s: %w", srcPath, err)
	}

	err = os.Symlink(target, dstPath)
	if err != nil {
		return fmt.Errorf("creating symlink %s: %w", dstPath, err)
	}

	return nil
}

// cloneCacheSymlink verifies via os.Root (RESOLVE_BENEATH) and lexical bounds
// that srcPath's link target stays strictly inside srcCacheDir before linking.
func cloneCacheSymlink(cacheRoot *os.Root, srcCacheDir, srcPath, dstPath string) error {
	target, err := os.Readlink(srcPath)
	if err != nil {
		return fmt.Errorf("reading symlink %s: %w", srcPath, err)
	}

	if target == "" || filepath.IsAbs(target) || !isInsidePath(filepath.Join(filepath.Dir(srcPath), target), srcCacheDir) {
		return fmt.Errorf("%w: %s -> %s", errEscapingCacheSymlink, srcPath, target)
	}

	rel, err := filepath.Rel(srcCacheDir, srcPath)
	if err != nil {
		return fmt.Errorf("resolving symlink %s: %w", srcPath, err)
	}

	_, statErr := cacheRoot.Stat(rel)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("%w: %s -> %s", errEscapingCacheSymlink, srcPath, target)
	}

	err = os.Symlink(target, dstPath)
	if err != nil {
		return fmt.Errorf("creating symlink %s: %w", dstPath, err)
	}

	return nil
}

// cloneRegularFile clones srcPath to dstPath via ficlone, falling back to io.Copy
// when maxFallbackBytes < 0 (unlimited) or the file size is <= maxFallbackBytes.
func cloneRegularFile(
	srcPath, dstPath string,
	ficlone func(dstFd, srcFd uintptr) bool,
	maxFallbackBytes int64,
) error {
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("opening source %s: %w", srcPath, err)
	}

	defer func() { _ = srcFile.Close() }()

	info, err := srcFile.Stat()
	if err != nil {
		return fmt.Errorf("stat source %s: %w", srcPath, err)
	}

	dstFile, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("creating destination %s: %w", dstPath, err)
	}

	defer func() { _ = dstFile.Close() }()

	if !ficlone(dstFile.Fd(), srcFile.Fd()) {
		if maxFallbackBytes >= 0 {
			if info.Size() > maxFallbackBytes {
				return fmt.Errorf("%w: %s (%d bytes)", errCacheReflinkFailed, srcPath, info.Size())
			}

			written, copyErr := io.Copy(dstFile, io.LimitReader(srcFile, maxFallbackBytes+1))
			if copyErr != nil {
				return fmt.Errorf("copying small cache file %s: %w", srcPath, copyErr)
			}

			if written > maxFallbackBytes {
				return fmt.Errorf("%w: %s (%d bytes)", errCacheReflinkFailed, srcPath, written)
			}
		} else {
			_, copyErr := io.Copy(dstFile, srcFile)
			if copyErr != nil {
				return fmt.Errorf("copying data for %s: %w", srcPath, copyErr)
			}
		}
	}

	err = dstFile.Chmod(info.Mode().Perm())
	if err != nil {
		return fmt.Errorf("setting permissions on %s: %w", dstPath, err)
	}

	err = dstFile.Close()
	if err != nil {
		return fmt.Errorf("closing destination %s: %w", dstPath, err)
	}

	return nil
}
