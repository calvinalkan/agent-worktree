//go:build linux && (amd64 || arm64)

package main

import "syscall"

// ficloneIoctl is Linux FICLONE (_IOW(0x94, 9, int)) for atomic CoW file cloning
// supported by Btrfs, XFS, OCFS2, and OpenZFS 2.2+.
const ficloneIoctl = 0x40049409

func tryFiclone(dstFd, srcFd uintptr) bool {
	if dstFd == ^uintptr(0) || srcFd == ^uintptr(0) {
		return false
	}

	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, dstFd, ficloneIoctl, srcFd)

	return errno == 0
}
