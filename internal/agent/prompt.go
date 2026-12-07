package agent

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"text/template"
	"time"
)

//go:embed prompt.md.tmpl
var promptTemplate string

// promptData is what the template renders.
type promptData struct {
	WorkDir, Platform, Date, Git string

	Notes []ServerNote // what MCP servers say about their tools, when the user asked for it
	Tools bool         // whether the model has tools: the prompt says nothing about tools when it has none
	Docs  []projectDoc // the user's and the project's instruction files
	Limit int
}

// ServerNote is the usage advice an MCP server gave about its own tools.
type ServerNote struct{ Server, Text string }

// BuildInstructions renders the system prompt for a session working in workDir: the general guidance (with
// the part about tools only if the model has any: tool language in a prompt without tools made some models type
// calls as text or answer nothing), the instruction files of the user and the project (readProjectDocs), and last the
// environment (directory, platform, date, git state), so that the text that rarely changes comes first and can
// be cached. Notes from MCP servers, if any, come after the guidance and before those files. userDir holds the user's
// own AGENTS.md; "" means none. The warnings name the files that were left out.
func BuildInstructions(ctx context.Context, workDir, userDir string, now time.Time, hasTools bool, notes ...ServerNote) (string, []string, error) {
	data := promptData{
		Notes:    notes,
		Tools:    hasTools,
		WorkDir:  workDir,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Date:     now.Format(time.DateOnly),
		Git:      gitSummary(ctx, workDir),
		Limit:    projectFileLimit,
	}
	var warnings []string
	data.Docs, warnings = readProjectDocs(workDir, userDir)

	tmpl, err := template.New("prompt").Parse(promptTemplate)
	if err != nil {
		return "", nil, fmt.Errorf("parsing system prompt template: %w", err)
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		return "", nil, fmt.Errorf("rendering system prompt: %w", err)
	}
	return out.String(), warnings, nil
}

// GitBranch returns the current branch of the repository containing dir, or "" if there is none.
func GitBranch(ctx context.Context, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// gitSummary describes the repository state in one line for the environment block.
func gitSummary(ctx context.Context, dir string) string {
	branch := GitBranch(ctx, dir)
	if branch == "" {
		return "no git repository detected"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	status, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain").Output()
	if err != nil {
		return "branch " + branch
	}
	state := "no uncommitted changes"
	if len(bytes.TrimSpace(status)) > 0 {
		state = "uncommitted changes present"
	}
	return fmt.Sprintf("branch %s, %s", branch, state)
}
