//go:build linux

package main

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
)

// zfsSuperMagic is the Linux statfs f_type magic number for OpenZFS.
const zfsSuperMagic = 0x2fc12fc1

// reflinkProbeSize is 16 KiB of non-compressible data so OpenZFS feature@embedded_data
// allocates a real DVA block rather than inlining <= 112-byte compressed data.
const reflinkProbeSize = 16 * 1024

var reflinkProbeSeq atomic.Uint64

// isZFSDatasetMountpoint reports whether dir sits on ZFS and is the root mountpoint
// of its own ZFS dataset (distinct st_dev from its parent directory).
func isZFSDatasetMountpoint(dir string) bool {
	if !isZFSFilesystem(dir) {
		return false
	}

	cleaned := filepath.Clean(dir)
	parent := filepath.Dir(cleaned)

	if parent == cleaned {
		return true
	}

	return !sameFilesystemDevice(cleaned, parent)
}

func isZFSFilesystem(dir string) bool {
	var st syscall.Statfs_t

	err := syscall.Statfs(dir, &st)
	if err != nil {
		return false
	}

	return st.Type == zfsSuperMagic
}

func sameFilesystemDevice(pathA, pathB string) bool {
	infoA, errA := os.Stat(pathA)
	if errA != nil {
		return false
	}

	infoB, errB := os.Stat(pathB)
	if errB != nil {
		return false
	}

	statA, okA := infoA.Sys().(*syscall.Stat_t)
	statB, okB := infoB.Sys().(*syscall.Stat_t)

	if !okA || !okB {
		return false
	}

	return statA.Dev == statB.Dev
}

// probeReflinkSupport checks whether CoW reflinks (FICLONE or OpenZFS block cloning)
// work between mainRepoRoot and baseDir without silently falling back to byte copies.
func probeReflinkSupport(mainRepoRoot, gitCommonDir, baseDir string) bool {
	seq := reflinkProbeSeq.Add(1)
	pid := os.Getpid()

	srcProbe := filepath.Join(baseDir, fmt.Sprintf(".wt-probe-src-%d-%d", pid, seq))
	dstProbe := filepath.Join(baseDir, fmt.Sprintf(".wt-probe-dst-%d-%d", pid, seq))

	buf := make([]byte, reflinkProbeSize)
	_, _ = rand.Read(buf)

	srcWrite, err := os.OpenFile(srcProbe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}

	defer func() { _ = os.Remove(srcProbe) }()

	_, writeErr := srcWrite.Write(buf)
	syncErr := srcWrite.Sync()
	closeErr := srcWrite.Close()

	if writeErr != nil || syncErr != nil || closeErr != nil {
		return false
	}

	srcRead, err := os.Open(srcProbe)
	if err != nil {
		return false
	}

	defer func() { _ = srcRead.Close() }()

	dstWrite, err := os.OpenFile(dstProbe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}

	defer func() {
		_ = dstWrite.Close()
		_ = os.Remove(dstProbe)
	}()

	cloned := tryFiclone(dstWrite.Fd(), srcRead.Fd())
	if cloned {
		if sameFilesystemDevice(mainRepoRoot, baseDir) {
			return true
		}

		// Across sibling ZFS datasets or Btrfs subvolumes st_dev differs, so
		// verify cross-mountpoint cloning against an existing file in the repo.
		if probeCrossDeviceFiclone(mainRepoRoot, gitCommonDir, baseDir, pid, seq) {
			return true
		}

		return isZFSFilesystem(mainRepoRoot) && isZFSFilesystem(baseDir) && zfsBlockCloningEnabled()
	}

	// OpenZFS 2.2.0-2.2.3 implemented block cloning in copy_file_range before
	// wiring FICLONE (.remap_file_range) in 2.2.4.
	if isZFSFilesystem(mainRepoRoot) && isZFSFilesystem(baseDir) && sameFilesystemDevice(mainRepoRoot, baseDir) {
		return zfsBlockCloningEnabled()
	}

	return false
}

func probeCrossDeviceFiclone(mainRepoRoot, gitCommonDir, baseDir string, pid int, seq uint64) bool {
	candidate := findExistingRegularFile(gitCommonDir, 4096)
	if candidate == "" {
		candidate = findExistingRegularFile(mainRepoRoot, 4096)
	}

	if candidate == "" {
		return false
	}

	srcFile, err := os.Open(candidate)
	if err != nil {
		return false
	}

	defer func() { _ = srcFile.Close() }()

	crossDst := filepath.Join(baseDir, fmt.Sprintf(".wt-probe-cross-%d-%d", pid, seq))

	dstFile, err := os.OpenFile(crossDst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}

	defer func() {
		_ = dstFile.Close()
		_ = os.Remove(crossDst)
	}()

	return tryFiclone(dstFile.Fd(), srcFile.Fd())
}

func findExistingRegularFile(dir string, minBytes int64) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}

	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}

		fullPath := filepath.Join(dir, entry.Name())

		info, statErr := os.Stat(fullPath)
		if statErr == nil && info.Mode().IsRegular() && info.Size() >= minBytes {
			return fullPath
		}
	}

	return ""
}

func zfsBlockCloningEnabled() bool {
	data, err := os.ReadFile("/sys/module/zfs/parameters/zfs_bclone_enabled")
	if err != nil {
		return false
	}

	val := strings.TrimSpace(string(data))

	return val == "1" || strings.EqualFold(val, "y")
}
