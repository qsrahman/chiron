package tui

import (
	"context"
	"errors"
	"image/color"
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/qsrahman/chiron/internal/agent"
)

// fakeAgent replays scripted events, or with block set waits for cancellation like a slow model.
type fakeAgent struct {
	events []agent.Event
	block  bool

	texts []string
	ctx   context.Context

	// What the slash commands act on.
	settings     agent.Settings
	estimate     agent.ContextEstimate
	resets       int
	undoable     bool // whether Undo finds an exchange
	rewindPrompt string
	conversation bool
	tools        agent.ToolList

	summary      string
	compaction   agent.Compaction
	compactErr   error
	compactFocus string
	// compactWaits makes Compact run until it is cancelled; compactCtx is what the last one got.
	compactWaits bool
	compactCtx   context.Context

	messages     []agent.Message
	sessionID    string
	sessions     []agent.SessionInfo
	sessionsErr  error
	resumed      string // the ID ResumeSession was last asked for
	resumeErr    error
	deleted      []string // the IDs DeleteSession was asked for
	deleteErr    error
	todos        []agent.Todo
	resumedTodos []agent.Todo    // what the list is once a session was resumed
	resumedMsgs  []agent.Message // what Messages returns once a session was resumed
	titles       map[string]string

	models     []string
	modelsErr  error
	modelCalls int
}

func (f *fakeAgent) Reset()                   { f.resets++; f.todos = nil }
func (f *fakeAgent) Undo() bool               { return f.undoable }
func (f *fakeAgent) HasConversation() bool    { return f.conversation }
func (f *fakeAgent) ToolList() agent.ToolList { return f.tools }
func (f *fakeAgent) Settings() agent.Settings {
	s := f.settings
	if s.Model == "" {
		s.Model = "test-model"
	}
	return s
}
func (f *fakeAgent) SetModel(model string) { f.settings.Model = model }
func (f *fakeAgent) Models(context.Context) ([]string, error) {
	f.modelCalls++
	return f.models, f.modelsErr
}
func (f *fakeAgent) SetReasoningEffort(e string) { f.settings.ReasoningEffort = e }
func (f *fakeAgent) Compact(ctx context.Context, focus string) (agent.Compaction, error) {
	f.compactFocus, f.compactCtx = focus, ctx
	if f.compactWaits {
		<-ctx.Done()
		return agent.Compaction{}, ctx.Err()
	}
	return f.compaction, f.compactErr
}
func (f *fakeAgent) Messages() []agent.Message                  { return f.messages }
func (f *fakeAgent) SessionID() string                          { return f.sessionID }
func (f *fakeAgent) ToolTitle(name string) string               { return f.titles[name] }
func (f *fakeAgent) ListSessions() ([]agent.SessionInfo, error) { return f.sessions, f.sessionsErr }
func (f *fakeAgent) Todos() []agent.Todo                        { return f.todos }
func (f *fakeAgent) DeleteSession(id string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, id)
	return nil
}
func (f *fakeAgent) ResumeSession(id string) error {
	if f.resumeErr != nil {
		return f.resumeErr
	}
	f.resumed, f.sessionID, f.messages, f.todos = id, id, f.resumedMsgs, f.resumedTodos
	return nil
}
func (f *fakeAgent) Summary() string                        { return f.summary }
func (f *fakeAgent) ContextEstimate() agent.ContextEstimate { return f.estimate }
func (f *fakeAgent) Rewind() (string, bool)                 { return f.rewindPrompt, f.rewindPrompt != "" }

func (f *fakeAgent) Send(ctx context.Context, text string) <-chan agent.Event {
	f.texts = append(f.texts, text)
	f.ctx = ctx
	ch := make(chan agent.Event)
	go func() {
		defer close(ch)
		if f.block {
			<-ctx.Done()
			ch <- agent.Error{Err: ctx.Err()}
			return
		}
		for _, e := range f.events {
			ch <- e
		}
	}()
	return ch
}

func newTestModel(s Agent) Model {
	return New(s, Info{WorkDir: "/work/demo", Branch: "main"})
}

func ctrl(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Mod: tea.ModCtrl} }

var enter = tea.KeyPressMsg{Code: tea.KeyEnter}

// update applies msg and returns the concrete model, which is all these tests need.
func update(m Model, msg tea.Msg) (Model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

// pump runs commands and feeds their messages back until none are left, as the Bubble Tea runtime would.
// Batches are unpacked. A spinner tick is delivered but its follow-up is dropped, since it would tick for as
// long as the turn runs.
func pump(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if next == nil {
			continue
		}
		switch msg := next().(type) {
		case nil:
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case spinner.TickMsg:
			m, _ = update(m, msg)
		default:
			var follow tea.Cmd
			m, follow = update(m, msg)
			queue = append(queue, follow)
		}
	}
	return m
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func typeAndEnter(t *testing.T, m Model, text string) (Model, tea.Cmd) {
	t.Helper()
	m.input.SetValue(text)
	return update(m, enter)
}

func lastEntry(m Model) entry { return m.entries[len(m.entries)-1] }

func TestSubmitStreamsThenRendersMarkdown(t *testing.T) {
	sender := &fakeAgent{events: []agent.Event{
		agent.TextDelta{Text: "Here is **bold"},
		agent.TextDelta{Text: "** text"},
		agent.Done{},
	}}
	m, cmd := typeAndEnter(t, newTestModel(sender), "hello")

	if m.input.Value() != "" {
		t.Error("input was not cleared after submit")
	}
	if m.events == nil {
		t.Error("model should be busy while the turn runs")
	}
	m = pump(t, m, cmd)

	if len(sender.texts) != 1 || sender.texts[0] != "hello" {
		t.Errorf("sender got %v, want [hello]", sender.texts)
	}
	if len(m.entries) != 2 || m.entries[0].role != roleUser || lastEntry(m).role != roleAssistant {
		t.Fatalf("entries = %+v, want a user then an assistant entry", m.entries)
	}
	rendered := lastEntry(m).rendered
	if !strings.Contains(rendered, "bold") || strings.Contains(rendered, "**") {
		t.Errorf("assistant entry not rendered as markdown: %q", rendered)
	}
	if m.events != nil || m.streaming != "" {
		t.Error("model should be idle with nothing streaming after the turn")
	}
}

func TestPartialTextIsVisibleWhileStreaming(t *testing.T) {
	sender := &fakeAgent{block: true}
	m, _ := typeAndEnter(t, newTestModel(sender), "hi")
	t.Cleanup(func() { m.cancel() })

	m, _ = update(m, eventMsg{agent.TextDelta{Text: "partial answer"}})

	if m.streaming != "partial answer" {
		t.Errorf("streaming = %q", m.streaming)
	}
	if !strings.Contains(m.View().Content, "partial answer") {
		t.Error("streamed text is not in the view")
	}
}

func TestEnterIsIgnoredWhenEmpty(t *testing.T) {
	sender := &fakeAgent{}
	if _, cmd := update(newTestModel(sender), enter); cmd != nil || len(sender.texts) != 0 {
		t.Fatal("empty input must not start a turn")
	}
}

func TestCtrlCCancelsTurnThenQuits(t *testing.T) {
	sender := &fakeAgent{block: true}
	m, wait := typeAndEnter(t, newTestModel(sender), "slow")

	m, cmd := update(m, ctrl('c'))
	if isQuit(cmd) {
		t.Fatal("first Ctrl-C while busy must cancel the turn, not quit")
	}
	if sender.ctx.Err() == nil {
		t.Error("the turn's context was not cancelled")
	}
	if !strings.Contains(m.activityLine(), "Cancelling") || !strings.Contains(ansi.Strip(m.helpView()), "quit now") {
		t.Errorf("activity %q / help %q should say the turn is being cancelled", m.activityLine(), m.helpView())
	}

	// A second Ctrl-C while the turn is still winding down quits.
	if _, cmd := update(m, ctrl('c')); !isQuit(cmd) {
		t.Error("second Ctrl-C should quit")
	}

	// Otherwise the agent reports the cancellation and the model goes idle.
	m = pump(t, m, wait)
	if lastEntry(m).role != roleNotice || lastEntry(m).text != "Cancelled" {
		t.Errorf("last entry = %+v, want a cancelled notice", lastEntry(m))
	}
	if m.events != nil || m.cancelling {
		t.Error("model should be idle after the cancelled turn ends")
	}
}

func TestCtrlCQuitsWhenIdle(t *testing.T) {
	if _, cmd := update(newTestModel(&fakeAgent{}), ctrl('c')); !isQuit(cmd) {
		t.Error("Ctrl-C while idle should quit")
	}
}

func TestCtrlDQuitsOnlyWithEmptyInput(t *testing.T) {
	m := newTestModel(&fakeAgent{})
	if _, cmd := update(m, ctrl('d')); !isQuit(cmd) {
		t.Error("Ctrl-D with an empty input should quit")
	}
	m.input.SetValue("draft")
	if _, cmd := update(m, ctrl('d')); isQuit(cmd) {
		t.Error("Ctrl-D with a draft should not quit")
	}
}

func TestErrorIsShownAndPartialTextKept(t *testing.T) {
	sender := &fakeAgent{events: []agent.Event{
		agent.TextDelta{Text: "half an ans"},
		agent.Error{Err: errors.New("boom")},
	}}
	m, cmd := typeAndEnter(t, newTestModel(sender), "hi")
	m = pump(t, m, cmd)

	if got := lastEntry(m); got.role != roleError || got.text != "boom" {
		t.Errorf("last entry = %+v, want the error", got)
	}
	if got := m.entries[len(m.entries)-2]; got.role != roleAssistant || got.text != "half an ans" {
		t.Errorf("entry before the error = %+v, want the partial answer", got)
	}
}

func TestResizeRelayoutsAndRerenders(t *testing.T) {
	sender := &fakeAgent{events: []agent.Event{agent.TextDelta{Text: "# Title"}, agent.Done{}}}
	m, cmd := typeAndEnter(t, newTestModel(sender), "hi")
	m = pump(t, m, cmd)

	m, _ = update(m, tea.WindowSizeMsg{Width: 40, Height: 12})

	if m.width != 40 || m.viewport.Height() != 12-headerHeight-(m.input.Height()+2)-helpHeight {
		t.Errorf("layout: width=%d viewport height=%d", m.width, m.viewport.Height())
	}
	if !strings.Contains(lastEntry(m).rendered, "Title") {
		t.Errorf("entry lost its content after resize: %q", lastEntry(m).rendered)
	}
}

func TestLightBackgroundSwitchesTheme(t *testing.T) {
	m := newTestModel(&fakeAgent{})
	if !m.th.dark {
		t.Fatal("dark should be the default")
	}
	m, _ = update(m, tea.BackgroundColorMsg{Color: color.White})
	if m.th.dark {
		t.Error("a light background should switch to the light theme")
	}
}

func TestToolCardsShowProgressAndResult(t *testing.T) {
	sender := &fakeAgent{events: []agent.Event{
		agent.TextDelta{Text: "Let me look."},
		agent.ToolStarted{CallID: "c1", Name: "read_file", Arguments: `{"path":"a.go"}`},
		agent.ToolStarted{CallID: "c2", Name: "list_dir", Arguments: `{"path":"."}`},
		// Parallel calls can finish in any order; each result must land on its own card.
		agent.ToolFinished{CallID: "c2", Name: "list_dir", Output: "a.go\nb.go"},
		agent.ToolFinished{CallID: "c1", Name: "read_file", Output: "error: no such file", Outcome: agent.CallFailed},
		agent.TextDelta{Text: "Done."},
		agent.Done{},
	}}
	m, cmd := typeAndEnter(t, newTestModel(sender), "look around")
	m = pump(t, m, cmd)

	// user, the text written before the calls, two cards, the final answer
	roles := []role{roleUser, roleAssistant, roleTool, roleTool, roleAssistant}
	if len(m.entries) != len(roles) {
		t.Fatalf("got %d entries, want %d: %+v", len(m.entries), len(roles), m.entries)
	}
	for i, want := range roles {
		if m.entries[i].role != want {
			t.Errorf("entry %d role = %v, want %v", i, m.entries[i].role, want)
		}
	}

	failed, ok := m.entries[2], m.entries[3]
	if !failed.done || failed.outcome != agent.CallFailed || !strings.Contains(failed.rendered, "×") || !strings.Contains(failed.rendered, "ERROR") || !strings.Contains(failed.rendered, "no such file") {
		t.Errorf("failed card not rendered as failed: %q", failed.rendered)
	}
	if !ok.done || ok.outcome != agent.CallOK || !strings.Contains(ok.rendered, "✓") || !strings.Contains(ok.rendered, "2 lines") || strings.Contains(ok.rendered, "b.go") {
		t.Errorf("a successful card is closed: a done mark and the line count, not the output: %q", ok.rendered)
	}
}

func TestRunningToolCardHasNoResultMarker(t *testing.T) {
	m := newTestModel(&fakeAgent{block: true})
	m, _ = update(m, eventMsg{agent.ToolStarted{CallID: "c1", Name: "shell", Arguments: `{"command":"sleep 5"}`}})

	card := lastEntry(m)
	plain := ansi.Strip(card.rendered)
	if card.done || !strings.Contains(plain, "shell") || strings.ContainsAny(plain, "✓×") {
		t.Errorf("a running card shows its name but no result marker: %q", plain)
	}
}

func TestAClosedCardShowsOnlyItsHeaderAndHowMuchItReturned(t *testing.T) {
	m := newTestModel(&fakeAgent{})
	m, _ = update(m, tea.WindowSizeMsg{Width: 50, Height: 20})
	lines := []string{"line1", "line2", "line3 " + strings.Repeat("x", 100), "line4", "line5", "line6", "line7", "line8", "line9"}

	m, _ = update(m, eventMsg{agent.ToolStarted{CallID: "c1", Name: "read_file", Arguments: `{"path":"main.go"}`}})
	m, _ = update(m, eventMsg{agent.ToolFinished{CallID: "c1", Name: "read_file", Output: strings.Join(lines, "\n")}})

	closed := ansi.Strip(lastEntry(m).rendered)
	if strings.Count(closed, "\n") != 0 || strings.Contains(closed, "line1") || !strings.Contains(closed, "9 lines") || !strings.Contains(closed, "main.go") {
		t.Errorf("a closed card is its header, with the line count at the right end:\n%s", closed)
	}

	m.cards.selected = 0
	m.toggleCard()
	opened := ansi.Strip(lastEntry(m).rendered)
	if !strings.Contains(opened, "line9") || strings.Count(opened, "\n") != 9 {
		t.Errorf("an opened card shows the whole output:\n%s", opened)
	}
	for _, line := range strings.Split(opened, "\n") {
		if w := ansi.StringWidth(line); w > m.contentWidth() {
			t.Errorf("line %q is %d cells wide, want at most %d", line, w, m.contentWidth())
		}
	}
}

func TestTheBottomRowShowsTheUsageAndTheHeaderDoesNot(t *testing.T) {
	tests := []struct {
		name   string
		budget int
		usage  agent.Usage
		bottom string // what the bottom row ends with; "" means it shows nothing
	}{
		{"nothing before the first response", 128000, agent.Usage{}, ""},
		{"tokens only when the agent has no budget", 0, agent.Usage{InputTokens: 900, OutputTokens: 50}, "950 tokens"},
		{"thousands and a share of the budget", 200000, agent.Usage{InputTokens: 24000, OutputTokens: 1500}, "25.5k tokens · 12%"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &fakeAgent{}
			a.settings.MaxContextTokens = tt.budget
			m := New(a, Info{})
			m, _ = update(m, eventMsg{tt.usage})

			header, bottom := ansi.Strip(m.headerView()), ansi.Strip(m.helpView())
			if strings.Contains(header, "tokens") || strings.Contains(header, "%") {
				t.Errorf("the usage belongs to the bottom row, not the header: %q", header)
			}
			if strings.Contains(bottom, "context") || tt.bottom == "" && strings.Contains(bottom, "tokens") || !strings.HasSuffix(bottom, tt.bottom) {
				t.Errorf("bottom row %q, want it to end with %q and not say context", bottom, tt.bottom)
			}
		})
	}
}

func TestTheUsageSitsAtTheRightEdgeBelowTheInputBoxAndGetsShorterInANarrowTerminal(t *testing.T) {
	for _, tt := range []struct {
		width int
		want  string // what the bottom row ends with
	}{
		{160, "25.5k tokens · 12%"},
		{60, "25.5k tokens · 12%"},
		{40, "25.5k tokens · 12%"},
		{30, "12%"}, // the key hints keep some room
		{20, "12%"},
	} {
		a := &fakeAgent{}
		a.settings.MaxContextTokens = 200000
		m := sized(a, tt.width, 24)
		m, _ = update(m, eventMsg{agent.Usage{InputTokens: 24000, OutputTokens: 1500}})

		line := ansi.Strip(m.helpView())
		if !strings.HasSuffix(line, tt.want) || lipgloss.Width(line) != m.contentWidth() {
			t.Errorf("width %d: %q is %d cells, want it to end with %q at the box's right edge (%d)", tt.width, line, lipgloss.Width(line), tt.want, m.contentWidth())
		}
	}
}

// estimatedAgent has a conversation worth about 6,000 tokens and a budget of 65,536.
func estimatedAgent() *fakeAgent {
	a := &fakeAgent{estimate: agent.ContextEstimate{Instructions: 1000, Tools: 2000, History: 3000, Budget: 65536}}
	a.settings.MaxContextTokens = 65536
	return a
}

func TestTheHeaderShowsAnEstimateBeforeTheFirstResponse(t *testing.T) {
	m := New(estimatedAgent(), Info{})
	if got := ansi.Strip(m.helpView()); !strings.HasSuffix(got, "~6.0k tokens · ~9%") {
		t.Errorf("a new or resumed conversation shows no size on the bottom row: %q", got)
	}

	m, _ = update(m, eventMsg{agent.Usage{InputTokens: 7000, OutputTokens: 500}})
	if bottom := ansi.Strip(m.helpView()); !strings.HasSuffix(bottom, " 7.5k tokens · 11%") || strings.Contains(bottom, "~") {
		t.Errorf("the server's count must replace the estimate: %q", bottom)
	}
}

func TestTheEstimateIsMadeAgainWhenTheConversationChanges(t *testing.T) {
	a := estimatedAgent()
	m := New(a, Info{})
	m, _ = update(m, eventMsg{agent.Usage{InputTokens: 7000, OutputTokens: 500}})

	a.estimate.History = 0 // what /reset does to the agent
	m, _ = typeAndEnter(t, m, "/reset")
	if got := ansi.Strip(m.helpView()); !strings.Contains(got, "~3.0k tokens") {
		t.Errorf("after /reset: %q", got)
	}

	a.estimate.History = 500 // a session with a short history is resumed in place
	a.sessions = []agent.SessionInfo{{ID: "s-1", Turns: 1, Prompt: "hi"}}
	m, _ = typeAndEnter(t, m, "/sessions")
	m, _ = update(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := ansi.Strip(m.helpView()); !strings.Contains(got, "~3.5k tokens") {
		t.Errorf("after resuming a session: %q", got)
	}
}

func TestTheEstimateCountsTheToolsOfServersThatConnectedLater(t *testing.T) {
	a := estimatedAgent()
	a.estimate.Tools = 0
	m := New(a, Info{})
	if got := ansi.Strip(m.helpView()); !strings.Contains(got, "~4.0k tokens") {
		t.Fatalf("before the servers: %q", got)
	}
	a.estimate.Tools = 2000
	m, _ = update(m, startupMsg{Startup{}})
	if got := ansi.Strip(m.helpView()); !strings.Contains(got, "~6.0k tokens") {
		t.Errorf("after the servers: %q", got)
	}
}

func TestUsageIsShownWhileBusyAndLatestWins(t *testing.T) {
	m := newTestModel(&fakeAgent{block: true})
	m, _ = typeAndEnter(t, m, "hi")
	t.Cleanup(func() { m.cancel() })

	m, _ = update(m, eventMsg{agent.Usage{InputTokens: 1000, OutputTokens: 0}})
	m, _ = update(m, eventMsg{agent.Usage{InputTokens: 2000, OutputTokens: 500}})

	if header := ansi.Strip(m.helpView()); !strings.Contains(header, "2.5k tokens") {
		t.Errorf("header = %q, want the latest context size", header)
	}
	if activity := ansi.Strip(m.activityLine()); !strings.Contains(activity, "Working") {
		t.Errorf("activity = %q, want a working indicator", activity)
	}
}

// The reply is drawn as markdown while it streams, not only once the turn is over.
func TestStreamedTextIsRenderedAsMarkdownBeforeTheTurnEnds(t *testing.T) {
	a := &fakeAgent{block: true}
	m, _ := typeAndEnter(t, newTestModel(a), "hi")
	m, _ = update(m, eventMsg{agent.TextDelta{Text: "Some **bold** words\n\n- item one\n"}})

	view := m.viewport.GetContent()
	if strings.Contains(view, "**") || strings.Contains(view, "- item") {
		t.Errorf("markdown syntax is still visible mid-stream:\n%q", view)
	}
	if !strings.Contains(view, "\x1b[1mbold") || !strings.Contains(view, "• item one") {
		t.Errorf("bold and the bullet are not rendered:\n%q", view)
	}

	m, _ = update(m, eventMsg{agent.TextDelta{Text: "- item two\n"}})
	m, _ = update(m, spinner.TickMsg{})
	if !strings.Contains(m.viewport.GetContent(), "item two") {
		t.Error("a spinner tick should redraw the streamed text")
	}
	m.cancel()
}

func TestShiftEnterAddsALineInsteadOfSending(t *testing.T) {
	a := &fakeAgent{}
	m := newTestModel(a)
	m.input.SetValue("first")
	m.input.CursorEnd()

	m, _ = update(m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})

	if len(a.texts) != 0 || m.events != nil {
		t.Error("shift+enter sent the prompt")
	}
	if got := m.input.Value(); got != "first\n" {
		t.Errorf("input = %q, want a new line added", got)
	}
}

// The transcript starts empty and goes back to empty after /clear: no banner either time.
func TestThereIsNoWelcomeBannerAtStartOrAfterClear(t *testing.T) {
	banned := []string{"Welcome", "AI coding assistant", "Describe what you want"}
	check := func(when string, m Model) {
		t.Helper()
		view := ansi.Strip(m.View().Content)
		for _, text := range banned {
			if strings.Contains(view, text) {
				t.Errorf("%s: the screen shows %q:\n%s", when, text, view)
			}
		}
		if strings.TrimSpace(ansi.Strip(m.viewport.GetContent())) != "" {
			t.Errorf("%s: the transcript is not empty: %q", when, m.viewport.GetContent())
		}
	}

	m := sized(&fakeAgent{}, 100, 24)
	check("at start", m)

	m.addEntry(entry{role: roleAssistant, text: "something"})
	m.refresh()
	m, _ = typeAndEnter(t, m, "/clear")
	check("after /clear", m)
}

// The placeholder is the one place that says commands exist, and it is not cut off in the middle of a phrase.
func TestTheInputPlaceholderPointsToTheCommands(t *testing.T) {
	for _, tt := range []struct {
		width int
		want  string
	}{{160, placeholder}, {80, placeholder}, {50, placeholder}, {45, placeholderShort}, {40, placeholderShort}} {
		view := ansi.Strip(sized(&fakeAgent{}, tt.width, 24).View().Content)
		if !strings.Contains(view, tt.want) {
			t.Errorf("width %d: the empty input does not show %q:\n%s", tt.width, tt.want, view)
		}
		if tt.want == placeholderShort && strings.Contains(view, placeholder) {
			t.Errorf("width %d: the long form was used where it does not fit", tt.width)
		}
	}
}

// At every supported width the hint appears whole, in the long or the short form.
func TestThePlaceholderIsNeverCutOff(t *testing.T) {
	for width := 40; width <= 130; width++ {
		view := ansi.Strip(sized(&fakeAgent{}, width, 24).View().Content)
		if !strings.Contains(view, placeholder) && !strings.Contains(view, placeholderShort) {
			t.Fatalf("width %d: neither form of the hint is on screen:\n%s", width, view)
		}
	}
}

// In a narrow terminal the header keeps the name of the program and the model, and gives up the servers, whole, before
// it cuts anything in the middle. It carries no usage figure.
func TestTheHeaderKeepsTheNameAndTheModelAtEveryWidth(t *testing.T) {
	for width := 40; width <= 130; width++ {
		a := &fakeAgent{}
		a.settings.MaxContextTokens = 100000
		m := sized(a, width, 24)
		m.status = "mcp 2/3"
		m.contextTokens = 6400

		header := strings.TrimRight(ansi.Strip(strings.Split(m.headerView(), "\n")[0]), " ")

		if !strings.HasPrefix(strings.TrimSpace(header), "chiron") || !strings.Contains(header, "test-model") {
			t.Fatalf("width %d: the header lost the name or the model: %q", width, header)
		}
		if ansi.StringWidth(header) > m.contentWidth() {
			t.Fatalf("width %d: the header is %d cells wide, want at most %d: %q", width, ansi.StringWidth(header), m.contentWidth(), header)
		}
		if strings.Contains(header, "tokens") {
			t.Fatalf("width %d: the header shows the usage: %q", width, header)
		}
		if strings.Contains(header, "mcp") && !strings.Contains(header, "mcp 2/3 · ") {
			t.Fatalf("width %d: the servers are cut off: %q", width, header)
		}
	}
}
