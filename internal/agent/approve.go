package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/openai/openai-go/v3/responses"

	"github.com/qsrahman/chiron/internal/tools"
)

// deniedOutput is what the model reads when the user refuses a call. The system prompt tells it not to repeat a
// denied call, and the two go together.
const deniedOutput = "error: the user denied this call; do not retry it or work around it"

// grant is what "allow for session" remembers: a tool, and the key its prompt gave (empty for the whole tool).
type grant struct{ tool, key string }

// approve decides whether a call to a tool that is not read-only may run, asking the user unless a grant or
// Settings.AutoApprove already answers. It returns the context's error if the turn is cancelled while waiting.
func (a *Agent) approve(ctx context.Context, tool tools.Tool, call responses.ResponseFunctionToolCall, events chan<- Event) (Decision, error) {
	p := promptFor(tool, call)
	g := grant{call.Name, p.GrantKey}
	if a.settings.AutoApprove || a.trusts(tool) || a.grants[g] || a.requestedByUser(tool, call.Arguments) {
		return Allow, nil
	}

	reply := make(chan Decision, 1)
	events <- ApprovalRequested{CallID: call.CallID, Tool: call.Name, Summary: p.Summary, Details: p.Details, GrantKey: p.GrantKey, Source: p.Source, Diff: p.Diff, Reply: reply}
	select {
	case d := <-reply:
		if d == AllowSession {
			a.grants[g] = true
		}
		events <- ApprovalAnswered{CallID: call.CallID, Decision: d}
		return d, nil
	case <-ctx.Done():
		return Deny, ctx.Err()
	}
}

// requestedByUser reports that the user's own words ask for this call. Their words are the prompt of this turn and
// the user messages of the history; a summary, which may repeat what a page said, is not among them.
func (a *Agent) requestedByUser(tool tools.Tool, arguments string) bool {
	t, ok := tool.(tools.RequestedByUser)
	if !ok {
		return false
	}
	messages := []string{a.history.lastPrompt}
	for _, it := range a.history.items {
		if it.kind != kindUser {
			continue
		}
		if f, ok := parse(it); ok {
			messages = append(messages, messageText(f.Content))
		}
	}
	if a.foreign != "" {
		for i, m := range messages {
			messages[i] = strings.ReplaceAll(m, a.foreign, " ")
		}
	}
	return t.RequestedByUser(arguments, messages)
}

// NotTheUsersWords says that text, which a message to come will hold, is data the user passed on, such as what was
// piped in, and not their words: an address in it is not one they asked for. A saved session does not keep this, so it
// is only for a run that is not saved.
func (a *Agent) NotTheUsersWords(text string) { a.foreign = text }

// trusts reports that calls to the tool never ask: it says so itself (Trusted), or the settings name it.
func (a *Agent) trusts(tool tools.Tool) bool {
	return isTrusted(tool) || slices.Contains(a.settings.AutoApproveTools, tool.Name())
}

func isTrusted(tool tools.Tool) bool {
	t, ok := tool.(tools.Trusted)
	return ok && t.Trusted()
}

// promptFor asks the tool to describe the call, or shows the arguments as they are.
func promptFor(tool tools.Tool, call responses.ResponseFunctionToolCall) tools.Prompt {
	if d, ok := tool.(tools.Describer); ok {
		return d.Describe(call.Arguments)
	}
	return tools.Prompt{Summary: "Call " + call.Name, Details: tools.FormatArguments(call.Arguments)}
}

// ToolList says how each tool is treated: which run without asking, which the user allowed, which ask first.
type ToolList struct {
	Free    []string // read-only tools, and tools the configuration allows
	Allowed []string // allowed for the session: the tool, or "tool: key"
	Ask     []string // tools whose calls ask, unless allowed by key
}

// ToolList describes the tools for /tools.
func (a *Agent) ToolList() ToolList {
	var l ToolList
	for _, name := range a.tools.Names() {
		tool, _ := a.tools.Get(name)
		switch {
		case tool.ReadOnly() || a.trusts(tool):
			l.Free = append(l.Free, name)
		case !a.grants[grant{name, ""}]:
			l.Ask = append(l.Ask, name)
		}
	}
	for g := range a.grants {
		if g.key == "" {
			l.Allowed = append(l.Allowed, g.tool)
		} else {
			// A command of several lines is listed on one.
			l.Allowed = append(l.Allowed, fmt.Sprintf("%s: %s", g.tool, strings.ReplaceAll(g.key, "\n", `\n`)))
		}
	}
	slices.SortFunc(l.Allowed, strings.Compare)
	return l
}
