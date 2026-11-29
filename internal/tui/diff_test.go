package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/qsrahman/chiron/internal/agent"
)

// diffAsked is a model with the dialog open on a change.
func diffAsked(t *testing.T, details string) Model {
	t.Helper()
	a := &fakeAgent{block: true}
	m := sized(a, 100, 30)
	m, _ = typeAndEnter(t, m, "change it")
	args := `{"path":"main.go","old_text":"\told()","new_text":"\tnew()"}`
	m, _ = update(m, eventMsg{agent.ToolStarted{CallID: "c1", Name: "edit_file", Arguments: args}})
	m, _ = update(m, eventMsg{agent.ApprovalRequested{CallID: "c1", Tool: "edit_file", Summary: "Edit main.go (1 replacement)", Details: details, Diff: true, Reply: make(chan agent.Decision, 1)}})
	return m
}

// The key of a grant may be a command of several lines; the dialog has one line for it.
func TestAGrantKeyOfSeveralLinesStaysOnOne(t *testing.T) {
	a := &fakeAgent{block: true}
	m := sized(a, 100, 30)
	m, _ = typeAndEnter(t, m, "run it")
	m, _ = update(m, eventMsg{agent.ApprovalRequested{CallID: "c1", Tool: "shell", Summary: "Run a shell command", Details: "cd x\nmake", GrantKey: "cd x\nmake", Reply: make(chan agent.Decision, 1)}})

	if got := screen(m); !strings.Contains(got, `For the session: shell: cd x\nmake`) {
		t.Errorf("screen:\n%s", got)
	}
}

func TestGoldenDiffModal(t *testing.T) {
	m := diffAsked(t, "/work/main.go\n@@ -1,3 +1,3 @@\n func main() {\n-\told()\n+\tnew()\n }")

	checkGolden(t, "modal_diff", screen(m))
}

func TestTheDialogColoursADiffByLine(t *testing.T) {
	long := strings.Repeat("added ", 30)
	// A removed line "-- x" and an added "++ y" look like the header lines of a diff, but are inside a hunk.
	m := diffAsked(t, "-not-a-removal/path\n@@ -1,3 +1,3 @@\n context\n--- x\n+++ y\n+"+long+"\n-gone\x1b[32m")
	view := m.approval.details.View()

	rowWith := func(text string) string {
		t.Helper()
		for row := range strings.SplitSeq(view, "\n") {
			if strings.Contains(ansi.Strip(row), text) {
				return strings.TrimRight(row, " ")
			}
		}
		t.Fatalf("no row with %q in %q", text, ansi.Strip(view))
		return ""
	}
	colour := func(style lipgloss.Style) string { // the escape sequence the style starts with
		before, _, _ := strings.Cut(style.Render("§"), "§")
		return before
	}
	for text, want := range map[string]string{
		"@@ -1,3":  colour(m.sty.diffHunk),
		"--- x":    colour(m.sty.diffDelete),
		"+++ y":    colour(m.sty.diffAdd),
		"-gone":    colour(m.sty.diffDelete),
		"+added a": colour(m.sty.diffAdd),
	} {
		if row := rowWith(text); !strings.HasPrefix(row, want) {
			t.Errorf("the row with %q should start with %q: %q", text, want, row)
		}
	}
	for _, text := range []string{"-not-a-removal", "context"} {
		if row := rowWith(text); strings.Contains(row, "\x1b[") {
			t.Errorf("the row with %q should have no colour: %q", text, row)
		}
	}
	// Every row of a wrapped line keeps its colour.
	added := 0
	for row := range strings.SplitSeq(view, "\n") {
		if strings.Contains(ansi.Strip(row), "added") {
			added++
			if !strings.HasPrefix(row, colour(m.sty.diffAdd)) {
				t.Errorf("a wrapped row lost its colour: %q", row)
			}
		}
	}
	if added < 2 {
		t.Errorf("the long line should wrap, %d rows", added)
	}
	// What the file holds cannot colour the dialog itself.
	if !strings.Contains(ansi.Strip(view), `-gone\x1b[32m`) {
		t.Errorf("the escape sequence should be shown as text: %q", ansi.Strip(view))
	}
}
