//go:build linux && (amd64 || arm64)

package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"syscall"
)

// ficloneIoctl is Linux FICLONE (_IOW(0x94, 9, int)) for atomic CoW file cloning
// supported by Btrfs, XFS, OCFS2, and OpenZFS 2.2+.
const ficloneIoctl = 0x40049409

// reflinkProbeSize is 16 KiB of incompressible random bytes so OpenZFS
// feature@embedded_data allocates a real DVA block rather than inlining tiny buffers.
const reflinkProbeSize = 16 * 1024

func tryFiclone(dstFd, srcFd uintptr) bool {
	if dstFd == ^uintptr(0) || srcFd == ^uintptr(0) {
		return false
	}

	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, dstFd, ficloneIoctl, srcFd)

	return errno == 0
}

// probeReflinkSupport reports whether FICLONE succeeds directly between
// mainRepoRoot and wtPath (returning false on EOPNOTSUPP or cross-mount EXDEV).
func probeReflinkSupport(mainRepoRoot, wtPath string) bool {
	srcDir := mainRepoRoot
	dotGit := filepath.Join(mainRepoRoot, gitDirName)

	info, statErr := os.Stat(dotGit)
	if statErr == nil && info.IsDir() {
		srcDir = dotGit
	}

	src, err := os.CreateTemp(srcDir, ".wt-probe-*")
	if err != nil {
		return false
	}

	defer func() {
		_ = src.Close()
		_ = os.Remove(src.Name())
	}()

	buf := make([]byte, reflinkProbeSize)
	_, _ = rand.Read(buf)

	_, writeErr := src.Write(buf)
	if writeErr != nil || src.Sync() != nil {
		return false
	}

	dst, err := os.CreateTemp(wtPath, ".wt-probe-*")
	if err != nil {
		return false
	}

	defer func() {
		_ = dst.Close()
		_ = os.Remove(dst.Name())
	}()

	return tryFiclone(dst.Fd(), src.Fd())
}
