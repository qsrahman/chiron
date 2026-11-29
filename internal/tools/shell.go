//go:build unix

package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// defaultTimeoutSeconds stops a command that hangs; a build that takes longer asks for more with timeout_s.
	defaultTimeoutSeconds = 120
	maxTimeoutSeconds     = 3600
	// maxCaptureBytes is the most kept of each stream. A command that writes more is a runaway, such as yes.
	maxCaptureBytes = 10 << 20
	// pipeGrace is how long the output may stay open after the shell has ended, or has been asked to: a process it
	// started may hold it, even one that left the process group.
	pipeGrace = time.Second
	// stopGrace is how long the rest of a stopped group gets to end before it is killed.
	stopGrace = time.Second
)

var errRunaway = errors.New("too much output")

type shellArgs struct {
	Command  string `json:"command" jsonschema:"the command line, run with sh -c"`
	Cwd      string `json:"cwd,omitempty" jsonschema:"the directory to run it in, instead of a cd in the command (default: the working directory)"`
	TimeoutS int    `json:"timeout_s,omitempty" jsonschema:"stop the command after this many seconds (default 120, at most 3600); raise it for a long build, such as a first configure that fetches dependencies"`
}

// shellTool runs commands. Only the directory a command starts in is confined: what it touches is not, which is why
// every command asks.
type shellTool struct {
	typedTool[shellArgs]
	files *Files
}

// ShellTools returns the shell tool. Output too long to return is saved under tempDir, which should be one of the
// directories of the file tools, so that the model can read it; what was saved there over a day ago is removed now.
func (f *Files) ShellTools(tempDir string) []Tool {
	outputs := newOutputStore(tempDir)
	outputs.prune(time.Now())
	run := func(ctx context.Context, a shellArgs) (string, error) { return f.shell(ctx, outputs, a) }
	typed := MustNew("shell", description("shell"), false, run).(typedTool[shellArgs])
	return []Tool{shellTool{typedTool: typed, files: f}}
}

// Validate refuses a command that could not be started.
func (t shellTool) Validate(arguments string) error {
	a, err := t.check(arguments)
	if err != nil {
		return err
	}
	_, err = t.files.commandDir(a)
	return err
}

// Describe is the approval prompt: the command as it runs, after where and how long if those were chosen. Allow for
// session covers that command in that directory, and no other.
func (t shellTool) Describe(arguments string) Prompt {
	a, err := t.check(arguments)
	var dir string
	if err == nil {
		dir, err = t.files.commandDir(a)
	}
	if err != nil {
		return Prompt{Summary: "Call shell", Details: FormatArguments(arguments) + "\n\n" + err.Error(), GrantKey: arguments}
	}
	p := Prompt{Summary: "Run a shell command", Details: a.Command, GrantKey: a.Command}
	var head []string
	if dir != t.files.roots[0].spellings[0] {
		head = append(head, "in "+visiblePath(dir))
		p.GrantKey += " (in " + visiblePath(dir) + ")"
	}
	if a.TimeoutS != 0 {
		head = append(head, fmt.Sprintf("time limit %d s", a.TimeoutS))
	}
	if len(head) > 0 {
		p.Summary += " " + strings.Join(head, ", ")
		p.Details = "# " + strings.Join(head, "\n# ") + "\n" + p.Details
	}
	return p
}

// commandDir checks the arguments and returns the directory the command starts in.
func (f *Files) commandDir(a shellArgs) (string, error) {
	switch {
	case strings.TrimSpace(a.Command) == "":
		return "", errors.New("command is empty")
	case strings.ContainsRune(a.Command, 0):
		return "", errors.New("command has a NUL byte")
	case a.TimeoutS < 0 || a.TimeoutS > maxTimeoutSeconds:
		return "", fmt.Errorf("timeout_s must be from 1 to %d, not %d", maxTimeoutSeconds, a.TimeoutS)
	}
	cwd := a.Cwd
	if strings.TrimSpace(cwd) == "" { // some models send "" for what they mean to leave out
		cwd = "."
	}
	l, err := f.roots.find(cwd)
	if err != nil {
		return "", err
	}
	info, err := l.root.Stat(l.name)
	switch {
	case err != nil:
		return "", l.explain(err)
	case !info.IsDir():
		return "", fmt.Errorf("cwd: %s is not a directory", cwd)
	}
	return l.abs, nil
}

// capture keeps the start of a stream up to maxCaptureBytes, and stops the command that writes more.
type capture struct {
	data     []byte
	overflow bool
	stop     func()
}

// Write never fails, so that the command is not blocked or killed by a full pipe before it is stopped as a whole.
func (c *capture) Write(p []byte) (int, error) {
	room := maxCaptureBytes - len(c.data)
	c.data = append(c.data, p[:min(room, len(p))]...)
	if len(p) > room && !c.overflow {
		c.overflow = true
		c.stop()
	}
	return len(p), nil
}

func (f *Files) shell(ctx context.Context, outputs *outputStore, a shellArgs) (string, error) {
	dir, err := f.commandDir(a)
	if err != nil {
		return "", err
	}
	seconds := a.TimeoutS
	if seconds == 0 {
		seconds = defaultTimeoutSeconds
	}
	timedOut := fmt.Errorf("stopped: the command did not finish within %d s (timeout_s sets the limit, up to %d)", seconds, maxTimeoutSeconds)

	limited, cancelLimit := context.WithTimeoutCause(ctx, time.Duration(seconds)*time.Second, timedOut)
	defer cancelLimit()
	running, stop := context.WithCancelCause(limited)
	defer stop(nil)

	cmd := exec.CommandContext(running, "sh", "-c", a.Command)
	cmd.Dir = dir
	cmd.Env = commandEnv(os.Environ(), dir)
	// A session of its own: it is a process group that can be stopped whole, and it has no terminal, so a program
	// that would ask for a password on it cannot write over the screen or wait for ever. Stdin stays /dev/null.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return signalGroup(cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = pipeGrace
	tooMuch := func() { stop(errRunaway) }
	stdout, stderr := &capture{stop: tooMuch}, &capture{stop: tooMuch}
	cmd.Stdout, cmd.Stderr = stdout, stderr

	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("starting the command: %w", err)
	}
	pid := cmd.Process.Pid
	f.running.add(pid)
	defer f.running.remove(pid)

	waitErr := cmd.Wait()

	held := errors.Is(waitErr, exec.ErrWaitDelay)
	if running.Err() != nil || held {
		endGroup(pid)
	}
	if err := ctx.Err(); err != nil {
		return "", err // the user cancelled: the agent says so
	}

	result := commandResult{stdout: stdout.data, stderr: stderr.data}
	status, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
	switch cause := context.Cause(running); {
	case errors.Is(cause, timedOut):
		result.status = timedOut.Error()
	case stdout.overflow || stderr.overflow:
		result.status = "stopped: the command wrote more than 10 MB of output, and the rest was dropped"
	case status.Signaled():
		result.status = "killed by signal: " + status.Signal().String()
	case cmd.ProcessState.ExitCode() != 0:
		result.status = fmt.Sprintf("exit %d", cmd.ProcessState.ExitCode())
	case waitErr != nil && !held:
		return "", fmt.Errorf("running the command: %w", waitErr)
	}
	if held && running.Err() == nil {
		result.note = "[processes the command left running held its output open; those in its process group were stopped]"
	}

	text := outputs.render(result)
	if result.status != "" {
		return "", errors.New(text)
	}
	return text, nil
}

// commandEnv is the environment of a command: this program's, without the one secret it holds.
func commandEnv(environ []string, dir string) []string {
	var env []string
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "OPENAI_API_KEY=") && !strings.HasPrefix(entry, "PWD=") {
			env = append(env, entry)
		}
	}
	return append(env, "PWD="+dir)
}

// signalGroup signals every process of the group. A group with nothing left in it is not an error.
func signalGroup(pid int, signal syscall.Signal) error {
	if err := syscall.Kill(-pid, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// endGroup asks what is left of a group to end, and kills it after stopGrace.
func endGroup(pid int) {
	_ = signalGroup(pid, syscall.SIGTERM)
	for deadline := time.Now().Add(stopGrace); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if syscall.Kill(-pid, 0) != nil {
			return
		}
	}
	_ = signalGroup(pid, syscall.SIGKILL)
}

// processes are the groups of the commands that are running, so that quitting leaves none behind.
type processes struct {
	mu   sync.Mutex
	pids map[int]bool
}

func (p *processes) add(pid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pids == nil {
		p.pids = map[int]bool{}
	}
	p.pids[pid] = true
}

func (p *processes) remove(pid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.pids, pid)
}

func (p *processes) killAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pid := range p.pids {
		_ = signalGroup(pid, syscall.SIGKILL)
	}
}
