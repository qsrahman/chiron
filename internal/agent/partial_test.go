package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qsrahman/chiron/internal/tools"
)

// messages is the text of the saved user and assistant messages.
func messages(a *Agent) string {
	var texts []string
	for _, m := range a.Messages() {
		if m.Role == "user" || m.Role == "assistant" {
			texts = append(texts, m.Role+": "+m.Text)
		}
	}
	return strings.Join(texts, " | ")
}

// The user has read the text, so the next prompt may refer to it.
func TestAStoppedReplyKeepsTheTextThatWasShown(t *testing.T) {
	for _, test := range []struct {
		name    string
		replies []reply
		want    string
	}{
		{
			name:    "the stream breaks every time",
			replies: []reply{{body: sse(textDelta("half a "), textDelta("reply"))}},
			want:    "user: go | assistant: half a reply\n\n[The reply was cut off: Stream ended without a final response]",
		},
		{
			name:    "the response fails",
			replies: []reply{{body: sse(textDelta("half"), failedEvent("invalid_prompt", "words of the server"))}},
			want:    "user: go | assistant: half\n\n[The reply was cut off: the server reported an error]",
		},
		{
			name: "after tools ran",
			replies: []reply{
				{body: sse(completedWith(functionCall("c1", "big", nameArgs{"x"})))},
				{body: sse(textDelta("half"), failedEvent("invalid_prompt", "no"))},
			},
			want: "user: go | assistant: half\n\n[Stopped after 1 model calls: the server reported an error]",
		},
		{
			// A retry takes the text off the screen, so it is not part of what stopped.
			name:    "text of an earlier attempt only",
			replies: []reply{{body: sse(textDelta("old"))}, apiError(400, "invalid_request", "no")},
			want:    "",
		},
		{
			name:    "no text",
			replies: []reply{apiError(400, "invalid_request", "no")},
			want:    "",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := newAgentWithTools(t, newScriptedServer(t, test.replies...), bigTool(10))

			events := drain(t, a.Send(context.Background(), "go"))

			lastError(t, events)
			if got := messages(a); got != test.want {
				t.Errorf("saved %q, want %q", got, test.want)
			}
		})
	}
}

func TestCancellingAReplyKeepsItsText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // or the server does not notice that the client left
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse(textDelta("half")))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	a := newTestAgent(&fakeServer{Server: server})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var last Event
	for e := range a.Send(ctx, "go") {
		if _, ok := e.(TextDelta); ok {
			cancel()
		}
		last = e
	}

	if failed, ok := last.(Error); !ok || !isCancel(failed.Err) {
		t.Fatalf("last event = %#v, want a cancellation", last)
	}
	if got, want := messages(a), "user: go | assistant: half\n\n[The reply was cut off: interrupted by the user]"; got != want {
		t.Errorf("saved %q, want %q", got, want)
	}
	if prompt, ok := a.Rewind(); !ok || prompt != "go" || a.HasConversation() {
		t.Errorf("/retry should drop the kept turn and send %q again: %q, %v", "go", prompt, messages(a))
	}
}

// With no response in the turn, the server's count is still the one from before it, so what was taken off it stays off.
func TestKeepingAPartialReplyAddsToWhatWasPruned(t *testing.T) {
	srv := newFakeServer(t,
		sse(completedWith(functionCall("c1", "big", nameArgs{"a"}))), sse(counted("one", 6000)),
		sse(completedWith(functionCall("c2", "big", nameArgs{"b"}))), sse(counted("two", 6100)),
		sse(textDelta("half"), failedEvent("invalid_prompt", "no")))
	a := newAgentWithTools(t, srv, bigTool(4000))
	drain(t, a.Send(context.Background(), "first"))
	drain(t, a.Send(context.Background(), "second"))
	before := a.ContextEstimate().Pruned
	if before == 0 {
		t.Fatal("the second turn should have dropped the work of the first")
	}

	drain(t, a.Send(context.Background(), "third"))

	if got := a.ContextEstimate().Pruned; got < before*3/2 {
		t.Errorf("pruned = %d after %d: both turns' tool work is in the last count and gone from the history", got, before)
	}
}

// A retry takes the text off the screen; cancelling while waiting for it must not bring it back.
func TestCancellingBeforeARetryKeepsNothing(t *testing.T) {
	a := newTestAgent(newFakeServer(t, sse(textDelta("old"), failedEvent("server_error", "busy"))))
	a.busyDelay = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for e := range a.Send(ctx, "go") {
		if _, ok := e.(Retry); ok {
			cancel()
		}
	}

	if got := messages(a); got != "" {
		t.Errorf("saved %q", got)
	}
}

func TestTextOfARequestThatWasShortenedAndSentAgainIsNotKept(t *testing.T) {
	srv := newScriptedServer(t,
		reply{body: sse(completedWith(functionCall("c1", "big", nameArgs{"x"})))},
		reply{body: sse(textDelta("old"), failedEvent("context_length_exceeded", "too long"))},
		apiError(400, "invalid_request", "no"))
	a := newAgentWithTools(t, srv, bigTool(4000))

	lastError(t, drain(t, a.Send(context.Background(), "go")))

	if got, want := lastNote(a), "[Stopped after 1 model calls: API error 400]"; got != want {
		t.Errorf("note = %q, want %q", got, want)
	}
}

func TestTextThatCameWithCallsIsKeptOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := tools.MustNew("stop", "cancels the turn", false, func(context.Context, nameArgs) (string, error) {
		cancel()
		return "", ctx.Err()
	})
	srv := newFakeServer(t, sse(textDelta("looking"), completedWith(messageItem("looking"), functionCall("c1", "stop", nameArgs{"x"}))))
	a := newAgentWithTools(t, srv, stop)

	lastError(t, drain(t, a.Send(ctx, "go")))

	if got, want := messages(a), "user: go | assistant: looking | assistant: [Stopped after 1 model calls: interrupted by the user]"; got != want {
		t.Errorf("saved %q, want %q", got, want)
	}
}
