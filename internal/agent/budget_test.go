package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"

	"github.com/qsrahman/chiron/internal/tools"
)

func TestShortenKeepsTheStartAndTheEndAndSaysHowMuchIsHidden(t *testing.T) {
	text := strings.Repeat("a", keepHead) + strings.Repeat("m", 5000) + strings.Repeat("z", keepTail)
	got := shorten(text)
	if !strings.HasPrefix(got, strings.Repeat("a", keepHead)) || !strings.HasSuffix(got, strings.Repeat("z", keepTail)) {
		t.Error("the start and the end must stay")
	}
	if !strings.Contains(got, "[... 5000 characters hidden; call the tool again if you need them ...]") {
		t.Errorf("the marker is missing or wrong: %q", got[keepHead:keepHead+100])
	}
	if short := strings.Repeat("x", shortenOver); shorten(short) != short {
		t.Error("a text that is not over the limit must stay as it is")
	}
	if got := shorten(strings.Repeat("é", 20000)); strings.Contains(got, "�") {
		t.Error("the cut split a character")
	}
}

func outputsItems(texts ...string) []item {
	var items []item
	for i, s := range texts {
		items = append(items, callOutputItem(string(rune('a'+i)), s))
	}
	return items
}

func TestDropOutputsGoesOldestFirstAndNotPastUpto(t *testing.T) {
	big := strings.Repeat("x", 12000)
	items := outputsItems(big, big, big)
	freed := dropOutputs(items, 2, 1, false)
	if freed <= 0 {
		t.Fatal("nothing was freed")
	}
	first, _ := outputText(items[0])
	second, _ := outputText(items[1])
	third, _ := outputText(items[2])
	if !strings.Contains(first, "characters hidden") || second != big || third != big {
		t.Errorf("only the oldest result should be shortened (needed 1 token): %d %d %d chars", len(first), len(second), len(third))
	}
}

func TestDropOutputsUsesPlaceholdersOnlyWhenAllowed(t *testing.T) {
	small := strings.Repeat("x", 4000) // nothing to shorten
	items := outputsItems(small, small)
	if dropOutputs(items, 2, 10_000, false) != 0 {
		t.Error("without placeholders a short result stays")
	}
	if dropOutputs(items, 2, 10_000, true) == 0 {
		t.Fatal("with placeholders results are replaced")
	}
	for i, it := range items {
		if text, _ := outputText(it); text != droppedOutput {
			t.Errorf("item %d = %.30q, want the placeholder", i, text)
		}
		if it.callID != string(rune('a'+i)) {
			t.Errorf("item %d lost its call id", i)
		}
	}
}

func bigTool(size int) tools.Tool {
	return tools.MustNew("big", "returns a lot", true, func(context.Context, nameArgs) (string, error) {
		return strings.Repeat("x", size), nil
	})
}

func TestEarlierResultsAreShortenedWhenTheNextRequestWouldPassTheBudget(t *testing.T) {
	srv := newFakeServer(t,
		sse(completedWith(functionCall("c1", "big", nameArgs{"a"}))),
		sse(completedWith(functionCall("c2", "big", nameArgs{"b"}))),
		sse(textDelta("done"), completed("done")),
	)
	a := newAgentWithTools(t, srv, bigTool(15000))
	a.settings.MaxContextTokens = 7200 // two whole results are about 7,500 tokens

	events := drain(t, a.Send(context.Background(), "go"))

	if err, ok := lastEvent(events).(Error); ok {
		t.Fatalf("the turn failed: %v", err.Err)
	}
	outs := outputsOf(t, srv.request(t, 2))
	first, _ := outs[0]["output"].(string)
	second, _ := outs[1]["output"].(string)
	if !strings.Contains(first, "characters hidden") {
		t.Error("the earlier result should have been shortened")
	}
	if strings.Contains(second, "characters hidden") {
		t.Error("the latest result is what the model reads next and must stay whole")
	}
	if !hasNotice(events, "older tool results") {
		t.Error("the user should be told")
	}
}

func hasNotice(events []Event, part string) bool {
	for _, e := range events {
		if n, ok := e.(Notice); ok && strings.Contains(n.Text, part) {
			return true
		}
	}
	return false
}

// Changing an old result makes a server read the request again from there, so it must not happen every round.
func TestAContextThatIsFullIsFreedWellBelowTheBudget(t *testing.T) {
	a := New(openai.NewClient(option.WithAPIKey("k")), testSettings("m"), "", &tools.Registry{})
	small := strings.Repeat("x", 4000) // about 1,000 tokens each
	turn := &turnState{items: outputsItems(small, small, small, small, small, small, small, small)}
	a.settings.MaxContextTokens = a.requestTokens(turn.items) - 100

	if err := a.fit(turn, len(turn.items), 0, func(string) {}); err != nil {
		t.Fatal(err)
	}

	if used, most := a.requestTokens(turn.items), a.settings.MaxContextTokens*3/4; used > most {
		t.Errorf("the next request is about %d tokens, want at most %d", used, most)
	}
	if last, _ := outputText(turn.items[7]); last != small {
		t.Error("more was dropped than needed: the newest result must stay")
	}
}

// The newest saved turn keeps its calls, which saving the next turn drops anyway. A long one must not make that next
// turn fail for want of room.
func TestAFullContextForgetsTheToolWorkOfEarlierTurnsFirst(t *testing.T) {
	srv := newFakeServer(t,
		sse(completedWith(functionCall("c1", "big", nameArgs{strings.Repeat("a", 20000)}))),
		sse(textDelta("first done"), completed("first done")),
		sse(completedWith(functionCall("c2", "big", nameArgs{strings.Repeat("b", 16000)}))),
		sse(textDelta("second done"), completed("second done")),
	)
	a := newAgentWithTools(t, srv, bigTool(4000))
	a.settings.MaxContextTokens = 8000 // either turn alone fits, both with their calls do not
	drain(t, a.Send(context.Background(), "first"))

	events := drain(t, a.Send(context.Background(), "second"))

	if err, ok := lastEvent(events).(Error); ok {
		t.Fatalf("the second turn failed: %v", err.Err)
	}
	outs := outputsOf(t, srv.request(t, 3))
	if len(outs) != 1 || outs[0]["call_id"] != "c2" {
		t.Fatalf("outputs sent = %v, want only that of c2", outs)
	}
	if out, _ := outs[0]["output"].(string); out != strings.Repeat("x", 4000) {
		t.Errorf("the result of this turn is what the model reads next and must stay whole, got %.40q", out)
	}
	if !hasNotice(events, "earlier turns") {
		t.Error("the user should be told")
	}
	if got := kinds(a.history.items); got != "user,assistant,user,function_call,function_call_output,assistant" {
		t.Errorf("history = %s", got)
	}
}

func TestForgettingEarlierToolWorkKeepsTheNewestResultsOfThisTurnProtected(t *testing.T) {
	a := New(openai.NewClient(option.WithAPIKey("k")), testSettings("m"), "", &tools.Registry{})
	call := func(id string, size int) item {
		return item{kind: kindCall, callID: id, param: responses.ResponseInputItemParamOfFunctionCall(strings.Repeat("a", size), id, "big")}
	}
	text := strings.Repeat("x", 4000) // about 1,000 tokens
	items := []item{
		userItem("first"), call("old", 16000), callOutputItem("old", "ok"), assistantItem("done"),
		userItem("second"), call("c1", 10), callOutputItem("c1", text),
		call("c2", 10), callOutputItem("c2", text),
	}
	turn := &turnState{items: items}
	sent := 7                          // the last response answered everything up to the output of c1
	a.settings.MaxContextTokens = 1300 // without the output of c1 under it, but still over three quarters

	if err := a.fit(turn, sent, 0, func(string) {}); err != nil {
		t.Fatal(err)
	}

	if got := kinds(turn.items); got != "user,assistant,user,function_call,function_call_output,function_call,function_call_output" {
		t.Fatalf("items = %s", got)
	}
	if out, _ := outputText(turn.items[6]); out != text {
		t.Errorf("the newest result = %.40q, want it whole", out)
	}
	if turn.forgotten < 4000 {
		t.Errorf("forgotten = %d tokens, want the size of the earlier calls and outputs", turn.forgotten)
	}
}

// argumentsOf are the arguments of the call items, in order, as they would be sent.
func argumentsOf(items []item) []string {
	var out []string
	for _, it := range items {
		if f, ok := parse(it); ok && it.kind == kindCall {
			out = append(out, f.Arguments)
		}
	}
	return out
}

func callWith(id, name, arguments string) item {
	return item{kind: kindCall, callID: id, param: responses.ResponseInputItemParamOfFunctionCall(arguments, id, name)}
}

func TestDropArgumentsLeavesOutLongValuesOldestFirst(t *testing.T) {
	long := strings.Repeat("x", 4000)
	write := `{"path":"a.go","content":"` + long + `"}`
	shorter := `{"omitted_to_fit_context":"content (4000 characters)","path":"a.go"}`
	// An item replayed from a server, with a field this program does not know.
	raw := `{"type":"function_call","call_id":"a","name":"write_file","arguments":` + strconv.Quote(write) + `,"extra":{"kept":true}}`
	items := []item{
		{kind: kindCall, callID: "a", param: param.Override[responses.ResponseInputItemUnionParam](json.RawMessage(raw))},
		callWith("b", "write_file", write),
		callWith("c", "write_file", write),
	}

	freed := dropArguments(items, 2, 1)

	if freed < 900 {
		t.Errorf("freed %d tokens, want about 1,000", freed)
	}
	got := argumentsOf(items)
	if got[0] != shorter {
		t.Errorf("arguments = %.100s, want %s", got[0], shorter)
	}
	if got[1] != write || got[2] != write {
		t.Error("only the oldest call was needed")
	}
	sent, _ := json.Marshal(items[0].param)
	if !strings.Contains(string(sent), `"extra":{"kept":true}`) || !strings.Contains(string(sent), `"call_id":"a"`) {
		t.Errorf("the rest of the item changed: %.300s", sent)
	}

	dropArguments(items, 2, 1_000_000)

	got = argumentsOf(items)
	if got[0] != shorter {
		t.Errorf("a second pass changed what was left: %.100s", got[0])
	}
	if got[1] != shorter || got[2] != write {
		t.Error("calls before the limit change, those past it do not")
	}
}

func TestDropArgumentsKeepsWhatIsShortAndTheTodoList(t *testing.T) {
	short := `{"path":"a.go","old_text":"one","new_text":"two"}`
	todo := `{"todos":[{"content":"` + strings.Repeat("s", 2000) + `","status":"pending"}]}`
	notJSON := strings.Repeat("{", 2000)
	items := []item{callWith("a", "edit_file", short), callWith("b", "todo", todo), callWith("c", "shell", notJSON)}

	dropArguments(items, 3, 1_000_000)

	got := argumentsOf(items)
	if got[0] != short || got[1] != todo {
		t.Errorf("arguments = %.80q and %.80q, want them unchanged", got[0], got[1])
	}
	if want := `{"omitted_to_fit_context":"arguments (2000 characters)"}`; got[2] != want {
		t.Errorf("arguments = %.80q, want %s", got[2], want)
	}
}

func TestLongArgumentsOfEarlierRoundsMakeRoomInALongTurn(t *testing.T) {
	long := strings.Repeat("a", 12000) // about 3,000 tokens
	srv := newFakeServer(t,
		sse(completedWith(functionCall("c1", "big", nameArgs{long}))),
		sse(completedWith(functionCall("c2", "big", nameArgs{long}))),
		sse(textDelta("done"), completed("done")),
	)
	a := newAgentWithTools(t, srv, bigTool(10))
	a.settings.MaxContextTokens = 4000 // one such call fits, two do not, and one is over three quarters of it

	events := drain(t, a.Send(context.Background(), "go"))

	if err, ok := lastEvent(events).(Error); ok {
		t.Fatalf("the turn failed: %v", err.Err)
	}
	sent, _ := json.Marshal(srv.request(t, 2)["input"])
	if !strings.Contains(string(sent), "omitted_to_fit_context") {
		t.Error("the arguments of the earlier call should have been left out")
	}
	got := argumentsOf(a.history.items)
	if len(got) != 2 || strings.Contains(got[0], long) || !strings.Contains(got[1], long) {
		t.Errorf("want only the newest call whole, got %d calls", len(got))
	}
	if !hasNotice(events, "arguments of older tool calls") {
		t.Error("the user should be told")
	}
}

func TestATurnThatCannotFitIsKeptWithoutItsLongArguments(t *testing.T) {
	srv := newFakeServer(t, callsThenAnswer(functionCall("c1", "big", nameArgs{strings.Repeat("a", 12000)}))...)
	a := newAgentWithTools(t, srv, bigTool(10))
	a.settings.MaxContextTokens = 600

	drain(t, a.Send(context.Background(), "go"))

	got := argumentsOf(a.history.items)
	if len(got) != 1 || !strings.Contains(got[0], omittedArgument) {
		t.Errorf("the kept call still carries its arguments: %d calls", len(got))
	}
}

func TestNothingIsShortenedUnderTheBudget(t *testing.T) {
	srv := newFakeServer(t, callsThenAnswer(functionCall("c1", "big", nameArgs{"a"}))...)
	a := newAgentWithTools(t, srv, bigTool(15000))

	drain(t, a.Send(context.Background(), "go"))

	if out, _ := outputsOf(t, srv.request(t, 1))[0]["output"].(string); strings.Contains(out, "hidden") {
		t.Error("a result under the budget was shortened")
	}
}

func TestATurnThatCannotFitIsKeptWithItsResultsDropped(t *testing.T) {
	srv := newFakeServer(t, callsThenAnswer(functionCall("c1", "big", nameArgs{"a"}))...)
	a := newAgentWithTools(t, srv, bigTool(15000))
	a.settings.MaxContextTokens = 600

	events := drain(t, a.Send(context.Background(), "go"))

	err := lastError(t, events)
	if !strings.Contains(err.Error(), "context budget") || !strings.Contains(err.Error(), "max_context_tokens") {
		t.Errorf("error = %v", err)
	}
	if srv.requestCount() != 1 {
		t.Errorf("the model was asked %d times, want 1", srv.requestCount())
	}
	if got := kinds(a.history.items); got != "user,function_call,function_call_output,assistant" {
		t.Errorf("history = %s", got)
	}
	if out, _ := outputText(a.history.items[2]); out != droppedOutput {
		t.Errorf("the kept result is %.40q, want the placeholder", out)
	}
	if !strings.Contains(lastNote(a), "its results passed the context budget") {
		t.Errorf("note = %q", lastNote(a))
	}
}

func TestARefusalAsTooLongShortensEarlierResultsAndTriesAgain(t *testing.T) {
	srv := newScriptedServer(t,
		reply{body: sse(completedWith(functionCall("c1", "big", nameArgs{"a"})))},
		apiError(400, "context_length_exceeded", "too long"),
		reply{body: sse(textDelta("done"), completed("done"))},
	)
	a := newAgentWithTools(t, srv, bigTool(20000))

	events := drain(t, a.Send(context.Background(), "go"))

	if _, ok := lastEvent(events).(Done); !ok {
		t.Fatalf("last event = %#v", lastEvent(events))
	}
	if out, _ := outputsOf(t, srv.request(t, 2))[0]["output"].(string); !strings.Contains(out, "characters hidden") {
		t.Error("the second try should carry a shorter result")
	}
	if got := retries(events); len(got) != 1 || !strings.Contains(got[0].Reason, "too long for the model") {
		t.Errorf("the user should be told: %+v", got)
	}
}

func TestARefusalIsRetriedOnlyOnce(t *testing.T) {
	srv := newScriptedServer(t,
		reply{body: sse(completedWith(functionCall("c1", "big", nameArgs{"a"})))},
		apiError(400, "context_length_exceeded", "too long"),
	)
	a := newAgentWithTools(t, srv, bigTool(20000))

	events := drain(t, a.Send(context.Background(), "go"))

	lastError(t, events)
	if srv.requestCount() != 3 {
		t.Errorf("requests = %d, want 3 (the first round, the refused one, one more)", srv.requestCount())
	}
}

func TestTheServersCountCorrectsTheEstimate(t *testing.T) {
	// The estimate says a few hundred tokens; the server counted the first request as far larger.
	counted := terminal("response.completed", "completed", `,"usage":{"input_tokens":5000,"output_tokens":10,"total_tokens":5010}`,
		functionCall("c1", "big", nameArgs{"a"}))
	srv := newFakeServer(t, sse(counted), sse(textDelta("done"), completed("done")))
	a := newAgentWithTools(t, srv, bigTool(9000)) // about 2,250 tokens
	a.settings.MaxContextTokens = 7000

	events := drain(t, a.Send(context.Background(), "go"))

	if out, _ := outputsOf(t, srv.request(t, 1))[0]["output"].(string); !strings.Contains(out, "characters hidden") {
		t.Error("5,000 counted plus the result passes 7,000: the result should have been shortened")
	}
	if !hasNotice(events, "this round's tool results shortened") {
		t.Error("the user should be told")
	}
}

// afterALargeTurn is an agent whose newest saved turn carries a long call, followed by the given replies to the next
// prompts.
func afterALargeTurn(t *testing.T, before []reply, then ...reply) (*Agent, *fakeServer) {
	t.Helper()
	large := []reply{
		{body: sse(completedWith(functionCall("c1", "big", nameArgs{strings.Repeat("a", 40000)})))},
		{body: sse(textDelta("first done"), completed("first done"))},
	}
	srv := newScriptedServer(t, slices.Concat(before, large, then)...)
	a := newAgentWithTools(t, srv, bigTool(10))
	for range len(before) + 1 {
		if err := lastErrorOrNil(drain(t, a.Send(context.Background(), "earlier"))); err != nil {
			t.Fatal(err)
		}
	}
	return a, srv
}

func sentJSON(t *testing.T, srv *fakeServer, n int) string {
	t.Helper()
	data, err := json.Marshal(srv.request(t, n)["input"])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// One saved turn cannot be summarized, so without this every later prompt would be refused, until /undo or /reset.
func TestARefusalAfterALargeTurnDropsItsToolWork(t *testing.T) {
	over := apiError(400, "context_length_exceeded", "too long")
	a, srv := afterALargeTurn(t, nil, over, reply{body: sse(textDelta("ok"), completed("ok"))})

	events := drain(t, a.Send(context.Background(), "second"))

	if _, ok := lastEvent(events).(Done); !ok {
		t.Fatalf("last event = %#v", lastEvent(events))
	}
	if got := sentJSON(t, srv, 3); strings.Contains(got, "function_call") || !strings.Contains(got, "first done") || !strings.Contains(got, "second") {
		t.Errorf("the second try should hold the messages and no tool work: %.300s", got)
	}
	if srv.requestCount() != 4 {
		t.Errorf("requests = %d, want 4: nothing could be summarized, so none asked for it", srv.requestCount())
	}
	if !hasNotice(events, "earlier turns dropped") || hasNotice(events, "Summarizing") {
		t.Errorf("notices = %q", notices(events))
	}
	if got := kinds(a.history.items); got != "user,assistant,user,assistant" {
		t.Errorf("history = %s", got)
	}
}

// A summary keeps the newest turn whole, so it alone does not make room when that turn is the large one.
func TestARefusalSummarizesAndDropsTheToolWorkOfTheNewestTurn(t *testing.T) {
	long := strings.Repeat("words ", 2000)
	over := apiError(400, "context_length_exceeded", "too long")
	older := []reply{{body: sse(textDelta(long), completed(long))}}
	a, srv := afterALargeTurn(t, older, over, summaryReply(goodSummary), reply{body: sse(textDelta("ok"), completed("ok"))})
	a.settings.MaxContextTokens = 2000 // so that the summary keeps only the newest turn

	events := drain(t, a.Send(context.Background(), "third"))

	if _, ok := lastEvent(events).(Done); !ok {
		t.Fatalf("last event = %#v", lastEvent(events))
	}
	got := sentJSON(t, srv, 5)
	if strings.Contains(got, "function_call") || !strings.Contains(got, "conversation_summary") {
		t.Errorf("the second try should hold the summary and no tool work: %.300s", got)
	}
	if !hasNotice(events, "Summarized") || !hasNotice(events, "earlier turns dropped") {
		t.Errorf("notices = %q", notices(events))
	}
}

func TestARefusalStillDropsToolWorkWhenTheSummaryFails(t *testing.T) {
	long := strings.Repeat("words ", 2000)
	over := apiError(400, "context_length_exceeded", "too long")
	older := []reply{{body: sse(textDelta(long), completed(long))}}
	a, srv := afterALargeTurn(t, older, over, apiError(400, "invalid_request", "no summaries here"), reply{body: sse(textDelta("ok"), completed("ok"))})
	a.settings.MaxContextTokens = 2000

	events := drain(t, a.Send(context.Background(), "third"))

	if _, ok := lastEvent(events).(Done); !ok {
		t.Fatalf("last event = %#v", lastEvent(events))
	}
	if got := sentJSON(t, srv, 5); strings.Contains(got, "function_call") || strings.Contains(got, "conversation_summary") {
		t.Errorf("the second try = %.300s", got)
	}
}
