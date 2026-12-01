package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/qsrahman/chiron/internal/agent"
)

func TestConfigShowsTheSettingsOfTheConversationAndOfTheRun(t *testing.T) {
	a := &fakeAgent{settings: agent.Settings{Model: "m-1", ReasoningEffort: "high", MaxContextTokens: 49152, AutoCompact: true, AutoApprove: true}}
	m := sized(a, 100, 40)
	m.info.Config = [][2]string{{"server", "http://localhost:1"}, {"trace", "on\x1b[31m"}}

	if _, handled := m.dispatch("/config"); !handled {
		t.Fatal("/config is not a command")
	}

	got := strings.Join(strings.Fields(ansi.Strip(lastEntry(m).rendered)), " ")
	for _, want := range []string{"model m-1", "reasoning_effort high", "max_context_tokens 49,152", "auto_compact on",
		"approvals every call is allowed (--yes)", "server http://localhost:1", "trace on[31m"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in: %s", want, got)
		}
	}
}

func TestConfigShowsTheDefaultsInWords(t *testing.T) {
	m, _ := runLine(t, &fakeAgent{settings: agent.Settings{Model: "m"}}, "/config")

	got := strings.Join(strings.Fields(ansi.Strip(lastEntry(m).rendered)), " ")
	for _, want := range []string{"reasoning_effort model default", "auto_compact off", "approvals asked for"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in: %s", want, got)
		}
	}
}
