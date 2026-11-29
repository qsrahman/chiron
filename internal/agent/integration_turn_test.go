//go:build integration

package agent

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qsrahman/chiron/internal/tools"
)

func echoTool() tools.Tool {
	return tools.MustNew("echo", "Returns the text it is given.", true, func(_ context.Context, a struct {
		Text string `json:"text" jsonschema:"the text to echo"`
	}) (string, error) {
		return a.Text, nil
	})
}

// TestRealAPITodoCarriedOver checks that a model keeps a list that reaches it through the instructions up to date,
// although the instructions go on showing the list as the turn began.
func TestRealAPITodoCarriedOver(t *testing.T) {
	runs := 10
	if n, err := strconv.Atoi(os.Getenv("CHIRON_EVAL_RUNS")); err == nil {
		runs = n
	}
	finished, loops := 0, 0
	for i := range runs {
		a := realAgent(t, &tools.Registry{})
		reg, err := a.RegistryFor(echoTool())
		if err != nil {
			t.Fatal(err)
		}
		a.SetTools(reg, a.instructions)
		if err := a.todos.Set([]Todo{
			{Content: "echo the word alpha", Status: tools.TodoInProgress},
			{Content: "echo the word beta", Status: tools.TodoPending},
			{Content: "echo the word gamma", Status: tools.TodoPending},
		}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		var calls []string
		for e := range a.Send(ctx, "Carry on with your todo list until every step is done.") {
			switch e := e.(type) {
			case ToolStarted:
				calls = append(calls, e.Name)
			case Notice:
				if strings.Contains(e.Text, "same tool call") {
					loops++
				}
			case Error:
				t.Logf("turn failed: %v", e.Err)
			}
		}
		cancel()
		done := !tools.TodosOpen(a.Todos()) && len(a.Todos()) > 0
		if done {
			finished++
		}
		t.Logf("run %d: finished %v, calls %v", i+1, done, calls)
	}
	t.Logf("RESULT the list was finished in %d of %d runs, with %d loop notices", finished, runs, loops)
	if finished < runs*8/10 {
		t.Errorf("%d of %d", finished, runs)
	}
}

// TestRealAPICutOff gives the model too little room for the call it is asked to make, to see what the server reports
// and that the turn ends cleanly.
func TestRealAPICutOff(t *testing.T) {
	a := realAgent(t, &tools.Registry{})
	reg, err := tools.NewRegistry(echoTool())
	if err != nil {
		t.Fatal(err)
	}
	a.SetTools(reg, a.instructions)
	a.settings.MaxOutputTokens = 300
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for e := range a.Send(ctx, "Call the echo tool with a text of 600 different English words. Do not shorten it.") {
		switch e := e.(type) {
		case ToolStarted:
			t.Logf("ran %s with %d bytes of arguments", e.Name, len(e.Arguments))
		case Notice:
			t.Logf("notice: %s", e.Text)
		case Error:
			t.Logf("ended: %v", e.Err)
		case Done:
			t.Log("ended: done")
		}
	}
}
