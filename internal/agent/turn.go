package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/openai/openai-go/v3/responses"

	"github.com/qsrahman/chiron/internal/tools"
)

// turnState is the turn that is running: what it has sent and done so far.
type turnState struct {
	prompt  string // what the user asked, to begin the turn again after a summary
	items   []item
	rounds  int  // rounds that got a response and ran its tools
	emptied bool // a response had nothing in it, and we asked again
	refused bool // the server refused a request as too long, and we shortened it once
	cut     int  // replies in a row that the output limit cut off while they called tools
	guard   loopGuard
	// shown is the text the user has seen of the reply being received, until the items hold it.
	shown strings.Builder
	// forgotten is the estimated size of the earlier turns' tool work that this turn dropped to fit the budget, since the
	// last response; the server's count of that request still includes it.
	forgotten int
}

// run executes a turn: ask the model, run the tool calls it makes, and repeat until it answers without calling
// a tool. What stays true:
//
//   - Every function call has its output before anything is sent or saved.
//   - The history changes only through history.save. A turn is saved whole, with its reply or with a closing
//     note, or not at all: once a round has run its tools (which may have had effects) or the user has seen text of
//     a reply, a cancel, a failure, a stop by a guard keeps the turn with that text and a note, so the model knows
//     what was done and said. A failure before either saves nothing, since there is nothing to keep and a prompt
//     with no reply would leave two user messages in a row.
//   - The calls of a reply that the output limit cut off are never run: arguments that were cut short can still
//     parse. The model is asked to make them again (see cutoff.go).
//   - The instructions do not change within a turn, but for the notice to a model that repeats itself: a change makes
//     a server read the whole conversation again instead of using its prompt cache.
//
// run holds what belongs to the turn as a whole: the budget check, the summary before it, the protection against a
// panic and the notice to a model that repeats itself, which only lives as long as the turn. A round is round.
func (a *Agent) run(ctx context.Context, text string, events chan<- Event) (err error) {
	// A panic outside the tools (they have their own protection) must not end the program either. History changes only
	// through save, so the turn is kept as for any failure: with a note if tools ran, and not at all if none did.
	var t *turnState
	defer func() {
		if r := recover(); r != nil {
			if t != nil {
				a.keepStopped(t, "an internal error")
			}
			err = fmt.Errorf("internal error: %v", r)
		}
	}()
	if budget, fixed := a.maxContext(), a.fixedTokens(); budget <= fixed {
		return fmt.Errorf("max_context_tokens (%d) is not more than the instructions and tool definitions alone (about %d tokens): raise it", budget, fixed)
	}
	a.compactIfDue(ctx, text, func(s string) { events <- Notice{Text: s} })
	t = &turnState{prompt: text, items: a.history.begin(text), guard: loopGuard{warnAt: a.loopWarnAt}}
	a.loopNote = ""
	a.fixTodoNotes(t.items)
	defer func() { a.loopNote, a.turnTodos = "", nil }()

	// A turn has no cap on its model calls. A model stuck on one step is told, then stopped, by the loop guard; the
	// context budget bounds the size of every request, and the user can cancel.
	for {
		if over, err := a.round(ctx, t, events); over {
			return err
		}
	}
}

// round asks the model once and runs the tool calls it makes. It reports whether the turn is over, and how: a nil
// error is a finished turn. When it is not over, another round follows.
func (a *Agent) round(ctx context.Context, t *turnState, events chan<- Event) (over bool, err error) {
	response, err := a.respond(ctx, t.items, &t.shown, events)
	if err != nil {
		if isContextOverflow(err) && !t.refused {
			t.refused = true
			if a.shrink(ctx, t, t.prompt, events) {
				return false, nil
			}
		}
		a.keepStopped(t, reasonOf(err))
		return true, describeError(err)
	}

	problem := responseProblem(response)
	if problem == noText && !t.emptied {
		t.emptied = true // and happens once
		events <- Retry{Reason: "The model sent an empty reply; trying again"}
		return false, nil
	}
	events <- Usage{InputTokens: response.Usage.InputTokens, OutputTokens: response.Usage.OutputTokens}
	if response.Usage.InputTokens > 0 {
		a.lastInput, a.pruned = response.Usage.InputTokens, 0
		t.forgotten = 0
	}

	calls := functionCalls(response.Output)
	if len(calls) > 0 && hitOutputLimit(response) {
		t.cut++
	} else {
		t.cut = 0
	}
	askAgain := t.cut > 0 && t.cut <= maxCutRounds
	if len(calls) == 0 || problem != "" && !askAgain {
		return true, a.finish(t, response, problem)
	}
	if askAgain {
		return a.cutRound(t, response, calls, events)
	}

	t.rounds++
	sent := len(t.items) // what the response answered
	t.items = append(t.items, outputItems(response.Output)...)
	t.shown.Reset() // the items hold it now
	a.checkpoint(t, events)
	outputs := a.runCallsReportingTodos(ctx, calls, events)
	for i, call := range calls {
		t.items = append(t.items, callOutputItem(call.CallID, outputs[i]))
	}
	a.checkpoint(t, events)
	if err := ctx.Err(); err != nil {
		a.keepStopped(t, reasonOf(err))
		return true, err // cancelled while tools ran; the model is not asked again
	}

	if err := a.fit(t, sent, response.Usage.InputTokens, func(s string) { events <- Notice{Text: s} }); err != nil {
		a.keepStopped(t, "its results passed the context budget")
		return true, err
	}

	verdict := t.guard.observe(calls, outputs)
	if verdict.stop != "" {
		a.keepStopped(t, verdict.stop)
		return true, errors.New(verdict.stop)
	}
	a.loopNote = verdict.note
	if verdict.notice != "" {
		events <- Notice{Text: verdict.notice}
	}
	return false, nil
}

// finish ends a turn on a response that calls no tool, or has a problem. A reply is kept if it is complete, or
// was cut off after text the user has already seen.
func (a *Agent) finish(t *turnState, response *responses.Response, problem string) error {
	text := response.OutputText()
	cutOff := response.Status == responses.ResponseStatusIncomplete
	switch {
	case text != "" && (problem == "" || cutOff):
		a.pruned = t.forgotten + a.history.save(append(t.items, assistantItem(text)))
	case problem != "":
		reason := problem
		if response.Status == responses.ResponseStatusFailed {
			reason = "the server reported an error" // the problem repeats what the server wrote
		}
		a.keepStopped(t, reason)
	}
	if problem != "" {
		return errors.New(problem)
	}
	return nil
}

// keepStopped saves a turn that ended without a complete answer, closed with a note, so that the model still knows
// the work already done and what it had begun to say. A turn with neither is not saved.
func (a *Agent) keepStopped(t *turnState, reason string) {
	note := fmt.Sprintf("[The reply was cut off: %s]", reason)
	if t.rounds > 0 {
		note = fmt.Sprintf("[Stopped after %d model calls: %s]", t.rounds, reason)
	}
	if shown := strings.TrimSpace(t.shown.String()); shown != "" {
		note = shown + "\n\n" + note
	} else if t.rounds == 0 {
		return
	}
	items := answerOpenCalls(t.items, interruptedOutput)
	// Added to, not set: with no response in this turn, the server's count is still the one from before it.
	a.pruned += t.forgotten + a.history.save(append(items, assistantItem(note)))
}

// checkpoint saves the turn as it stands, closed as it has to be if the program ends now, so that the record of what
// its calls did does not end with it. The history is not changed: the turn goes on, and is saved again when it ends. A
// save that fails is not reported here, since that last one writes everything and reports.
func (a *Agent) checkpoint(t *turnState, events chan<- Event) {
	if a.saving == nil {
		return
	}
	items := answerOpenCalls(slices.Clone(t.items), lostOutput)
	note := assistantItem(fmt.Sprintf("[Stopped after %d model calls: chiron ended before the turn did]", t.rounds))
	kept, _ := dropEarlierWork(append(items, note))
	// The note of a fork is told now: the last save finds nothing to say about it.
	if fork, _ := a.write(kept); fork != "" {
		events <- Notice{Text: fork}
	}
}

// shrink makes the turn's request shorter after the server refused it as too long, and reports whether it did, so
// the same request can be sent again. Before the first round that means summarising, whatever auto_compact says, and
// dropping the tool work of earlier turns: a summary keeps the newest saved turn whole, and if that one is too large,
// every later prompt would be refused. Later in the turn it means shortening the results of the rounds before.
func (a *Agent) shrink(ctx context.Context, t *turnState, prompt string, events chan<- Event) bool {
	if t.rounds == 0 {
		summarized := false
		if a.planCut() > 0 {
			events <- Notice{Text: "Summarizing earlier messages…"}
			if c, err := a.compact(ctx, ""); err == nil {
				events <- Notice{Text: c.String()}
				summarized = true
			}
		}
		t.items = a.history.begin(prompt)
		a.fixTodoNotes(t.items) // the summary may have taken the calls that held the list
		dropped, _ := a.forgetEarlierWork(t, func(s string) { events <- Notice{Text: s} })
		if !summarized && dropped == 0 {
			return false
		}
	} else {
		results := 0
		for _, it := range t.items {
			if text, ok := outputText(it); ok {
				results += tools.EstimateText(text)
			}
		}
		// Half of them: shortened first, dropped only if that is not enough.
		if dropOutputs(t.items, len(t.items), results/2+1, true) == 0 {
			return false
		}
	}
	// A Retry, so that a front-end drops any text the failed attempt streamed.
	events <- Retry{Reason: "The request was too long for the model; trying again, shorter"}
	return true
}
