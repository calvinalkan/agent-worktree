package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/calvinalkan/agent-task/pkg/fs"
	flag "github.com/spf13/pflag"
)

// LsCmd returns the ls command.
func LsCmd(cfg Config, fsys fs.FS, git *Git, env map[string]string) *Command {
	flags := flag.NewFlagSet("ls", flag.ContinueOnError)
	flags.BoolP("help", "h", false, "Show help")
	flags.Bool("json", false, "Output as JSON")

	return &Command{
		Flags: flags,
		Usage: "ls [flags]",
		Short: "List worktrees for current repo",
		Long: `List all worktrees managed by wt for the current repository.

Only shows worktrees that have .wt/worktree.json metadata (created by wt).
Output columns: NAME, PATH, CREATED (relative age).

Use --json for machine-readable output suitable for scripting.`,
		Exec: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, _ []string) error {
			return execList(ctx, stdin, stdout, stderr, cfg, fsys, git, env, flags)
		},
	}
}

func execList(ctx context.Context, _ io.Reader, stdout, stderr io.Writer, cfg Config, fsys fs.FS, git *Git, env map[string]string, flags *flag.FlagSet) error {
	jsonOutput, _ := flags.GetBool("json")

	// Get main repo root (works from inside worktrees too)
	mainRepoRoot, err := git.MainRepoRoot(ctx, cfg.EffectiveCwd)
	if err != nil {
		return err
	}

	// Find worktrees
	baseDir := resolveWorktreeBaseDir(cfg, mainRepoRoot, env)

	worktrees, err := findWorktreesWithPaths(fsys, baseDir)
	if err != nil {
		return fmt.Errorf("scanning worktrees: %w", err)
	}

	// Output
	if jsonOutput {
		return outputListJSON(stdout, worktrees)
	}

	return outputListTable(stdout, stderr, worktrees)
}

// WorktreeWithPath combines WorktreeInfo with its filesystem path.
type WorktreeWithPath struct {
	WorktreeInfo

	Path string `json:"path"`
}

// findWorktreesWithPaths scans baseDir for wt-managed worktrees and returns them with paths.
func findWorktreesWithPaths(fsys fs.FS, baseDir string) ([]WorktreeWithPath, error) {
	entries, err := fsys.ReadDir(baseDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("reading directory: %w", err)
	}

	result := make([]WorktreeWithPath, 0, len(entries))

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		wtPath := filepath.Join(baseDir, entry.Name())

		info, readErr := readWorktreeInfo(fsys, wtPath)
		if readErr != nil {
			// Not a wt-managed worktree, skip
			continue
		}

		result = append(result, WorktreeWithPath{
			WorktreeInfo: info,
			Path:         wtPath,
		})
	}

	return result, nil
}

func outputListTable(stdout, stderr io.Writer, worktrees []WorktreeWithPath) error {
	if len(worktrees) == 0 {
		fprintln(stderr, "No worktrees found. Create one with: wt create")

		return nil
	}

	// Header
	fprintf(stdout, "%-15s %-50s %s\n", "NAME", "PATH", "CREATED")

	for _, wt := range worktrees {
		age := formatAge(wt.Created)
		fprintf(stdout, "%-15s %-50s %s\n", wt.Name, wt.Path, age)
	}

	return nil
}

func formatAge(t time.Time) string {
	elapsed := time.Since(t)

	switch {
	case elapsed < time.Minute:
		return "just now"
	case elapsed < time.Hour:
		mins := int(elapsed.Minutes())
		if mins == 1 {
			return "1 minute ago"
		}

		return fmt.Sprintf("%d minutes ago", mins)
	case elapsed < 24*time.Hour:
		hours := int(elapsed.Hours())
		if hours == 1 {
			return "1 hour ago"
		}

		return fmt.Sprintf("%d hours ago", hours)
	default:
		days := int(elapsed.Hours() / 24)
		if days == 1 {
			return "1 day ago"
		}

		return fmt.Sprintf("%d days ago", days)
	}
}

// jsonWorktree is the JSON output format for a worktree.
type jsonWorktree struct {
	Name       string    `json:"name"`
	AgentID    string    `json:"agent_id"`
	ID         int       `json:"id"`
	Path       string    `json:"path"`
	BaseBranch string    `json:"base_branch"`
	Created    time.Time `json:"created"`
}

func outputListJSON(output io.Writer, worktrees []WorktreeWithPath) error {
	result := make([]jsonWorktree, len(worktrees))

	for i, wt := range worktrees {
		result[i] = jsonWorktree{
			Name:       wt.Name,
			AgentID:    wt.AgentID,
			ID:         wt.ID,
			Path:       wt.Path,
			BaseBranch: wt.BaseBranch,
			Created:    wt.Created,
		}
	}

	enc := json.NewEncoder(output)
	enc.SetIndent("", "  ")

	encodeErr := enc.Encode(result)
	if encodeErr != nil {
		return fmt.Errorf("encoding JSON: %w", encodeErr)
	}

	return nil
}
