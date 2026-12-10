package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	flag "github.com/spf13/pflag"
)

// Errors for info command.
var (
	errInvalidField         = errors.New("invalid field (valid: name, agent_id, id, path, base_branch, created, backend, branch)")
	errWorktreeNotFoundInfo = errors.New("worktree not found")
)

// InfoCmd returns the info command.
func InfoCmd(cfg Config, git *Git, env map[string]string) *Command {
	flags := flag.NewFlagSet("info", flag.ContinueOnError)
	flags.BoolP("help", "h", false, "Show help")
	flags.Bool("json", false, "Output as JSON")
	flags.String("field", "", "Output single field: name, agent_id, id, path, base_branch, created, backend, branch")

	return &Command{
		Flags: flags,
		Usage: "info [identifier] [flags]",
		Short: "Show worktree info",
		Long: `Display information about a worktree.

Without arguments, shows info for the current worktree (works from the worktree
root or any subdirectory inside a wt-managed worktree created by 'wt create').

With an identifier argument, looks up any worktree by:
  • name      - the worktree directory/branch name
  • agent_id  - the generated identifier (e.g., swift-fox)
  • id        - the numeric ID (e.g., 3)

JSON output (--json):
  {"name", "agent_id", "id", "path", "base_branch", "backend", "created"}

Examples:
  wt info                     # Current worktree
  wt info swift-fox           # Lookup by name or agent_id
  wt info 3                   # Lookup by numeric ID
  wt info --field id          # Get worktree ID for port allocation
  wt info foo --field path    # Get path for a specific worktree
  wt info --json              # Machine-readable JSON on stdout

See also: wt ls, wt merge, wt remove`,
		Exec: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args []string) error {
			return execInfo(ctx, stdin, stdout, stderr, cfg, git, env, flags, args)
		},
	}
}

func execInfo(
	ctx context.Context,
	_ io.Reader,
	stdout, _ io.Writer,
	cfg Config,
	git *Git,
	env map[string]string,
	flags *flag.FlagSet,
	args []string,
) error {
	jsonOutput, _ := flags.GetBool("json")
	field, _ := flags.GetString("field")

	repo, err := openRepoContext(ctx, cfg, git, env)
	if err != nil {
		return err
	}

	wt, err := resolveTargetWorktree(ctx, git, repo, cfg.EffectiveCwd, args, errWorktreeNotFoundInfo)
	if err != nil {
		return err
	}

	if field != "" {
		return outputField(stdout, &wt.WorktreeInfo, wt.Path, field)
	}

	if jsonOutput {
		return outputInfoJSON(stdout, &wt.WorktreeInfo, wt.Path)
	}

	return outputInfoText(stdout, &wt.WorktreeInfo, wt.Path)
}

func outputField(stdout io.Writer, info *WorktreeInfo, path, field string) error {
	switch field {
	case "name":
		fprintln(stdout, info.Name)
	case "agent_id":
		fprintln(stdout, info.AgentID)
	case "id":
		fprintln(stdout, info.ID)
	case "path":
		fprintln(stdout, path)
	case "base_branch":
		fprintln(stdout, info.BaseBranch)
	case "created":
		fprintln(stdout, info.Created.Format("2006-01-02T15:04:05Z"))
	case "backend":
		fprintln(stdout, effectiveWorktreeBackend(info.Backend))
	case "branch":
		fprintln(stdout, effectiveWorktreeBranch(info))
	default:
		return fmt.Errorf("%w: %s", errInvalidField, field)
	}

	return nil
}

func outputInfoText(stdout io.Writer, info *WorktreeInfo, path string) error {
	fprintf(stdout, "name:        %s\n", info.Name)
	fprintf(stdout, "agent_id:    %s\n", info.AgentID)
	fprintf(stdout, "id:          %d\n", info.ID)
	fprintf(stdout, "path:        %s\n", path)
	fprintf(stdout, "branch:      %s\n", effectiveWorktreeBranch(info))
	fprintf(stdout, "base_branch: %s\n", info.BaseBranch)
	fprintf(stdout, "backend:     %s\n", effectiveWorktreeBackend(info.Backend))
	fprintf(stdout, "created:     %s\n", info.Created.Format("2006-01-02T15:04:05Z"))

	return nil
}

type infoJSON struct {
	Name       string `json:"name"`
	AgentID    string `json:"agent_id"`
	ID         int    `json:"id"`
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	BaseBranch string `json:"base_branch"`
	Backend    string `json:"backend"`
	Created    string `json:"created"`
}

func outputInfoJSON(stdout io.Writer, info *WorktreeInfo, path string) error {
	output := infoJSON{
		Name:       info.Name,
		AgentID:    info.AgentID,
		ID:         info.ID,
		Path:       path,
		Branch:     effectiveWorktreeBranch(info),
		BaseBranch: info.BaseBranch,
		Backend:    effectiveWorktreeBackend(info.Backend),
		Created:    info.Created.Format("2006-01-02T15:04:05Z"),
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")

	encodeErr := enc.Encode(output)
	if encodeErr != nil {
		return fmt.Errorf("encoding JSON: %w", encodeErr)
	}

	return nil
}
