package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/qsrahman/chiron/internal/tools"
)

// cutOff is a response that reached the output limit while it was calling tools.
func cutOff(items ...string) string {
	return sse(terminal("response.incomplete", "incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, items...))
}

const loneReasoning = `{"type":"reasoning","id":"rs_late","summary":[],"encrypted_content":"x"}`

func agentWithRecorder(t *testing.T, srv *fakeServer) (*Agent, *recorder) {
	t.Helper()
	ran := &recorder{}
	registry, err := tools.NewRegistry(fakeTool("other", true, 0, ran))
	if err != nil {
		t.Fatal(err)
	}
	return New(srv.client(), testSettings("m"), "", registry), ran
}

// otherCall is a call to the tool of agentWithRecorder.
func otherCall(id, name string) string {
	return functionCall(id, "other", map[string]any{"name": name})
}

func requestBody(t *testing.T, srv *fakeServer, i int) string {
	t.Helper()
	data, err := json.Marshal(srv.request(t, i))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCallsCutOffByTheOutputLimitAreNotRunAndTheModelIsAskedAgain(t *testing.T) {
	// The arguments parse, and are still not to be trusted: they may have been cut short.
	srv := newFakeServer(t, cutOff(otherCall("c1", "half"), loneReasoning), sse(completedWith(otherCall("c2", "whole"))), sse(textDelta("done"), completed("done")))
	a, ran := agentWithRecorder(t, srv)

	events := drain(t, a.Send(context.Background(), "go"))

	if err := lastErrorOrNil(events); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ran.log, ", "); got != "start whole, end whole" {
		t.Errorf("the tool ran: %s", got)
	}
	notices := 0
	for _, e := range events {
		switch e := e.(type) {
		case Notice:
			if strings.Contains(e.Text, "output limit") {
				notices++
			}
		case ToolStarted:
			if e.CallID == "c1" {
				t.Error("a call that is not run was shown as started")
			}
		}
	}
	if notices != 1 {
		t.Errorf("%d notices", notices)
	}
	second := requestBody(t, srv, 1)
	for _, want := range []string{`"arguments":"{}"`, `"call_id":"c1"`, "this call was not run", `"id":"fc_c1"`} {
		if !strings.Contains(second, want) {
			t.Errorf("the second request lacks %s: %s", want, second)
		}
	}
	for _, gone := range []string{"half", "rs_late"} {
		if strings.Contains(second, gone) {
			t.Errorf("the second request should not carry %q: %s", gone, second)
		}
	}
}

func TestAModelWhoseCallsAreAlwaysCutOffIsStopped(t *testing.T) {
	cut := cutOff(otherCall("c1", "x"))
	srv := newFakeServer(t, cut, cut, cut)
	a, ran := agentWithRecorder(t, srv)

	events := drain(t, a.Send(context.Background(), "go"))

	if err := lastErrorOrNil(events); err == nil || !strings.Contains(err.Error(), "Response incomplete: max_output_tokens") {
		t.Errorf("err = %v", err)
	}
	if len(ran.log) != 0 || srv.requestCount() != maxCutRounds+1 {
		t.Errorf("ran %v after %d requests", ran.log, srv.requestCount())
	}
	// No tool ran, so there is no work to keep.
	if len(a.history.items) != 0 {
		t.Errorf("history holds %d items", len(a.history.items))
	}
}

func TestACallThatGetsThroughStartsTheCountAgain(t *testing.T) {
	cut := cutOff(otherCall("c1", "x"))
	good := sse(completedWith(otherCall("c2", "y")))
	srv := newFakeServer(t, cut, cut, good, cut, cut, sse(textDelta("done"), completed("done")))
	a, _ := agentWithRecorder(t, srv)

	if err := lastErrorOrNil(drain(t, a.Send(context.Background(), "go"))); err != nil {
		t.Fatal(err)
	}
}

func TestAResponseCutOffForAnotherReasonStillEndsTheTurn(t *testing.T) {
	srv := newFakeServer(t, sse(terminal("response.incomplete", "incomplete", `,"incomplete_details":{"reason":"content_filter"}`,
		otherCall("c1", "x"))))
	a, ran := agentWithRecorder(t, srv)

	events := drain(t, a.Send(context.Background(), "go"))

	if err := lastErrorOrNil(events); err == nil || !strings.Contains(err.Error(), "content_filter") {
		t.Errorf("err = %v", err)
	}
	if len(ran.log) != 0 || srv.requestCount() != 1 {
		t.Errorf("ran %v after %d requests", ran.log, srv.requestCount())
	}
}
