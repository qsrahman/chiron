//go:build unix

package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// The test binary, run by a command with this variable set, leaves the process group of the command, keeps its output
// open and writes its process id to the named file.
const escapeVar = "CHIRON_TEST_LEAVE_GROUP"

func TestMain(m *testing.M) {
	pidFile := os.Getenv(escapeVar)
	if pidFile == "" {
		os.Exit(m.Run())
	}
	if _, err := syscall.Setsid(); err != nil {
		fmt.Println("setsid:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		os.Exit(1)
	}
	time.Sleep(time.Minute)
}

// shellWorkspace is a working directory and a temporary directory with the shell and file tools.
func shellWorkspace(t *testing.T) (dir, temp string, f *Files, shell Tool) {
	t.Helper()
	dir, temp = t.TempDir(), t.TempDir()
	f, err := OpenFiles(dir, temp)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return dir, temp, f, f.ShellTools(temp)[0]
}

// sh runs a command as the agent does, and returns what the model reads and whether the call failed.
func sh(t *testing.T, shell Tool, args shellArgs) (output string, failed bool) {
	t.Helper()
	raw := arguments(t, args)
	if err := shell.(Validator).Validate(raw); err != nil {
		t.Fatal(err)
	}
	out, err := shell.Run(context.Background(), raw)
	if err != nil {
		return err.Error(), true
	}
	return out, false
}

func TestShellOutput(t *testing.T) {
	dir, temp, _, shell := shellWorkspace(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		args    shellArgs
		want    string
		failed  bool
		contain bool
	}{
		{name: "stdout", args: shellArgs{Command: "echo one; echo two"}, want: "one\ntwo"},
		{name: "nothing", args: shellArgs{Command: "true"}, want: "(no output)"},
		{name: "exit status", args: shellArgs{Command: "echo out; exit 3"}, want: "exit 3\nout", failed: true},
		{name: "exit status and nothing", args: shellArgs{Command: "false"}, want: "exit 1", failed: true},
		{name: "both streams", args: shellArgs{Command: "echo out; echo err >&2"}, want: "[stdout]\nout\n[stderr]\nerr"},
		{name: "stderr alone", args: shellArgs{Command: "echo err >&2; exit 2"}, want: "exit 2\n[stderr]\nerr", failed: true},
		{name: "killed", args: shellArgs{Command: "kill -KILL $$"}, want: "killed by signal: killed", failed: true},
		{name: "stdin is closed", args: shellArgs{Command: "cat; echo end"}, want: "end"},
		{name: "no terminal", args: shellArgs{Command: "if (exec </dev/tty) 2>/dev/null; then echo terminal; else echo none; fi"}, want: "none"},
		{name: "escape codes", args: shellArgs{Command: `printf '\033[31mred\033[0m \033]0;title\007plain\n'`}, want: "red plain"},
		{name: "progress bar", args: shellArgs{Command: `printf '10%%\r50%%\r100%%\ndone\r\nlast\r'`}, want: "100%\ndone\nlast"},
		{name: "binary", args: shellArgs{Command: `printf 'a\000b'`}, want: "[binary output left out: 3 bytes]"},
		{name: "not UTF-8", args: shellArgs{Command: `printf 'caf\351\n'`}, want: "caf�"},
		{name: "working directory", args: shellArgs{Command: `basename "$PWD"; basename "$(pwd)"`, Cwd: "sub"}, want: "sub\nsub"},
		{name: "temporary directory", args: shellArgs{Command: `pwd -P`, Cwd: temp}, want: filepath.Base(temp), contain: true},
		{name: "empty cwd", args: shellArgs{Command: `basename "$PWD"`, Cwd: " "}, want: filepath.Base(dir)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, failed := sh(t, shell, tt.args)
			if failed != tt.failed || (got != tt.want && !(tt.contain && strings.Contains(got, tt.want))) {
				t.Errorf("%q: got %q (failed %v), want %q (failed %v)", tt.args.Command, got, failed, tt.want, tt.failed)
			}
		})
	}
}

func TestShellHidesTheAPIKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret")
	t.Setenv("CHIRON_TEST_OTHER", "visible")
	_, _, _, shell := shellWorkspace(t)

	out, _ := sh(t, shell, shellArgs{Command: "env"})

	if strings.Contains(out, "sk-secret") || strings.Contains(out, "OPENAI_API_KEY") {
		t.Error("the command sees the API key")
	}
	if !strings.Contains(out, "CHIRON_TEST_OTHER=visible") {
		t.Error("the rest of the environment should be there")
	}
}

func TestShellRefusesWhatCannotRun(t *testing.T) {
	dir, _, _, shell := shellWorkspace(t)
	put(t, filepath.Join(dir, "file"), "x")
	for want, args := range map[string]any{
		"command is empty":    shellArgs{Command: " \n"},
		"NUL byte":            shellArgs{Command: "a\x00"},
		"timeout_s must be":   shellArgs{Command: "true", TimeoutS: 3601},
		"not -1":              shellArgs{Command: "true", TimeoutS: -1},
		"access denied":       shellArgs{Command: "true", Cwd: "/"},
		"is not a directory":  shellArgs{Command: "true", Cwd: "file"},
		"no such file":        shellArgs{Command: "true", Cwd: "gone"},
		"invalid arguments":   map[string]any{"cmd": "true"},
		"unexpected addition": map[string]any{"command": "true", "background": true},
	} {
		if err := shell.(Validator).Validate(arguments(t, args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want one with %q", args, err, want)
		}
	}
	if shell.ReadOnly() {
		t.Error("the shell must ask")
	}
}

func TestShellPrompt(t *testing.T) {
	dir, _, _, shell := shellWorkspace(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	for _, tt := range []struct {
		args shellArgs
		want Prompt
	}{
		{shellArgs{Command: "go test ./...\necho done"},
			Prompt{Summary: "Run a shell command", Details: "go test ./...\necho done", GrantKey: "go test ./...\necho done"}},
		{shellArgs{Command: "make", Cwd: "sub", TimeoutS: 600},
			Prompt{Summary: "Run a shell command in " + sub + ", time limit 600 s", Details: "# in " + sub + "\n# time limit 600 s\nmake", GrantKey: "make (in " + sub + ")"}},
		// The same directory by another name is the same grant.
		{shellArgs{Command: "make", Cwd: dir}, Prompt{Summary: "Run a shell command", Details: "make", GrantKey: "make"}},
	} {
		if got := shell.(Describer).Describe(arguments(t, tt.args)); got != tt.want {
			t.Errorf("prompt = %#v\nwant     %#v", got, tt.want)
		}
	}
}

// alive reports whether the process still exists, waiting a moment for one that is ending.
func alive(pid int) bool {
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
	}
	return true
}

func pidIn(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				return pid
			}
		}
	}
	t.Fatalf("no process id appeared in %s", path)
	return 0
}

// Each command starts a child, writes its process id and then hangs. Stopping the command must end the child too.
func TestShellStopsTheWholeGroup(t *testing.T) {
	for name, command := range map[string]string{
		"a child":                       "sleep 60 & echo $! > pid; echo started; wait",
		"a child that ignores SIGTERM":  `sh -c 'trap "" TERM; echo $$ > pid; sleep 60' & echo started; wait`,
		"a shell that ignores SIGTERM":  `trap "" TERM; sleep 60 & echo $! > pid; echo started; wait; sleep 60`,
		"a child with its own output":   `sh -c 'trap "" TERM; echo $$ > pid; exec sleep 60' >/dev/null 2>&1 & echo started; sleep 60`,
		"a shell replaced by a program": "echo $$ > pid; echo started; exec sleep 60",
	} {
		for _, how := range []string{"timeout", "cancel"} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				dir, _, _, shell := shellWorkspace(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				args := shellArgs{Command: command}
				if how == "timeout" {
					args.TimeoutS = 1
				} else {
					go func() {
						pidIn(t, filepath.Join(dir, "pid"))
						cancel()
					}()
				}
				started := time.Now()

				_, err := shell.Run(ctx, arguments(t, args))

				if took := time.Since(started); took > 15*time.Second {
					t.Errorf("took %s", took)
				}
				if how == "cancel" && !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v, want context.Canceled", err)
				}
				want := "stopped: the command did not finish within 1 s (timeout_s sets the limit, up to 3600)\nstarted"
				if how == "timeout" && (err == nil || err.Error() != want) {
					t.Errorf("err = %v, want %q", err, want)
				}
				if pid := pidIn(t, filepath.Join(dir, "pid")); alive(pid) {
					t.Errorf("process %d is still running", pid)
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			})
		}
	}
}

// A process that has left the group cannot be stopped, but the call must not wait for it.
func TestShellDoesNotWaitForAProcessThatLeftTheGroup(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, how := range []string{"the command ends", "cancel"} {
		t.Run(how, func(t *testing.T) {
			dir, _, _, shell := shellWorkspace(t)
			pidFile := filepath.Join(dir, "pid")
			command := fmt.Sprintf("%s=%q %q & while [ ! -s %q ]; do sleep 0.05; done; echo started", escapeVar, pidFile, self, pidFile)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if how == "cancel" {
				command += "; sleep 60"
				go func() { pidIn(t, pidFile); cancel() }()
			}
			t.Cleanup(func() { _ = syscall.Kill(pidIn(t, pidFile), syscall.SIGKILL) })
			started := time.Now()

			out, err := shell.Run(ctx, arguments(t, shellArgs{Command: command}))

			if took := time.Since(started); took > 15*time.Second {
				t.Errorf("took %s", took)
			}
			switch how {
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v", err)
				}
			default:
				if err != nil || !strings.HasPrefix(out, "started\n[processes the command left running held its output open") {
					t.Errorf("%q, %v", out, err)
				}
			}
		})
	}
}

func TestShellEndsABackgroundProcessThatHoldsTheOutput(t *testing.T) {
	dir, _, _, shell := shellWorkspace(t)

	out, failed := sh(t, shell, shellArgs{Command: "sleep 60 & echo $! > pid; echo started"})

	if failed || !strings.HasPrefix(out, "started\n[processes the command left running") {
		t.Errorf("%q, %v", out, failed)
	}
	if pid := pidIn(t, filepath.Join(dir, "pid")); alive(pid) {
		t.Errorf("process %d is still running", pid)
	}
}

func TestClosingKillsRunningCommands(t *testing.T) {
	dir, _, f, shell := shellWorkspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = shell.Run(ctx, arguments(t, shellArgs{Command: `trap "" TERM; echo $$ > pid; sleep 60`}))
	}()
	defer func() { cancel(); <-done }()
	pid := pidIn(t, filepath.Join(dir, "pid"))

	f.running.killAll()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the command was not killed")
	}
	if alive(pid) {
		t.Errorf("process %d is still running", pid)
	}
}

// savedFile returns the file a result names.
func savedFile(t *testing.T, output string) string {
	t.Helper()
	_, rest, found := strings.Cut(output, "[the whole output is in ")
	path, _, ok := strings.Cut(rest, ": read the part")
	if !found || !ok {
		t.Fatalf("no saved file is named: ...%q", output[max(0, len(output)-300):])
	}
	return path
}

func TestLongOutputKeepsBothEndsAndIsSaved(t *testing.T) {
	_, temp, f, shell := shellWorkspace(t)

	out, failed := sh(t, shell, shellArgs{Command: `i=1; while [ $i -le 5000 ]; do echo "line $i é"; i=$((i+1)); done; echo problem >&2; exit 1`})

	if !failed || !utf8.ValidString(out) || len(out) > 16_000 {
		t.Fatalf("failed %v, %d bytes", failed, len(out))
	}
	for _, want := range []string{"exit 1\n[stdout]\nline 1 é\n", " bytes left out ...]", "line 5000 é\n[stderr]\nproblem\n[the whole output is in "} {
		if !strings.Contains(out, want) {
			t.Errorf("the result lacks %q", want)
		}
	}
	path := savedFile(t, out)
	if !strings.HasPrefix(path, temp) {
		t.Errorf("saved to %s, outside %s", path, temp)
	}
	whole := content(t, path)
	if !strings.Contains(whole, "\nline 2500 é\n") || !strings.HasPrefix(whole, "exit 1\n") || strings.Contains(whole, "left out") {
		t.Errorf("the file does not hold all of it: %d bytes", len(whole))
	}
	for name, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v", name, info.Mode(), err)
		}
	}
	// The model reads the middle with read_file.
	if got, err := call(t, f, "read_file", readArgs{Path: path, Offset: 2502, Limit: 1}); err != nil || !strings.HasPrefix(got, "2502| line 2500 é") {
		t.Errorf("%q, %v", got, err)
	}
}

func TestShares(t *testing.T) {
	for _, tt := range []struct{ out, err, wantOut, wantErr int }{
		{100, 100, 14_900, 100},
		{50_000, 0, 15_000, 0},
		{0, 50_000, 0, 15_000},
		{50_000, 50_000, 10_500, 4_500},
		{50_000, 1_000, 14_000, 1_000},
		{1_000, 50_000, 1_000, 14_000},
	} {
		if o, e := shares(tt.out, tt.err); o != tt.wantOut || e != tt.wantErr {
			t.Errorf("shares(%d, %d) = %d, %d; want %d, %d", tt.out, tt.err, o, e, tt.wantOut, tt.wantErr)
		}
	}
}

func TestARunawayIsStopped(t *testing.T) {
	_, _, _, shell := shellWorkspace(t)
	started := time.Now()

	out, failed := sh(t, shell, shellArgs{Command: "yes"})

	if !failed || !strings.HasPrefix(out, "stopped: the command wrote more than 10 MB") || time.Since(started) > 30*time.Second {
		t.Fatalf("failed %v after %s: %.100q", failed, time.Since(started), out)
	}
	info, err := os.Stat(savedFile(t, out))
	if err != nil || info.Size() > maxCaptureBytes+1000 || info.Size() < maxCaptureBytes/2 {
		t.Errorf("saved %d bytes, %v", info.Size(), err)
	}
}

func TestOldOutputsAreRemovedAtStart(t *testing.T) {
	temp := t.TempDir()
	store := newOutputStore(temp)
	old, err := store.save("old")
	if err != nil {
		t.Fatal(err)
	}
	recent, err := store.save("recent")
	if err != nil {
		t.Fatal(err)
	}
	then := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(old, then, then); err != nil {
		t.Fatal(err)
	}
	f, err := OpenFiles(t.TempDir(), temp)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	f.ShellTools(temp)

	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old output is still there: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("the recent output is gone: %v", err)
	}
}

// The temporary directory may be shared, so a directory that others could have prepared is not written to.
func TestOutputIsNotSavedWhereOthersCanReach(t *testing.T) {
	for name, prepare := range map[string]func(dir, elsewhere string) error{
		"open to others": func(dir, _ string) error {
			if err := os.Mkdir(dir, 0o700); err != nil {
				return err
			}
			return os.Chmod(dir, 0o755)
		},
		"a symlink": func(dir, elsewhere string) error { return os.Symlink(elsewhere, dir) },
	} {
		t.Run(name, func(t *testing.T) {
			temp, elsewhere := t.TempDir(), t.TempDir()
			store := newOutputStore(temp)
			if err := prepare(store.dir, elsewhere); err != nil {
				t.Fatal(err)
			}

			out := store.render(commandResult{stdout: []byte(strings.Repeat("x", 20_000))})

			if !strings.Contains(out, "could not be saved") {
				t.Errorf("...%q", out[len(out)-200:])
			}
			if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
				t.Error("something was written through the symlink")
			}
		})
	}
}
