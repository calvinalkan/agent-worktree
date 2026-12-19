package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func Test_CopyPathReflink_Copies_Files_Modes_And_Symlinks_When_Tree_Has_Mixed_Entries(t *testing.T) {
	t.Parallel()

	srcRoot := t.TempDir()
	dstRoot := t.TempDir()

	binDir := filepath.Join(srcRoot, "node_modules", ".bin")

	err := os.MkdirAll(binDir, 0o750)
	if err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	pkgDir := filepath.Join(srcRoot, "node_modules", "pkg")

	err = os.MkdirAll(pkgDir, 0o750)
	if err != nil {
		t.Fatalf("mkdir pkg failed: %v", err)
	}

	cliPath := filepath.Join(pkgDir, "cli.sh")

	err = os.WriteFile(cliPath, []byte("#!/bin/sh\necho hi\n"), 0o755)
	if err != nil {
		t.Fatalf("write cli.sh failed: %v", err)
	}

	err = os.Chmod(cliPath, 0o755)
	if err != nil {
		t.Fatalf("chmod cli.sh failed: %v", err)
	}

	linkPath := filepath.Join(binDir, "pkg-cli")

	err = os.Symlink("../pkg/cli.sh", linkPath)
	if err != nil {
		t.Fatalf("symlink failed: %v", err)
	}

	err = copyPathReflink(t.Context(), srcRoot, dstRoot, "node_modules", false, false)
	if err != nil {
		t.Fatalf("copyPathReflink failed: %v", err)
	}

	dstCLI := filepath.Join(dstRoot, "node_modules", "pkg", "cli.sh")

	info, err := os.Lstat(dstCLI)
	if err != nil {
		t.Fatalf("stat dst cli.sh failed: %v", err)
	}

	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("expected executable bits preserved on copied file, got mode %v", info.Mode())
	}

	dstLink := filepath.Join(dstRoot, "node_modules", ".bin", "pkg-cli")

	linkInfo, err := os.Lstat(dstLink)
	if err != nil {
		t.Fatalf("lstat dst symlink failed: %v", err)
	}

	if linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink to be preserved, got mode %v", linkInfo.Mode())
	}

	target, err := os.Readlink(dstLink)
	if err != nil {
		t.Fatalf("readlink failed: %v", err)
	}

	if target != "../pkg/cli.sh" {
		t.Errorf("expected symlink target %q, got %q", "../pkg/cli.sh", target)
	}

	// Mutating destination file must not mutate source file (CoW isolation).
	err = os.WriteFile(dstCLI, []byte("mutated in worktree\n"), 0o755)
	if err != nil {
		t.Fatalf("mutate dst failed: %v", err)
	}

	srcData, err := os.ReadFile(cliPath)
	if err != nil {
		t.Fatalf("read src failed: %v", err)
	}

	if string(srcData) != "#!/bin/sh\necho hi\n" {
		t.Errorf("source file was modified by destination write: %q", string(srcData))
	}
}

func Test_CopyPathReflink_Skips_Existing_Files_When_Overwrite_Disabled(t *testing.T) {
	t.Parallel()

	srcRoot := t.TempDir()
	dstRoot := t.TempDir()

	err := os.WriteFile(filepath.Join(srcRoot, "tracked.txt"), []byte("from-main"), 0o644)
	if err != nil {
		t.Fatalf("write src tracked.txt: %v", err)
	}

	err = os.WriteFile(filepath.Join(dstRoot, "tracked.txt"), []byte("from-worktree-branch"), 0o644)
	if err != nil {
		t.Fatalf("write dst tracked.txt: %v", err)
	}

	err = copyPathReflink(t.Context(), srcRoot, dstRoot, "tracked.txt", false, true)
	if err != nil {
		t.Fatalf("copyPathReflink failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dstRoot, "tracked.txt"))
	if err != nil {
		t.Fatalf("read dst tracked.txt: %v", err)
	}

	if string(got) != "from-worktree-branch" {
		t.Errorf("expected existing destination file to remain unchanged, got %q", string(got))
	}

	// Missing paths are skipped cleanly when skipMissing is true.
	err = copyPathReflink(t.Context(), srcRoot, dstRoot, "does-not-exist", false, true)
	if err != nil {
		t.Errorf("expected missing path to be skipped, got: %v", err)
	}
}

func Test_CopyPathReflink_Returns_Error_When_Path_Invalid_Or_Reserved(t *testing.T) {
	t.Parallel()

	srcRoot := t.TempDir()
	dstRoot := t.TempDir()

	invalid := []string{"", "../escape", "/abs/path", ".git", ".git/config", ".wt/worktree.json"}
	for _, relPath := range invalid {
		err := copyPathReflink(t.Context(), srcRoot, dstRoot, relPath, false, true)
		if err == nil {
			t.Errorf("expected error for path %q, got nil", relPath)
		}
	}
}

func Test_CopyPathReflink_Returns_Error_When_Context_Cancelled(t *testing.T) {
	t.Parallel()

	srcRoot := t.TempDir()
	dstRoot := t.TempDir()

	err := os.WriteFile(filepath.Join(srcRoot, "file.txt"), []byte("hello"), 0o644)
	if err != nil {
		t.Fatalf("write src file: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err = copyPathReflink(ctx, srcRoot, dstRoot, "file.txt", false, false)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got: %v", err)
	}
}

func Test_CopyPathReflink_Skips_Destination_When_Nested_Inside_Source(t *testing.T) {
	t.Parallel()

	srcRoot := t.TempDir()
	dstRoot := filepath.Join(srcRoot, "worktrees", "wt-1")

	err := os.MkdirAll(filepath.Join(srcRoot, "cache"), 0o750)
	if err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}

	err = os.WriteFile(filepath.Join(srcRoot, "cache", "a.txt"), []byte("cached"), 0o644)
	if err != nil {
		t.Fatalf("write a.txt: %v", err)
	}

	err = os.MkdirAll(dstRoot, 0o750)
	if err != nil {
		t.Fatalf("mkdir dstRoot: %v", err)
	}

	err = copyPathReflink(t.Context(), srcRoot, dstRoot, "worktrees", false, true)
	if err != nil {
		t.Fatalf("expected nested destination inside source to be skipped without recursion, got: %v", err)
	}

	_, err = os.Stat(filepath.Join(dstRoot, "worktrees", "wt-1"))
	if !os.IsNotExist(err) {
		t.Errorf("expected dstRoot not to be copied into itself, stat err: %v", err)
	}
}

func Test_CopyPathReflink_Skips_Special_Files_When_Directory_Contains_Sockets_Or_FIFOs(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == windowsOS {
		t.Skip("skipping Unix socket/FIFO test on Windows")
	}

	srcCLI := NewCLITesterAt(t, t.TempDir())
	dstCLI := NewCLITesterAt(t, t.TempDir())

	srcCLI.WriteFile("local-state/config.txt", "ok\n")
	mustMakeSpecialFiles(t, filepath.Join(srcCLI.Dir, "local-state"))

	err := copyPathReflink(t.Context(), srcCLI.Dir, dstCLI.Dir, "local-state", false, false)
	if err != nil {
		t.Fatalf("expected copyPathReflink to skip special files without failing, got: %v", err)
	}

	if got := dstCLI.ReadFile("local-state/config.txt"); got != "ok\n" {
		t.Errorf("expected config.txt copied, got %q", got)
	}

	for _, special := range []string{"local-state/mysqld.sock", "local-state/events.pipe"} {
		_, lstatErr := os.Lstat(filepath.Join(dstCLI.Dir, special))
		if !os.IsNotExist(lstatErr) {
			t.Errorf("expected %s skipped, lstat err=%v", special, lstatErr)
		}
	}
}
