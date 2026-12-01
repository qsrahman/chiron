package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/qsrahman/chiron/internal/session"
	"github.com/qsrahman/chiron/internal/tools"
)

// counted is a final answer for which the server counted input tokens.
func counted(text string, input int) string {
	return terminal("response.completed", "completed", fmt.Sprintf(`,"usage":{"input_tokens":%d,"output_tokens":5,"total_tokens":%d}`, input, input+5), messageItem(text))
}

// A saved turn drops the tool work of the one before it, which the last request still carried: what the server counted
// for that request is then too much, and must not pass for the size of the conversation.
func TestWhatASaveDropsIsTakenOffTheServersCount(t *testing.T) {
	srv := newFakeServer(t,
		sse(completedWith(functionCall("c1", "big", nameArgs{"a"}))), sse(counted("one", 6000)),
		sse(counted("two", 6100)),
		sse(counted("three", 120)),
	)
	a := newAgentWithTools(t, srv, bigTool(20000)) // about 5,000 tokens of result

	// Long enough that a summary would have an old turn to replace.
	drain(t, a.Send(context.Background(), "first "+strings.Repeat("word ", 2400)))
	if got := a.ContextEstimate().Pruned; got != 0 {
		t.Errorf("after the first turn Pruned = %d, want 0: its tool work is still there", got)
	}
	drain(t, a.Send(context.Background(), "second"))

	if got := a.ContextEstimate().Pruned; got < 5000 || got > 6000 {
		t.Errorf("Pruned = %d, want about the 5,000 tokens of the dropped result", got)
	}
	// The next request is small, so no summary is due although the server's last count says otherwise.
	a.settings.AutoCompact = true
	a.settings.MaxContextTokens = 7000
	events := drain(t, a.Send(context.Background(), "third"))
	if hasNotice(events, "Summariz") {
		t.Error("a summary was made for a conversation far below the trigger")
	}
	if got := a.ContextEstimate().Pruned; got != 0 {
		t.Errorf("Pruned = %d after a new count that dropped nothing", got)
	}
}

// A count that comes with a turn that is not saved is a new one, from which nothing has been dropped.
func TestANewCountStartsWithNothingDropped(t *testing.T) {
	refused := terminal("response.completed", "completed", `,"usage":{"input_tokens":300,"output_tokens":5,"total_tokens":305}`, refusalItem)
	srv := newFakeServer(t,
		sse(completedWith(functionCall("c1", "big", nameArgs{"a"}))), sse(counted("one", 6000)),
		sse(counted("two", 6100)),
		sse(refused),
	)
	a := newAgentWithTools(t, srv, bigTool(20000))
	drain(t, a.Send(context.Background(), "first"))
	drain(t, a.Send(context.Background(), "second"))

	lastError(t, drain(t, a.Send(context.Background(), "third")))

	if got := a.ContextEstimate(); got.LastInput != 300 || got.Pruned != 0 {
		t.Errorf("last input %d, pruned %d; want 300 and 0", got.LastInput, got.Pruned)
	}
}

func TestEveryChangeOutsideATurnDropsTheServersCount(t *testing.T) {
	for name, change := range map[string]func(*Agent) error{
		"reset":     func(a *Agent) error { a.Reset(); return nil },
		"resume":    func(a *Agent) error { return a.Resume(session.File{ID: "x"}, "") },
		"undo":      func(a *Agent) error { a.Undo(); return nil },
		"rewind":    func(a *Agent) error { a.Rewind(); return nil },
		"model":     func(a *Agent) error { a.SetModel("other"); return nil },
		"tools":     func(a *Agent) error { a.SetTools(&tools.Registry{}, ""); return nil },
		"a summary": func(a *Agent) error { _, err := a.Compact(context.Background(), ""); return err },
	} {
		t.Run(name, func(t *testing.T) {
			answer := reply{body: sse(counted("ok", 300))}
			srv := newScriptedServer(t, answer, answer, summaryReply(goodSummary))
			a := newTestAgent(srv)
			a.settings.MaxContextTokens = 400 // so that there is something to summarize
			for range 2 {
				drain(t, a.Send(context.Background(), strings.Repeat("words ", 100)))
			}
			if a.ContextEstimate().LastInput == 0 {
				t.Fatal("no count to drop")
			}
			a.summaryFailures = 1

			if err := change(a); err != nil {
				t.Fatal(err)
			}

			if got := a.ContextEstimate().LastInput; got != 0 {
				t.Errorf("the count is still %d", got)
			}
			if replaced := name == "reset" || name == "resume"; replaced && a.summaryFailures != 0 {
				t.Errorf("failed summaries of the conversation before are still counted: %d", a.summaryFailures)
			}
		})
	}
}
