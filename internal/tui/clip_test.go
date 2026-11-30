package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/qsrahman/chiron/internal/agent"
)

// What an error says is often at its end: the server's reason, then what to do about it.
func TestALongErrorIsShownWhole(t *testing.T) {
	a := &fakeAgent{block: true}
	m := sized(a, 80, 30)
	m, _ = typeAndEnter(t, m, "go")
	long := "API error 500: mlx runner failed: panic: Command buffer execution failed: Insufficient Memory " +
		"(00000008:kIOGPUCommandBufferCallbackErrorOutOfMemory)\ngoroutine 1 [running]\tCheck the server's log."

	m, _ = update(m, eventMsg{agent.Error{Err: errors.New(long)}})

	shown := ansi.Strip(lastEntry(m).rendered)
	squashed := strings.Join(strings.Fields(shown), "")
	for _, want := range []string{"ERROR", "Insufficient Memory", "kIOGPUCommandBufferCallbackErrorOutOfMemory", "goroutine 1", "Check the server's log."} {
		if !strings.Contains(squashed, strings.Join(strings.Fields(want), "")) {
			t.Errorf("the error lacks %q:\n%s", want, shown)
		}
	}
	for _, line := range strings.Split(shown, "\n") {
		if ansi.StringWidth(line) > m.contentWidth() {
			t.Errorf("a line is wider than the screen: %q", line)
		}
	}
}

func TestAnEndlessErrorIsCutAndSaysSo(t *testing.T) {
	m := sized(&fakeAgent{block: true}, 80, 30)
	m, _ = typeAndEnter(t, m, "go")

	m, _ = update(m, eventMsg{agent.Error{Err: errors.New(strings.Repeat("a line of a long dump\n", 200))}})

	lines := strings.Split(ansi.Strip(lastEntry(m).rendered), "\n")
	if len(lines) != maxErrorLines+1 || !strings.Contains(lines[len(lines)-1], "more lines") {
		t.Errorf("%d lines ending %q", len(lines), lines[len(lines)-1])
	}
}

// The first line of a diff dialog names the file; a word of it is not split where the dialog ends.
func TestTheHeaderOfADiffWrapsBetweenWords(t *testing.T) {
	path := "/Users/somebody/Projects/raylib/quecon/internal/core/palette.go"
	m := diffAsked(t, path+" (new file, 17 lines)\n@@ -0,0 +1 @@\n+package core")

	view := ansi.Strip(m.approval.details.View())

	for _, word := range []string{"(new", "file,", "17", "lines)", "palette.go"} {
		found := false
		for _, row := range strings.Split(view, "\n") {
			found = found || strings.Contains(row, word)
		}
		if !found {
			t.Errorf("%q is split across rows:\n%s", word, view)
		}
	}
	if joined := strings.Join(strings.Fields(view), ""); !strings.Contains(joined, strings.ReplaceAll(path+"(newfile,17lines)", " ", "")) {
		t.Errorf("part of the header is lost:\n%s", view)
	}
}

// "exit 1" alone does not say what went wrong: the closed card of a command also shows the last line it complained
// with.
func TestAClosedCardOfAFailedCommandShowsTheCause(t *testing.T) {
	const cause = "internal/host/console.go:21:62: undefined: rl.PixelFormat"
	tests := []struct {
		name, tool, output string
		want               string // the line under the header
	}{
		{"the last line of stderr", "shell", "error: exit 1\n[stdout]\nFAIL\tdemo [build failed]\nFAIL\n[stderr]\n# demo/internal/host\n" + cause,
			"ERROR exit 1 · " + cause},
		{"stdout when there is nothing else", "shell", "error: exit 2\ncollected 3 items\n1 failed, 2 passed\n", "ERROR exit 2 · 1 failed, 2 passed"},
		{"notes of the tool are not the cause", "shell", "error: exit 1\n[stderr]\nboom\n[the whole output is in /tmp/x.txt: read the part you need with read_file]", "ERROR exit 1 · boom"},
		{"a command that was stopped", "shell", "error: stopped: the command did not finish within 1 s\nstill working", "ERROR stopped: the command did not finish within 1 s · still working"},
		{"a line without a word says nothing", "shell", "error: exit 2\n[stdout]\nmain.go:3: trailing whitespace.\n+\t\n", "ERROR exit 2 · main.go:3: trailing whitespace."},
		{"a caret under the source line", "shell", "error: exit 1\n[stderr]\nmain.c:2:1: error: expected ';'\n  ^~~~", "ERROR exit 1 · main.c:2:1: error: expected ';'"},
		{"the verdict of go test is not the cause", "shell", "error: exit 1\n--- FAIL: TestInput (0.00s)\n    core_test.go:142: should be pressed\nFAIL\nFAIL\tdemo/internal/core\t0.463s\nFAIL\n",
			"ERROR exit 1 · --- FAIL: TestInput (0.00s)"},
		{"the compiler giving up is not the cause", "shell", "error: exit 1\n[stderr]\nvm.go:7:2: undefined: lua.State\nvm.go:41:3: too many errors",
			"ERROR exit 1 · vm.go:7:2: undefined: lua.State"},
		{"a failing test among passing ones", "shell", "error: exit 1\n=== RUN   TestRep\n    vm_test.go:57: nil pointer\n--- FAIL: TestRep (0.00s)\n=== RUN   TestHashes\n--- PASS: TestHashes (0.00s)\nFAIL\nFAIL\tdemo\t0.4s\nFAIL",
			"ERROR exit 1 · --- FAIL: TestRep (0.00s)"},
		{"packages that pass come after the one that failed", "shell", "error: exit 1\n--- FAIL: TestRect (0.00s)\n    core_test.go:116: bad\nFAIL\nFAIL\tdemo/core\t0.4s\nok  \tdemo/lua\t0.5s\nFAIL",
			"ERROR exit 1 · --- FAIL: TestRect (0.00s)"},
		{"a stack trace under the failure", "shell", "error: exit 1\n--- FAIL: TestRep (0.00s)\n    vm_test.go:9: nil pointer\n        stack traceback:\n        \t[G]: ?\nFAIL",
			"ERROR exit 1 · --- FAIL: TestRep (0.00s)"},
		{"a signal", "shell", "error: killed by signal: killed\n[stderr]\nout of memory", "ERROR killed by signal: killed · out of memory"},
		{"no output", "shell", "error: exit 1", "ERROR exit 1"},
		{"a call that never ran", "shell", "error: command is empty\nsecond line", "ERROR command is empty"},
		{"another tool", "docs__shell", "error: exit 1\nsomething", "ERROR exit 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := sized(&fakeAgent{}, 130, 30)
			m, _ = update(m, eventMsg{agent.ToolStarted{CallID: "c1", Name: tt.tool, Arguments: `{"command":"make"}`}})

			m, _ = update(m, eventMsg{agent.ToolFinished{CallID: "c1", Name: tt.tool, Output: tt.output, Outcome: agent.CallFailed}})

			lines := strings.Split(ansi.Strip(lastEntry(m).rendered), "\n")
			// The badge is padded, so runs of spaces count as one.
			if len(lines) != 2 || strings.Join(strings.Fields(lines[1]), " ") != tt.want {
				t.Errorf("card:\n%s\nwant the second line %q", strings.Join(lines, "\n"), tt.want)
			}
		})
	}
}

// An opened card shows the output as it is, without repeating its end in the first line.
func TestAnOpenedCardOfAFailedCommandShowsTheOutputAsItIs(t *testing.T) {
	m := sized(&fakeAgent{}, 100, 30)
	m, _ = update(m, eventMsg{agent.ToolStarted{CallID: "c1", Name: "shell", Arguments: `{"command":"make"}`}})
	m, _ = update(m, eventMsg{agent.ToolFinished{CallID: "c1", Name: "shell", Output: "error: exit 1\n[stderr]\nboom", Outcome: agent.CallFailed}})
	e := m.entries[len(m.entries)-1]
	e.expanded = true

	shown := ansi.Strip(m.renderTool(e))

	if strings.Count(shown, "boom") != 1 || strings.Contains(shown, "·") {
		t.Errorf("card:\n%s", shown)
	}
}

func TestACardCountsTheItemsOfAListOfObjects(t *testing.T) {
	m := newTestModel(&fakeAgent{})

	m, _ = update(m, eventMsg{agent.ToolStarted{CallID: "c1", Name: "todo", Arguments: `{"todos":[{"content":"a","status":"pending"},{"content":"b","status":"pending"}]}`}})
	m, _ = update(m, eventMsg{agent.ToolStarted{CallID: "c2", Name: "edit", Arguments: `{"path":"f","edits":[{"old":"x"}],"tags":["a","b"]}`}})

	if got := ansi.Strip(m.entries[len(m.entries)-2].rendered); !strings.Contains(got, "todo (todos=2 items)") {
		t.Errorf("card = %q", got)
	}
	// A list of plain values is short enough to show.
	if got := ansi.Strip(lastEntry(m).rendered); !strings.Contains(got, `edit  f (edits=1 item, tags=["a","b"])`) {
		t.Errorf("card = %q", got)
	}
}
