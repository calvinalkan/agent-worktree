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

	// Load config (handles --cwd resolution internally)
	cfg, err := LoadConfig(ctx, git, LoadConfigInput{
		WorkDirOverride: *flagCwd,
		ConfigPath:      *flagConfig,
		Env:             env,
	})
	if err != nil {
		fprintError(stderr, err)

		return 1
	}

	// Create all commands
	commands := []*Command{
		CreateCmd(cfg, git, env),
		LsCmd(cfg, git, env),
		InfoCmd(cfg, git, env),
		RemoveCmd(cfg, git, env),
		MergeCmd(cfg, git, env),
		PushCmd(cfg, git, env),
		InitCmd(),
	}

	commandMap := make(map[string]*Command, len(commands)*2)
	for _, cmd := range commands {
		commandMap[cmd.Name()] = cmd
		for _, alias := range cmd.Aliases {
			commandMap[alias] = cmd
		}
	}

	commandAndArgs := globalFlags.Args()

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

	// Run command in goroutine so we can handle signals
	done := make(chan int, 1)

	go func() {
		done <- cmd.Run(ctx, stdin, stdout, stderr, commandAndArgs[1:])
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
	fprintln(output, "  • Config precedence: --config > <repo>/.wt/config.json >")
	fprintln(output, "    $XDG_CONFIG_HOME/wt/config.json (or ~/.config/wt/config.json) > defaults.")
	fprintln(output, `  • Config keys: {"base": "~/code/worktrees", "backend": "auto", "copy": []}.`)
	fprintln(output, "  • Hooks: executable <repo>/.wt/hooks/post-create (non-zero rolls back) and")
	fprintln(output, "    pre-delete (non-zero aborts), run with PWD=$WT_PATH and env WT_ID,")
	fprintln(output, "    WT_AGENT_ID, WT_NAME, WT_PATH, WT_BASE_BRANCH, WT_REPO_ROOT.")
	fprintln(output)
	fprintln(output, "Run 'wt <command> --help' for more information on a command.")
}

// Config holds the application configuration.
type Config struct {
	Base    string   `json:"base"`
	Backend string   `json:"backend,omitempty"`
	Copy    []string `json:"copy,omitempty"`

	// Resolved paths (computed, not serialized)
	EffectiveCwd string `json:"-"` // Absolute working directory (from -C flag or os.Getwd)
}

// DefaultConfig returns the default configuration.
func DefaultConfig() Config {
	return Config{
		Base:    "~/code/worktrees",
		Backend: backendAuto,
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
// 2. Project config: .wt/config.json in repository root
// 3. User config: $XDG_CONFIG_HOME/wt/config.json or ~/.config/wt/config.json
// 4. Built-in defaults
//
// Project and user configs are merged, with project taking precedence.
func LoadConfig(ctx context.Context, git *Git, input LoadConfigInput) (Config, error) {
	// Resolve effective working directory
	workDir := input.WorkDirOverride
	if workDir == "" {
		var err error

		workDir, err = os.Getwd()
		if err != nil {
			return Config{}, fmt.Errorf("cannot get working directory: %w", err)
		}
	}

	// Make workDir absolute
	if !filepath.IsAbs(workDir) {
		cwd, err := os.Getwd()
		if err != nil {
			return Config{}, fmt.Errorf("cannot get working directory: %w", err)
		}

		workDir = filepath.Join(cwd, workDir)
	}

	// If explicit config path provided, use ONLY that file
	if input.ConfigPath != "" {
		configPath := input.ConfigPath
		if !filepath.IsAbs(configPath) {
			configPath = filepath.Join(workDir, configPath)
		}

		cfg, err := loadConfigFile(configPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				cfg = DefaultConfig()
				cfg.EffectiveCwd = workDir

				return cfg, nil
			}

			return Config{}, err
		}

		cfg = applyConfigDefaults(cfg)
		cfg.EffectiveCwd = workDir

		return cfg, nil
	}

	// Start with defaults
	cfg := DefaultConfig()

	// Load user config (lowest precedence after defaults)
	userConfigPath := getUserConfigPath(input.Env)
	if userConfigPath != "" {
		userCfg, loadErr := loadConfigFile(userConfigPath)
		if loadErr == nil {
			cfg = mergeConfigs(cfg, userCfg)
		} else if !errors.Is(loadErr, os.ErrNotExist) {
			// File exists but is invalid - this is an error
			return Config{}, loadErr
		}
	}

	// Load project config (higher precedence than user config)
	repoRoot, err := git.RepoRoot(ctx, workDir)
	if err == nil {
		projectConfigPath := filepath.Join(repoRoot, ".wt", "config.json")

		projectCfg, loadErr := loadConfigFile(projectConfigPath)
		if loadErr == nil {
			cfg = mergeConfigs(cfg, projectCfg)
		} else if !errors.Is(loadErr, os.ErrNotExist) {
			// File exists but is invalid - this is an error
			return Config{}, loadErr
		}
	}

	cfg.EffectiveCwd = workDir

	return cfg, nil
}

// loadConfigFile loads and parses a config file.
func loadConfigFile(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var cfg Config

	err = json.Unmarshal(data, &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	err = validateBackendMode(cfg.Backend)
	if err != nil {
		return Config{}, fmt.Errorf("invalid config %s: %w", path, err)
	}

	return cfg, nil
}

// mergeConfigs merges override into base, with override taking precedence.
// Empty/zero values in override do not override base values.
func mergeConfigs(base, override Config) Config {
	result := base

	if override.Base != "" {
		result.Base = override.Base
	}

	if override.Backend != "" {
		result.Backend = override.Backend
	}

	if override.Copy != nil {
		result.Copy = slices.Clone(override.Copy)
	}

	return result
}

// applyConfigDefaults fills in missing fields with default values.
func applyConfigDefaults(cfg Config) Config {
	defaults := DefaultConfig()

	if cfg.Base == "" {
		cfg.Base = defaults.Base
	}

	if cfg.Backend == "" {
		cfg.Backend = defaults.Backend
	}

	return cfg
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
