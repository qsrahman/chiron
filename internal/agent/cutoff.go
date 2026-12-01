package agent

import (
	"encoding/json"

	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
)

const (
	// maxCutRounds is how many replies in a row may be cut off while calling tools and be asked for again. A model
	// that cannot make its call shorter would otherwise go on for ever.
	maxCutRounds = 2

	// cutCallOutput answers a call of a reply that was cut off.
	cutCallOutput = "error: this call was not run. The reply reached the output limit, so its arguments may be " +
		"incomplete. Make the call again with all of its arguments; if they are long, do the work in several smaller calls."
)

// hitOutputLimit reports that the response stops where it does because it reached the most tokens a reply may have,
// so that what it was writing last may be cut short.
func hitOutputLimit(r *responses.Response) bool {
	return r.Status == responses.ResponseStatusIncomplete && r.IncompleteDetails.Reason == "max_output_tokens"
}

// cutRound answers the calls of a cut reply without running them, so that the model can make them again. No tool ran,
// so it does not count as a round that may have had effects, and the loop guard, which such replies would look alike
// to, has no say: maxCutRounds bounds them.
func (a *Agent) cutRound(t *turnState, response *responses.Response, calls []responses.ResponseFunctionToolCall, events chan<- Event) (over bool, err error) {
	events <- Notice{Text: "The reply reached the output limit; its tool calls were not run, and the model is asked to make them again"}
	sent := len(t.items)
	t.items = append(t.items, cutItems(response.Output)...)
	t.shown.Reset() // the items hold it now
	for _, call := range calls {
		t.items = append(t.items, callOutputItem(call.CallID, cutCallOutput))
	}
	if err := a.fit(t, sent, response.Usage.InputTokens, func(s string) { events <- Notice{Text: s} }); err != nil {
		a.keepStopped(t, "its results passed the context budget")
		return true, err
	}
	return false, nil
}

// cutItems are the output items of a cut reply as they are sent back. A call goes with empty arguments, since what it
// has may not be JSON, which a server can refuse; reasoning that nothing follows is left out, which the API refuses.
func cutItems(output []responses.ResponseOutputItemUnion) []item {
	for len(output) > 0 && output[len(output)-1].Type == kindReasoning {
		output = output[:len(output)-1]
	}
	items := outputItems(output)
	for i, o := range output {
		if o.Type != kindCall {
			continue
		}
		// Changed in the raw item, so that what this version of the library does not know stays.
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(o.RawJSON()), &fields) != nil {
			continue
		}
		fields["arguments"], fields["status"] = json.RawMessage(`"{}"`), json.RawMessage(`"completed"`)
		if raw, err := json.Marshal(fields); err == nil {
			items[i].param = param.Override[responses.ResponseInputItemUnionParam](json.RawMessage(raw))
		}
	}
	return items
}
