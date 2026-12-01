package agent

import (
	"encoding/json"
	"slices"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
)

// interruptedOutput answers a call the user interrupted: it did not finish, or did not run. The model
// reads it, so it must say that the call may have done part of its work.
const interruptedOutput = "The user interrupted this call: it did not finish, or did not run."

// lostOutput answers a call in what is saved while a turn runs. The model only reads it after a resume, when chiron
// ended before the result was saved.
const lostOutput = "chiron ended before the result of this call was saved: it may have run, in part or in full, or not at all."

// item is one entry of the conversation: the input item sent to the API and what kind it is. The kind is
// kept next to it because an item replayed from raw JSON (so unknown fields survive) cannot be asked.
type item struct {
	kind   string // "user", "assistant", or the API's own type: "reasoning", "function_call", "message", ...
	callID string // for "function_call" and "function_call_output"
	param  responses.ResponseInputItemUnionParam
}

const (
	kindUser       = "user"
	kindReasoning  = "reasoning"
	kindAssistant  = "assistant"
	kindCall       = "function_call"
	kindCallOutput = "function_call_output"
)

func userItem(text string) item {
	return item{kind: kindUser, param: responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleUser)}
}

func assistantItem(text string) item {
	return item{kind: kindAssistant, param: responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleAssistant)}
}

// outputItems turns response output items into input items for the next request. The raw JSON is
// replayed unchanged so reasoning items and fields this SDK version does not know survive.
func outputItems(output []responses.ResponseOutputItemUnion) []item {
	items := make([]item, 0, len(output))
	for _, o := range output {
		it := item{kind: o.Type, param: param.Override[responses.ResponseInputItemUnionParam](json.RawMessage(o.RawJSON()))}
		if o.Type == kindCall {
			it.callID = o.AsFunctionCall().CallID
		}
		items = append(items, it)
	}
	return items
}

// callOutputItem answers one function call.
func callOutputItem(callID, output string) item {
	p := responses.ResponseInputItemParamOfFunctionCallOutput(output)
	p.OfFunctionCallOutput.CallID = openai.String(callID)
	return item{kind: kindCallOutput, callID: callID, param: p}
}

// answerOpenCalls adds the output for every function call that has none, so the history stays valid (the API
// rejects a call without an output) whatever stopped the turn.
func answerOpenCalls(items []item, output string) []item {
	answered := map[string]bool{}
	for _, it := range items {
		if it.kind == kindCallOutput {
			answered[it.callID] = true
		}
	}
	for _, it := range slices.Clone(items) {
		if it.kind == kindCall && !answered[it.callID] {
			items = append(items, callOutputItem(it.callID, output))
		}
	}
	return items
}

// isToolWork reports the items that only matter while a turn runs and for the turn after it.
func isToolWork(kind string) bool {
	return kind == kindReasoning || kind == kindCall || kind == kindCallOutput
}

// history is the conversation as the next request starts from it. It changes in four places only: save, undo
// (which rewind uses), reset and compact; a turn in progress works on a copy.
type history struct {
	items    []item
	summary  string // notes standing for the turns compact replaced; sent first in every request, never an item
	replaced int    // how many turns the summary stands for

	lastPrompt string // the prompt most recently begun, for rewind
	lastSaved  bool   // whether that prompt's turn is in items
}

// begin returns the items of a new turn: the history and the user's message. The history is not changed; only
// the prompt is remembered (as not saved yet).
func (h *history) begin(prompt string) []item {
	h.lastPrompt, h.lastSaved = prompt, false
	return append(slices.Clone(h.items), userItem(prompt))
}

// undo drops the last turn: the last user message and everything after it. It reports whether there was one.
func (h *history) undo() bool {
	for i := len(h.items) - 1; i >= 0; i-- {
		if h.items[i].kind == kindUser {
			h.items = h.items[:i]
			h.lastSaved = false
			return true
		}
	}
	return false
}

// reset forgets the whole conversation, the summary too.
func (h *history) reset() {
	h.items, h.summary, h.replaced, h.lastSaved = nil, "", 0, false
}

// rewind gets ready to send the last prompt again: its turn is dropped if it was saved (a failed turn was not).
// It returns that prompt, or false if there has not been one.
func (h *history) rewind() (string, bool) {
	if h.lastSaved {
		h.undo()
	}
	return h.lastPrompt, h.lastPrompt != ""
}

// save makes a finished turn the new history. The newest turn keeps everything, so a follow-up can refer to
// what its tools found; every earlier turn loses its tool work (see dropEarlierWork). It returns the estimated size of
// what it dropped, which the last request still carried.
func (h *history) save(turn []item) (dropped int) {
	h.items, dropped = dropEarlierWork(turn)
	h.lastSaved = true
	return dropped
}

// dropEarlierWork leaves only the messages in every turn before the newest, because the final reply says what the
// calls found and the reasoning, calls and outputs are the bulk of the history. Calls and outputs are dropped
// together, so no call is left without its output. It returns a new slice and the estimated size of what it dropped.
func dropEarlierWork(turns []item) (kept []item, dropped int) {
	newest := 0
	for i, it := range turns {
		if it.kind == kindUser {
			newest = i
		}
	}
	kept = make([]item, 0, len(turns))
	for _, it := range turns[:newest] {
		if isToolWork(it.kind) {
			dropped += it.tokens()
			continue
		}
		kept = append(kept, it)
	}
	return append(kept, turns[newest:]...), dropped
}

// params converts items to what the API takes.
func params(items []item) []responses.ResponseInputItemUnionParam {
	out := make([]responses.ResponseInputItemUnionParam, len(items))
	for i, it := range items {
		out[i] = it.param
	}
	return out
}
