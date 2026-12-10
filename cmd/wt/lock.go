//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	lockFilePerm       = 0o600
	lockDirPerm        = 0o750
	lockMaxBackoff     = 25 * time.Millisecond
	lockMaxEINTRChecks = 1000
)

var (
	errLockWouldBlock = errors.New("lock would block")
	errInodeMismatch  = errors.New("lock file inode mismatch")
	errInvalidLockFD  = errors.New("lock file descriptor out of range")
	errMissingStatSys = errors.New("missing syscall.Stat_t file metadata")
)

// repoLock represents a held advisory exclusive file lock.
type repoLock struct {
	mu   sync.Mutex
	file *os.File
}

// Close unlocks and closes the underlying file handle. Safe to call multiple times.
func (lk *repoLock) Close() error {
	lk.mu.Lock()
	defer lk.mu.Unlock()

	if lk.file == nil {
		return nil
	}

	file := lk.file
	lk.file = nil

	var unlockErr error

	fd, fdErr := fdToInt(file.Fd())
	if fdErr != nil {
		unlockErr = fdErr
	} else {
		err := flockRetryEINTR(fd, syscall.LOCK_UN)
		if err != nil {
			unlockErr = fmt.Errorf("unlocking lock: %w", err)
		}
	}

	var closeErr error

	err := file.Close()
	if err != nil {
		closeErr = fmt.Errorf("closing lock handle: %w", err)
	}

	return errors.Join(unlockErr, closeErr)
}

// acquireRepoLock acquires an exclusive repository lock with timeout.
// Permanent filesystem errors such as EROFS fail immediately without misreporting contention.
func acquireRepoLock(
	ctx context.Context,
	lockPath string,
	timeout time.Duration,
	opErr, timeoutErr error,
) (*repoLock, error) {
	lockCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	lock, err := lockFilePolling(lockCtx, lockPath)
	if err == nil {
		return lock, nil
	}

	return nil, classifyRepoLockError(ctx, err, lockPath, opErr, timeoutErr)
}

// classifyRepoLockError distinguishes read-only sandbox errors and permanent I/O errors
// from lock contention timeouts.
func classifyRepoLockError(ctx context.Context, err error, lockPath string, opErr, timeoutErr error) error {
	if errors.Is(err, syscall.EROFS) {
		return fmt.Errorf("%w: %s: %w: %w", opErr, lockPath, errReadOnlyGitDir, err)
	}

	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", opErr, ctx.Err())
	}

	if errors.Is(err, context.DeadlineExceeded) && timeoutErr != nil {
		return errors.Join(opErr, timeoutErr, fmt.Errorf("locking %s: %w", lockPath, err))
	}

	return fmt.Errorf("%w: %w", opErr, err)
}

func lockFilePolling(ctx context.Context, path string) (*repoLock, error) {
	backoff := time.Millisecond

	for {
		ctxErr := ctx.Err()
		if ctxErr != nil {
			return nil, fmt.Errorf("acquiring lock on %s: %w", path, ctxErr)
		}

		file, openErr := openLockFile(path)
		if openErr != nil {
			return nil, fmt.Errorf("opening lockfile: %w", openErr)
		}

		acqErr := tryAcquireExclusive(file, path)
		if acqErr == nil {
			return &repoLock{file: file}, nil
		}

		_ = file.Close()

		retryable := errors.Is(acqErr, errLockWouldBlock) || errors.Is(acqErr, errInodeMismatch)
		if !retryable {
			return nil, acqErr
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("acquiring lock on %s: %w", path, ctx.Err())
		case <-time.After(backoff):
		}

		if backoff < lockMaxBackoff {
			backoff = min(backoff*2, lockMaxBackoff)
		}
	}
}

func openLockFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, lockFilePerm)
	if err == nil {
		return file, nil
	}

	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	mkdirErr := os.MkdirAll(filepath.Dir(path), lockDirPerm)
	if mkdirErr != nil {
		return nil, fmt.Errorf("create lock dir: %w", mkdirErr)
	}

	file, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, lockFilePerm)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	return file, nil
}

func tryAcquireExclusive(file *os.File, path string) error {
	fd, err := fdToInt(file.Fd())
	if err != nil {
		return err
	}

	err = flockRetryEINTR(fd, syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return errLockWouldBlock
		}

		return fmt.Errorf("flock: %w", err)
	}

	matched, matchErr := lockFileMatchesPath(path, file)
	if matchErr != nil {
		_ = flockRetryEINTR(fd, syscall.LOCK_UN)

		if errors.Is(matchErr, os.ErrNotExist) {
			return errInodeMismatch
		}

		return matchErr
	}

	if !matched {
		_ = flockRetryEINTR(fd, syscall.LOCK_UN)

		return errInodeMismatch
	}

	return nil
}

func lockFileMatchesPath(path string, file *os.File) (bool, error) {
	fInfo, err := file.Stat()
	if err != nil {
		return false, fmt.Errorf("stat open lock file: %w", err)
	}

	pInfo, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("stat lock path: %w", err)
	}

	fSys, fOK := fInfo.Sys().(*syscall.Stat_t)
	pSys, pOK := pInfo.Sys().(*syscall.Stat_t)

	if !fOK || !pOK || fSys == nil || pSys == nil {
		return false, errMissingStatSys
	}

	return fSys.Dev == pSys.Dev && fSys.Ino == pSys.Ino, nil
}

func flockRetryEINTR(fd int, how int) error {
	var err error

	for range lockMaxEINTRChecks {
		err = syscall.Flock(fd, how)
		if err == nil {
			return nil
		}

		if !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("flock syscall: %w", err)
		}
	}

	return fmt.Errorf("flock syscall interrupted: %w", err)
}

func fdToInt(fd uintptr) (int, error) {
	if fd > uintptr(math.MaxInt) {
		return 0, errInvalidLockFD
	}

	return int(fd), nil
}
