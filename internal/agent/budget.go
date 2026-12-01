package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"

	"github.com/qsrahman/chiron/internal/tools"
)

const (
	// defaultMaxContextTokens is the budget for a whole request (instructions, tool definitions and history).
	// It sits well below the window of most models, because the estimate is rough.
	defaultMaxContextTokens = 64 * 1024

	// A tool result longer than shortenOver characters is cut to its first keepHead and last keepTail characters.
	shortenOver = 8000
	keepHead    = 4000
	keepTail    = 1000

	// droppedOutput replaces a result when shortening is not enough.
	droppedOutput = "[output dropped to fit the context]"

	// An argument of an old call longer than longArgument bytes, such as the content of a written file, may be left
	// out. Its name and size go under omittedArgument, which no tool of ours takes: a model that copies such a call is
	// refused, where a note in place of the text could end up in a file.
	longArgument    = 500
	omittedArgument = "omitted_to_fit_context"
)

// shorten keeps the start and the end of a long text, which is what the model needs to read, and says how much
// is hidden.
func shorten(text string) string {
	if utf8.RuneCountInString(text) <= shortenOver {
		return text
	}
	runes := []rune(text)
	hidden := len(runes) - keepHead - keepTail
	return string(runes[:keepHead]) +
		fmt.Sprintf("\n[... %d characters hidden; call the tool again if you need them ...]\n", hidden) +
		string(runes[len(runes)-keepTail:])
}

// outputText is the text of a function call output item.
func outputText(it item) (string, bool) {
	if it.kind != kindCallOutput || it.param.OfFunctionCallOutput == nil {
		return "", false
	}
	return it.param.OfFunctionCallOutput.Output.OfString.Value, true
}

// dropOutputs makes the results of items[:upto] smaller, oldest first, until about `needed` tokens are freed:
// first by shortening the long ones, then, if placeholders is true, by replacing results with a placeholder. It
// replaces items and never edits one, because they are shared with the history. It returns the tokens freed.
func dropOutputs(items []item, upto, needed int, placeholders bool) int {
	freed := 0
	replace := func(text func(string) string) {
		for i := 0; i < upto && freed < needed; i++ {
			old, ok := outputText(items[i])
			if !ok {
				continue
			}
			replacement := text(old)
			if replacement == old {
				continue
			}
			next := callOutputItem(items[i].callID, replacement)
			freed += items[i].tokens() - next.tokens()
			items[i] = next
		}
	}
	replace(shorten)
	if placeholders {
		replace(func(string) string { return droppedOutput })
	}
	return freed
}

// dropArguments leaves the long arguments out of the calls in items[:upto], oldest first, until about `needed` tokens
// are freed. What names the work, such as a path, stays. The todo list is left alone, because the model reads it in
// the call that set it. Like dropOutputs it replaces items, and returns the tokens freed.
func dropArguments(items []item, upto, needed int) int {
	freed := 0
	for i := 0; i < upto && freed < needed; i++ {
		if items[i].kind != kindCall {
			continue
		}
		next, ok := withoutLongArguments(items[i])
		if !ok {
			continue
		}
		freed += items[i].tokens() - next.tokens()
		items[i] = next
	}
	return freed
}

// withoutLongArguments returns the call item with its long arguments left out, and false if there is nothing to leave
// out. The raw item is changed in those arguments only, so that what this version of the library does not know stays.
func withoutLongArguments(it item) (item, bool) {
	raw, err := json.Marshal(it.param)
	if err != nil {
		return item{}, false
	}
	var call map[string]json.RawMessage
	var name, arguments string
	if json.Unmarshal(raw, &call) != nil || json.Unmarshal(call["name"], &name) != nil ||
		json.Unmarshal(call["arguments"], &arguments) != nil || name == tools.TodoName || len(arguments) <= longArgument {
		return item{}, false
	}
	var values map[string]json.RawMessage
	var omitted []string
	if json.Unmarshal([]byte(arguments), &values) != nil || values == nil {
		values = map[string]json.RawMessage{}
		omitted = []string{sizeNote("arguments", arguments)}
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if value := values[key]; len(value) > longArgument {
			text := string(value)
			_ = json.Unmarshal(value, &text) // a string is counted without its quotes and escapes
			omitted = append(omitted, sizeNote(key, text))
			delete(values, key)
		}
	}
	if len(omitted) == 0 {
		return item{}, false
	}
	values[omittedArgument], err = json.Marshal(strings.Join(omitted, ", "))
	if err != nil {
		return item{}, false
	}
	shorter, err := json.Marshal(values)
	if err != nil {
		return item{}, false
	}
	if call["arguments"], err = json.Marshal(string(shorter)); err != nil {
		return item{}, false
	}
	if raw, err = json.Marshal(call); err != nil {
		return item{}, false
	}
	it.param = param.Override[responses.ResponseInputItemUnionParam](json.RawMessage(raw))
	return it, true
}

// sizeNote says which argument was left out and how long it was.
func sizeNote(name, value string) string {
	return fmt.Sprintf("%s (%d characters)", name, utf8.RuneCountInString(value))
}

// maxContext is the budget for a request.
func (a *Agent) maxContext() int { return a.settings.MaxContextTokens }

// fixedTokens is what every request carries whatever the history: the instructions and the tool definitions.
func (a *Agent) fixedTokens() int { return a.instructionTokens() + a.toolTokens() }

func (a *Agent) instructionTokens() int {
	return tools.EstimateTokens(map[string]string{"instructions": a.currentInstructions()})
}

func (a *Agent) toolTokens() int {
	if a.tools.Len() == 0 {
		return 0
	}
	return tools.EstimateTokens(a.tools.Specs())
}

// requestTokens estimates the whole request for these items, summary included.
func (a *Agent) requestTokens(items []item) int {
	n := a.fixedTokens()
	if s := a.history.summary; s != "" {
		n += tools.EstimateTokens(summaryMessage(s))
	}
	for _, it := range items {
		n += it.tokens()
	}
	return n
}

// fit makes the next request of a turn fit the budget after a round of tools. `sent` is how many items the last
// response answered, so the server's count of that request is exact for them and only what came after is
// estimated. The tool work of earlier turns goes first, since saving this turn drops it anyway. Results of earlier
// rounds go next, then the long arguments of their calls, so the work goes on; the latest ones are what the model has
// to read next. Both are cut to three quarters of the budget, not just under it: a server's prompt cache holds only
// for an unchanged start, so each cut makes it read the request again, which takes a local model minutes. It returns a
// note for the user for each step it took, and an error when even that is not enough.
func (a *Agent) fit(t *turnState, sent int, serverInput int64, notice func(string)) error {
	budget := a.maxContext()
	used := a.requestTokens(t.items)
	if serverInput > 0 {
		used = int(serverInput)
		for _, it := range t.items[sent:] {
			used += it.tokens()
		}
	}
	if used <= budget {
		return nil
	}
	if dropped, freed := a.forgetEarlierWork(t, notice); dropped > 0 {
		sent -= dropped
		used -= freed
	}
	if used <= budget {
		return nil
	}
	if freed := dropOutputs(t.items, sent, used-budget*3/4, true); freed > 0 {
		notice("Context full: older tool results shortened or dropped")
		used -= freed
	}
	if freed := dropArguments(t.items, sent, used-budget*3/4); freed > 0 {
		notice("Context full: long arguments of older tool calls left out")
		used -= freed
	}
	if used <= budget {
		return nil
	}
	if freed := dropOutputs(t.items, len(t.items), used-budget, false); freed > 0 {
		notice("Context full: this round's tool results shortened")
		used -= freed
	}
	if used <= budget {
		return nil
	}
	// The calls have run and may have had effects: keep the turn, with its results and long arguments dropped, or every
	// later request would carry them.
	dropOutputs(t.items, len(t.items), used, true)
	dropArguments(t.items, len(t.items), used)
	return fmt.Errorf("this turn grew past the context budget (about %d of %d tokens); ask for less, or raise max_context_tokens", used, budget)
}

// forgetEarlierWork drops the tool work of the turns before this one from the turn's request, and reports how many
// items went and their estimated size.
func (a *Agent) forgetEarlierWork(t *turnState, notice func(string)) (dropped, freed int) {
	kept, freed := dropEarlierWork(t.items)
	dropped = len(t.items) - len(kept)
	if dropped == 0 {
		return 0, 0
	}
	t.items, t.forgotten = kept, t.forgotten+freed
	a.fixTodoNotes(t.items)
	notice("Context full: tool calls and results of earlier turns dropped")
	return dropped, freed
}
