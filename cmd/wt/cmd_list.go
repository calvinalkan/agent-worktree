package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	flag "github.com/spf13/pflag"
)

// LsCmd returns the ls command.
func LsCmd(cfg Config, git *Git, env map[string]string) *Command {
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
Works from both the main repository and any linked worktree.

Use --json for machine-readable output suitable for scripting.
JSON output (--json) returns an array of objects with keys:
  {"name", "agent_id", "id", "path", "base_branch", "backend", "created"}

Examples:
  wt ls                         # Human-readable table
  wt ls --json                  # JSON array ([] when none exist)

See also: wt create, wt info, wt remove`,
		Exec: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, _ []string) error {
			return execList(ctx, stdin, stdout, stderr, cfg, git, env, flags)
		},
	}
}

func execList(
	ctx context.Context,
	_ io.Reader,
	stdout, stderr io.Writer,
	cfg Config,
	git *Git,
	env map[string]string,
	flags *flag.FlagSet,
) error {
	jsonOutput, _ := flags.GetBool("json")

	repo, err := openRepoContext(ctx, cfg, git, env)
	if err != nil {
		return err
	}

	worktrees, err := findRepoWorktreesWithPaths(ctx, git, repo)
	if err != nil {
		return fmt.Errorf("scanning worktrees: %w", err)
	}

	if jsonOutput {
		return outputListJSON(stdout, worktrees)
	}

	return outputListTable(stdout, stderr, worktrees)
}

func outputListTable(stdout, stderr io.Writer, worktrees []WorktreeWithPath) error {
	if len(worktrees) == 0 {
		fprintln(stderr, "No worktrees found. Create one with: wt create")

		return nil
	}

	fprintf(stdout, "%-15s %-50s %s\n", "NAME", "PATH", "CREATED")

	for i := range worktrees {
		wt := &worktrees[i]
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
	Branch     string    `json:"branch"`
	BaseBranch string    `json:"base_branch"`
	Backend    string    `json:"backend"`
	Created    time.Time `json:"created"`
}

func outputListJSON(output io.Writer, worktrees []WorktreeWithPath) error {
	result := make([]jsonWorktree, len(worktrees))

	for i := range worktrees {
		wt := &worktrees[i]
		result[i] = jsonWorktree{
			Name:       wt.Name,
			AgentID:    wt.AgentID,
			ID:         wt.ID,
			Path:       wt.Path,
			Branch:     effectiveWorktreeBranch(&wt.WorktreeInfo),
			BaseBranch: wt.BaseBranch,
			Backend:    effectiveWorktreeBackend(wt.Backend),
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
