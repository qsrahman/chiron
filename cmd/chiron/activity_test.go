package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qsrahman/chiron/internal/agent"
)

type eventsSender []agent.Event

func (s eventsSender) Send(context.Context, string) <-chan agent.Event {
	events := make(chan agent.Event, len(s))
	for _, e := range s {
		events <- e
	}
	close(events)
	return events
}

func TestAPromptRunSaysWhatTheToolsDoOnStderr(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("the launch is on Friday\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, _ := callingModel(t, "read_file", `"{\"path\":\"notes.txt\"}"`)
	useServer(t, srv.URL)

	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-p", "go"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("exit code %d: %s", code, errOut.String())
	}

	want := "[tool read_file {\"path\":\"notes.txt\"}]\n[tool read_file: ok]\n"
	if errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
	if out.String() != "4\n" {
		t.Errorf("stdout holds more than the answer: %q", out.String())
	}
}

func TestToolActivityIsOneCleanLineEach(t *testing.T) {
	long := strings.Repeat("a", 500)
	events := eventsSender{
		agent.ToolStarted{CallID: "1", Name: "shell", Arguments: "{\"command\":\"printf '\x1b[2J'\n# " + long + "\"}"},
		agent.ToolFinished{CallID: "1", Name: "shell", Outcome: agent.CallFailed, Output: "error: exit 1\x1b]0;title\a\nmore detail"},
		agent.ToolFinished{CallID: "2", Name: "write_file", Outcome: agent.CallDenied, Output: "error: denied"},
		agent.ToolFinished{CallID: "3", Name: "shell\x1b[31m", Outcome: agent.CallCancelled, Output: "interrupted"},
		agent.Done{},
	}
	var out, errOut bytes.Buffer

	if err := runPrompt(context.Background(), events, "go", &out, &errOut); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSuffix(errOut.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("lines = %q", lines)
	}
	if strings.ContainsAny(errOut.String(), "\x1b\a") {
		t.Errorf("control characters reach the terminal: %q", errOut.String())
	}
	if !strings.HasPrefix(lines[0], `[tool shell {"command":"printf '[2J' # aaa`) || !strings.HasSuffix(lines[0], "…]") || len([]rune(lines[0])) > 220 {
		t.Errorf("start = %q", lines[0])
	}
	want := []string{"[tool shell: failed: error: exit 1]0;title]", "[tool write_file: denied]", "[tool shell[31m: cancelled]"}
	for i, w := range want {
		if lines[i+1] != w {
			t.Errorf("line %d = %q, want %q", i+1, lines[i+1], w)
		}
	}
}

// Both streams go to one terminal, where a tool line must not be glued to the end of the text before it.
func TestAToolLineStartsOnALineOfItsOwn(t *testing.T) {
	events := eventsSender{
		agent.TextDelta{Text: "Let me look."},
		agent.ToolStarted{CallID: "1", Name: "a"}, agent.ToolStarted{CallID: "2", Name: "b"},
		agent.TextDelta{Text: "Done.\n"},
		agent.ToolStarted{CallID: "3", Name: "c"},
		agent.Done{},
	}
	var terminal bytes.Buffer

	if err := runPrompt(context.Background(), events, "go", &terminal, &terminal); err != nil {
		t.Fatal(err)
	}

	want := "Let me look.\n[tool a ]\n[tool b ]\nDone.\n[tool c ]\n\n"
	if terminal.String() != want {
		t.Errorf("terminal = %q, want %q", terminal.String(), want)
	}
}
