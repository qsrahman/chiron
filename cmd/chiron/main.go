package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"

	"github.com/qsrahman/chiron/internal/agent"
	"github.com/qsrahman/chiron/internal/config"
	"github.com/qsrahman/chiron/internal/session"
	"github.com/qsrahman/chiron/internal/tools"
	"github.com/qsrahman/chiron/internal/tui"
)

// version can be set at build time: -ldflags "-X main.version=v0.1.0". Otherwise main takes it from the build.
var version string

// openAIBaseURL is used when no base_url is configured. It is always passed to the client explicitly: the SDK
// would otherwise read OPENAI_BASE_URL itself, which would let a project's environment redirect the key and
// every prompt.
const openAIBaseURL = "https://api.openai.com/v1/"

func main() {
	info, _ := debug.ReadBuildInfo() // nil if there is none
	version = versionOf(version, info)

	// Ctrl-C cancels the running turn instead of killing the process mid-write.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// versionOf is the version the linker set, or else the one the build recorded: the module's tag for go install, and
// for a build in a checkout a version made from the commit. "dev" if neither is known.
func versionOf(linked string, info *debug.BuildInfo) string {
	switch {
	case linked != "":
		return linked
	case info != nil && info.Main.Version != "" && info.Main.Version != "(devel)":
		return info.Main.Version
	}
	return "dev"
}

// run is separate from main so tests can call it without exiting the process.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("chiron", flag.ContinueOnError)
	flags.SetOutput(stderr)
	showVersion := flags.Bool("version", false, "print version and exit")
	prompt := flags.String("p", "", "send `prompt` non-interactively, print the answer and exit (- reads it from standard input; a - after it adds standard input as data)")
	configPath := flags.String("config", "", "config file (default ~/.config/chiron/config.json)")

	model := flags.String("model", "", "model name (default from the config file, or built in)")
	noMCP := flags.Bool("no-mcp", false, "do not start the MCP servers of the config file")
	noBuiltin := flags.Bool("no-builtin", false, "do not offer the built-in tools")
	resume := flags.Bool("resume", false, "resume the latest saved conversation of this directory")
	yes := flags.Bool("yes", false, "allow every tool call without asking (in -p mode, calls that would ask are denied without it)")

	if err := flags.Parse(args); err != nil {
		return 2
	}
	piped := flags.Arg(0) == stdinArg
	var misuse string
	switch {
	case piped && flags.NArg() > 1:
		misuse = `"-" must be last, after the flags`
	case !piped && flags.NArg() > 0:
		misuse = fmt.Sprintf("unexpected argument %q", flags.Arg(0))
	case piped && *prompt == "":
		misuse = `"-" needs -p`
	case piped && *prompt == stdinArg:
		misuse = "standard input can be read only once"
	}
	if misuse != "" {
		fmt.Fprintln(stderr, "chiron:", misuse)
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, "chiron", version)
		return 0
	}

	cfg, err := loadConfig(*configPath, *model, stderr)
	if err == nil {
		err = start(ctx, cfg, runOptions{prompt: *prompt, stdin: stdin, piped: piped, autoApprove: *yes, noMCP: *noMCP, noBuiltin: *noBuiltin, resume: *resume}, stdout, stderr)
	}
	if err != nil {
		fmt.Fprintln(stderr, "chiron:", err)
		return 1
	}
	return 0
}

// runOptions are the choices of one run that are not settings of the agent.
type runOptions struct {
	prompt      string // one prompt to send and print, instead of the chat UI
	stdin       io.Reader
	piped       bool // standard input is data for the prompt
	autoApprove bool // --yes
	noMCP       bool // --no-mcp
	noBuiltin   bool // --no-builtin
	resume      bool // --resume
}

// start builds the agent for the current directory and runs either one prompt or the chat UI.
func start(ctx context.Context, cfg config.Config, opts runOptions, stdout, stderr io.Writer) error {
	// Local servers often need no key, so only insist on one for the OpenAI API.
	if cfg.APIKey == "" && cfg.BaseURL == "" {
		return errors.New("no API key: set OPENAI_API_KEY or api_key in the config file")
	}
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("finding working directory: %w", err)
	}
	var builtins []tools.Tool
	if !opts.noBuiltin {
		files, err := tools.OpenFiles(workDir, os.TempDir())
		if err != nil {
			return fmt.Errorf("setting up the file tools: %w", err)
		}
		defer files.Close()
		builtins = append(files.Tools(), files.ShellTools(os.TempDir())...)
		builtins = append(builtins, tools.WebTools(tools.WebOptions{UserAgent: "chiron/" + version, AllowPrivate: cfg.AllowPrivateFetch})...)
	}
	trusted, err := trustedBuiltins(cfg.AutoApprove, builtins)
	if err != nil {
		return err
	}
	userDir := ""
	if path, err := config.DefaultPath(); err == nil { // without a home directory there is no file of the user's
		userDir = filepath.Dir(path)
	}
	instructions, warnings, err := agent.BuildInstructions(ctx, workDir, userDir, time.Now(), len(builtins) > 0)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintln(stderr, "chiron: warning:", oneLine(w))
	}
	a := agent.New(newClient(cfg), agent.Settings{
		Model:           cfg.Model,
		ReasoningEffort: cfg.ReasoningEffort,
		AutoApprove:     opts.autoApprove,

		AutoApproveTools: trusted,

		MaxOutputTokens:  cfg.MaxOutputTokens,
		MaxContextTokens: cfg.MaxContextTokens,
		AutoCompact:      cfg.AutoCompact,
	}, instructions, &tools.Registry{})
	registry, err := a.RegistryFor(builtins...) // the agent's own todo tool joins them
	if err != nil {
		return err
	}
	a.SetTools(registry, instructions)

	if opts.prompt == stdinArg || opts.piped {
		// About 4 bytes make a token, so more than this could never be sent.
		text, err := readStdin(ctx, opts.stdin, 4*a.Settings().MaxContextTokens)
		if err != nil {
			return err
		}
		if opts.piped {
			data := "<piped_input>\n" + text + "\n</piped_input>"
			a.NotTheUsersWords(data)
			opts.prompt += "\n\n" + pipedNote + "\n" + data
		} else {
			opts.prompt = text
		}
	}

	if err := openSessions(a, cfg, opts, workDir, stderr); err != nil {
		return err
	}

	// What the front-end talks to: the agent, or the agent with a log of what it does.
	var front tui.Agent = a
	if cfg.Trace {
		if stateDir, err := config.StateDir(); err != nil {
			fmt.Fprintln(stderr, "chiron: warning: no trace log:", err)
		} else {
			log := newTraceLog(stateDir)
			defer log.close()
			front = tracedAgent{Agent: a, log: log}
		}
	}

	// The servers start in the background, and the agent gets their tools once they have answered.
	hub := startMCP(ctx, cfg, opts.noMCP)
	var mcpc *mcpControl
	if hub != nil {
		defer hub.Close()
		mcpc = &mcpControl{ctx: ctx, hub: hub, agent: a, workDir: workDir, userDir: userDir, builtins: builtins}
	}

	if opts.prompt != "" {
		if mcpc != nil {
			reportMCP(mcpc.connect(), stderr)
		}
		return runPrompt(ctx, front, opts.prompt, stdout, stderr)
	}
	info := tui.Info{
		WorkDir: workDir,
		Branch:  agent.GitBranch(ctx, workDir),
		Config:  settingRows(cfg, opts, os.Getenv("OPENAI_API_KEY")),
	}
	// The prompts you type are kept with the sessions, and by the same switch.
	if stateDir, err := config.StateDir(); err == nil && cfg.Sessions {
		info.HistoryPath = filepath.Join(stateDir, "history")
	}
	if mcpc != nil {
		info.Startup, info.Servers = mcpc.connect, mcpc
	}
	return tui.Run(front, info)
}

// trustedBuiltins checks the names in the config file's auto_approve against the built-in tools and returns those whose
// calls are to run without asking. A name that is none of them is an error, not a tool that goes on asking: the user
// meant to allow something. With no built-in tools nothing is trusted, since a name would then pick out a tool of an
// MCP server, whose own auto_approve is the way to allow those.
func trustedBuiltins(names []string, builtins []tools.Tool) ([]string, error) {
	if len(builtins) == 0 {
		return nil, nil
	}
	asks := map[string]bool{}
	readOnly := map[string]bool{}
	for _, t := range builtins {
		if t.ReadOnly() {
			readOnly[t.Name()] = true
		} else {
			asks[t.Name()] = true
		}
	}
	var trusted []string
	for _, name := range names {
		switch {
		case asks[name]:
			if !slices.Contains(trusted, name) {
				trusted = append(trusted, name)
			}
		case readOnly[name]:
			return nil, fmt.Errorf("auto_approve: %q never asks, so there is nothing to allow", name)
		default:
			return nil, fmt.Errorf("auto_approve: %q is not a built-in tool; the ones that ask are %s", name, strings.Join(slices.Sorted(maps.Keys(asks)), ", "))
		}
	}
	return trusted, nil
}

// loadConfig reads the config file and applies the key from the environment and the flags.
// A missing file is fine for the default path but an error for an explicit --config.
func loadConfig(path, model string, warn io.Writer) (config.Config, error) {
	explicit := path != ""
	if !explicit {
		var err error
		if path, err = config.DefaultPath(); err != nil {
			return config.Config{}, err
		}
	}
	file, err := config.Load(path, warn)
	if err != nil && (explicit || !errors.Is(err, fs.ErrNotExist)) {
		return config.Config{}, err
	}
	cfg, resolveErr := config.Resolve(file, path, os.Getenv("OPENAI_API_KEY"), model)
	if err == nil {
		cfg.File = path // it was read
	}
	return cfg, resolveErr
}

// sender is what a -p run needs of the agent.
type sender interface {
	Send(ctx context.Context, text string) <-chan agent.Event
}

// runPrompt sends one prompt and streams the answer to w, with what the tools do on notices, so that w holds the answer
// alone. After a retry the text of the failed attempt has
// already been written, so the answer can start over; the notice goes to stderr to say so. Nobody can answer an
// approval request here, so a call that needs one is denied (the model is told) unless --yes allowed everything.
func runPrompt(ctx context.Context, a sender, prompt string, w, notices io.Writer) error {
	var failure error
	midLine := false // the text written so far does not end a line
	for event := range a.Send(ctx, prompt) {
		switch e := event.(type) {
		case agent.TextDelta:
			fmt.Fprint(w, e.Text)
			midLine = e.Text != "" && !strings.HasSuffix(e.Text, "\n")
		case agent.Retry:
			fmt.Fprintf(notices, "\n[%s]\n", e.Reason)
		case agent.Notice:
			fmt.Fprintf(notices, "\n[%s]\n", e.Text)
		case agent.ToolStarted:
			if midLine { // both streams may be one terminal
				fmt.Fprintln(notices)
				midLine = false
			}
			fmt.Fprintf(notices, "[tool %s %s]\n", oneLine(e.Name), oneLine(e.Arguments))
		case agent.ToolFinished:
			fmt.Fprintf(notices, "[tool %s: %s]\n", oneLine(e.Name), howItEnded(e))
		case agent.ApprovalRequested:
			fmt.Fprintf(notices, "\n[denied: %q; run with --yes to allow tool calls]\n", e.Summary)
			e.Reply <- agent.Deny
		case agent.Error:
			failure = e.Err
		case agent.Done:
			fmt.Fprintln(w)
		}
	}
	return failure
}

// activityWidth is the most characters of a name, of arguments or of a reason shown in one line of tool activity.
const activityWidth = 200

// oneLine makes text from the model or a tool safe and short enough for a line of a terminal.
func oneLine(text string) string {
	runes := []rune(strings.Join(strings.Fields(tui.Sanitize(text)), " "))
	if len(runes) > activityWidth {
		return string(runes[:activityWidth-1]) + "…"
	}
	return string(runes)
}

// howItEnded is the outcome of a call in a few words; a failed one says the first line of why.
func howItEnded(e agent.ToolFinished) string {
	switch e.Outcome {
	case agent.CallFailed:
		why, _, _ := strings.Cut(e.Output, "\n")
		return "failed: " + oneLine(why)
	case agent.CallDenied:
		return "denied"
	case agent.CallCancelled:
		return "cancelled"
	}
	return "ok"
}

// newClient builds the API client. The base URL and the key are always given explicitly, so that what the
// SDK reads from the environment (OPENAI_BASE_URL among others) cannot decide where they are sent.
//
// extra options are applied last; tests use them to replace the HTTP transport.
func newClient(cfg config.Config, extra ...option.RequestOption) openai.Client {
	baseURL := cmp.Or(cfg.BaseURL, openAIBaseURL)
	opts := []option.RequestOption{option.WithBaseURL(baseURL), option.WithMiddleware(agent.ReadableErrors)}
	if cfg.APIKey != "" {
		opts = append(opts, option.WithAPIKey(cfg.APIKey))
	}
	return openai.NewClient(append(opts, extra...)...)
}

// openSessions turns on saving, and resumes a saved conversation when asked to. Resuming works even when saving is
// off. Without a home directory there is nowhere to keep sessions: that is an error only for a resume.
func openSessions(a *agent.Agent, cfg config.Config, opts runOptions, workDir string, stderr io.Writer) error {
	stateDir, err := config.StateDir()
	if err != nil {
		if opts.resume {
			return err
		}
		return nil
	}

	store := session.NewStore(stateDir)
	endpoint := endpointOf(cfg.BaseURL)

	// A directory is known by where it really is, so reaching it through a symlink finds the same sessions.
	if real, err := filepath.EvalSymlinks(workDir); err == nil {
		workDir = real
	}

	// A one-shot -p run is a script's call, not a conversation: it can resume a session but is never saved.
	if cfg.Sessions && opts.prompt == "" {
		a.EnableSessions(store, workDir, endpoint)
	}

	if !opts.resume {
		return nil
	}

	f, damaged, err := store.Latest(workDir)
	for _, d := range damaged { // one of them may have been the session meant
		fmt.Fprintln(stderr, "chiron: warning:", d)
	}
	if err != nil {
		return err
	}
	return a.Resume(f, endpoint)
}

// endpointOf is the scheme and host of the server, which says whose reasoning items a saved session holds. The
// path and anything else in the URL is left out of the file.
func endpointOf(baseURL string) string {
	u, err := url.Parse(cmp.Or(baseURL, openAIBaseURL))
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
