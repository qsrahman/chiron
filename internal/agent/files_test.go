package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/qsrahman/chiron/internal/session"
	"github.com/qsrahman/chiron/internal/tools"
)

// agentWithFiles is an agent whose tools are the real file tools in a temporary working directory, asking before
// every change.
func agentWithFiles(t *testing.T, srv *fakeServer) (*Agent, string) {
	t.Helper()
	dir := t.TempDir()
	files, err := tools.OpenFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(files.Close)
	a := New(srv.client(), Settings{Model: "m", Streaming: true}, "", &tools.Registry{})
	registry, err := a.RegistryFor(files.Tools()...)
	if err != nil {
		t.Fatal(err)
	}
	a.SetTools(registry, "")
	return a, dir
}

func TestAnEditAsksWithADiffAndIsDoneOnlyWhenAllowed(t *testing.T) {
	for _, decision := range []Decision{Deny, Allow} {
		t.Run(map[Decision]string{Deny: "denied", Allow: "allowed"}[decision], func(t *testing.T) {
			srv := newFakeServer(t, callsThenAnswer(functionCall("c1", "edit_file", map[string]any{"path": "f", "old_text": "old", "new_text": "new"}))...)
			a, dir := agentWithFiles(t, srv)
			path := filepath.Join(dir, "f")
			if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			asked := 0
			var outcome Outcome
			for e := range a.Send(context.Background(), "go") {
				switch e := e.(type) {
				case ApprovalRequested:
					asked++
					if !e.Diff || !strings.Contains(e.Details, "\n-old\n+new") || e.Summary != "Edit f (1 replacement)" {
						t.Errorf("request = %+v", e)
					}
					if data, _ := os.ReadFile(path); string(data) != "old\n" {
						t.Errorf("written before the answer: %q", data)
					}
					e.Reply <- decision
				case ToolFinished:
					outcome = e.Outcome
				}
			}

			want, wantOutcome := "old\n", CallDenied
			if decision == Allow {
				want, wantOutcome = "new\n", CallOK
			}
			if data, _ := os.ReadFile(path); string(data) != want {
				t.Errorf("content = %q, want %q", data, want)
			}
			if asked != 1 || outcome != wantOutcome {
				t.Errorf("asked %d times, outcome %v", asked, outcome)
			}
		})
	}
}

func TestAChangeThatCannotSucceedDoesNotAsk(t *testing.T) {
	srv := newFakeServer(t, callsThenAnswer(
		functionCall("c1", "edit_file", map[string]any{"path": "f", "old_text": "missing", "new_text": "x"}),
		functionCall("c2", "write_file", map[string]any{"path": "f", "content": "x"}),
		functionCall("c3", "write_file", map[string]any{"path": "/etc/x", "content": "x"}),
	)...)
	a, dir := agentWithFiles(t, srv)
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("here\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	events := drain(t, a.Send(context.Background(), "go"))

	for _, e := range events {
		if r, ok := e.(ApprovalRequested); ok {
			t.Errorf("asked about %q", r.Summary)
			r.Reply <- Deny
		}
	}
	for id, want := range map[string]string{"c1": "error: could not find old_text in f", "c2": "error: f exists and you have not read it", "c3": "error: access denied"} {
		if f := finished(events, id); f.Outcome != CallFailed || !strings.HasPrefix(f.Output, want) {
			t.Errorf("%s: %q, want it to start %q", id, f.Output, want)
		}
	}
}

// Whatever a read returns passes the cut of the agent whole, so its footer is never lost.
func TestAReadResultSurvivesTheOutputCap(t *testing.T) {
	for name, line := range map[string]string{
		"short lines":          "x",
		"long lines":           strings.Repeat("x", 9_999),
		"one enormous line":    strings.Repeat("é", 40_000),
		"multi-byte":           strings.Repeat("世", 300),
		"just under the limit": strings.Repeat("x", 15_999),
	} {
		t.Run(name, func(t *testing.T) {
			content := strings.Repeat(line+"\n", min(20_000, 200_000/len(line)+2))
			srv := newFakeServer(t, callsThenAnswer(functionCall("c1", "read_file", map[string]any{"path": "f"}))...)
			a, dir := agentWithFiles(t, srv)
			if err := os.WriteFile(filepath.Join(dir, "f"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}

			output := finished(drain(t, a.Send(context.Background(), "go")), "c1").Output

			if len(output) > maxOutputBytes || strings.Contains(output, "[output cut") || !utf8.ValidString(output) {
				t.Errorf("%d bytes", len(output))
			}
			if !strings.Contains(output[max(0, len(output)-200):], "Continue with offset=") {
				t.Errorf("no footer: %q", output[max(0, len(output)-200):])
			}
		})
	}
}

// The model that has not seen the conversation has not seen the files either.
func TestAReplacedConversationForgetsWhatWasRead(t *testing.T) {
	for name, replace := range map[string]func(*Agent) error{
		"reset":  func(a *Agent) error { a.Reset(); return nil },
		"resume": func(a *Agent) error { return a.Resume(session.File{ID: "x"}, "") },
	} {
		t.Run(name, func(t *testing.T) {
			replies := append(
				callsThenAnswer(functionCall("c1", "read_file", map[string]any{"path": "f"})),
				callsThenAnswer(functionCall("c2", "write_file", map[string]any{"path": "f", "content": "new"}))...)
			srv := newFakeServer(t, replies...)
			a, dir := agentWithFiles(t, srv)
			if err := os.WriteFile(filepath.Join(dir, "f"), []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			drain(t, a.Send(context.Background(), "read"))

			if err := replace(a); err != nil {
				t.Fatal(err)
			}
			events := drain(t, a.Send(context.Background(), "write"))

			if f := finished(events, "c2"); !strings.Contains(f.Output, "you have not read it") {
				t.Errorf("output = %q", f.Output)
			}
		})
	}
}
