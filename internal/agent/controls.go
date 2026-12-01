package agent

import (
	"slices"

	"github.com/qsrahman/chiron/internal/tools"
)

// The methods below are what the slash commands use. They are called between turns, never while one runs: the
// agent is not safe for concurrent use.

// Reset forgets the whole conversation.
func (a *Agent) Reset() {
	a.history.reset()
	a.todos.Clear()
	a.conversationReplaced()
	if a.saving != nil {
		a.saving.id, a.saving.title = "", "" // the old file stays; the next conversation gets its own
	}
}

// conversationReplaced drops what only held for the conversation that was here, after a reset or a resumed session:
// what the tools saw in it, the server's count and the run of failed summaries.
func (a *Agent) conversationReplaced() {
	for _, name := range a.tools.Names() {
		tool, _ := a.tools.Get(name)
		if f, ok := tool.(tools.Forgetter); ok {
			f.Forget()
		}
	}
	a.summaryFailures = 0
	a.requestChanged()
}

// requestChanged is called when something other than a turn changes what the next request carries or who reads it.
// The server's count of the last request no longer holds.
func (a *Agent) requestChanged() { a.lastInput = 0 }

// Undo drops the last exchange and reports whether there was one.
func (a *Agent) Undo() bool {
	a.requestChanged()
	undone := a.history.undo()
	a.saveSession()
	return undone
}

// Rewind drops the last turn if it was saved and returns its prompt to send again; false if there has not been
// one. A turn that failed before any tool ran or any reply was shown was never saved, so only the prompt comes back.
func (a *Agent) Rewind() (string, bool) {
	a.requestChanged()
	prompt, ok := a.history.rewind()
	a.saveSession()
	return prompt, ok
}

// HasConversation reports whether there is a conversation in memory.
func (a *Agent) HasConversation() bool { return len(a.history.items) > 0 || a.history.summary != "" }

// SetTools replaces the tools and the instructions that describe them, when MCP servers have connected or been
// reconnected. Like the other settings it changes only between turns.
func (a *Agent) SetTools(registry *tools.Registry, instructions string) {
	a.tools, a.instructions = registry, instructions
	a.requestChanged()
}

// Settings returns the current settings.
func (a *Agent) Settings() Settings { return a.settings }

// SetModel switches the model for the next request. What the server counted belongs to the model that counted it.
func (a *Agent) SetModel(model string) {
	if model != a.settings.Model {
		// Reasoning items only make sense to the model that wrote them, as for a resumed session.
		a.history.items = slices.DeleteFunc(a.history.items, func(it item) bool { return it.kind == kindReasoning })
	}
	a.settings.Model = model
	a.requestChanged()
}

// SetReasoningEffort sets the reasoning effort for the next request; "" sends none.
func (a *Agent) SetReasoningEffort(effort string) { a.settings.ReasoningEffort = effort }
