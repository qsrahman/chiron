package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qsrahman/chiron/internal/agent"
	"github.com/qsrahman/chiron/internal/session"
)

// tracesKept is how many logs are kept: starting a new one deletes the oldest beyond it.
const tracesKept = 50

// tracedAgent is the agent with what it does written to a log. Everything but Send and Compact is the agent's own.
type tracedAgent struct {
	*agent.Agent
	log *traceLog
}

// Send is the agent's, with the prompt and every event recorded.
func (a tracedAgent) Send(ctx context.Context, text string) <-chan agent.Event {
	a.log.begin(traceRecord{Type: "prompt", Model: a.Settings().Model, Text: text})
	return a.log.relay(a.Agent.Send(ctx, text))
}

// Compact is the agent's, recorded here because it answers with a result instead of events.
func (a tracedAgent) Compact(ctx context.Context, focus string) (agent.Compaction, error) {
	start := a.log.now()
	c, err := a.Agent.Compact(ctx, focus)
	r := traceRecord{Type: "compact", Text: focus, DurationMS: a.log.since(start)}
	if err != nil {
		r.Error = err.Error()
	} else {
		r.Output = c.String()
	}
	a.log.write(r)
	return c, err
}

// traceRecord is one line of a log. Each type fills the fields that mean something for it. The fields are listed here
// rather than taken from the events, because an event may hold what cannot be written (a channel, an error).
type traceRecord struct {
	Time         string       `json:"time"`
	Type         string       `json:"type"`
	Model        string       `json:"model,omitempty"`
	Call         string       `json:"call,omitempty"`
	Name         string       `json:"name,omitempty"`
	Arguments    string       `json:"arguments,omitempty"`
	Outcome      string       `json:"outcome,omitempty"`
	Text         string       `json:"text,omitempty"`
	Output       string       `json:"output,omitempty"`
	Error        string       `json:"error,omitempty"`
	Decision     string       `json:"decision,omitempty"`
	DurationMS   *int64       `json:"duration_ms,omitempty"` // a pointer, so that no time at all is written too
	InputTokens  int64        `json:"input_tokens,omitempty"`
	OutputTokens int64        `json:"output_tokens,omitempty"`
	Todos        []agent.Todo `json:"todos,omitempty"`
}

var outcomes = map[agent.Outcome]string{
	agent.CallOK: "ok", agent.CallFailed: "failed", agent.CallCancelled: "cancelled", agent.CallDenied: "denied",
}

// traceLog writes the records of one run, a JSON object a line, to a private file of its own. The file is made with
// the first record, so a run that does nothing leaves none. A log that cannot be written is given up: it is there to
// explain a run and must never end one.
type traceLog struct {
	dir  string
	path string // set when the file is made

	mu      sync.Mutex // a turn and a compaction write from goroutines of their own
	file    *os.File
	broken  bool
	failure error // why it was given up, until the user has been told

	reply strings.Builder // the text streamed so far, written as one record

	// now is the clock, replaceable so that tests can control time. The times below are the running turn's: when it
	// began, when each call began to run, and when the open question was asked. Only one question is open at a time.
	now     func() time.Time
	started time.Time
	running map[string]time.Time
	asked   time.Time
}

func newTraceLog(stateDir string) *traceLog {
	return &traceLog{dir: filepath.Join(stateDir, "traces"), now: time.Now, running: map[string]time.Time{}}
}

var decisions = map[agent.Decision]string{agent.Deny: "deny", agent.Allow: "allow", agent.AllowSession: "allow_session"}

// begin records the start of a turn and starts its clock.
func (l *traceLog) begin(prompt traceRecord) {
	clear(l.running)
	l.started = l.now()
	l.write(prompt)
}

// since is the time passed since start, as a record holds it.
func (l *traceLog) since(start time.Time) *int64 {
	ms := l.now().Sub(start).Milliseconds()
	return &ms
}

// relay passes the events on unchanged, recording each first. The first failure to write is announced as a notice,
// ahead of the event that follows it, so that the last event stays last.
func (l *traceLog) relay(in <-chan agent.Event) <-chan agent.Event {
	out := make(chan agent.Event)
	go func() {
		defer close(out)
		for e := range in {
			l.event(e)
			if err := l.takeFailure(); err != nil {
				out <- agent.Notice{Text: "Could not write the trace log, which stops here: " + err.Error()}
			}
			out <- e
		}
	}()
	return out
}

// event records one event. Streamed text is gathered and written whole, before whatever comes next.
func (l *traceLog) event(e agent.Event) {
	switch e := e.(type) {
	case agent.TextDelta:
		l.reply.WriteString(e.Text)
		return
	case agent.Retry:
		l.reply.Reset() // the reply starts over
		l.write(traceRecord{Type: "retry", Text: e.Reason})
		return
	}
	l.endReply()
	switch e := e.(type) {
	case agent.ToolStarted:
		l.running[e.CallID] = l.now()
		l.write(traceRecord{Type: "tool_started", Call: e.CallID, Name: e.Name, Arguments: e.Arguments})
	case agent.ToolFinished:
		r := traceRecord{Type: "tool_finished", Call: e.CallID, Name: e.Name, Outcome: outcomes[e.Outcome], Output: e.Output}
		if start, ran := l.running[e.CallID]; ran {
			r.DurationMS = l.since(start)
			delete(l.running, e.CallID)
		}
		l.write(r)
	case agent.ApprovalRequested:
		delete(l.running, e.CallID) // it waits for the answer before it runs
		l.asked = l.now()
		l.write(traceRecord{Type: "approval_requested", Call: e.CallID, Name: e.Tool, Text: e.Summary})
	case agent.ApprovalAnswered:
		l.write(traceRecord{Type: "approval_answered", Call: e.CallID, Decision: decisions[e.Decision], DurationMS: l.since(l.asked)})
		l.running[e.CallID] = l.now()
	case agent.Usage:
		l.write(traceRecord{Type: "usage", InputTokens: e.InputTokens, OutputTokens: e.OutputTokens})
	case agent.TodoUpdated:
		l.write(traceRecord{Type: "todos", Todos: e.Items})
	case agent.Notice:
		l.write(traceRecord{Type: "notice", Text: e.Text})
	case agent.Done:
		l.write(traceRecord{Type: "done", DurationMS: l.since(l.started)})
	case agent.Error:
		l.write(traceRecord{Type: "error", Error: e.Err.Error(), DurationMS: l.since(l.started)})
	}
}

func (l *traceLog) endReply() {
	if l.reply.Len() > 0 {
		l.write(traceRecord{Type: "reply", Text: l.reply.String()})
		l.reply.Reset()
	}
}

func (l *traceLog) write(r traceRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.broken {
		return
	}
	now := time.Now()
	r.Time = now.UTC().Format("2006-01-02T15:04:05.000Z")
	err := l.open(now)
	if err == nil {
		encoder := json.NewEncoder(l.file)
		encoder.SetEscapeHTML(false) // the file is read by people
		err = encoder.Encode(r)
	}
	if err != nil {
		l.broken, l.failure = true, err
	}
}

// open makes the file of this run, if there is none yet, and deletes the oldest logs beyond tracesKept.
func (l *traceLog) open(now time.Time) error {
	if l.file != nil {
		return nil
	}
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", l.dir, err)
	}
	path := filepath.Join(l.dir, session.NewID(now)+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	l.file, l.path = file, path

	// The names start with the time, so they sort by age. A log that cannot be deleted is left for the next run.
	logs, _ := filepath.Glob(filepath.Join(l.dir, "*.jsonl"))
	slices.Sort(logs)
	for _, old := range logs[:max(0, len(logs)-tracesKept)] {
		if old != path {
			_ = os.Remove(old)
		}
	}
	return nil
}

func (l *traceLog) takeFailure() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.failure
	l.failure = nil
	return err
}

func (l *traceLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close() // every record is already written
		l.file, l.broken = nil, true
	}
}
