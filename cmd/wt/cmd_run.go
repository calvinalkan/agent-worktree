package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	flag "github.com/spf13/pflag"
)

// Run is the main entry point. Returns exit code.
// sigCh can be nil if signal handling is not needed (e.g., in tests).
func Run(stdin io.Reader, stdout, stderr io.Writer, args []string, env map[string]string, sigCh <-chan os.Signal) int {
	// Create fresh global flags for this invocation
	globalFlags := flag.NewFlagSet("wt", flag.ContinueOnError)
	globalFlags.SetInterspersed(false)
	globalFlags.Usage = func() {}
	globalFlags.SetOutput(&strings.Builder{})

	flagHelp := globalFlags.BoolP("help", "h", false, "Show help")
	flagVersion := globalFlags.BoolP("version", "v", false, "Show version and exit")
	flagCwd := globalFlags.StringP("cwd", "C", "", "Run as if started in `dir`")
	flagConfig := globalFlags.StringP("config", "c", "", "Use specified config `file`")

	err := globalFlags.Parse(args[1:])
	if err != nil {
		fprintError(stderr, err)
		fprintln(stderr)
		printGlobalOptions(stderr)

		return 1
	}

	// Handle --version early, before loading config
	if *flagVersion {
		if commit == "none" && date == "unknown" {
			fprintf(stdout, "wt %s (built from source)\n", version)
		} else {
			fprintf(stdout, "wt %s (%s, %s)\n", version, commit, date)
		}

		return 0
	}

	// Create context early so config loading can be cancelled
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create git with explicit environment for isolation
	envSlice := make([]string, 0, len(env))
	for k, v := range env {
		envSlice = append(envSlice, k+"="+v)
	}

	git := NewGit(envSlice)

	configInput := LoadConfigInput{
		WorkDirOverride: *flagCwd,
		ConfigPath:      *flagConfig,
		Env:             env,
	}

	commandAndArgs := globalFlags.Args()

	// Fast-path `wt seed` so Git post-checkout hook guards (WT_IN_WT=1,
	// branch/file switches) return in-process without spawning git in LoadConfig,
	// and so hook-mode config errors log a warning and still exit 0.
	if !*flagHelp && len(commandAndArgs) > 0 && commandAndArgs[0] == "seed" {
		return runCommandWithSignals(ctx, cancel, stdin, stdout, stderr, sigCh, SeedCmd(git, configInput, env), commandAndArgs[1:])
	}

	// Load config (handles --cwd resolution internally)
	cfg, err := LoadConfig(ctx, git, configInput)
	if err != nil {
		fprintError(stderr, err)

		return 1
	}

	// Create all commands
	commands := []*Command{
		CreateCmd(&cfg, git, env),
		SeedCmd(git, configInput, env),
		LsCmd(&cfg, git, env),
		InfoCmd(&cfg, git, env),
		RemoveCmd(&cfg, git, env),
		MergeCmd(&cfg, git, env),
		PushCmd(&cfg, git, env),
		InitCmd(),
	}

	commandMap := make(map[string]*Command, len(commands)*2)
	for _, cmd := range commands {
		commandMap[cmd.Name()] = cmd
		for _, alias := range cmd.Aliases {
			commandMap[alias] = cmd
		}
	}

	// Show help: explicit --help or bare `wt` with no args
	if *flagHelp || len(commandAndArgs) == 0 {
		printUsage(stdout, commands)

		return 0
	}

	// Dispatch to command
	cmdName := commandAndArgs[0]

	if cmdName == "help" {
		return runHelpCommand(stdout, stderr, commands, commandMap, commandAndArgs[1:])
	}

	cmd, ok := commandMap[cmdName]
	if !ok {
		fprintErrorMsg(stderr, "unknown command: %s", cmdName)
		fprintln(stderr)
		printUsage(stderr, commands)

		return 1
	}

	return runCommandWithSignals(ctx, cancel, stdin, stdout, stderr, sigCh, cmd, commandAndArgs[1:])
}

func runCommandWithSignals(
	ctx context.Context,
	cancel context.CancelFunc,
	stdin io.Reader,
	stdout, stderr io.Writer,
	sigCh <-chan os.Signal,
	cmd *Command,
	args []string,
) int {
	// Run command in goroutine so we can handle signals
	done := make(chan int, 1)

	go func() {
		done <- cmd.Run(ctx, stdin, stdout, stderr, args)
	}()

	// Handle nil sigCh for tests
	if sigCh == nil {
		return <-done
	}

	// Wait for completion or first signal
	select {
	case exitCode := <-done:
		return exitCode
	case <-sigCh:
		fprintln(stderr, "Interrupted, waiting up to 10s for cleanup... (Ctrl+C again to force exit)")
		cancel()
	}

	// Wait for completion, timeout, or second signal
	select {
	case <-done:
		fprintln(stderr, "Cleanup complete.")

		return 130
	case <-time.After(10 * time.Second):
		fprintln(stderr, "Cleanup timed out, forced exit.")

		return 130
	case <-sigCh:
		fprintln(stderr, "Forced exit.")

		return 130
	}
}

func fprintln(output io.Writer, a ...any) {
	_, _ = fmt.Fprintln(output, a...)
}

func fprintf(output io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(output, format, a...)
}

// ANSI color codes for terminal output.
const (
	colorRed   = "\033[31m"
	colorReset = "\033[0m"
)

// fprintError prints an error message with optional red coloring for TTY.
func fprintError(output io.Writer, err error) {
	if IsTerminal() {
		fprintln(output, colorRed+"error:"+colorReset, err)
	} else {
		fprintln(output, "error:", err)
	}
}

// fprintErrorMsg prints an error message string with optional red coloring for TTY.
func fprintErrorMsg(output io.Writer, msg string, args ...any) {
	if IsTerminal() {
		fprintln(output, colorRed+"error:"+colorReset, fmt.Sprintf(msg, args...))
	} else {
		fprintln(output, "error:", fmt.Sprintf(msg, args...))
	}
}

const globalOptionsHelp = `  -h, --help             Show help
  -v, --version          Show version and exit
  -C, --cwd <dir>        Run as if started in <dir>
  -c, --config <file>    Use specified config file`

func printGlobalOptions(output io.Writer) {
	fprintln(output, "Usage: wt [flags] <command> [args]")
	fprintln(output)
	fprintln(output, "Global flags:")
	fprintln(output, globalOptionsHelp)
	fprintln(output)
	fprintln(output, "Run 'wt --help' for a list of commands.")
}

func runHelpCommand(
	stdout, stderr io.Writer,
	commands []*Command,
	commandMap map[string]*Command,
	args []string,
) int {
	if len(args) == 0 {
		printUsage(stdout, commands)

		return 0
	}

	target, ok := commandMap[args[0]]
	if !ok {
		fprintErrorMsg(stderr, "unknown command: %s", args[0])
		fprintln(stderr)
		printUsage(stderr, commands)

		return 1
	}

	target.PrintHelp(stdout)

	return 0
}

func printUsage(output io.Writer, commands []*Command) {
	fprintln(output, "wt - git worktree manager for agentic coding workflows")
	fprintln(output)
	fprintln(output, "Usage: wt [flags] <command> [args]")
	fprintln(output)
	fprintln(output, "Flags:")
	fprintln(output, globalOptionsHelp)
	fprintln(output)
	fprintln(output, "Commands:")

	for _, cmd := range commands {
		fprintln(output, cmd.HelpLine())
	}

	fprintf(output, "  %-26s %s\n", "help [command]", "Show help for wt or a command")
	fprintln(output)
	fprintln(output, "Workflow:")
	fprintln(output, "  wt create --json                 Create isolated worktree + branch (parse path/id)")
	fprintln(output, "  wt ls --json                     List managed worktrees for the current repo")
	fprintln(output, "  wt merge <name>                  Rebase onto base branch, fast-forward, and clean up")
	fprintln(output, "  wt remove <name> --with-branch   Delete worktree and branch without merging")
	fprintln(output)
	fprintln(output, "Conventions:")
	fprintln(output, "  • Identifiers: <name>, <agent_id>, or numeric <id> work in info/remove/merge/push")
	fprintln(output, "    (omit identifier in info/merge/push to target the current worktree).")
	fprintln(output, "  • Streams: structured output (--json, --field, --switch) writes to stdout;")
	fprintln(output, "    status messages, warnings, and hook output write to stderr.")
	fprintln(output, "  • Safety: remove, merge, and push (without --keep) refuse to delete the worktree")
	fprintln(output, "    containing cwd (run from main repo with <name>, or pass --keep). Lifecycle")
	fprintln(output, "    commands require write access to the shared .git directory.")
	fprintln(output)
	fprintln(output, "Config & Hooks:")
	fprintln(output, "  • Config precedence: --config > <worktree>/.wt/config.json >")
	fprintln(output, "    <main-repo>/.wt/config.json > $XDG_CONFIG_HOME/wt/config.json")
	fprintln(output, "    (or ~/.config/wt/config.json) > defaults.")
	fprintln(output, `  • Config keys: {"base": "~/code/worktrees", "copy": [], "caches": [".zig-cache", "target", "node_modules"]}.`)
	fprintln(output, "  • Global Git 2.54+ hook (seeds plain 'git worktree add' automatically):")
	fprintln(output, `    [hook "wt-seed"] event = post-checkout, command = wt seed`)
	fprintln(output, "  • Lifecycle hooks: executable <repo>/.wt/hooks/post-create (non-zero rolls back)")
	fprintln(output, "    and pre-delete (non-zero aborts), run with PWD=$WT_PATH and env WT_ID,")
	fprintln(output, "    WT_AGENT_ID, WT_NAME, WT_PATH, WT_BASE_BRANCH, WT_REPO_ROOT.")
	fprintln(output)
	fprintln(output, "Run 'wt <command> --help' for more information on a command.")
}

// Config holds the application configuration.
type Config struct {
	Base   string   `json:"base"`
	Copy   []string `json:"copy,omitempty"`
	Caches []string `json:"caches,omitempty"`

	// Resolved paths (computed, not serialized)
	EffectiveCwd string `json:"-"` // Absolute working directory (from -C flag or os.Getwd)
}

// DefaultConfig returns the default configuration.
func DefaultConfig() Config {
	return Config{
		Base:   "~/code/worktrees",
		Caches: []string{".zig-cache", "target", "node_modules"},
	}
}

// LoadConfigInput holds the inputs for LoadConfig.
type LoadConfigInput struct {
	WorkDirOverride string            // -C/--cwd flag value; if empty, os.Getwd() is used
	ConfigPath      string            // -c/--config flag value
	Env             map[string]string // Environment variables (for XDG_CONFIG_HOME)
}

// LoadConfig loads configuration with the following precedence (highest first):
// 1. --config flag (explicit path) - if provided, uses ONLY this file
// 2. Project config: .wt/config.json in worktree root (falling back to main repo root)
// 3. User config: $XDG_CONFIG_HOME/wt/config.json or ~/.config/wt/config.json
// 4. Built-in defaults
//
// Project and user configs are merged, with project taking precedence.
func LoadConfig(ctx context.Context, git *Git, input LoadConfigInput) (Config, error) {
	workDir, err := filepath.Abs(input.WorkDirOverride)
	if err != nil {
		return Config{}, fmt.Errorf("cannot get working directory: %w", err)
	}

	cfg := DefaultConfig()

	if input.ConfigPath != "" {
		configPath := input.ConfigPath
		if !filepath.IsAbs(configPath) {
			configPath = filepath.Join(workDir, configPath)
		}

		_, err = mergeConfigFile(&cfg, configPath)
		if err != nil {
			return Config{}, err
		}

		cfg.EffectiveCwd = workDir

		return cfg, nil
	}

	userConfigPath := getUserConfigPath(input.Env)
	if userConfigPath != "" {
		_, err = mergeConfigFile(&cfg, userConfigPath)
		if err != nil {
			return Config{}, err
		}
	}

	// Load project config, falling back to mainRepoRoot/.wt/config.json when
	// running inside a linked worktree without its own .wt/config.json.
	repoRoot, err := git.RepoRoot(ctx, workDir)
	if err == nil {
		found, mergeErr := mergeConfigFile(&cfg, filepath.Join(repoRoot, ".wt", "config.json"))
		if mergeErr != nil {
			return Config{}, mergeErr
		}

		if !found {
			commonDir, commonErr := git.GitCommonDir(ctx, workDir)
			if commonErr == nil && filepath.Base(commonDir) == gitDirName {
				_, mergeErr = mergeConfigFile(&cfg, filepath.Join(filepath.Dir(commonDir), ".wt", "config.json"))
				if mergeErr != nil {
					return Config{}, mergeErr
				}
			}
		}
	}

	cfg.EffectiveCwd = workDir

	return cfg, nil
}

func mergeConfigFile(dst *Config, path string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("reading config %s: %w", path, err)
	}

	var override Config

	err = json.Unmarshal(data, &override)
	if err != nil {
		return false, fmt.Errorf("parsing config %s: %w", path, err)
	}

	*dst = mergeConfigs(dst, &override)

	return true, nil
}

// mergeConfigs merges override into base, with override taking precedence.
// Empty/nil values in override inherit base values, while explicit empty slices
// (such as "caches": []) override base slices.
func mergeConfigs(base, override *Config) Config {
	result := *base

	if override.Base != "" {
		result.Base = override.Base
	}

	if override.Copy != nil {
		result.Copy = slices.Clone(override.Copy)
	}

	if override.Caches != nil {
		result.Caches = slices.Clone(override.Caches)
	}

	return result
}

// getUserConfigPath returns the user config path.
// Uses env map for XDG_CONFIG_HOME instead of os.Getenv().
func getUserConfigPath(env map[string]string) string {
	if xdg, ok := env["XDG_CONFIG_HOME"]; ok && xdg != "" {
		return filepath.Join(xdg, "wt", "config.json")
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Join(home, ".config", "wt", "config.json")
}

// ExpandPath expands ~ to home directory.
// If env is provided and contains HOME, uses that; otherwise falls back to os.UserHomeDir().
func ExpandPath(path string, env map[string]string) string {
	if strings.HasPrefix(path, "~/") {
		var home string

		if env != nil {
			// Allow custom home in e2e tests.
			home = env["HOME"]
		}

		if home == "" {
			var err error

			home, err = os.UserHomeDir()
			if err != nil {
				return path
			}
		}

		return filepath.Join(home, path[2:])
	}

	return path
}

// IsAbsolutePath returns true if path is absolute (starts with / or ~).
func IsAbsolutePath(path string) bool {
	return strings.HasPrefix(path, "/") || strings.HasPrefix(path, "~")
}

// isTerminal is a function variable that returns true if stdin is a terminal.
// It can be overridden in tests to control TTY behavior.
var isTerminal = func() bool {
	stat, err := os.Stdin.Stat()
	if err != nil {
		return false
	}

	return (stat.Mode() & os.ModeCharDevice) != 0
}

// IsTerminal returns true if stdin is a terminal.
func IsTerminal() bool {
	return isTerminal()
}
