package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

const (
	nullOIDSHA1    = "0000000000000000000000000000000000000000"
	nullOIDSHA256  = "0000000000000000000000000000000000000000000000000000000000000000"
	nonNullOIDSHA1 = "1111111111111111111111111111111111111111"
	newHeadOIDSHA1 = "2222222222222222222222222222222222222222"
	mainSecretEnv  = "MAIN_SECRET=1\n"
	devShmRoot     = "/dev/shm"
)

var shmSeq atomic.Uint64

func Test_Seed_Exits_Silently_When_Hook_Guards_Do_Not_Match(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)
	cli.WriteFile(".wt/config.json", `{"base": "worktrees", "copy": [".env"]}`)
	cli.WriteFile(".env", "API_KEY=from-main\n")
	cli.WriteFile("node_modules/pkg/index.js", "module.exports = 1;\n")

	wtPath := filepath.Join(cli.Dir, "worktrees", "linked-wt")
	runTestGit(t, cli.Dir, "worktree", "add", "-b", "linked-wt", wtPath, testBaseBranchMain)

	wtCLI := NewCLITesterAt(t, wtPath)

	// WT_IN_WT=1, non-null prevHEAD, and branchFlag != "1" are silent no-ops.
	wtCLI.Env["WT_IN_WT"] = "1"
	assertSilentNoOp(t, wtCLI, "seed")
	assertSilentNoOp(t, wtCLI, "seed", nullOIDSHA1, newHeadOIDSHA1, "1")
	delete(wtCLI.Env, "WT_IN_WT")

	assertSilentNoOp(t, wtCLI, "seed", nonNullOIDSHA1, newHeadOIDSHA1, "1")
	assertSilentNoOp(t, wtCLI, "seed", nullOIDSHA1, newHeadOIDSHA1, "0")

	if wtCLI.FileExists(".env") || wtCLI.FileExists("node_modules") {
		t.Fatal("expected non-matching guards not to seed files")
	}

	// Main checkout and bare repo (git-dir == git-common-dir) are silent no-ops.
	mainOnly := NewCLITester(t)
	initRealGitRepo(t, mainOnly.Dir)
	mainOnly.WriteFile(".wt/config.json", `{"copy": [".env"]}`)
	assertSilentNoOp(t, mainOnly, "seed")
	assertSilentNoOp(t, mainOnly, "seed", nullOIDSHA1, newHeadOIDSHA1, "1")

	bareCLI := NewCLITester(t)
	runTestGit(t, bareCLI.Dir, "init", "--bare")
	assertSilentNoOp(t, bareCLI, "seed", nullOIDSHA1, newHeadOIDSHA1, "1")

	// Valid 64-zero SHA-256 null OID + branchFlag=1 from a linked worktree subdir seeds root.
	wtCLI.WriteFile("src/nested/keep.txt", "ok")
	stdout, stderr, code := wtCLI.RunInDir(filepath.Join(wtPath, "src", "nested"), "seed", nullOIDSHA256, newHeadOIDSHA1, "1")

	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("expected SHA-256 null OID hook seed to succeed, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	if got := wtCLI.ReadFile(".env"); got != "API_KEY=from-main\n" {
		t.Errorf("expected .env seeded at worktree root, got %q", got)
	}
}

func Test_Seed_Handles_Errors_And_Warnings_When_Args_Repo_Or_Config_Invalid(t *testing.T) {
	t.Parallel()

	nonGit := NewCLITester(t)
	AssertContains(t, nonGit.MustFail("seed"), "not a git repository")
	assertSilentNoOp(t, nonGit, "seed", nullOIDSHA1, newHeadOIDSHA1, "1")

	for _, badArgs := range [][]string{{"seed", "a"}, {"seed", "a", "b"}, {"seed", "a", "b", "c", "d"}} {
		AssertContains(t, nonGit.MustFail(badArgs...), "unexpected arguments")
	}

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)

	wtPath := filepath.Join(cli.Dir, "worktrees", "wt-bad")
	runTestGit(t, cli.Dir, "worktree", "add", "-b", "wt-bad", wtPath, testBaseBranchMain)
	wtCLI := NewCLITesterAt(t, wtPath)

	for _, badCfg := range []struct {
		json    string
		wantErr string
	}{
		{`{malformed`, "parsing config"},
		{`{"copy": ["../escape"]}`, "invalid copy path"},
	} {
		cli.WriteFile(".wt/config.json", badCfg.json)
		AssertContains(t, wtCLI.MustFail("seed"), badCfg.wantErr)

		_, hookStderr, hookCode := wtCLI.Run("seed", nullOIDSHA1, newHeadOIDSHA1, "1")
		if hookCode != 0 {
			t.Fatalf("expected exit code 0 in hook mode for %s, got %d", badCfg.json, hookCode)
		}

		AssertContains(t, hookStderr, "warning: wt seed:")
	}
}

func Test_Seed_And_Create_Coordinate_When_Git_PostCheckout_Hook_Is_Active(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == windowsOS {
		t.Skip("skipping shell hook test on Windows")
	}

	wtBin := buildSharedWtBinary(t)

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)

	hooksDir := t.TempDir()
	hookLog := filepath.Join(t.TempDir(), "hook.log")
	spyHook := bashShebang(t) + "\nprintf 'WT_IN_WT=%s\\n' \"${WT_IN_WT:-unset}\" >> " + strconv.Quote(hookLog) +
		"\nexec " + strconv.Quote(wtBin) + ` seed "$@"` + "\n"

	err := os.WriteFile(filepath.Join(hooksDir, "post-checkout"), []byte(spyHook), 0o755)
	if err != nil {
		t.Fatalf("write post-checkout hook: %v", err)
	}

	runTestGit(t, cli.Dir, "config", "core.hooksPath", hooksDir)

	cli.WriteFile(".gitignore", ".env\nnode_modules/\nworktrees/\n")
	gitCommitFile(t, cli.Dir, ".gitignore")

	// Keep .wt/config.json untracked in mainRepoRoot to exercise linked-worktree config fallback.
	cli.WriteFile(".wt/config.json", `{"base": "worktrees", "copy": [".env"]}`)
	cli.WriteFile(".env", mainSecretEnv)
	cli.WriteFile("node_modules/pkg/ver.txt", "from-main\n")

	// 1. Plain `git worktree add` fires post-checkout -> `wt seed` populates .env & CoW caches.
	plainWt := filepath.Join(t.TempDir(), "plain-wt")
	runTestGit(t, cli.Dir, "worktree", "add", "-b", "plain-branch", plainWt, testBaseBranchMain)
	plainCLI := NewCLITesterAt(t, plainWt)

	if got := plainCLI.ReadFile(".env"); got != mainSecretEnv {
		t.Fatalf("expected .env seeded by post-checkout hook, got %q", got)
	}

	// Subsequent branch switch and file checkout must not clobber modified .env.
	plainCLI.WriteFile(".env", "LOCAL_OVERRIDE=1\n")
	runTestGit(t, plainWt, "checkout", "-b", "switched-branch")
	plainCLI.WriteFile("README.md", "dirty\n")
	runTestGit(t, plainWt, "checkout", "--", "README.md")

	if got := plainCLI.ReadFile(".env"); got != "LOCAL_OVERRIDE=1\n" {
		t.Errorf("expected git switch / file checkout not to clobber .env, got %q", got)
	}

	// 2. `wt create` sets WT_IN_WT=1 (no double-seed), seeds before post-create, and seeds from main (never sibling).
	cli.WriteExecutable(".wt/hooks/post-create", bashShebang(t)+"\nset -e\ngrep -q 'MAIN_SECRET=1' \"$WT_PATH/.env\"\n")

	var out1 jsonCreateOutput

	err = json.Unmarshal([]byte(cli.MustRun("create", "--name", "wt-1", "--json")), &out1)
	if err != nil {
		t.Fatalf("unmarshal wt-1 json: %v", err)
	}

	logData, err := os.ReadFile(hookLog)
	if err != nil {
		t.Fatalf("read hook log: %v", err)
	}

	AssertContains(t, string(logData), "WT_IN_WT=1")

	// Poison sibling wt-1 and invoke `wt create wt-2` from inside wt-1 -> must still seed from mainRepoRoot!
	wt1CLI := NewCLITesterAt(t, out1.Path)
	wt1CLI.WriteFile(".env", "MAIN_SECRET=poisoned\n")
	wt1CLI.WriteFile("node_modules/pkg/ver.txt", "poisoned\n")

	var out2 jsonCreateOutput

	err = json.Unmarshal([]byte(wt1CLI.MustRun("create", "--name", "wt-2", "--json")), &out2)
	if err != nil {
		t.Fatalf("unmarshal wt-2 json: %v", err)
	}

	if got := cli.ReadFileAt(out2.Path, ".env"); got != mainSecretEnv {
		t.Errorf("expected wt-2 seeded from mainRepoRoot, got %q", got)
	}

	// 3. `wt create --no-copy` suppresses both internal seeding and the global post-checkout hook.
	_ = os.Remove(filepath.Join(cli.Dir, ".wt", "hooks", "post-create"))

	var out3 jsonCreateOutput

	err = json.Unmarshal([]byte(cli.MustRun("create", "--name", "wt-nocopy", "--no-copy", "--json")), &out3)
	if err != nil {
		t.Fatalf("unmarshal wt-nocopy json: %v", err)
	}

	if cli.FileExistsAt(out3.Path, ".env") || cli.FileExistsAt(out3.Path, "node_modules") {
		t.Error("expected --no-copy to leave .env and node_modules unseeded even with hook active")
	}

	// 4. Real Git 2.54+ `-c hook.wt-seed.event=post-checkout -c hook.wt-seed.command=...` e2e check.
	if !gitSupportsConfigHooks() {
		return
	}

	runTestGit(t, cli.Dir, "config", "--unset", "core.hooksPath")

	hookCmd := strconv.Quote(wtBin) + " seed"
	git254Wt := filepath.Join(t.TempDir(), "wt-git254")

	runTestGit(
		t, cli.Dir,
		"-c", "hook.wt-seed.event=post-checkout",
		"-c", "hook.wt-seed.command="+hookCmd,
		"worktree", "add", "-b", "feat-git254", git254Wt, testBaseBranchMain,
	)

	if got := cli.ReadFileAt(git254Wt, ".env"); got != mainSecretEnv {
		t.Errorf("expected Git 2.54 config hook to seed .env, got %q", got)
	}

	clonedDir := filepath.Join(t.TempDir(), "cloned")
	runTestGit(
		t, cli.Dir,
		"-c", "hook.wt-seed.event=post-checkout",
		"-c", "hook.wt-seed.command="+hookCmd,
		"clone", cli.Dir, clonedDir,
	)

	if cli.FileExistsAt(clonedDir, ".env") {
		t.Error("expected git clone main checkout not to seed untracked .env")
	}
}

func Test_Config_Merges_Caches_OptOut_And_MainRepo_Fallback_When_Loading(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)

	xdgDir := filepath.Join(t.TempDir(), "xdg")
	cli.Env["XDG_CONFIG_HOME"] = xdgDir
	git := newTestGit()

	load := func(dir string) Config {
		t.Helper()

		cfg, err := LoadConfig(t.Context(), git, LoadConfigInput{WorkDirOverride: dir, Env: cli.Env})
		if err != nil {
			t.Fatalf("LoadConfig(%s) failed: %v", dir, err)
		}

		return cfg
	}

	if def := load(cli.Dir); !slices.Equal(def.Caches, []string{".zig-cache", "target", "node_modules"}) || def.Copy != nil {
		t.Fatalf("unexpected defaults: Caches=%v Copy=%v", def.Caches, def.Copy)
	}

	xdgCLI := NewCLITesterAt(t, xdgDir)
	xdgCLI.WriteFile("wt/config.json", `{"caches": ["vendor", ".cache"]}`)
	cli.WriteFile(".wt/config.json", `{"base": "worktrees", "copy": [".env"]}`)

	if inh := load(cli.Dir); !slices.Equal(inh.Caches, []string{"vendor", ".cache"}) {
		t.Errorf("expected XDG caches inherited when omitted in project config, got %v", inh.Caches)
	}

	// Explicit `"caches": []` in untracked mainRepoRoot/.wt/config.json disables caches in linked worktrees.
	cli.WriteFile(".wt/config.json", `{"base": "worktrees", "copy": [".env"], "caches": []}`)
	wtPath := filepath.Join(cli.Dir, "worktrees", "wt-cfg")
	runTestGit(t, cli.Dir, "worktree", "add", "-b", "wt-cfg", wtPath, testBaseBranchMain)

	if fb := load(wtPath); fb.Caches == nil || len(fb.Caches) != 0 || !slices.Equal(fb.Copy, []string{".env"}) {
		t.Errorf("expected empty caches [] and copy [.env] via mainRepoRoot fallback, got Caches=%#v Copy=%v", fb.Caches, fb.Copy)
	}

	// Worktree-local .wt/config.json takes precedence over mainRepoRoot fallback.
	NewCLITesterAt(t, wtPath).WriteFile(".wt/config.json", `{"caches": [".gradle"]}`)

	if ov := load(wtPath); !slices.Equal(ov.Caches, []string{".gradle"}) {
		t.Errorf("expected worktree Caches [.gradle], got %v", ov.Caches)
	}
}

func Test_Seed_Handles_CoW_Toggle_Small_File_Fallback_And_Idempotency_When_Seeding(t *testing.T) {
	t.Parallel()

	mainCLI := NewCLITesterAt(t, t.TempDir())
	mainCLI.WriteFile(".env", "DB_PORT=5432\n")
	mainCLI.WriteFile("existing.txt", "from-main\n")
	mainCLI.WriteFile(".zig-cache/h/tiny.txt", strings.Repeat("z", 80))
	mainCLI.WriteFile(".zig-cache/h/boundary.bin", strings.Repeat("b", cacheSmallFileMaxBytes))
	mainCLI.WriteFile("target/large.rlib", strings.Repeat("L", cacheSmallFileMaxBytes+1))

	// 1. CoW probe false: `copy` copies .env, skips missing, preserves existing; `caches` skips silently.
	noCoW := NewCLITesterAt(t, t.TempDir())
	noCoW.WriteFile("existing.txt", "from-wt\n")

	var stderr bytes.Buffer

	err := seedWorktreeWithHooks(
		t.Context(), &stderr, mainCLI.Dir, noCoW.Dir,
		[]string{".env", "missing.env", "existing.txt"},
		[]string{".zig-cache", "target"},
		seedHooks{
			probeReflink: func(string, string) bool { return false },
			ficlone:      func(uintptr, uintptr) bool { return false },
		},
	)
	if err != nil || stderr.Len() != 0 {
		t.Fatalf("CoW=false seed failed: err=%v stderr=%q", err, stderr.String())
	}

	if noCoW.ReadFile(".env") != "DB_PORT=5432\n" || noCoW.ReadFile("existing.txt") != "from-wt\n" {
		t.Fatal("unexpected copy behavior when CoW=false")
	}

	if noCoW.FileExists(".zig-cache") || noCoW.FileExists("target") {
		t.Fatal("expected caches skipped when CoW probe returns false")
	}

	// 2. CoW probe true + ficlone false: <= 128 KiB files copy via fallback; > 128 KiB fails & rolls back target/.
	wtCLI := NewCLITesterAt(t, t.TempDir())

	err = seedWorktreeWithHooks(
		t.Context(), &stderr, mainCLI.Dir, wtCLI.Dir,
		[]string{".env"},
		[]string{".zig-cache", "target"},
		seedHooks{
			probeReflink: func(string, string) bool { return true },
			ficlone:      func(uintptr, uintptr) bool { return false },
		},
	)
	if err != nil {
		t.Fatalf("CoW=true fallback seed failed: %v", err)
	}

	if len(wtCLI.ReadFile(".zig-cache/h/tiny.txt")) != 80 || len(wtCLI.ReadFile(".zig-cache/h/boundary.bin")) != cacheSmallFileMaxBytes {
		t.Fatal("expected <= 128 KiB cache files copied via fallback")
	}

	AssertContains(t, stderr.String(), `warning: failed to seed cache "target"`)

	if wtCLI.FileExists("target") {
		t.Error("expected partial target/ removed when > 128 KiB file fails ficlone")
	}

	// 3. Re-running is idempotent, preserves worktree edits, and skips probing when caches already exist.
	wtCLI.WriteFile(".env", "WT_LOCAL=1\n")
	wtCLI.WriteFile(".zig-cache/h/tiny.txt", "wt-edited")
	mainCLI.WriteFile(".env", "MAIN_UPDATED=2\n")
	mainCLI.WriteFile(".zig-cache/h/extra.txt", "new")

	probeCalls := 0

	stderr.Reset()

	err = seedWorktreeWithHooks(
		t.Context(), &stderr, mainCLI.Dir, wtCLI.Dir,
		[]string{".env"}, []string{".zig-cache"},
		seedHooks{
			probeReflink: func(string, string) bool {
				probeCalls++

				return true
			},
			ficlone: func(uintptr, uintptr) bool { return false },
		},
	)
	if err != nil || probeCalls != 0 {
		t.Fatalf("idempotent rerun: err=%v probeCalls=%d (want 0)", err, probeCalls)
	}

	if wtCLI.ReadFile(".env") != "WT_LOCAL=1\n" || wtCLI.ReadFile(".zig-cache/h/tiny.txt") != "wt-edited" || wtCLI.FileExists(".zig-cache/h/extra.txt") {
		t.Error("expected existing .env and .zig-cache untouched on rerun")
	}
}

func Test_Seed_Skips_Special_Files_And_Transient_Paths_When_Cloning_Caches(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == windowsOS {
		t.Skip("skipping Unix socket/FIFO test on Windows")
	}

	mainCLI := NewCLITesterAt(t, t.TempDir())
	wtCLI := NewCLITesterAt(t, t.TempDir())

	mainCLI.WriteFile(".zig-cache/h/manifest.txt", "zig-hash\n")
	mainCLI.WriteFile(".zig-cache/tmp/in-flight.o", "scratch")
	mainCLI.WriteFile("target/debug/bin", "rust-bin")
	mainCLI.WriteFile("target/.cargo-lock", "lock")
	mainCLI.WriteExecutable("node_modules/pkg/cli.js", "#!/usr/bin/env node\n")

	mustMakeSpecialFiles(t, filepath.Join(mainCLI.Dir, "target"))
	mustSymlink(t, "../pkg/cli.js", filepath.Join(mainCLI.Dir, "node_modules", ".bin", "cli"))
	// Dangling in-tree symlink (e.g. optional peer binary) must also be allowed.
	mustSymlink(t, "../pkg/optional.js", filepath.Join(mainCLI.Dir, "node_modules", ".bin", "optional"))

	var stderr bytes.Buffer

	err := seedWorktreeWithHooks(
		t.Context(), &stderr, mainCLI.Dir, wtCLI.Dir,
		nil, DefaultConfig().Caches,
		seedHooks{probeReflink: func(string, string) bool { return true }, ficlone: tryFiclone},
	)
	if err != nil || stderr.Len() != 0 {
		t.Fatalf("seed failed: err=%v stderr=%q", err, stderr.String())
	}

	if !wtCLI.FileExists(".zig-cache/h/manifest.txt") || !wtCLI.FileExists("target/debug/bin") {
		t.Error("expected valid cache artifacts cloned")
	}

	linkInfo, err := os.Lstat(filepath.Join(wtCLI.Dir, "node_modules", ".bin", "optional"))
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Errorf("expected dangling internal symlink preserved, err=%v", err)
	}

	for _, skipped := range []string{".zig-cache/tmp", "target/.cargo-lock", "target/mysqld.sock", "target/events.pipe"} {
		_, lstatErr := os.Lstat(filepath.Join(wtCLI.Dir, skipped))
		if !os.IsNotExist(lstatErr) {
			t.Errorf("expected %s skipped, lstat err=%v", skipped, lstatErr)
		}
	}
}

func Test_Seed_Rejects_Escaping_Symlinks_And_Rolls_Back_Cache_When_In_Hook_Mode(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == windowsOS {
		t.Skip("skipping symlink test on Windows")
	}

	outsideFile := filepath.Join(t.TempDir(), "outside-secret.txt")
	writeTestFile(t, outsideFile, "secret\n")

	cases := []struct {
		name  string
		links [][2]string
	}{
		{"relative_escape", [][2]string{{".bin/escape", "../../outside-secret.txt"}}},
		{"absolute_escape", [][2]string{{"abs-escape", outsideFile}}},
		{"multihop_escape", [][2]string{{"sub/hop", ".."}, {"sub/zzz-evil", "hop/../outside-secret.txt"}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cli := NewCLITester(t)
			initRealGitRepo(t, cli.Dir)
			cli.WriteFile("outside-secret.txt", "secret\n")
			cli.WriteFile("node_modules/aaa-pkg/index.js", "cloned-before-symlink\n")
			cli.WriteFile("target/ok.txt", "healthy-sibling\n")

			for _, link := range tc.links {
				mustSymlink(t, link[1], filepath.Join(cli.Dir, "node_modules", link[0]))
			}

			wtPath := filepath.Join(t.TempDir(), "wt-"+tc.name)
			runTestGit(t, cli.Dir, "worktree", "add", "-b", "br-"+tc.name, wtPath, testBaseBranchMain)

			var stderr bytes.Buffer

			err := execSeedWithHooks(
				t.Context(), &stderr, newTestGit(),
				LoadConfigInput{WorkDirOverride: wtPath, Env: cli.Env},
				cli.Env, []string{nullOIDSHA1, newHeadOIDSHA1, "1"},
				seedHooks{probeReflink: func(string, string) bool { return true }, ficlone: tryFiclone},
			)
			if err != nil {
				t.Fatalf("expected hook mode to return nil (exit 0), got: %v", err)
			}

			AssertContains(t, stderr.String(), `warning: failed to seed cache "node_modules"`)

			if cli.FileExistsAt(wtPath, "node_modules") {
				t.Error("expected partial destination node_modules removed on escaping symlink")
			}

			if got := cli.ReadFileAt(wtPath, "target/ok.txt"); got != "healthy-sibling\n" {
				t.Errorf("expected healthy sibling cache target seeded, got %q", got)
			}
		})
	}
}

func Test_Legacy_JSON_With_Backend_Field_Remains_Compatible_When_Listed_Inspected_And_Removed(t *testing.T) {
	t.Parallel()

	cli := NewCLITester(t)
	initRealGitRepo(t, cli.Dir)
	cli.WriteFile(".wt/config.json", `{"base": "worktrees", "backend": "reflink"}`)

	wtPath := filepath.Join(cli.Dir, "worktrees", "legacy-wt")
	runTestGit(t, cli.Dir, "worktree", "add", "-b", "legacy-wt", wtPath, testBaseBranchMain)

	NewCLITesterAt(t, wtPath).WriteFile(".wt/worktree.json", `{
  "name": "legacy-wt",
  "agent_id": "swift-fox",
  "id": 7,
  "branch": "legacy-wt",
  "base_branch": "master",
  "backend": "reflink",
  "zfs": {"dataset": "tank/old", "snapshot": "tank/old@wt"},
  "created": "2025-01-07T16:30:00Z"
}`)

	AssertContains(t, cli.MustRun("ls"), "legacy-wt")

	lsJSON := cli.MustRun("ls", "--json")
	AssertContains(t, lsJSON, `"name": "legacy-wt"`)
	AssertNotContains(t, lsJSON, `"backend"`)

	infoText := cli.MustRun("info", "legacy-wt")
	AssertContains(t, infoText, "id:          7")
	AssertNotContains(t, infoText, "backend:")

	cli.MustRun("remove", "legacy-wt", "--force", "--with-branch")

	if cli.FileExistsAt(wtPath, ".") {
		t.Error("expected legacy worktree directory removed")
	}
}

func Test_ProbeReflink_And_Seed_Match_Linux_Filesystem_When_Cloning_Large_Cache(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("Linux-only live FICLONE filesystem test")
	}

	mainCLI := NewCLITesterAt(t, t.TempDir())
	wtCLI := NewCLITesterAt(t, t.TempDir())

	largePayload := make([]byte, 256*1024)
	for i := range largePayload {
		largePayload[i] = byte((i*31 + 17) ^ (i >> 7))
	}

	err := os.MkdirAll(filepath.Join(mainCLI.Dir, "target"), 0o750)
	if err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	err = os.WriteFile(filepath.Join(mainCLI.Dir, "target", "lib.rlib"), largePayload, 0o644)
	if err != nil {
		t.Fatalf("write 256 KiB artifact: %v", err)
	}

	mainCLI.WriteFile(".env", "LIVE_FS=1\n")

	supported := probeReflinkSupport(mainCLI.Dir, wtCLI.Dir)

	var stderr bytes.Buffer

	err = seedWorktree(t.Context(), &stderr, mainCLI.Dir, wtCLI.Dir, []string{".env"}, []string{"target"})
	if err != nil || stderr.Len() != 0 {
		t.Fatalf("live seedWorktree failed: err=%v stderr=%q", err, stderr.String())
	}

	if wtCLI.ReadFile(".env") != "LIVE_FS=1\n" {
		t.Error("expected .env copied on live filesystem")
	}

	if supported {
		cloned, readErr := os.ReadFile(filepath.Join(wtCLI.Dir, "target", "lib.rlib"))
		if readErr != nil || !bytes.Equal(cloned, largePayload) {
			t.Fatalf("expected 256 KiB artifact CoW-cloned via real FICLONE (err=%v)", readErr)
		}
	} else if wtCLI.FileExists("target/lib.rlib") {
		t.Error("expected 256 KiB cache skipped when probeReflinkSupport is false")
	}

	// Verify tmpfs (/dev/shm) returns false for both same-tmpfs (EOPNOTSUPP) and cross-mount (EXDEV).
	shmTmp := filepath.Join(devShmRoot, fmt.Sprintf("wt-nocow-%d-%d", os.Getpid(), shmSeq.Add(1)))
	if os.Mkdir(shmTmp, 0o700) != nil {
		return
	}

	t.Cleanup(func() { _ = os.RemoveAll(shmTmp) })

	if probeReflinkSupport(shmTmp, shmTmp) || probeReflinkSupport(mainCLI.Dir, shmTmp) {
		t.Error("expected probeReflinkSupport to return false on tmpfs and across mountpoints")
	}
}

func buildSharedWtBinary(t *testing.T) string {
	t.Helper()

	binPath := filepath.Join(t.TempDir(), "wt")

	out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("building test wt binary: %v\n%s", err, string(out))
	}

	return binPath
}

func assertSilentNoOp(t *testing.T, cli *CLI, args ...string) {
	t.Helper()

	stdout, stderr, code := cli.Run(args...)
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("expected silent exit 0 for %v, got code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
	}
}

func mustSymlink(t *testing.T, target, linkPath string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(linkPath), 0o750)
	if err != nil {
		t.Fatalf("mkdir parent for symlink %s: %v", linkPath, err)
	}

	err = os.Symlink(target, linkPath)
	if err != nil {
		t.Fatalf("symlink %s -> %s: %v", linkPath, target, err)
	}
}

func mustMakeSpecialFiles(t *testing.T, dir string) {
	t.Helper()

	err := syscall.Mknod(filepath.Join(dir, "mysqld.sock"), syscall.S_IFSOCK|0o600, 0)
	if err != nil {
		t.Fatalf("mknod mysqld.sock: %v", err)
	}

	err = syscall.Mkfifo(filepath.Join(dir, "events.pipe"), 0o600)
	if err != nil {
		t.Fatalf("mkfifo events.pipe: %v", err)
	}
}

func gitSupportsConfigHooks() bool {
	out, err := testGitCmd("--version").Output()
	if err != nil {
		return false
	}

	var major, minor int

	_, err = fmt.Sscanf(strings.TrimSpace(string(out)), "git version %d.%d", &major, &minor)

	return err == nil && (major > 2 || (major == 2 && minor >= 54))
}
