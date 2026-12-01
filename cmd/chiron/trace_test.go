package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qsrahman/chiron/internal/agent"
	"github.com/qsrahman/chiron/internal/config"
	"github.com/qsrahman/chiron/internal/tools"
)

func traceFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(os.Getenv("XDG_STATE_HOME"), "chiron", "traces", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// readTrace decodes the records of a log, a line each.
func readTrace(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []map[string]any
	for line := range strings.Lines(string(data)) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("not a JSON line: %q: %v", line, err)
		}
		records = append(records, r)
	}
	return records
}

func types(records []map[string]any) []string {
	var out []string
	for _, r := range records {
		out = append(out, fmt.Sprint(r["type"]))
	}
	return out
}

// relayed sends the events through the log and returns what came out.
func relayed(log *traceLog, events ...agent.Event) []agent.Event {
	in := make(chan agent.Event)
	go func() {
		defer close(in)
		for _, e := range events {
			in <- e
		}
	}()
	var out []agent.Event
	for e := range log.relay(in) {
		out = append(out, e)
	}
	return out
}

func TestATracedRunRecordsThePromptTheCallsAndTheReply(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("the launch is on Friday\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, _ := callingModel(t, "read_file", `"{\"path\":\"notes.txt\"}"`)
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfg, []byte(`{"base_url": "`+srv.URL+`", "api_key": "sk-never-logged", "model": "m1", "trace": true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	runOK(t, "-p", "read my notes", "--config", cfg)

	files := traceFiles(t)
	if len(files) != 1 {
		t.Fatalf("trace files = %v", files)
	}
	records := readTrace(t, files[0])
	want := []string{"prompt", "usage", "tool_started", "tool_finished", "reply", "usage", "done"}
	if got := types(records); !slices.Equal(got, want) {
		t.Fatalf("records = %v, want %v", got, want)
	}
	if r := records[0]; r["text"] != "read my notes" || r["model"] != "m1" || r["time"] == nil {
		t.Errorf("prompt record = %v", r)
	}
	if r := records[2]; r["name"] != "read_file" || r["call"] != "call_1" || !strings.Contains(fmt.Sprint(r["arguments"]), "notes.txt") {
		t.Errorf("start record = %v", r)
	}
	if r := records[3]; r["outcome"] != "ok" || !strings.Contains(fmt.Sprint(r["output"]), "Friday") {
		t.Errorf("finish record = %v", r)
	}
	if records[3]["duration_ms"] == nil || records[6]["duration_ms"] == nil {
		t.Errorf("durations are missing: %v, %v", records[3], records[6])
	}
	if records[4]["text"] != "4" {
		t.Errorf("reply record = %v", records[4])
	}
	data, _ := os.ReadFile(files[0])
	if strings.Contains(string(data), "sk-never-logged") {
		t.Error("the API key is in the log")
	}
	for path, mode := range map[string]os.FileMode{files[0]: 0o600, filepath.Dir(files[0]): 0o700} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, %v; want %v", path, info.Mode().Perm(), err, mode)
		}
	}
}

func TestNothingIsTracedUnlessAsked(t *testing.T) {
	isolate(t)
	srv, _ := recordingServer(t)
	useServer(t, srv.URL)

	runOK(t, "-p", "hi")

	if _, err := os.Stat(filepath.Join(os.Getenv("XDG_STATE_HOME"), "chiron", "traces")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a trace directory exists: %v", err)
	}
}

func TestTheReplyIsRecordedOnceAndATriedAgainReplyIsDropped(t *testing.T) {
	isolate(t)
	log := newTraceLog(t.TempDir())

	relayed(log,
		agent.TextDelta{Text: "half"}, agent.Retry{Reason: "broken"},
		agent.TextDelta{Text: "Let me "}, agent.TextDelta{Text: "look."},
		agent.ToolStarted{CallID: "c", Name: "shell"},
		agent.TextDelta{Text: "Cancelled while writing"},
		agent.Error{Err: context.Canceled},
	)

	records := readTrace(t, log.path)
	want := []string{"retry", "reply", "tool_started", "reply", "error"}
	if got := types(records); !slices.Equal(got, want) {
		t.Fatalf("records = %v, want %v", got, want)
	}
	if records[1]["text"] != "Let me look." || records[3]["text"] != "Cancelled while writing" || records[4]["error"] != "context canceled" {
		t.Errorf("records = %v", records)
	}
}

// A new kind of event must get a record, or the log silently loses it.
func TestEveryKindOfEventIsRecorded(t *testing.T) {
	samples := map[string]agent.Event{
		"TextDelta": agent.TextDelta{Text: "x"}, "ToolStarted": agent.ToolStarted{}, "ToolFinished": agent.ToolFinished{},
		"ApprovalRequested": agent.ApprovalRequested{Reply: make(chan agent.Decision, 1)}, "Usage": agent.Usage{},
		"TodoUpdated": agent.TodoUpdated{}, "Retry": agent.Retry{}, "Notice": agent.Notice{}, "Done": agent.Done{},
		"Error": agent.Error{Err: errors.New("boom")}, "ApprovalAnswered": agent.ApprovalAnswered{},
	}
	file, err := parser.ParseFile(token.NewFileSet(), "../../internal/agent/events.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == "isEvent" {
			declared = append(declared, f.Recv.List[0].Type.(*ast.Ident).Name)
		}
	}
	slices.Sort(declared)
	if known := slices.Sorted(maps.Keys(samples)); !slices.Equal(declared, known) {
		t.Fatalf("events declared %v, sampled here %v", declared, known)
	}
	for name, event := range samples {
		isolate(t)
		log := newTraceLog(t.TempDir())

		sent := []agent.Event{event}
		if _, text := event.(agent.TextDelta); text {
			sent = append(sent, agent.Done{}) // streamed text is written when something follows it
		}
		out := relayed(log, sent...)

		if len(out) != len(sent) {
			t.Errorf("%s did not come through", name)
		}
		if data, _ := os.ReadFile(log.path); len(data) == 0 {
			t.Errorf("%s left no record", name)
		}
	}
}

func TestALogThatCannotBeWrittenIsReportedOnceAndStopsNothing(t *testing.T) {
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "traces"), []byte("a file where the directory should be"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := newTraceLog(state)

	out := relayed(log, agent.Notice{Text: "one"}, agent.Notice{Text: "two"}, agent.Done{})
	out = append(out, relayed(log, agent.Done{})...)

	var notices []string
	for _, e := range out {
		if n, ok := e.(agent.Notice); ok {
			notices = append(notices, n.Text)
		}
	}
	if len(notices) != 3 || !strings.HasPrefix(notices[0], "Could not write the trace log") {
		t.Errorf("notices = %q, want one about the log, then the two that were sent", notices)
	}
	if _, ok := out[len(out)-1].(agent.Done); !ok || len(out) != 5 {
		t.Errorf("events = %#v", out)
	}
}

func TestOnlyTheNewestTracesAreKept(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "traces")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range tracesKept + 5 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("20200101-%06d-aaaa.jsonl", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	log := newTraceLog(state)

	relayed(log, agent.Done{})

	left, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(left) != tracesKept || !slices.Contains(left, log.path) || slices.Contains(left, filepath.Join(dir, "20200101-000005-aaaa.jsonl")) {
		t.Errorf("%d logs left, want the newest %d", len(left), tracesKept)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a file that is no log was removed: %v", err)
	}
}

func TestACompactionByHandIsRecorded(t *testing.T) {
	isolate(t)
	a := agent.New(newClient(config.Config{BaseURL: "http://localhost:1"}), agent.Settings{Model: "m"}, "", &tools.Registry{})
	log := newTraceLog(t.TempDir())

	_, err := tracedAgent{Agent: a, log: log}.Compact(context.Background(), "the plan")

	records := readTrace(t, log.path)
	if err == nil || len(records) != 1 || records[0]["type"] != "compact" || records[0]["text"] != "the plan" || records[0]["error"] != err.Error() || records[0]["duration_ms"] == nil {
		t.Errorf("err = %v, records = %v", err, records)
	}
}

// durations lists each record's type with its duration_ms, "-" for none.
func durations(records []map[string]any) []string {
	var out []string
	for _, r := range records {
		d := "-"
		if v, ok := r["duration_ms"]; ok {
			d = fmt.Sprint(v)
		}
		out = append(out, fmt.Sprintf("%v %s", r["type"], d))
	}
	return out
}

func TestTheLogSaysHowLongThingsTookAndWhatTheUserAnswered(t *testing.T) {
	log := newTraceLog(t.TempDir())
	var now time.Time
	log.now = func() time.Time { return now }
	at := func(ms int, e agent.Event) {
		now = time.UnixMilli(int64(ms))
		log.event(e)
	}

	now = time.UnixMilli(0)
	log.begin(traceRecord{Type: "prompt"})
	at(10, agent.ToolStarted{CallID: "read"})
	at(10, agent.ToolFinished{CallID: "read"})
	at(20, agent.ToolStarted{CallID: "write"})
	at(21, agent.ApprovalRequested{CallID: "write"})
	at(5021, agent.ApprovalAnswered{CallID: "write", Decision: agent.AllowSession})
	at(5051, agent.ToolFinished{CallID: "write"})
	at(5060, agent.ToolStarted{CallID: "never"})
	at(5061, agent.ApprovalRequested{CallID: "never"})
	at(9000, agent.ToolFinished{CallID: "never", Outcome: agent.CallCancelled})
	at(9001, agent.Error{Err: context.Canceled})

	records := readTrace(t, log.path)
	want := []string{
		"prompt -", "tool_started -", "tool_finished 0",
		// The time of a call does not include the wait for the answer, and a call that never ran has none.
		"tool_started -", "approval_requested -", "approval_answered 5000", "tool_finished 30",
		"tool_started -", "approval_requested -", "tool_finished -", "error 9001",
	}
	if got := durations(records); !slices.Equal(got, want) {
		t.Errorf("records = %q, want %q", got, want)
	}
	if got := records[5]; got["decision"] != "allow_session" || got["call"] != "write" {
		t.Errorf("answer record = %v", got)
	}
}

func TestEveryAnswerHasAWord(t *testing.T) {
	log := newTraceLog(t.TempDir())

	for _, d := range []agent.Decision{agent.Deny, agent.Allow, agent.AllowSession} {
		log.event(agent.ApprovalAnswered{Decision: d})
	}

	var got []string
	for _, r := range readTrace(t, log.path) {
		got = append(got, fmt.Sprint(r["decision"]))
	}
	if want := []string{"deny", "allow", "allow_session"}; !slices.Equal(got, want) {
		t.Errorf("decisions = %q", got)
	}
}
