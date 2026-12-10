package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Test_SelectBackend_Waterfall_Picks_Expected_Backend_When_Auto_Mode_Used(t *testing.T) {
	t.Parallel()

	repoRoot := t.TempDir()
	baseDir := t.TempDir()
	gitCommonDir := filepath.Join(repoRoot, ".git")

	err := os.MkdirAll(gitCommonDir, 0o750)
	if err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}

	repo := repoContext{
		mainRepoRoot: repoRoot,
		gitCommonDir: gitCommonDir,
		baseDir:      baseDir,
	}

	// Case 1: Dedicated ZFS dataset mountpoint + delegated zfs allow -> picks "zfs".
	fakeBinAllow := writeFakeZFSScript(t, repoRoot, "tank/code/repos/app", baseDir, true)
	zfsAllow := NewZFSRunner(map[string]string{"PATH": fakeBinAllow + ":" + os.Getenv("PATH")})

	gotBackend, plan, err := selectBackend(
		t.Context(),
		backendAuto,
		zfsAllow,
		backendHooks{
			isZFSMountpoint: func(string) bool { return true },
			probeReflink:    func(string, string, string) bool { return true },
		},
		repo,
	)
	if err != nil {
		t.Fatalf("selectBackend case 1 failed: %v", err)
	}

	if gotBackend != backendZFS {
		t.Errorf("case 1: got backend %q, want %q", gotBackend, backendZFS)
	}

	if plan.sourceDataset != "tank/code/repos/app" || plan.baseDataset != "tank/code" {
		t.Errorf("case 1: unexpected zfs plan %+v", plan)
	}

	// Case 2: Dedicated ZFS mountpoint without non-interactive privileges (e.g. inside sandbox)
	// degrades cleanly to "reflink".
	fakeBinNoPriv := writeFakeZFSScript(t, repoRoot, "tank/code/repos/app", baseDir, false)
	zfsNoPriv := NewZFSRunner(map[string]string{"PATH": fakeBinNoPriv})

	gotBackend, _, err = selectBackend(
		t.Context(),
		backendAuto,
		zfsNoPriv,
		backendHooks{
			isZFSMountpoint: func(string) bool { return true },
			probeReflink:    func(string, string, string) bool { return true },
		},
		repo,
	)
	if err != nil {
		t.Fatalf("selectBackend case 2 failed: %v", err)
	}

	if gotBackend != backendReflink {
		t.Errorf("case 2: got backend %q, want %q", gotBackend, backendReflink)
	}

	// Case 3: Plain repo directory on single tank/code ZFS dataset (not its own mountpoint)
	// picks "reflink" out of the box without needing per-repo datasets.
	gotBackend, _, err = selectBackend(
		t.Context(),
		backendAuto,
		zfsNoPriv,
		backendHooks{
			isZFSMountpoint: func(string) bool { return false },
			probeReflink:    func(string, string, string) bool { return true },
		},
		repo,
	)
	if err != nil {
		t.Fatalf("selectBackend case 3 failed: %v", err)
	}

	if gotBackend != backendReflink {
		t.Errorf("case 3: got backend %q, want %q", gotBackend, backendReflink)
	}

	// Case 4: Non-CoW filesystem (ext4 / cross-disk) falls back to "git".
	gotBackend, _, err = selectBackend(
		t.Context(),
		backendAuto,
		zfsNoPriv,
		backendHooks{
			isZFSMountpoint: func(string) bool { return false },
			probeReflink:    func(string, string, string) bool { return false },
		},
		repo,
	)
	if err != nil {
		t.Fatalf("selectBackend case 4 failed: %v", err)
	}

	if gotBackend != backendGit {
		t.Errorf("case 4: got backend %q, want %q", gotBackend, backendGit)
	}
}

func Test_Create_Returns_Error_When_Explicit_Backend_Is_Invalid_Or_Unsupported(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)
	cli.WriteFile("config.json", `{"base": "worktrees"}`)

	// 1. Invalid --backend flag.
	_, stderr, code := cli.Run("--config", "config.json", "create", "--backend", "bogus")
	if code != 1 {
		t.Fatalf("expected exit code 1 for invalid backend flag, got %d", code)
	}

	AssertContains(t, stderr, "invalid backend")

	// 2. Invalid backend in config.json.
	cli.WriteFile("bad-config.json", `{"base": "worktrees", "backend": "bogus"}`)

	_, stderr, code = cli.Run("--config", "bad-config.json", "create")
	if code != 1 {
		t.Fatalf("expected exit code 1 for invalid config backend, got %d", code)
	}

	AssertContains(t, stderr, "invalid backend")

	// 3. Explicit --backend zfs when repo is only a plain subdirectory of tank/code.
	parentMount := filepath.Dir(cli.Dir)
	baseDir := filepath.Join(cli.Dir, "worktrees")
	fakeBin := writeFakeZFSScript(t, parentMount, "tank/code", baseDir, true)
	cli.Env["PATH"] = fakeBin + ":" + cli.Env["PATH"]

	_, stderr, code = cli.Run("--config", "config.json", "create", "--backend", "zfs", "--name", "not-ds")
	if code != 1 {
		t.Fatalf("expected exit code 1 when repo is not a ZFS dataset mountpoint, got %d", code)
	}

	AssertContains(t, stderr, "sits inside dataset tank/code")
	AssertContains(t, stderr, "--backend=reflink")
}

func Test_Create_Reflink_Backend_Clones_Warm_Caches_And_Resets_Dirty_Files_When_Auto_Selects_Reflink(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)

	cli.WriteFile(".gitignore", "target/\n.env\nworktrees/\n")
	gitCommitFile(t, cli.Dir, ".gitignore")

	// Populate warm gitignored build artifacts + dirty tracked edit + non-ignored scratch file.
	cli.WriteExecutable("target/debug/app", "#!/bin/sh\necho warm-binary\n")
	cli.WriteFile(".env", "DB_PORT=5432\n")
	cli.WriteFile("README.md", "dirty uncommitted edit\n")
	cli.WriteFile("scratch.tmp", "untracked non-ignored junk\n")

	cfg := Config{
		Base:         "worktrees",
		Backend:      backendAuto,
		EffectiveCwd: cli.Dir,
	}

	git := newTestGit()

	var stdout, stderr bytes.Buffer

	err := execCreateWithHooks(
		t.Context(),
		&stdout,
		&stderr,
		cfg,
		git,
		cli.Env,
		&createOptions{customName: "reflink-clean", jsonOutput: true},
		backendHooks{
			isZFSMountpoint: func(string) bool { return false },
			probeReflink:    func(string, string, string) bool { return true },
		},
	)
	if err != nil {
		t.Fatalf("execCreateWithHooks (reflink) failed: %v\nstderr: %s", err, stderr.String())
	}

	var out jsonCreateOutput

	err = json.Unmarshal(stdout.Bytes(), &out)
	if err != nil {
		t.Fatalf("unmarshal json output: %v\nstdout: %s", err, stdout.String())
	}

	if out.Backend != backendReflink {
		t.Errorf("expected backend %q, got %q", backendReflink, out.Backend)
	}

	// Warm gitignored caches came over automatically with +x preserved and zero "copy" config.
	appInfo, err := os.Stat(filepath.Join(out.Path, "target", "debug", "app"))
	if err != nil {
		t.Fatalf("expected warm target/debug/app cloned in reflink worktree: %v", err)
	}

	if appInfo.Mode().Perm()&0o111 == 0 {
		t.Errorf("expected executable permission preserved on target/debug/app, got %v", appInfo.Mode())
	}

	if gotEnv := cli.ReadFile("worktrees/reflink-clean/.env"); gotEnv != "DB_PORT=5432\n" {
		t.Errorf("expected warm .env cloned, got %q", gotEnv)
	}

	// Dirty tracked README.md was reset to clean HEAD and non-ignored scratch.tmp was cleaned.
	if gotReadme := cli.ReadFile("worktrees/reflink-clean/README.md"); strings.Contains(gotReadme, "dirty uncommitted") {
		t.Errorf("expected dirty tracked README.md reset to HEAD, got %q", gotReadme)
	}

	if cli.FileExists("worktrees/reflink-clean/scratch.tmp") {
		t.Error("expected non-ignored untracked scratch.tmp removed when --with-changes is false")
	}

	dirty, err := git.IsDirty(t.Context(), out.Path)
	if err != nil {
		t.Fatalf("IsDirty failed: %v", err)
	}

	if dirty {
		t.Error("expected reflink worktree git status to be clean")
	}

	// Verify --no-copy skips warm gitignored caches even under reflink backend.
	stdout.Reset()
	stderr.Reset()

	err = execCreateWithHooks(
		t.Context(),
		&stdout,
		&stderr,
		cfg,
		git,
		cli.Env,
		&createOptions{customName: "reflink-nocopy", noCopy: true, jsonOutput: true},
		backendHooks{
			isZFSMountpoint: func(string) bool { return false },
			probeReflink:    func(string, string, string) bool { return true },
		},
	)
	if err != nil {
		t.Fatalf("execCreateWithHooks (reflink --no-copy) failed: %v", err)
	}

	if cli.FileExists("worktrees/reflink-nocopy/.env") || cli.FileExists("worktrees/reflink-nocopy/target") {
		t.Error("expected --no-copy to omit gitignored warm caches under reflink backend")
	}
}

func Test_Create_Reflink_Backend_Preserves_Staged_Index_And_Untracked_When_WithChanges_Set(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)

	cli.WriteFile(".gitignore", "node_modules/\nworktrees/\n")
	gitCommitFile(t, cli.Dir, ".gitignore")

	// 1. Stage a new file in the git index.
	cli.WriteFile("staged.txt", "staged content\n")

	stageCmd := testGitCmdInDir(cli.Dir, "add", "staged.txt")

	stageOut, err := stageCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git add staged.txt failed: %v\n%s", err, stageOut)
	}

	// 2. Unstaged modification + untracked file + warm cache.
	cli.WriteFile("README.md", "unstaged modification\n")
	cli.WriteFile("untracked.txt", "untracked notes\n")
	cli.WriteFile("node_modules/pkg/index.js", "module.exports = 42;\n")

	cfg := Config{
		Base:         "worktrees",
		Backend:      backendAuto,
		EffectiveCwd: cli.Dir,
	}

	var stdout, stderr bytes.Buffer

	err = execCreateWithHooks(
		t.Context(),
		&stdout,
		&stderr,
		cfg,
		newTestGit(),
		cli.Env,
		&createOptions{customName: "reflink-dirty", withChanges: true, switchOutput: true},
		backendHooks{
			isZFSMountpoint: func(string) bool { return false },
			probeReflink:    func(string, string, string) bool { return true },
		},
	)
	if err != nil {
		t.Fatalf("execCreateWithHooks (reflink --with-changes) failed: %v\nstderr: %s", err, stderr.String())
	}

	wtPath := strings.TrimSpace(stdout.String())

	// Verify staged.txt is still staged in the new worktree's index!
	cachedCmd := testGitCmdInDir(wtPath, "diff", "--cached", "--name-only")

	cachedOut, err := cachedCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git diff --cached failed: %v\n%s", err, cachedOut)
	}

	if !strings.Contains(string(cachedOut), "staged.txt") {
		t.Errorf("expected staged.txt preserved in new worktree git index, got: %q", string(cachedOut))
	}

	if got := cli.ReadFile("worktrees/reflink-dirty/README.md"); got != "unstaged modification\n" {
		t.Errorf("expected unstaged README.md preserved, got %q", got)
	}

	if got := cli.ReadFile("worktrees/reflink-dirty/untracked.txt"); got != "untracked notes\n" {
		t.Errorf("expected untracked.txt preserved, got %q", got)
	}

	if got := cli.ReadFile("worktrees/reflink-dirty/node_modules/pkg/index.js"); got != "module.exports = 42;\n" {
		t.Errorf("expected warm node_modules preserved, got %q", got)
	}
}

func Test_Create_And_Merge_ZFS_Backend_Clones_Attaches_And_Destroys_Dataset_When_ZFS_Selected(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)

	// Place worktrees outside cli.Dir so cp -a inside fake zfs clone mimics a dedicated repo dataset.
	extBase := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "wt-config.json")

	cfgBytes, err := json.Marshal(map[string]string{
		"base":    extBase,
		"backend": "zfs",
	})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}

	err = os.WriteFile(cfgPath, cfgBytes, 0o600)
	if err != nil {
		t.Fatalf("write config: %v", err)
	}

	cli.WriteFile(".gitignore", "target/\n")
	gitCommitFile(t, cli.Dir, ".gitignore")

	// Warm build artifact + dirty tracked edit (should be reset since --with-changes is not set).
	cli.WriteFile("target/cache.bin", "warm-zfs-cache\n")
	cli.WriteFile("README.md", "dirty main repo edit\n")

	repoName := filepath.Base(cli.Dir)
	repoBaseDir := filepath.Join(extBase, repoName)
	fakeBin := writeFakeZFSScript(t, cli.Dir, "tank/code/repos/"+repoName, repoBaseDir, true)
	logPath := filepath.Join(fakeBin, "zfs.log")
	cli.Env["PATH"] = fakeBin + ":" + cli.Env["PATH"]

	// Restore clean tracked README.md in main repo after create so merge into master will succeed.
	stdout, stderr, code := cli.Run("--config", cfgPath, "create", "--name", "zfs-session", "--json")
	if code != 0 {
		t.Fatalf("wt create --backend zfs failed (code %d):\n%s", code, stderr)
	}

	var created jsonCreateOutput

	err = json.Unmarshal([]byte(stdout), &created)
	if err != nil {
		t.Fatalf("unmarshal create json: %v\nstdout: %s", err, stdout)
	}

	if created.Backend != backendZFS {
		t.Errorf("expected backend %q, got %q", backendZFS, created.Backend)
	}

	// Verify wt info --field backend reports "zfs".
	fieldOut, stderr, code := cli.Run("--config", cfgPath, "info", "zfs-session", "--field", "backend")
	if code != 0 {
		t.Fatalf("wt info --field backend failed: %s", stderr)
	}

	if strings.TrimSpace(fieldOut) != backendZFS {
		t.Errorf("expected info --field backend %q, got %q", backendZFS, strings.TrimSpace(fieldOut))
	}

	// Verify .git in the cloned ZFS mountpoint was converted to a linked worktree pointer file.
	dotGitInfo, err := os.Lstat(filepath.Join(created.Path, ".git"))
	if err != nil {
		t.Fatalf("lstat worktree .git: %v", err)
	}

	if dotGitInfo.IsDir() {
		t.Error("expected cloned .git directory to be replaced by a linked worktree .git pointer file")
	}

	// Warm target/cache.bin survived O(1) ZFS clone, while dirty README.md was reset cleanly!
	cacheBytes, err := os.ReadFile(filepath.Join(created.Path, "target", "cache.bin"))
	if err != nil || string(cacheBytes) != "warm-zfs-cache\n" {
		t.Errorf("expected warm target/cache.bin in ZFS worktree, got %q (err=%v)", string(cacheBytes), err)
	}

	wtReadme, err := os.ReadFile(filepath.Join(created.Path, "README.md"))
	if err != nil {
		t.Fatalf("read worktree README.md: %v", err)
	}

	if strings.Contains(string(wtReadme), "dirty main repo edit") {
		t.Errorf("expected dirty tracked edit reset in ZFS worktree, got %q", string(wtReadme))
	}

	// Clean main repo's uncommitted README edit, commit a change in the ZFS worktree, and wt merge it!
	resetCmd := testGitCmdInDir(cli.Dir, "checkout", "--", "README.md")

	resetOut, err := resetCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reset main repo README.md: %v\n%s", err, resetOut)
	}

	gitCommitInDir(t, created.Path, "zfs-feature.txt", "built in zfs clone\n", "Add zfs feature")

	_, stderr, code = cli.Run("--config", cfgPath, "merge", "zfs-session")
	if code != 0 {
		t.Fatalf("wt merge zfs-session failed (code %d):\n%s", code, stderr)
	}

	if !gitBranchContainsFile(t, cli.Dir, "master", "zfs-feature.txt") {
		t.Error("expected commit from ZFS worktree merged onto master")
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read fake zfs log: %v", err)
	}

	zfsLog := string(logBytes)
	AssertContains(t, zfsLog, "snapshot tank/code/repos/"+repoName+"@wt-zfs-session")
	AssertContains(t, zfsLog, "clone -p -o mountpoint="+created.Path)
	AssertContains(t, zfsLog, "destroy -r tank/code/wt-"+sanitizeZFSComponent(repoName)+"/zfs-session")
	AssertContains(t, zfsLog, "destroy tank/code/repos/"+repoName+"@wt-zfs-session")
}

func Test_WriteWorktreeGitPointer_Copies_By_Value_When_Across_Mountpoints(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	dstDir := t.TempDir()
	srcGit := filepath.Join(srcDir, ".git")
	dstGit := filepath.Join(dstDir, ".git")
	want := "gitdir: /home/calvin/code/repos/demo/.git/worktrees/s1\n"

	err := os.WriteFile(srcGit, []byte(want), 0o600)
	if err != nil {
		t.Fatalf("write src .git: %v", err)
	}

	err = writeWorktreeGitPointer(srcGit, dstGit)
	if err != nil {
		t.Fatalf("writeWorktreeGitPointer failed: %v", err)
	}

	got, err := os.ReadFile(dstGit)
	if err != nil {
		t.Fatalf("read dst .git: %v", err)
	}

	if string(got) != want {
		t.Errorf("dst .git = %q, want %q", string(got), want)
	}

	srcInfo, err := os.Stat(srcGit)
	if err != nil {
		t.Fatalf("expected src .git to remain intact (copy, not rename): %v", err)
	}

	dstInfo, err := os.Stat(dstGit)
	if err != nil {
		t.Fatalf("stat dst .git: %v", err)
	}

	if os.SameFile(srcInfo, dstInfo) {
		t.Error("expected dst .git to be a distinct copied file, not renamed or hard-linked")
	}
}

func Test_Create_Reflink_Preserves_Existing_Branch_And_Probes_Custom_Path_When_Flags_Given(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)

	// Add a gitignored warm cache in main repo.
	cli.WriteFile(".gitignore", ".cache/\n")
	runTestGit(t, cli.Dir, "add", ".gitignore")
	runTestGit(t, cli.Dir, "commit", "-m", "add gitignore")

	// Create existing branch t3/reflink-resume with a unique commit ahead of master.
	runTestGit(t, cli.Dir, "checkout", "-b", "t3/reflink-resume")
	cli.WriteFile("feature.txt", "keep-this-commit")
	runTestGit(t, cli.Dir, "add", "feature.txt")
	runTestGit(t, cli.Dir, "commit", "-m", "feature commit")

	wantHead := strings.TrimSpace(runTestGit(t, cli.Dir, "rev-parse", "HEAD"))

	runTestGit(t, cli.Dir, "checkout", testBaseBranchMain)

	cli.WriteFile(".cache/warm.bin", "cached-bytes")

	customParent := t.TempDir()
	customPath := filepath.Join(customParent, "reflink-target")

	var probedDir string

	var stdout, stderr bytes.Buffer

	cfg := DefaultConfig()
	cfg.Base = "worktrees"
	cfg.EffectiveCwd = cli.Dir

	err := execCreateWithHooks(
		t.Context(),
		&stdout,
		&stderr,
		cfg,
		NewGit(nil),
		cli.Env,
		&createOptions{
			customBranch: "t3/reflink-resume",
			customPath:   customPath,
			fromBranch:   testBaseBranchMain,
			backend:      backendReflink,
			jsonOutput:   true,
		},
		backendHooks{
			isZFSMountpoint: func(string) bool { return false },
			probeReflink: func(_, _, targetDir string) bool {
				probedDir = targetDir

				return true
			},
		},
	)
	if err != nil {
		t.Fatalf("execCreateWithHooks failed: %v\nstderr: %s", err, stderr.String())
	}

	if !sameCanonicalPath(probedDir, customParent) {
		t.Errorf("probeReflink called with %q, want custom path parent %q", probedDir, customParent)
	}

	gotHead := strings.TrimSpace(runTestGit(t, customPath, "rev-parse", "HEAD"))
	if gotHead != wantHead {
		t.Errorf("reflink reset existing branch: got HEAD %s, want %s", gotHead, wantHead)
	}

	featureData, err := os.ReadFile(filepath.Join(customPath, "feature.txt"))
	if err != nil || string(featureData) != "keep-this-commit" {
		t.Errorf("expected feature.txt preserved, got %q (err=%v)", string(featureData), err)
	}

	cacheData, err := os.ReadFile(filepath.Join(customPath, ".cache", "warm.bin"))
	if err != nil || string(cacheData) != "cached-bytes" {
		t.Errorf("expected warm cache preserved, got %q (err=%v)", string(cacheData), err)
	}
}

func Test_Create_ZFS_Supports_Custom_Path_And_Slash_Branch_When_Flags_Given(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)
	cli.WriteFile("config.json", `{"base": "worktrees"}`)

	customParent := t.TempDir()
	customPath := filepath.Join(customParent, "zfs-custom-wt")

	fakeBin := writeFakeZFSScript(t, cli.Dir, "tank/code/repos/app", customParent, true)
	cli.Env["PATH"] = fakeBin + ":" + cli.Env["PATH"]

	stdout, stderr, code := cli.Run(
		"--config", "config.json",
		"create",
		"--backend", "zfs",
		"--branch", "t3/zfs-branch",
		"--path", customPath,
		"--json",
	)
	if code != 0 {
		t.Fatalf("create --backend zfs --branch --path failed (code %d):\n%s", code, stderr)
	}

	var out jsonCreateOutput

	err := json.Unmarshal([]byte(stdout), &out)
	if err != nil {
		t.Fatalf("unmarshal json: %v\n%s", err, stdout)
	}

	if out.Backend != backendZFS || out.Branch != "t3/zfs-branch" || out.Path != customPath {
		t.Fatalf("unexpected create output: %+v", out)
	}

	gotBranch := strings.TrimSpace(runTestGit(t, customPath, "branch", "--show-current"))
	if gotBranch != "t3/zfs-branch" {
		t.Errorf("git branch = %q, want %q", gotBranch, "t3/zfs-branch")
	}

	_, rmStderr, rmCode := cli.Run("--config", "config.json", "remove", "--path", customPath, "--with-branch", "--force")
	if rmCode != 0 {
		t.Fatalf("remove --path zfs worktree failed (code %d):\n%s", rmCode, rmStderr)
	}

	logBytes, err := os.ReadFile(filepath.Join(fakeBin, "zfs.log"))
	if err != nil {
		t.Fatalf("read zfs.log: %v", err)
	}

	AssertContains(t, string(logBytes), "destroy -r tank/code/wt-")
	AssertContains(t, string(logBytes), "mountpoint="+customPath)
}

// writeFakeZFSScript creates a self-contained fake `zfs` executable in a temp dir
// supporting list, allow, snapshot, clone (via cp -a), and destroy for E2E testing.
func writeFakeZFSScript(
	t *testing.T,
	repoMount, repoDataset, basePath string,
	allowDelegated bool,
) string {
	t.Helper()

	const baseDataset = "tank/code"

	binDir := t.TempDir()
	logFile := filepath.Join(binDir, "zfs.log")
	zfsPath := filepath.Join(binDir, "zfs")

	allowLine := ""
	if allowDelegated {
		allowLine = "echo 'user calvin create,destroy,mount,snapshot,clone'"
	}

	script := bashShebang(t) + `
set -euo pipefail
echo "$*" >> "` + logFile + `"

subcmd="${1:-}"
shift || true

case "$subcmd" in
  list)
    # Parse -H -o <cols> <target>
    cols=""
    target=""
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -H) shift ;;
        -o) cols="$2"; shift 2 ;;
        *) target="$1"; shift ;;
      esac
    done
    if [[ "$cols" == "name,mountpoint" ]]; then
      printf '%s\t%s\n' "` + repoDataset + `" "` + repoMount + `"
      exit 0
    fi
    if [[ "$cols" == "name" ]]; then
      if [[ "$target" == "` + basePath + `"* ]]; then
        printf '%s\n' "` + baseDataset + `"
      else
        printf '%s\n' "` + repoDataset + `"
      fi
      exit 0
    fi
    exit 1
    ;;
  allow)
    ` + allowLine + `
    exit 0
    ;;
  snapshot)
    exit 0
    ;;
  clone)
    mp=""
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -p) shift ;;
        -o)
          opt="$2"
          if [[ "$opt" == mountpoint=* ]]; then
            mp="${opt#mountpoint=}"
          fi
          shift 2
          ;;
        *) shift ;;
      esac
    done
    if [[ -n "$mp" ]]; then
      mkdir -p "$(dirname "$mp")"
      cp -a "` + repoMount + `" "$mp"
    fi
    exit 0
    ;;
  destroy)
    exit 0
    ;;
  *)
    exit 1
    ;;
esac
`

	err := os.WriteFile(zfsPath, []byte(script), 0o755)
	if err != nil {
		t.Fatalf("write fake zfs script: %v", err)
	}

	err = os.Chmod(zfsPath, 0o755)
	if err != nil {
		t.Fatalf("chmod fake zfs script: %v", err)
	}

	return binDir
}
