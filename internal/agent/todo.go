package agent

import (
	"context"
	"slices"

	"github.com/openai/openai-go/v3/responses"

	"github.com/qsrahman/chiron/internal/tools"
)

// Todo is one step of the model's todo list.
type Todo = tools.TodoItem

// TodoTool is the tool the model calls to keep its todo list. It is bound to this agent's list, which lives as long
// as the agent. Get the registry with RegistryFor, which adds it.
func (a *Agent) TodoTool() tools.Tool { return tools.NewTodoTool(a.todos) }

// Todos returns the model's todo list as it is now.
func (a *Agent) Todos() []Todo { return a.todos.Items() }

// RegistryFor returns a registry of the given tools and the todo tool. With no other tool there is none, so that a
// chat without tools stays a plain chat, and the prompt that mentions the tool is used exactly when it is offered.
func (a *Agent) RegistryFor(list ...tools.Tool) (*tools.Registry, error) {
	if len(list) > 0 {
		list = slices.Concat(list, []tools.Tool{a.TodoTool()}) // a copy: the caller's slice may have room to spare
	}
	return tools.NewRegistry(list...)
}

// currentInstructions is what a request carries as instructions: the system prompt, the todo list if the conversation
// no longer holds it, and the notice to a model that repeats itself (see guard.go). Both go last, so that the text
// before them can still be cached. Between turns it is what the next turn would send.
func (a *Agent) currentInstructions() string {
	var notes string
	if a.turnTodos != nil {
		notes = *a.turnTodos
	} else {
		notes = a.todoNotes(a.history.items)
	}
	return a.instructions + notes + a.loopNote
}

// fixTodoNotes decides, as a turn begins with these items, what its instructions say of the todo list. It stays so for
// the whole turn, which keeps the calls it makes.
func (a *Agent) fixTodoNotes(items []item) {
	notes := a.todoNotes(items)
	a.turnTodos = &notes
}

// todoNotes is the todo list for the instructions of a request with these items, or "". It is left out while they hold
// a call that set the list: the model reads it there. The history keeps the tool calls of the newest turn only, and a
// summary drops more, so after that the instructions are the one place the list is sure to survive.
func (a *Agent) todoNotes(items []item) string {
	calls := map[string]bool{}
	for _, it := range items {
		switch it.kind {
		case kindCall:
			if f, ok := parse(it); ok && f.Name == tools.TodoName {
				calls[it.callID] = true
			}
		case kindCallOutput:
			// A refused call, or a result that was dropped to make room, does not hold the list.
			if text, ok := outputText(it); ok && calls[it.callID] && tools.SetTheTodos(text) {
				return ""
			}
		}
	}
	return a.todos.Notes()
}

// runCallsReportingTodos runs the calls of a round, and tells the front-end if the model changed its todo list.
func (a *Agent) runCallsReportingTodos(ctx context.Context, calls []responses.ResponseFunctionToolCall, events chan<- Event) []string {
	listed := a.todos.Revision()
	outputs := a.runCalls(ctx, calls, events)
	if a.todos.Revision() != listed {
		events <- TodoUpdated{Items: a.todos.Items()}
	}
	return outputs
}
