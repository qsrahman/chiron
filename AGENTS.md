# AGENTS.md — developer guide

Read [PLAN.md](PLAN.md) first for goals, decisions and the phase table.

## Layout

```
cmd/chiron/     main: flags, wiring, -p mode, the trace log
internal/config/    config file, env and flag precedence
internal/agent/     loop, events, history, system prompt (no UI imports)
internal/tools/     Tool interface, MustNew, Registry, the todo list and its tool, the file, shell and web tools (descriptions in descriptions/*.md)
internal/tui/       Bubble Tea chat UI (model, theme, layout, cards, chrome; golden tests in testdata/)
internal/mcp/       MCP servers adapted to tools.Tool: connect, adapter, results, transports (Phase 4b)
internal/session/   saved conversations: private files, atomic writes, list, load and prune (Phase 9b)
```

Packages are created in the phase that needs them; do not add empty ones.

## Commands

```bash
go build ./...
go vet ./...
go test ./...
go test -race ./...   # required whenever concurrency code changes
```

Build, vet and test must pass before a commit. CI (`.github/workflows/ci.yml`) runs them with the race detector on
Linux and macOS, plus `gofmt`, `go mod tidy -diff`, `staticcheck` and `govulncheck`. To run the linter as CI does
(its version is pinned in the workflow, and is raised by hand):

```bash
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 -tags=integration ./...
```

Fuzz tests (`fuzz_test.go` in a package) run their seed inputs as part of `go test`. To search for new inputs, run one
target at a time; a failing input is written to the package's `testdata/fuzz/`, and is committed with its fix:

```bash
go test ./internal/tui -run '^$' -fuzz '^FuzzRender$' -fuzztime 1m
```

Run the targets of `internal/tools` after changing the edit matcher, how lines or output are cut, or how addresses are
found in a message.

Manual TUI check: build the binary and run it in a real terminal, or drive it through a pseudo-terminal
(Python `pty`) sending a prompt and `Ctrl-C`; the TUI is not covered by the go tests' real terminal output. A pseudo-terminal check races the process exit: poll for it instead of reading it once.

Real-server checks (cost a few tokens, never run by default; skip without a key or base URL). They use the
default config file and the environment, like the CLI:

```bash
go test -tags=integration -run TestRealAPI -v -count=1 ./internal/agent
```

## Live end-to-end check

`e2e/run.sh` runs the real binary in a pseudo-terminal and reads the screen through a terminal emulator (pyte, in a
venv it creates under `e2e/.venv`). Nothing is mocked: the model is the one in your config (or
`CHIRON_LIVE_BASE_URL` and `CHIRON_LIVE_MODEL`), the MCP server is the test binary of `internal/mcp` run as a
real stdio process. It costs a few dozen model calls and takes a few minutes; `-k name` runs the scenarios whose name
contains `name`. Its temporary directory is removed when it ends; `--keep` keeps it. The `toolbox_*` scenarios use the `toolbox` server of your own config file when it has one (and skip
otherwise): files are written and edited only in a temporary working directory and checked on disk afterwards, the
shell runs `echo`, one page is fetched and one Brave search is made, and your `auto_approve` list decides which calls
ask. It is never part of `go test`. Run it after a change to the UI, the turn loop or MCP, because the
unit tests look at the model's state and the entries, not at the screen (a command's output that was never refreshed
onto the screen passed every unit test and was only seen here). When a scenario fails, decide first whether the
harness or the program is wrong: the emulator must implement every sequence the renderer uses (it needed scroll up
and down added), and the model is fast, so a prompt that must still be running when the next key is typed has to be
a slow one (an essay, not a short count). Invariants checked after every turn: nothing in the last column, no stale
text from a redraw, no leftover stand-in character, no banner.

## Conventions

- **Do not hand-roll.** Before writing a utility, check `openai-go`, `modelcontextprotocol/go-sdk`,
  `google/jsonschema-go` and the standard library. Tool schemas come from `jsonschema.For[Args]()`.
- **The agent core never imports the TUI.** It emits `Event` values; front-ends render them. Approvals and
  questions are events carrying a reply channel.
- **History is local** (`store=false`). Append response output items unchanged (via `param.Override` and
  `RawJSON()`); never rebuild them from parsed fields, or reasoning items and unknown fields are lost. Items carry
  their kind (`item` in `history.go`) because a replayed raw item cannot be asked what it is.
- **What must stay true of a turn** (`turn.go`, pinned by tests):
  - The history changes only through `history.save`; a turn in progress works on a copy.
  - The instructions do not change within a turn except for the loop notice: a server's prompt cache holds only while
    the start of a request stays the same. Do not put anything that changes per round into them.
  - The calls of a reply cut off by the output limit are never run (`cutoff.go`). Their items are one of two places a
    response item is changed before it is sent back: empty arguments, and no trailing reasoning. The other is a full
    context (`dropArguments` in `budget.go`): older calls lose their long arguments.
  - Every function call has its output before anything is sent or saved (`answerOpenCalls`).
  - A turn is saved whole (with its reply or a closing note) or not at all. After at least one completed round, or
    once text of a reply is on the screen (`turnState.shown`), a cancel, failure or guard keeps the turn with that text
    and a note, because tools may have had effects and the user has read the text. A failure before both saves
    nothing.
  - The newest turn keeps its reasoning, calls and outputs; earlier turns keep only their messages, and calls and
    outputs are dropped together.
  - The note the model reads names the kind of failure (`reasonOf`) and never repeats text a server wrote.
  - A cancellation stays recognisable (`errors.Is(err, context.Canceled)`) through `describeError`.
- **Text from the model, tools and servers is sanitised** before display (`sanitize.go`, applied in `render` and to
  the streamed text and the session info). The Markdown renderer decodes HTML entities after that, so its input also goes
  through `removeUnsafeEntities`. New code that shows such text must go through the same path.
- **API errors:** an error status reaches the code as `*openai.Error` only because `newClient` installs
  `agent.ReadableErrors`; a fault inside an accepted response is a `streamFault` (`fault.go`), whose code and words
  decide whether it is retried (`respond`) or the request shortened (`isContextOverflow`).
- **Config:** unknown keys are an error; the only environment variable is `OPENAI_API_KEY`; the client is always
  built with an explicit base URL (`newClient`), because the OpenAI library reads `OPENAI_BASE_URL` itself.
- **Tool errors go to the model** as the tool output text, not as Go errors that abort the loop. A panic in a tool is
  one of them (`executeSafely`), and a panic in the turn itself ends it as a failure (`run` recovers); neither may end
  the program.
- **Adding a tool:** define an `Args` struct (`json` tags for names, `jsonschema` tags for descriptions), write
  `func(ctx, Args) (string, error)`, wrap it with `tools.MustNew`, and add it to the registry in `main`. The
  agent loop and the TUI need no change; the TUI shows every call as a card.
- **MCP.** `internal/mcp` is the only package that imports the MCP SDK. A `Hub` starts the servers in parallel
  (`Start`), each within its own startup timeout, `Wait` blocks until they have answered, `Tools` returns the adapters with unique names, `Close` ends
  everything. Its tools are never read-only and may be `tools.Trusted` (config `auto_approve`), `tools.Titled`
  (`server → tool`) and `tools.Describer` (with a `Source`). The agent gets them through `Agent.SetTools`, only while
  idle: `main` runs `connectMCP` in the TUI's `Info.Startup`, and the UI holds prompts until it is done. Secrets
  (header and env values, URLs) never go into an error, a log or a status. Tests start the test binary itself as a
  stdio server (`TestMain` with an environment switch; its tools include `die` and `pid` for the restart tests) and use
  `httptest` with the SDK's streamable handler. A server restarts itself in `server.live` (called by every tool call);
  `Hub.Reconnect` is for the commands and must only run between turns.
- **The conversation outside a turn.** The size in the bottom row and the todo panel are the agent's, shown from copies in
  the `Model`. Every path that changes the conversation other than a turn (`/reset`, `/undo`, `/retry`, `/model`, a
  resumed session, a summary) ends with `conversationChanged`, which takes both in again. In the agent such a path calls
  `requestChanged`, which drops the server's token count, or `conversationReplaced` when the conversation is another one.
- **Queue and cards.** Prompts typed during a turn wait in `Model.queue` (`queue.go`) and start in
  `nextQueued` when the turn closes; startTurn must never touch the input, so a draft survives. Work that changes the
  conversation in the background goes through `Model.follow` with a channel of agent events, as a turn and `/compact`
  do: while `Model.events` is set nothing else may use what that work changes. Cards are selected
  with `Model.card` (`cards.go`); anything that rewrites `entries` must keep `card` valid (`/clear` resets it).
- **Approvals.** The top-level `auto_approve` of the config file names built-in tools that never ask
  (`Settings.AutoApproveTools`, read by `Agent.trusts`). `trustedBuiltins` in `main` checks the names against the real
  built-in tools and gives the agent none when there are none (`--no-builtin`): a name picks out a tool by name, and an
  MCP server may have a `write_file` of its own, which only its own `auto_approve` may allow. Every call to a tool whose `ReadOnly()` is false goes through `Agent.approve` (`approve.go`)
  unless `Settings.AutoApprove` or a session grant covers it. A tool may implement `tools.Describer` (summary,
  details, grant key, whether the details are a diff) and `tools.Validator`, whose error text is what the model reads
  (argument errors start `invalid arguments:`); `MustNew` tools validate against their schema and refuse unknown
  fields, and an invalid call is answered without asking. The TUI shows the details with `escape`, never `sanitize`: the user must see exactly what
  runs. Tests that are not about approval use `testSettings`, which allows every call.
- **Todo list.** `tools.TodoList` holds the model's checklist; the `todo` tool is `Trusted` (never asks) and not read-only
  (so calls run in order, with no lock), and reads its own arguments, ignoring unknown fields. The `Agent` owns the list:
  `RegistryFor` adds the tool only next to another tool (the with-tools prompt mentions it, so keep the two together),
  `currentInstructions` appends the list while a step is open **and the items no longer hold a call that set it**
  (`todoNotes`, fixed for a turn by `fixTodoNotes`; call it again wherever a turn's items are rebuilt; the budget counts
  it), `TodoUpdated` reports a change, and
  `persist`/`Resume` save and restore it (`Reset` clears it). Build registries with `RegistryFor`, not `NewRegistry`.
- **Read-only tools run concurrently; mutating tools run alone, in model order.** Mark a tool read-only only if
  it cannot change anything outside the process.
- **File tools are confined** to the working directory and the temporary directory by `os.Root` (`roots.go`). A tool
  that takes a path turns it into a `location` with `roots.find` and uses only the root's methods on it; it never opens
  `location.abs` with the `os` package. Only regular files are opened (`Files.open`: a named pipe would block for ever),
  and a change never goes through a symlink in the last place of the path.
- **What a prompt shows is what is done.** `write_file` and `edit_file` build a `change` without writing (`plan`), which
  `Validate` (refuse before asking), `Describe` (the diff) and `Run` (apply) share. `Run` plans again, since the file
  may have changed while the user was asked.
- **What was read** is `Files.seen` (path with symlinks followed, to time and size). A new tool that shows file content
  records it; `Forget` (`tools.Forgetter`) is called when the conversation is replaced (`/reset`, a resume).
- **A tool result keeps under 20 KiB** by itself (`read_file` caps at 16,000 bytes), so its footer survives; a test in
  `internal/agent/files_test.go` proves it.
- **The shell** (`shell.go`, unix only; `shell_other.go` offers nothing elsewhere) runs each command in its own
  session (`Setsid`): a process group to stop whole, and no terminal. Stopping is `SIGTERM` to the group, `WaitDelay`
  for the output, then `endGroup`; `Files.Close` kills what still runs. A failed or stopped command is a Go error whose
  first line says why; a cancel returns `context.Canceled`. Output goes through `outputStore.render`, which keeps it
  under the agent's cut and saves the whole of a long one. Tests start real processes: check that none survives.
- **Web tools** (`web.go`, `webfetch.go`, `markdown.go`, `websearch.go`): every request goes through `newWebClient`,
  whose dialer vets the address it connects to (`code.dny.dev/ssrf`) and which never uses a proxy; do not make a
  request any other way. Tests allow only their own server (`WebOptions.control`) and never use the network; the real
  pages are checked by hand with `TestRealWeb` (integration tag), which also shows whether the search page still parses.
- **Calls the user asked for** (`tools.RequestedByUser`) run without asking. The agent gives it the user's messages
  only: never a summary, a tool result or the model's words. Data inside a user message that the user did not write
  (piped input) is named with `Agent.NotTheUsersWords`; that is not saved, so a front-end that saves sessions needs
  more than this.
- **Evaluation on real models:** `TestRealAPIFileTools` and `TestRealAPIFileToolsComparisons` (integration tag) run
  the scenarios of PLAN.md section 5.7; run them after changing a tool description or the prompt's rules about tools.
  Their shell and web tools are stand-ins with the real definitions that run and reach nothing: never let an
  evaluation run a command a model wrote or fetch an address it chose.
- **Trace log.** `cmd/chiron/trace.go` wraps the agent (`tracedAgent`) and records the events passing from `Send`, and
  `Compact`. A new event type needs a case in `traceLog.event` (a test reads `events.go` and fails without one); a new
  method of `tui.Agent` that changes the conversation by calling the model needs an override. Records are the fields of
  `traceRecord`, never an event marshalled as it is. A log failure becomes one notice and never ends a run.
  Durations are measured there from the events; a call's clock starts again when its approval is answered.
- **`agent.Send` contract:** the caller must read the returned channel until it closes (the last event is `Done`
  or `Error`); cancel the context to stop early. A turn that does not succeed changes the history only if it has tool
  work or shown text to keep.
- **TUI conventions.** Bubble Tea copies the model on every `Update`, so keep it a plain value: no
  `strings.Builder` or mutex fields. Anything slow or blocking (reading agent events) runs in a `tea.Cmd` and
  returns a message. The TUI depends on the `tui.Agent` interface, not on `*agent.Agent`, so tests drive
  it with a fake and synthetic messages (see `internal/tui/model_test.go`). Bubble Tea v2 APIs: `View()`
  returns `tea.View`, keys are `tea.KeyPressMsg`.
- **Use what Bubble Tea gives, before writing it.** The `View` carries more than the screen: `WindowTitle`,
  `ProgressBar`, `ReportFocus` (then `FocusMsg` and `BlurMsg`), `Cursor`, `MouseMode`, and `KeyboardEnhancements`
  (then `KeyboardEnhancementsMsg`); `tea.Raw` writes a control sequence (the bell), `tea.SetClipboard` copies through the
  terminal. The input's cursor is the terminal's (`SetVirtualCursor(false)`, `Cursor()`), moved by the rows above the
  box and its border in `View`. Hit-testing of the dialog is the compositor's: the buttons are child layers with an ID
  and `Compositor.Hit` says which was clicked; **a layer's `Z` is absolute, not relative to its parent**, so children
  need a higher one or they sit under the parent and never get the hit. Terminals ignore what they do not support, so
  none of these needs a check, except `Shift+Enter`, which is named in the help only after `KeyboardEnhancementsMsg`.
- **Input keys.** `Up`/`Down` are the prompt history (`history.go`): from an empty input only, and while the input
  still holds the recalled prompt unedited (`recalling`); a recalled `/command` is marked dismissed so the suggestion
  list does not take the arrows. `Ctrl-R` is a mode (`search.go`) that takes every key until it closes and leaves the
  input alone until `Enter`. `Ctrl-G` writes the input to a private temporary file and runs `$VISUAL`/`$EDITOR` with
  `tea.ExecProcess` (`editor.go`; its result is an `editorDoneMsg`, never sent as a prompt). Prompts are added to
  the history where Enter is handled, before commands run. Transcript scrolling is `PgUp`/`PgDn` and the wheel only.
- **UI look.** There is a margin of one column on each side. Colours come only from the palette in `theme.go`; never hard-code a colour or an ANSI index
  elsewhere, and never paint the terminal background (bands are derived from it). Everything in the transcript
  shares the `gutter` indent and is capped at `maxTextWidth`; `render` clamps every line to the content width,
  because a line wider than the terminal wraps and wrecks the layout. Tool cards show parsed arguments, never raw
  JSON. Key bindings live in `keys.go` and feed both the key handling and the help bar.
- **Glamour gotcha.** Glamour registers a custom `Chroma` colour table once under a single global name, so
  the first theme to render wins for the whole process. Code colours therefore use named chroma styles
  (`monokai`, `github`) via `CodeBlock.Theme`; `TestCodeColoursFollowTheTheme` guards this. Glamour also counts a
  tab as zero cells, so tabs are expanded before rendering, and it pads output with blank lines, which
  `trimBlankLines` removes so every gap between items is exactly one row. Fenced code blocks at the left edge are
  not glamour's: `splitFences` cuts them out and `codeBand` draws them on a shaded band (the highlighter resets its
  colours after every token, so the band colour is put back after each reset). Fences inside list items stay with
  glamour. Lines are wrapped after a hyphen, which splits `--config`: `keepHyphenated` swaps the hyphens inside words
  for a stand-in before rendering and they are swapped back last (after the list items are re-wrapped).
- **`/config`** shows what `cmd/chiron/settings.go` puts in `tui.Info.Config`, after the agent's own settings. A new
  config key gets a row there, and nothing secret ever does: no key, URL path, header or environment value.
- **Slash commands.** A command is one entry of `commandList` in `internal/tui/commands.go` (name, usage,
  one-line description, optional argument list, handler); adding one needs no other change, and `/help` and the
  suggestion list pick it up. The TUI talks to the agent through the `tui.Agent` interface, so a new command that
  needs the agent adds a method there and to the test fake. Output goes to the transcript with `say` and
  `sayTable` (dim info entries, never in the model's history). Commands run only between turns.
- **UI tests.** The main screens have golden files (`internal/tui/testdata/*.golden`, plain text). After an
  intended visual change run `go test ./internal/tui -update` and review the diff. The flag goes after the
  package. `TestNoLineIsWiderThanTheTerminal` guards the layout at several widths; colours are tested in
  `theme_test.go` because the goldens have none. To see the real colours, dump `View().Content` and convert the
  ANSI to HTML.
- **Instruction files** (`agent/projectfiles.go`) go to the model's server without a question, so a project's are
  stat'ed and opened only through the repository's `os.Root`, and only regular files are opened. Tests pass `""` as the
  user directory, or set `XDG_CONFIG_HOME`: never read the real one.
- **System prompt.** The text lives in `internal/agent/prompt.md.tmpl` (embedded, `text/template`); change the
  wording there, and add new facts about the session through `promptData` in `prompt.go`. Do not mention tools
  that are not registered yet.
- **Budget and summaries.** `budget.go` holds the budget (`fit` after every round with tools, `dropOutputs`, `shorten`);
  `compact.go` the summary: `planCompaction` cuts at a turn start, `summarize` sends the turns as labelled text with no
  tools, `acceptSummary` refuses a bad answer. The summary is `history.summary`, **never an item**, and `Agent.input`
  puts it first in every request; `undo`, `rewind` and `reset` need no special case for it. Anything the agent does on its
  own is reported with `Notice`. History changes only in `save`, `undo`, `reset`, `compact` and `Resume`.
- **Sessions.** `internal/session` knows files, not meaning: `File{Items []Item{Kind, CallID, Raw}}`, atomic `Save`
  (temporary file in the same directory, then rename), `Load` by name, `List`, `Latest(dir)`. The agent
  turns its history into items (`persist`) and back (`Resume`, `itemFromFile`; `ResumeSession(id)` is the same for a running UI, between turns, and `/sessions` is its picker in `tui/picker.go`, which also deletes: `DeleteSession`, never the session in use); messages and results are rebuilt from
  their text so shortening and summaries treat them like new ones, and the rest is replayed raw. Every save checks the file's modification time against the one it wrote last (`Store.Stamp`) and forks to a new file if another process has written it. `persist` runs at the
  end of `Send`, before the last event, and after `Undo`, `Rewind` and `Compact` (their errors are ignored: the next save
  writes everything again). `checkpoint` (`turn.go`) writes the turn in progress before its calls run and after them,
  with `lostOutput` for what is unanswered; it never touches `history`, and a new path that runs calls needs it too. The file is named when there is first something to save. `-p` runs never call `EnableSessions`, so they save nothing. **Tests must never touch the real
  state directory:** set `XDG_STATE_HOME` (the `isolate` helper does) or use a temporary `session.Store`.
- **Guards.** `guard.go` holds loop detection (window 10, more than 5 repeats stop the turn) and the warning before it:
  when the newest step has appeared more than twice, the turn's `loopGuard` says so and `Agent.loopNote` is appended to the
  instructions (after the todo list) until the model takes a different step or the turn ends. `run` holds what belongs to
  the whole turn (budget check, summary, recovery), `round` one model call and its tools; the stream idle timeout is a field
  on `Agent` so tests can shorten it. Cancelling must stay distinguishable from timeouts: only a user cancel
  satisfies `errors.Is(err, context.Canceled)`.
- **Tests use no network.** Point the SDK at an `httptest` server with `option.WithBaseURL` and scripted SSE. The
  fake server in `agent_test.go` scripts one reply per request (`newFakeServer` for streams, `newScriptedServer` for
  HTTP errors and JSON) and has builders for the cases a client must handle: a broken stream, an `error` event, an
  empty, refused, incomplete or failed response, and an API error. Add a builder there when a new case appears. To
  keep a test off the network when the code builds its own client, inject a transport with
  `option.WithHTTPClient` (see `newClient`). Test the TUI through `Update` with synthetic messages.
- **Prompt changes are tested on real models.** Reading a prompt tells you little: tool language in a no-tools prompt
  made some models type calls as text or answer nothing. Compare old and new on scenarios with a pass/fail check each,
  several runs, on the models in use, and pin the sentences the code depends on with tests.
- **Comments explain why**, not what. No line-by-line commentary.
- Config uses `encoding/json`, `config.Expand` (for `${VAR}` in string values, the config file's and the MCP servers';
  not `os.ExpandEnv`, which silently drops an unset variable) and the standard `flag` package only. A program chiron
  starts gets `tools.WithoutAPIKey(os.Environ())`. Never print `api_key` or MCP `headers`/`env` values in logs or errors.

## Code quality

Priorities, in order: simple and easy to read, then easy to extend, then efficient.

- **Obvious over clever.** Prefer plain loops, explicit types and straight-line code. If a reader needs a
  comment to follow the mechanics, rewrite the code; keep comments for the *why*.
- **Modular, not over-modular.** One package per real responsibility (see Layout). No interface until there are
  two implementations or a test needs a seam; no wrapper types, factories or layers "for later".
- **Extend by adding, not editing.** A new tool is a new file that is built with `tools.MustNew` and added to the registry; a new
  front-end consumes `agent.Event`. Adding either must not require changes to the loop.
- **Go conventions.**
  - `gofmt` and `go vet` clean; exported identifiers have doc comments starting with the name.
  - `context.Context` is the first parameter of anything that blocks or does I/O; honour cancellation.
  - Accept small interfaces, return concrete types. Define interfaces where they are used.
  - Return errors; wrap with `fmt.Errorf("doing x: %w", err)`; compare with `errors.Is` / `errors.As`. No
    `panic` outside `main`, tests and `Must...` constructors (like `tools.MustNew`) whose only failure is a
    programming error.
  - No package-level mutable state and no `init()` side effects; pass dependencies explicitly (constructor
    arguments), so tests can substitute them.
  - Every goroutine has an owner, ends when its `ctx` is cancelled, and its channel is closed by the sender.
  - Table-driven tests with `t.Run`; use `t.TempDir()` and `t.Cleanup()`; run with `-race` when touching
    concurrency.
  - Short, lower-case package names; no stutter (`agent.Agent` is fine, `agent.AgentLoop` is not).

## Workflow for every change

1. Write or update tests first when the behaviour is observable.
2. Implement, then run build, vet and test. For a behaviour change, also break the code on purpose and see the
   test fail (a mutation check): a test that cannot fail proves nothing.
3. Review and update `PLAN.md`, `README.md`, `AGENTS.md` and `CHANGELOG.md` if the change affects features,
   architecture or conventions.
4. Commit with a Conventional Commit message (`feat(tools): ...`, `fix(agent): ...`, `docs: ...`). No co-author
   trailer.
5. To release, move the `CHANGELOG.md` entries from `Unreleased` to the new version, commit, tag `v0.N.0` and push
   both. The tag starts `.github/workflows/release.yml`, which tests, runs `scripts/dist.sh` and creates the GitHub
   release with the changelog section as its notes; the script also builds a tag by hand.

## Changelog

`CHANGELOG.md` follows Keep a Changelog 1.1.0 and SemVer. Add entries under `Unreleased` in the same commit as
the change.
