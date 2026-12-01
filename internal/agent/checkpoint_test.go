package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qsrahman/chiron/internal/session"
	"github.com/qsrahman/chiron/internal/tools"
)

// onDisk is the session a chiron started now would resume: what is left if this one ends here.
func onDisk(t *testing.T, store *session.Store) session.File {
	t.Helper()
	f, _, err := store.Latest("/work")
	if err != nil {
		t.Errorf("nothing was saved: %v", err)
	}
	return f
}

// resumed is the conversation of a saved file as an agent shows it: each message and call on a line.
func resumed(t *testing.T, f session.File) string {
	t.Helper()
	b := newTestAgent(newFakeServer(t))
	if err := b.Resume(f, endpoint); err != nil {
		t.Errorf("resume: %v", err)
	}
	var lines []string
	for _, m := range b.Messages() {
		if m.Role == "tool" {
			lines = append(lines, "tool "+m.CallID+" "+map[Outcome]string{CallOK: "ok", CallCancelled: "cancelled", CallFailed: "failed"}[m.Outcome]+": "+m.Output)
			continue
		}
		lines = append(lines, m.Role+": "+m.Text)
	}
	return strings.Join(lines, "\n")
}

// A command or an edit may have happened when the program dies, so the call is on disk before it runs.
func TestACallIsSavedBeforeItRuns(t *testing.T) {
	store := session.NewStore(t.TempDir())
	var files []session.File
	probe := tools.MustNew("probe", "looks at the disk", false, func(_ context.Context, a nameArgs) (string, error) {
		files = append(files, onDisk(t, store))
		return "ran " + a.Name, nil
	})
	srv := newFakeServer(t,
		sse(completedWith(functionCall("c1", "probe", nameArgs{"one"}))),
		sse(completedWith(functionCall("c2", "probe", nameArgs{"two"}))),
		sse(textDelta("done"), completed("done")))
	a := newAgentWithTools(t, srv, probe)
	a.EnableSessions(store, "/work", endpoint)

	drain(t, a.Send(context.Background(), "go"))

	if len(files) != 2 {
		t.Fatalf("the tool ran %d times", len(files))
	}
	note := "\nassistant: [Stopped after %s model calls: chiron ended before the turn did]"
	want := "user: go\ntool c1 cancelled: " + lostOutput + strings.Replace(note, "%s", "1", 1)
	if got := resumed(t, files[0]); got != want {
		t.Errorf("during the first call:\n%s\nwant:\n%s", got, want)
	}
	want = "user: go\ntool c1 ok: ran one\ntool c2 cancelled: " + lostOutput + strings.Replace(note, "%s", "2", 1)
	if got := resumed(t, files[1]); got != want {
		t.Errorf("during the second call:\n%s\nwant:\n%s", got, want)
	}
	if files[0].Title != "go" || files[0].Turns != 1 {
		t.Errorf("title %q, turns %d", files[0].Title, files[0].Turns)
	}
	// The turn that ends replaces what was saved on the way.
	if got, want := resumed(t, onDisk(t, store)), "user: go\ntool c1 ok: ran one\ntool c2 ok: ran two\nassistant: done"; got != want {
		t.Errorf("after the turn:\n%s", got)
	}
}

func TestResultsAreSavedBeforeTheModelIsAskedAgain(t *testing.T) {
	store := session.NewStore(t.TempDir())
	var asked atomic.Int32
	var during session.File
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if asked.Add(1) == 1 {
			_, _ = io.WriteString(w, sse(completedWith(functionCall("c1", "big", nameArgs{"x"}))))
			return
		}
		during = onDisk(t, store)
		_, _ = io.WriteString(w, sse(textDelta("done"), completed("done")))
	}))
	t.Cleanup(server.Close)
	a := newAgentWithTools(t, &fakeServer{Server: server}, bigTool(10))
	a.EnableSessions(store, "/work", endpoint)

	drain(t, a.Send(context.Background(), "go"))

	if got := resumed(t, during); !strings.Contains(got, "tool c1 ok: ") || strings.Contains(got, lostOutput) {
		t.Errorf("while the model was asked again:\n%s", got)
	}
}

// Saving on the way must not change the conversation the turn works from.
func TestSavingDuringATurnLeavesTheHistoryAlone(t *testing.T) {
	store := session.NewStore(t.TempDir())
	var a *Agent
	var during []string
	probe := tools.MustNew("probe", "looks at the history", false, func(context.Context, nameArgs) (string, error) {
		during = append(during, kinds(a.history.items)+" | "+kinds(itemsOf(t, onDisk(t, store))))
		return "ok", nil
	})
	srv := newFakeServer(t, append(
		callsThenAnswer(functionCall("c1", "probe", nameArgs{"a"})),
		callsThenAnswer(functionCall("c2", "probe", nameArgs{"b"}))...)...)
	a = newAgentWithTools(t, srv, probe)
	a.EnableSessions(store, "/work", endpoint)
	drain(t, a.Send(context.Background(), "first"))
	before := kinds(a.history.items)

	drain(t, a.Send(context.Background(), "second"))

	// The file is what saving the turn would make of it: earlier turns keep only their messages.
	want := before + " | user,assistant,user,function_call,function_call_output,assistant"
	if len(during) != 2 || during[1] != want {
		t.Errorf("history | file during the second turn = %q, want %q", during, want)
	}
}

func itemsOf(t *testing.T, f session.File) []item {
	t.Helper()
	var items []item
	for _, raw := range f.Items {
		it, err := itemFromFile(raw)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, it)
	}
	return items
}

// The save on the way is the one that finds the other writer, so it is the one that has to say so.
func TestAForkFoundDuringATurnIsReported(t *testing.T) {
	store := session.NewStore(t.TempDir())
	var other string
	probe := tools.MustNew("probe", "writes the file as another chiron would", false, func(_ context.Context, a nameArgs) (string, error) {
		if a.Name == "write" {
			f := onDisk(t, store)
			other = f.ID
			time.Sleep(10 * time.Millisecond) // so that the file's time moves on
			if _, err := store.Save(f); err != nil {
				return "", err
			}
		}
		return "ok", nil
	})
	srv := newFakeServer(t, callsThenAnswer(functionCall("c1", "probe", nameArgs{"write"}))...)
	a := newAgentWithTools(t, srv, probe)
	a.EnableSessions(store, "/work", endpoint)

	events := drain(t, a.Send(context.Background(), "go"))

	var forks []string
	for _, n := range notices(events) {
		if strings.Contains(n, "Another chiron") {
			forks = append(forks, n)
		}
	}
	if len(forks) != 1 || a.SessionID() == other {
		t.Errorf("notices %q, session %s, other %s", forks, a.SessionID(), other)
	}
}
