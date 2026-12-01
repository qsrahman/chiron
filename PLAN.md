# chiron — Product Requirements Document

Status: living document. Update it whenever a change affects scope, architecture or phases.
Last reviewed: 2026-11-29 (the tools plan was revised after ergane's plan, after ergane built its tools (section 9.5),
after its later fixes (section 9.6) and after a real run on a C++ project (section 5.9)).

## 1. Goal

A terminal-based AI coding agent written in Go. It talks to the user in a Bubble Tea TUI, uses the
OpenAI Responses API (`openai-go`) and operates on the local machine through tools: file read, write and edit,
shell, web fetch and todo list. It streams output, runs independent tools
concurrently, and can load extra tools from MCP servers. Web search is a small keyless built-in (DuckDuckGo, best effort);
another provider comes through an MCP server (section 5.5). OpenAI's hosted `web_search` tool will not be used.

Non-goals for v1: a GUI, sandboxing of shell commands, multi-agent orchestration, MCP OAuth flows, per-project
config, background jobs, images, a hosted search tool.

## 2. Principles

- **Simple and modular, not over-modular.** Four packages and a `main`; no extra layers. Readable code beats
  clever code, and new tools or front-ends must be addable without editing the agent loop. The detailed Go
  rules are in `AGENTS.md`.
- **Do not hand-roll what a dependency already provides.** Check `openai-go`, the MCP SDK and the standard
  library before writing a utility.
- **The agent core knows nothing about the UI.** It emits events; front-ends render them.
- **Every phase ships code, tests, docs and one commit.**
- **Comments explain why, not what.**

## 3. Decisions

| Area | Decision | Reason |
|---|---|---|
| Language / UI | Go, Bubble Tea v2 (`charm.land/bubbletea/v2`) | Single binary, first-class concurrency, strongest Go TUI ecosystem. |
| API | OpenAI Responses via `github.com/openai/openai-go/v3` | Requested. Typed streaming events and an accumulator are built in. |
| History | Local history, `store=false` | We own sessions, compaction and resume; works under zero data retention. Output items are replayed as-is (including reasoning items) using the SDK's `param.Override` + `RawJSON()` pattern. |
| Safety | Ask before every `write_file`, `edit_file`, `shell`, `web_fetch` and `web_search` (and every MCP call); per-tool "always allow for this session". File tools are confined to the working directory and the temp directory (`os.Root`); run chiron in a project directory. Shell is not sandboxed. See section 5.2. | Predictable and simple. A fetch that does not ask lets an injected page read a file and send it out. |
| Search and listing | No built-in tool: the model uses `shell` (`ls`, `rg`, `find`), and an MCP server can supply read-only ones | Two tools fewer to describe, evaluate and keep right (no `rg` dependency, no `.gitignore` rules). The cost: every shell command asks, so listing and searching ask each time (a session grant covers one exact command). |
| Tool schemas | Generated from Go structs with `google/jsonschema-go` (`jsonschema.For[T]`) | Already a dependency of the MCP SDK; nothing hand-written. |
| MCP | Official `github.com/modelcontextprotocol/go-sdk`; stdio servers (`CommandTransport`) and remote HTTP servers (Streamable HTTP client transport) | Official SDK; tools adapt to our `Tool` interface. Both transports are needed by the config. |
| Config | One file: `$XDG_CONFIG_HOME/chiron/config.json`, else `~/.config/chiron/config.json`. No per-project config. | Requested. `os.UserConfigDir` would give `~/Library/Application Support` on macOS, so the path is built explicitly. Precedence: `--model` > file > defaults; the only environment variable is `OPENAI_API_KEY` (section 6). |
| Model | `gpt-5.4-mini` is the intended default; configurable via `--model` or the config file (the `CHIRON_MODEL` variable is removed in Phase 3.7). | Requested. Model IDs change often, so it is never hard-coded in logic. Confirm the ID against the account when Phase 1 first hits the real API. |
| API key / endpoint | `api_key` and `base_url` in the config, or the `OPENAI_API_KEY` env var (the `OPENAI_BASE_URL` variable is removed in Phase 3.7); no flag for the URL (removed after v0.14.0). There is deliberately no `--api-key` flag (shell history, process lists). The resolved values are passed to the client with `option.WithAPIKey` / `option.WithBaseURL`; an API key is only required when `base_url` is unset. | Lets the agent target OpenAI-compatible servers (for example a local one at `http://localhost:11434/v1`). `base_url` is unset by default, which means the OpenAI API. |
| Secrets in config | `"${NAME}"` in a string value pulls from the environment (only the braced form; section 4.6 and 6). The loader warns when the file is readable by group or others. | Keep keys out of the file where possible. |
| Commits | Conventional Commits, no co-author trailer | User preference. |
| Versioning | Tag `v0.N.0` at the end of each phase | Keep a Changelog + SemVer. |

## 4. Architecture

```
cmd/chiron/main.go     flags, wiring, -p mode, starts the TUI
internal/config/           config file, env and flag precedence
internal/agent/            loop, events, history
internal/tools/            Tool interface + registry; fs, shell, web, todo, ask
internal/mcp/              MCP servers adapted to tools.Tool
internal/tui/              Bubble Tea model / update / view
```

### 4.1 Tool interface

```go
type Tool interface {
    Name() string
    Spec() responses.ToolUnionParam              // JSON schema sent to the model
    ReadOnly() bool                              // true: may run concurrently, never needs approval
    Run(ctx context.Context, arguments string) (string, error)   // arguments: the model's raw JSON
}

// Generic constructor: the schema (google/jsonschema-go) and the argument decoding derive from the Args
// struct. Unknown argument fields are rejected. It panics on a type that cannot be a schema (a programming
// error, like regexp.MustCompile).
func MustNew[Args any](name, desc string, readOnly bool,
    run func(ctx context.Context, a Args) (string, error)) Tool
```

A `tools.Registry` holds the tools (unique names, registration order); the zero value is empty.

Tool failures, an unknown tool name and invalid arguments are all returned to the model as the
`function_call_output` text (`error: ...`), not raised as Go errors, so the model can recover. MCP tools
implement the same interface.

### 4.2 Agent loop

1. Send history + tools with `store=false` and `include: ["reasoning.encrypted_content"]` (implemented in
   Phase 1; confirmed against the real API on 2026-11-29, see section 8).
2. Stream the response (`client.Responses.NewStreaming`), emitting `TextDelta` events. The final
   `response.completed` event carries the whole response, so its output items are used directly;
   `responses.ResponseAccumulator` is not needed.
3. Append all output items to the turn's input unchanged.
4. If there are no function calls, replace the history with the turn's input and emit `Done`. A reply that the output
   limit (`max_output_tokens`) cut off while calling tools does not end the turn: its calls are **not run**, since
   arguments that were cut short can still parse. Each is answered with a note that asks for it again, and is sent back
   with empty arguments (what it had may not be JSON) and without reasoning that nothing follows; the user sees a
   `Notice`. After 2 such replies in a row the third ends the turn as incomplete. They do not count as rounds that may
   have had effects, so a turn with nothing else is not saved, and the loop guard does not see them. (From ergane.)
   **The instructions stay the same for a whole turn,** but for the loop notice, so that a server's prompt cache holds
   (section 4.9).
5. Otherwise split the calls, in model order, into groups: each run of consecutive read-only calls is one
   concurrent group (`sync.WaitGroup`, results written by index); every other call (mutating or unknown) is its
   own serial group. Each call emits `ToolStarted` and `ToolFinished`. (Phase 3, done.)
6. Mutating calls emit `ApprovalRequested` and block on a reply channel (honouring `ctx`) unless the user chose
   "always allow" for that tool. (Phase 4.)
7. Append a `function_call_output` per `call_id` (in call order, whatever order they finished), then loop.
   A turn has no cap on its model calls (the `max_turns` cap of 25 was removed after v0.10.0): the loop guard below, the
   context budget and Ctrl-C are what bound it.
   If the context is cancelled while tools run, the model is not asked again. Loop detection (Phase 3.5): a
   step is identified by its calls, arguments and outputs; if one step appears more than 5 times among the last
   10, the turn stops with an error and is kept with a closing note. Before that, when the newest step has appeared
   more than twice in the window, the next requests carry a notice in their instructions (the trusted channel; a note
   in the tool result would be data by the prompt's own rule) and the user sees a `Notice`. The notice goes as soon as
   the model takes a different step, and does not outlive the turn. Measured on the configured model with a tool that
   never changes its answer: 6 of 6 turns ended by themselves with the notice and 1 of 6 without it (5 were stopped);
   with a locked file, 6 of 6 both ways, with 14 tool calls against 18. `TestRealAPILoopNotice` repeats it.
8. Each response yields a `Usage` event (input and output tokens). A stream that sends nothing for 10 minutes
   (`defaultIdleTimeout`) is abandoned with a "stopped sending data" error, which is not a user cancellation. It was
   2 minutes until a local model (gemma4:12b-mlx on Ollama) lost a turn after 48 model calls: Ollama sends nothing
   while it reads the prompt (about 8 s per 2,000 tokens there, with 50,000 to read) or while it writes a tool call.

`Ctrl-C` cancels the context of the current turn only. Shell commands run in their own process group so cancel
kills the whole tree.

### 4.3 Events

`TextDelta`, `Usage{InputTokens, OutputTokens}`, `Retry{Reason}`, `ToolStarted{CallID, Name, Arguments}`,
`ToolFinished{CallID, Name, Output, Outcome}` (`CallOK`, `CallFailed`, `CallCancelled`, `CallDenied`),
`ApprovalRequested{CallID, Tool, Summary, Details, GrantKey, Reply chan<- Decision}` (done in 4a.1),
`TodoUpdated`, `Done`, `Error`. The agent returns `<-chan Event`.
Approvals and questions are events with reply channels so any front-end (TUI now, others later) can answer them.

### 4.4 Testing strategy

Tests never touch the network. `openai-go` accepts `option.WithBaseURL`, so tests point the client at an
`httptest` server that replays scripted SSE fixtures. The TUI is tested through its `Update` function with
synthetic messages. Real-API checks are manual and documented in the README.

CI (`.github/workflows/ci.yml`, after v0.14.0) runs `gofmt`, `go mod tidy -diff`, `go vet` (the integration tag too)
and `go test -race` on Linux and macOS, prints the coverage without a minimum, and runs `govulncheck` on each push and
weekly. Dependabot proposes module and action updates. No CI step calls a model.

### 4.5 Approvals, queue and cards (Phase 4a)

- **Which calls ask:** every call to a tool whose `ReadOnly()` is false. Read-only tools never ask and keep running
  concurrently. Mutating calls run one at a time, so at most one prompt is open.
- **Validate before asking:** the arguments are checked first (a JSON object with the schema's required keys). A call
  with invalid arguments, or to an unknown tool, is answered with the error (an unknown tool with the list of
  available ones) and the user is never asked about it.
- **Event:** `ApprovalRequested{CallID, Tool, Summary, Details, GrantKey, Reply chan<- Decision}`. `Summary` is one
  line ("Run a shell command"); `Details` is what is about to happen (a command, a diff, MCP parameters). The reply
  channel is buffered so the UI never blocks sending the answer.
- **Decision:** `Deny`, `Allow` (once) or `AllowSession`. `AllowSession` is remembered by tool name plus `GrantKey`,
  so for `shell` it covers that command and not "any shell"; tools without a key are granted per tool.
- **Tools describe their own prompt** through an optional interface, so Phases 5 and 6 supply a diff or a command
  without changing the loop. Tools that do not implement it get a generic prompt showing the arguments.
- **Denial:** the model gets `error: the user denied this call; do not retry it or work around it` and the card shows
  it as denied. Cancelling the turn abandons an open prompt (the call is reported cancelled, not denied).
- **Non-interactive mode:** with `-p` nobody can answer, so a mutating call is denied with the usual denial text unless
  `--yes` was given, which allows every call for that run. There is no per-tool list.
- **Grants last until the program exits** and survive `/reset` (a reset clears context, not permissions). There is no
  `auto_approve` list for built-in tools (section 6: approval is not configurable); MCP has its own (4b.1).
- **What the user approves is what runs:** `Details` is shown without the usual sanitising: control characters appear as
  visible escapes (`\x1b`, `\r`), long details are never cut (the modal scrolls) and a size line says how big they are.
  The denial text is fixed; there is no note to the model.
- **Stray keys:** the modal ignores every key but Ctrl-C for 500 ms after it opens, so type-ahead (a "y" in the middle
  of a word) cannot answer it. A window too small for the modal gets a screen no taller than itself.
- **Modal (TUI):** a rounded, primary-coloured dialog centered over the transcript (lipgloss `Layer`/`Compositor`),
  scrollable when the details are long. Options: Allow, Allow for session, Deny, with **Deny preselected** so an
  answer by reflex refuses; keys `y`, `s`, `n`/`Esc`, arrows and Enter. A prototype of the overlay comes first; if
  `Layer`/`Compositor` does not fit, fall back to an inline panel that replaces the input box.
- **Queue:** Enter while a turn runs adds the text to a queue shown above the input; when a turn ends without error the
  next prompt is sent. Ctrl-C cancels the turn and drops the queue, and the UI says how many were dropped. After a turn
  that fails on its own the queue is held (a notice says how many are waiting) so a broken server is not hit once per
  prompt; the next Enter sends the first. Up on an empty input pulls the last queued prompt back into the input.
  Commands are never queued (they stay refused during a turn).
- **Expandable cards:** the model keeps a selected card index; Tab / Shift+Tab move it when the input is empty;
  Enter or Space toggle that card; Esc clears the selection. Closed cards (the default) show only their header, with
  the line count and duration at the right end (and one line of an error), expanded ones show the whole output (still width-clamped, at most the 20 KiB the agent keeps) and the viewport scrolls to keep the selected card in view.

### 4.6 MCP client (Phases 4b.1 and 4b.2)

Informed by a read of muagent's `mcp_client.py` and `mcp_hub.py` (Python; see section 9.2).

- **Transports:** stdio via `mcp.CommandTransport` (shortened `TerminateDuration`, about 2 s, so quitting never hangs)
  and remote servers via `mcp.StreamableClientTransport` with our own `http.Client`. No OAuth, no sampling, no
  elicitation (no such capabilities are declared, so servers do not ask).
- **Trust:** the server's own `readOnlyHint` is **ignored**: a server can claim anything about itself. Every MCP call
  asks for approval unless the tool is listed in that server's `auto_approve`. Because nothing is declared
  read-only, MCP calls run one at a time.
- **Prompt:** the adapter describes its own calls (`tools.Describer`): the summary is `server → tool`, the details are
  the pretty-printed arguments (those that fit on a line of 200 characters first, then the long ones, so a file's
  path is in sight before its content; until v0.12.0 strictly the model's order), and a muted line under them says
  where the server runs (its command, or the host of its URL), so the user sees which program receives the call. The server's own description is not shown there. For
  this `tools.Prompt` gets a `Source` field that the dialog shows. **Allow for session covers that tool with any
  arguments** (an empty grant key), listed by `/tools`; there is no per-server grant.
- **Descriptions** and schemas go to the model as the server gives them (only results are treated as untrusted data).
- **Process environment:** a stdio server inherits the environment of chiron, without `OPENAI_API_KEY`, plus its own
  `env`, which may name the key. Until v0.14.0 it inherited the key too (a user decision, reversed after a review: the
  server is often a package just downloaded, and the shell already withheld it). Everything else is inherited; an
  allow-list stays possible later.
- **Remote servers:** the URL must be https unless it points at loopback, and may not contain credentials. The
  configured headers are sent only to the configured origin: redirects to another origin are refused, and the
  header-adding `RoundTripper` checks the host of every request itself (Go's default client forwards custom headers
  across a cross-domain redirect; it strips only `Authorization`, `Cookie` and `WWW-Authenticate`).
- **Stderr:** a stdio server's stderr goes to a private log file (mode 0600, under the user's state directory, emptied
  at each launch and appended to on a restart), never to the terminal, which would corrupt the TUI. The status shows
  the log path.
- **Config values:** `${NAME}` in `command`, `args`, `env`, `url` and `headers` is expanded strictly: an unset variable
  is an error that names the variable and where it is used (never the value), the expanded text is not scanned
  again, and that server fails without stopping the others. (The top-level `model` and `base_url` are as strict, and
  must not end up empty; `api_key` takes nothing for an unset variable.) Server names may only use letters, digits, `_` and `-`.
- **Connecting:** all enabled servers are launched before any is waited for, connect and list their tools in
  parallel, each with its own deadline of `startup_timeout` seconds (default 30, since `npx` downloads a package on its
  first run; until v0.11.1 all shared 10 s). The longest deadline bounds the wait; `--no-mcp` starts none for a run, in
  the TUI and with `-p`. The chat opens at once and shows "connecting"; a
  prompt sent before they finish waits (up to that deadline) so the model sees the tools. Failure notices reach the
  TUI as messages, never printed over the screen. The registry is built once from the servers that connected in time;
  a late or failed server stays out for the session, and tool-list change notifications are ignored.
- **Lost connection:** the connection is watched with the SDK's `KeepAlive` and `Wait`. After a server dies, the next
  call starts it again, at most 3 times per session; the call that found it dead fails and is not repeated, since it
  may have done part of its work. Restarting does not change the registry: if the restarted server no longer has a
  tool, that call fails with the server's error text.
- **Tool adapter:** `server__tool`, characters outside `[a-zA-Z0-9_-]` replaced by `_`, cut to 64 characters. Names
  are made unique across servers with a numeric suffix (`a` + `b__c` and `a__b` + `c` would both give `a__b__c`) and
  are assigned in sorted server order after every server has answered, so they never depend on who was faster. A name
  the API rejects fails the whole request, so this matters. Schemas pass through, with an empty `properties` added
  when missing. Arguments are checked only for being a JSON object with the schema's required keys; types are left
  to the server, whose own errors go back to the model as text.
- **Config extras:** `tools: ["a","b"]` exposes only those tools and is an error for a name the server does not have
  (a typo would otherwise offer nothing, silently); the count of hidden tools is shown in the status.
  `instructions: true` adds the server's own usage notes to the system prompt, framed as notes from the server and not
  as orders, cut to 4000 characters. Without it they are not used.
- **Results:** text parts joined; structured content used when there is no text; images and audio become a short
  placeholder (`[image: image/png, 12 KB]`); resource links keep their URL; embedded text resources are included.
  `isError` becomes a tool failure. Output goes through the agent's central 20 KiB cap like every tool result (cut with a
  note); each call has a timeout of `call_timeout` seconds (default 300; 2 minutes until v0.12.0, which cut off
  builds), a call it ends tells the model so and names the setting, and cancelling the turn cancels the request.
- **Shutdown:** servers close in parallel (closing one can take seconds), including servers that failed to start.
- **Cards:** MCP calls show as `server → tool`, not the mangled name.
- **Built-in clash:** a built-in tool with the same name as an MCP tool is kept and the MCP tool is left out with a
  notice (a built-in name containing `__` could clash).
- **Status:** a line per server at startup (connected with N tools, hidden count, or the error, never a secret) and a
  count in the header. The `/servers` and `/reconnect` commands arrive with this phase (the slash-command framework is Phase 3.8); a reconnect
  applies between turns so a turn's tools never change under it.
- **Limits to respect:** OpenAI function names allow `[a-zA-Z0-9_-]`; the docs I found give a 64 (chat) or 128
  (responses) character maximum and at most 128 tools per request. If a configuration exceeds the tool count, extra
  tools are skipped with a warning. (Native namespaces and `tool_search` exist on newer models and are the way out
  for very large tool sets, not used now.)
- **Tests:** `mcp.NewInMemoryTransports()` with a test server; the test binary re-run as a stdio server (including one
  that exits, for the restart rule); an `httptest` server with the SDK's streamable handler to check that headers
  arrive, that a cross-origin redirect does not carry them, and that no secret appears in errors or logs.

### 4.7 Turn semantics and context (Phases 3.7 and 9)

From a read of muagent's `agent.py`, `context.py`, `compaction.py` and `TURN.md`.

**What must stay true** (pinned by tests and listed in AGENTS.md):

- The history changes in a few places only: save a turn, undo (used by retry), reset, compact. A turn in progress
  works on a copy.
- Every function call has its output before anything is sent or saved, and an output never outlives its call; calls
  and outputs are dropped together.
- User and assistant messages alternate in the saved history; a turn is saved with a reply or a closing note, or not
  at all.
- The newest user message and the summary are never trimmed away.
- The agent prints nothing and imports no UI; the TUI shows what events say.

**How a turn can end:**

| Ending | Saved? | You see |
|---|---|---|
| the model answers | whole turn | the reply |
| cut off after some text (`incomplete`) | the partial reply | the text, then the reason |
| cut off at the output limit while calling tools | asked again, the calls not run; the third in a row ends the turn: saved with a note only if a round had run tools | notice, then the reply, or the reason |
| failed, refused, no text, other status | nothing, unless a round already ran | the matching message |
| empty reply | retried once, with a notice | notice, then the reply |
| stream breaks (no final event, no `error` event, or connection lost) | retried up to twice if nothing ran | notice, streamed text cleared, reply |
| the server reports a passing fault (an `error` event, an `error` object in the stream or a failed response; overloaded, rate limit, server error) | retried up to twice, after 2 s and 4 s; then as a failure | notice, streamed text cleared, reply |
| any other fault reported in the stream | as a failure (the same request would get the same answer) | the server's reason |
| loop stop, idle timeout | whole turn with a closing note | the message |
| context budget exceeded after shortening | whole turn with results dropped, closing note | the message |
| cancelled (Ctrl-C) | after a completed round: whole turn, open calls answered as interrupted, closing note; before: nothing | `Cancelled` |
| API or network failure | after a completed round: whole turn with a note; before: nothing | the described error |

**Context budget and compaction (Phase 9):** a budget `max_context_tokens` (default 65,536) counts the whole request:
instructions, tool definitions and history, not the reply. It is meant to sit well below the model's real window.
Tokens are estimated at about 4 bytes of UTF-8 each (the opaque encrypted reasoning content left out) and corrected
with the server's `usage.input_tokens` when present. That count includes the tool work of the turn before, which saving
the new turn drops: its estimate is taken off, for the size shown and for the trigger of a summary.

- **In a turn,** after each round with tools, if the next request would pass the budget: first drop the reasoning, calls
  and outputs of earlier turns, which saving this turn drops anyway (without this, the turn after a long one failed
  after one call: 49,000 tokens of the one before, most of them the contents of files it wrote). Then shorten tool
  results of earlier rounds, oldest first (a result over 8,000 characters keeps its first 4,000 and last 1,000 with a
  note that says how much is hidden and that the tool can be called again), then replace what is still too much by a
  placeholder, until the request is at three quarters of the budget; if outputs are not enough for that, replace the
  arguments over 500 bytes of earlier rounds' calls (not `todo`) by `omitted_to_fit_context` naming each and its size, a
  key no built-in tool accepts, so a model that copies it is refused instead of writing a placeholder into a file. This
  is the one other place besides a cut-off reply where a response item is changed. In a measured turn of 88 calls, file
  contents in `write_file` and `edit_file` calls were 31,000 of 38,000 tokens. Then shorten the latest round's results;
  only if even that does not fit the budget, keep the turn with a note and stop. Freeing only what was needed was
  measured on a local model: nearly every later round cut again, each cut lost the server's prompt cache from the first
  changed item, and the next reply took 4 to 5 minutes. Cutting further means the model may have to repeat a call for a
  result.
- **Before a turn, if `auto_compact` is on (it is off by default: a summary is an extra model call that rewrites the
  history, so it is the user's choice; `/compact` does it on request),** and the next request would pass `compact_at`
  (0.75) of the budget, summarise the oldest turns with
  the chat model, keeping about `keep_recent_tokens` (15,000, at most half the trigger) of the newest verbatim, cutting
  at a turn start so a call stays with its output. The turns go to the model as labelled text, not as a conversation
  to continue, with no tools. The answer has fixed headings (goal, constraints, progress, decisions, requests in
  order, exact references, next steps); an `<analysis>` scratchpad is dropped and a missing `<summary>` tag forgiven,
  since not every model writes it. The previous summary is an input, so there is always one summary. A summary that is
  empty, has no headings, is longer than what it replaces, or hit the output cap is refused, and the history stays
  whole. After 3 failures in a row summaries pause until `/compact` works.
- **The summary** goes first in every request as a user message that says it is notes about what happened and not
  instructions (it may repeat text from a web page that tried to give orders). It is not an item of the history, so
  `/undo` and `/retry` keep working on later turns.
- **A server that refuses a request as too long** (HTTP 400 or 413, or a fault inside the response, with
  `context_length_exceeded` or similar wording; wording about a rate limit does not count)
  gets one retry: summarise before the first round, otherwise shorten earlier results.

### 4.8 Slash commands (Phase 3.8 onwards)

From muagent's `commands.py`, the completer in `repl.py` and `tests/test_commands.py`.

- **Definition:** `Command{Name, Description, Args, Handler}`. The name matches `/[a-z][a-z0-9-]*` (the slash means a
  plain prompt can never be mistaken for a command; lowercase means the typed word can be lowercased before lookup).
  The description is one short line (under 90 characters). Duplicate names are an error found by a test, not a panic at
  run time. Aliases are separate entries (`/exit`, `/quit`). The handler returns a message, which may be empty, and an
  error.
- **Dispatch:** trim the line; split at the first space; lowercase the word; the rest is the argument, trimmed, case
  kept. A **lone** `/word` that is not a command gives `Unknown command: /rest. Type /help to list commands.` and is
  not sent. A line with more words that starts with `/` is a prompt. A handler error is shown as `Command error: ...`
  and the session goes on.
- **While a turn runs** every command is refused with a message ("wait for the turn to finish, or press Ctrl-C").
  Nothing is queued: a queued `/reset` or `/model` could apply a change the user no longer wants.
- **Suggestions:** an inline list above the input while the line starts with `/` and has no space yet: matching
  commands, sorted, each with its description. After the name, the command's argument source supplies the words
  (a fixed list, or a function of live state such as the servers that failed). Commands that take free text (`/model`)
  suggest nothing. Plain text never opens the list.
- **Output:** info entries in the transcript, dim, one line for a message or aligned rows for a table (label column
  and text column, long text wrapped under its column). They are not part of the model's history.
- **Behaviours to keep (each pinned by a test):**
  - `/retry` drops its own exchange first (a partial reply that was kept, or nothing after a failed turn) and resends
    the prompt; `Nothing to retry` with no prompt. After `/undo`, `/retry` must not remove an older exchange.
  - `/undo` removes the last exchange (`Last exchange removed` or `Nothing to undo`).
  - `/reset` forgets the history (and the summary); `/clear` clears the transcript view only.
  - `/model` shows the model, or switches it keeping the name's case; the next request uses it.
  - `/effort` shows `model default` or the level; sets a level case-insensitively; `default` leaves it out; an unknown
    level is rejected with the list of valid ones.
  - `/context` rows: instructions, tools (N), history, total (marked `~` while estimated, or "counted by the server"
    when the server's count of the last request still holds), last request.
  - `/config` (after v0.14.0) lists model, effort, budget, `auto_compact` and approvals from the agent, then the rows
    the front-end was given at start (`tui.Info.Config`, built in `cmd`), which hold no secret: scheme and host of the
    server, where the key came from, MCP server names.
  - `/help` lists every registered command, sorted, in aligned columns wrapped to the width, then the keys that work.
  - `/tools` (4a.1): groups tools into run without asking, allowed this session, ask first; `Tools: none` when empty.
  - `/servers` and `/reconnect` (4b.2): see section 4.6.
- **Settings are read where used,** so `/model` and `/effort` take effect on the next request. The agent exposes
  `SetModel` and `SetReasoningEffort`, which are only called between turns.

### 4.9 Todo list (designed from ergane's `todos.py`)

- **Tool:** `todo` with `todos: [{content, status}]`; statuses `pending`, `in_progress`, `completed`, `cancelled`. Every call
  replaces the whole list, an empty list clears it, and sending the list that is already there changes nothing. A list
  with two `in_progress`, an empty or over-long step (200 characters), an unknown status or more than 30 steps is
  refused with a text that says how to fix it, and the old list stays. Fields the tool does not know (`activeForm` from
  other agents' lists) are ignored: a real model sent one, and refusing it cost a round for nothing.
- **Approval and order:** the tool is `Trusted` (never asks) and not read-only, so two calls in one response run one at a
  time in the model's order and no lock is needed (the loop waits for the call).
- **Offered with another tool only** (`Agent.RegistryFor`), so a chat without tools stays a plain chat; the with-tools
  prompt, which carries the one bullet about it, is used exactly then.
- **Kept in view:** the list lives on the `Agent` (`tools.TodoList`). The model reads it in the call that set it, while
  the history holds that call. Once it does not (the history keeps the calls of the newest turn only, and a summary
  drops more), a list with an open step is appended to the instructions (`currentInstructions`, also counted by the
  budget). This is decided as a turn begins and holds for the whole turn: up to v0.13.0 the list was in the
  instructions of every request, and each change of it made a server read the whole conversation again instead of
  using its prompt cache (from ergane). A refused call and a result dropped to fit the budget do not count as holding
  the list. How much a cache saves was not measured; chiron sends no `prompt_cache_key`.
- **Measured** for that change, with a list that arrives through the instructions and a task to finish it: finished in
  30 of 30 runs, against 29 of 30 before (`TestRealAPITodoCarriedOver`).
- **Events and UI:** `TodoUpdated{Items}` after a round that changed the list; a panel above the input while a step is
  open; `/todo` prints the list. The generic card of the call stays.
- **Sessions:** saved in the session file (`todos`, optional, the format version stays 1); `Resume` restores it, and a
  session saved without one clears the list in memory. `/reset` clears it; `/undo` and `/retry` leave it, as they leave
  files. (ergane does not save its list.)
- **Measured** on the configured model with an echo tool next to it: for a task of dependent steps it used the list in 3
  of 6 runs with the bullet and 2 of 6 without; for a question and for one call, in 0 of 12 runs. The bullet is
  conservative on purpose; `TestRealAPITodo` (integration tag) repeats the measurement.

## 5. Tools (v1)

Revised twice after ergane, a sibling project: first from its tools plan (drawn from opencode, pi, codex and
workshop-mcp), then from what it learned by building the tools and evaluating them on real models (section 9.5), with its later fixes added (9.6).
All of them are built: `todo`, the file tools (`read_file`, `write_file`, `edit_file`), `shell`, `web_fetch` and
`web_search`.

| Tool | Read-only | Notes |
|---|---|---|
| `read_file` | yes | A text file only (UTF-8, no NUL byte; a directory or a binary file is an error that says what to use: a shell command such as `ls` for a directory). Each line starts with its number as `12\| ` (decided by the comparison of section 5.10); `offset` and `limit`; the output is cut by size (about 16,000 characters, not by a fixed number of lines) with a footer that names the offset to continue from; a line is cut at 10,000 characters; a missing path suggests the nearest name. |
| `write_file` | no | Create or overwrite; parent directories are created; refuses a symlink, a directory or another file that is not regular; over an existing file it needs a read of that file in this session and fails if the file changed since (creating a file, or writing or editing one already read, updates what was seen; section 5.9). The model reads one line back; the diff goes to the approval prompt. |
| `edit_file` | no | One change per call: `path`, `old_text`, `new_text`, `replace_all`. Exact match, then normalized (section 5.3). No read is required first: finding `old_text` shows the model knows that text. A call that cannot succeed is refused before the user is asked. The model reads one line back (`Edited path (2 replacements)`). |
| `shell` | no | `command`, `cwd`, `timeout_s`; one fresh process per call (section 5.4). |
| `todo` | no (trusted) | Whole-list replace, one `in_progress`; never asks, runs alone; panel in the TUI, saved with the session (section 4.9). Done after v0.9.0. |
| `web_fetch` | no | Asks before each call (section 5.5). SSRF-safe client, pages of converted text, 5 MB cap, 30 s. |
| `web_search` | no | Keyless: a form POST to DuckDuckGo's HTML endpoint, best effort; `query` and `max_results` (1 to 20, default 10). Asks before each call. On by default (`--no-builtin` switches every built-in off). Another provider through an MCP server (section 5.5). |
| MCP tools | no | Namespaced `server__tool`; every call asks for approval unless listed in the server's `auto_approve`. The server's own read-only hint is ignored. |

Six built-in tools and `todo`; OpenAI suggests fewer than 20 at the start of a turn, and every definition
is paid for in every request: measure them with `/context` once they exist. They are on by default;
`--no-builtin` leaves them out of a run. `todo` stays whenever any tool is offered, an MCP one included (`Agent.RegistryFor`, as today), so a chat with no tools at all is still the plain chat. There is no per-tool
list: to leave one out, do not use it (it asks first, or is not read-only); with no built-in tool and no MCP server chiron
is the plain chat, with the prompt that has no tool language.

### 5.1 What chiron's loop asks of every tool

1. **A tool result over 20 KiB loses its middle** (`maxOutputBytes`; the start and the end are kept, errors included;
   until v0.12.0 the end was cut and errors were not cut at all). Each tool caps itself lower, at about 16,000
   characters, so that nothing of its own result is lost; a test proves that every footer survives the global cut.
2. **`ReadOnly()` decides whether a tool asks,** and read-only calls of one response run at the same time. Such a tool
   honours its context and is safe to call from several goroutines.
3. **A tool that needs a setting** is built in `main` with it and offered only when it is set, next to
   `Agent.RegistryFor`.
4. **Credentials live only in the user's own files** (`config.json` holds the API key). The file tools are confined to the
   roots, and chiron's own directories are not singled out (section 5.2).
5. **Guidance about a tool goes in its description,** not in the system prompt, with one exception found by evaluation
   (section 5.7). A prompt change needs real-model tests.
6. **Names and descriptions are checked when the tool is made:** `MustNew` refuses a name outside `[A-Za-z0-9_-]{1,64}`
   (the API refuses a request with any other) and an empty description, and a test requires a description on every
   parameter of every built-in.
7. **Descriptions follow OpenAI's advice** for function definitions (section 5.8).

### 5.2 Security design

- **Roots.** `os.Root` (standard library since Go 1.24) opened on the working directory and on the system temp directory.
  It refuses `..` and symlinks that leave the tree and is safe from several goroutines, which replaces the hand-written
  realpath checks of other agents. A symlink inside a tree must be relative; an absolute one is refused with a message.
  Everything else is refused, with a message telling the model to ask the user. The temp directory is where scratch scripts
  and the saved output of `shell` go (section 5.4).
- **No deny list (decided).** chiron's own config and state directories (the API key, the prompt history, the saved
  sessions) are not refused by the file tools: `shell` can read them whatever those tools do, so a list would protect only
  part of the surface, and the roots are the protection. The residual risk is stated, not hidden: with the working directory at
  the home directory, `read_file`, which does not ask, can return `config.json`. Run chiron in a project directory; the README
  says so. (An earlier draft kept a deny list because `shell` asks and `read_file` does not; the author chose ergane's rule.)
- **Writes** use the root's own file calls, create files exclusively where they must be new, never follow a symlink, and
  replace a file by writing a temporary file in the same directory and renaming it, keeping its mode and, for a text file,
  its byte order mark.
- **The environment of `shell`.** Everything is inherited except `OPENAI_API_KEY`, the secret chiron holds. Variables the
  user exported for MCP servers (`${NAME}` in the config) are the user's own environment and stay: stripping them would
  break `git` and `gh` when the same token serves both (ergane's decision 13, after weighing a name pattern as dcode does).
  The README says so. MCP servers inherit the same (section 4.6).
- **Exfiltration.** Reads that never ask plus a fetch that never asks would let an injected page tell the model to read a
  file and send it out. That is why `web_fetch` asks, and why it is not read-only.
- **The approval prompt shows the change.** For `edit_file` and `write_file` `Describer.Details` is a unified diff computed
  without writing (`go-udiff`, already in the module graph), against the existing file or, for a new one, its start. The
  preview and the edit are one plan, so the preview is what is done. The model is told one line; the user reviews the diff.

### 5.3 `edit_file`

- Paths, for every file tool: `~` is expanded and an absolute path is turned into one relative to its root before
  `os.Root` sees it, since a root's methods refuse absolute paths. Both spellings of a root count: on macOS `$TMPDIR` is
  under `/var`, a symlink to `/private/var`.
- Try `old_text` exactly. If it is not found, try again after normalizing both sides: trailing whitespace on each line,
  smart quotes, Unicode dashes and spaces (opencode and pi both ship this, which is the evidence that it matters). A
  normalized match replaces the file's own text and keeps its indentation and its line endings (CRLF stays CRLF; a file
  with mixed endings is written back with its dominant one) and its byte order mark.
- More than one match is an error that names the line numbers, unless `replace_all`. No match is an error that shows the
  lines of the file closest to the start of `old_text`, by a simple similarity score (standard library only).
- Details ergane found by testing: an `old_text` of only whitespace matches only exactly (normalized, it would equal any
  blank line); two matches that overlap are two matches, so ambiguous; a normalized match takes the unchanged first and
  last lines from the file, not from `new_text`, and keeps the blank lines `new_text` ends with beyond those of
  `old_text`; an edit that leaves the file as it was is an error.
- Refused with a reason: an empty `old_text`, `old_text` equal to `new_text`, a file with a NUL byte or invalid UTF-8,
  a file over 8 MiB (use the shell).
- **A call that would fail never asks.** The matching runs in `Validate`, which `execute` calls before the approval, so the
  model gets the error and the user is not asked about an edit that cannot be made. (Ergane asks first and shows in the
  preview that it would fail.) `Run` matches again, since the file may have changed meanwhile.
- Left out on purpose: `edits[]`, a dry run, the diff in the result, and re-indenting the replacement.
- **No patch tool, for any model.** Opencode gives GPT-5 and later models `apply_patch`; ergane decided on `edit_file` only,
  one mechanism for every model, and so does this plan. If an evaluation shows a model doing clearly worse, the description
  is tightened first.

### 5.4 `shell`

- `sh -c` in a fresh process each call, stdin from `/dev/null` (a command that reads it sees end-of-file instead of
  hanging), its own process group, stopped as a group (SIGTERM, then SIGKILL after a short grace) on timeout (default
  120 s; `timeout_s` may raise it, up to 3600, or a long build could never finish) or on
  cancel (`exec.Cmd.Cancel` with `WaitDelay`, which also ends the wait for a child that left the group and still holds the
  output pipe: ergane's `run_command` hung there). The environment is the one in section 5.2.
- Output: stdout and stderr together; a line `exit N` when the code is not zero; stderr labelled when there is any;
  terminal escape codes stripped (`charmbracelet/x/ansi`, already in use); a line rewritten with carriage returns (a
  progress bar) reduced to its last version; binary output replaced by a note; and over about
  16,000 characters the head (a quarter) and the tail with a line saying how much was left out, because a failing build
  prints its verdict last.
- **The whole output is saved to a file in the temp directory** and the note names it, so the model can read the middle with
  `read_file` instead of running the command again. A first plan here (and ergane's) had no such file, to avoid tracking and
  deleting it; ergane reversed that after reading pi and opencode, which both save it, and the temp directory is a root, which
  answers the earlier objection that a file in the state directory could not be read. Files are named by the process and
  the call, kept in one directory, and those older than a day are removed when chiron starts.
- Every command asks (no read-only allowlist in v1), with the command as the grant key. No background jobs in v1: the
  description tells the model to use `cwd` and not `cd x &&`, and not to start a server or a watcher, which would run until
  the timeout. At most 10 MB of each stream is kept: a command that
  writes more is a runaway (`yes`), so it is stopped and the note says so.

### 5.5 Web tools

- **`web_fetch` asks before each call,** with the host as the grant key, so "Allow for session" covers that host only. A
  URL that appears in the user's own messages may be allowed without asking (the rule of Ollama's app, section 9.5): a
  refinement to try in Phase 8.
- **The client is SSRF-safe:** http and https only; the type of the response is checked before the body is read, and
  binary is refused; the dialer's `Control` hook checks the address actually connected to, so a DNS answer that changes
  cannot get past it, and it asks `code.dny.dev/ssrf` (a maintained list of the special-purpose ranges, used as the
  dialer's `Control`), not tables of ranges that we would have to keep right. The standard library alone is not enough: a
  check of `netip.Addr` (tried) calls `100.64.0.0/10` (carrier-grade NAT, where Tailscale lives), `198.18.0.0/15`,
  `192.0.0.0/24`, `2001:db8::/32` and the NAT64 prefix global unicast and lets them through. Check the package's upkeep
  when it is added. ergane wrote ranges and charset sniffing and a depth guard, then deleted them for `is_global`,
  `UnicodeDammit` and a catch of the recursion error. Every redirect hop is checked, at most 10; the body is read through `io.LimitReader` after decompression
  (5 MB); 30 s and the turn's context. Both layers stay: the question protects against a bad URL the user approves by
  reflex, the filter against an address that should never be reached. Loopback and private addresses, a local
  development server included, are refused by default (decided); the config setting `allow_private_fetch` allows them.
- **No proxy:** the transport's `Proxy` is nil, set on purpose and tested. Through a proxy the dialer's check would see
  the proxy's address and not the target's.
- **Content:** ask for `text/markdown` first. From HTML take `<main>` or the single `<article>`, drop navigation,
  footers, scripts and hidden elements, and make links absolute. A page is kept for a few minutes, so reading it in
  parts fetches it once and every part is of the same page.
- **Output:** HTML to Markdown (`html-to-markdown/v2`), other text as it is (the charset from the header, or `x/net/html/charset`
  when it is missing); `start_index` and `max_length` page the converted text and the footer names the next index; the
  description says the result is untrusted. `robots.txt` is not consulted (a fetch the user directed, not a crawler; opencode,
  pi, codex and ergane do not either).
- **`web_search` is a small keyless built-in (decided), and `web_fetch` is built in too.** Fetch is the one that can be steered
  to an arbitrary URL and gains from what only chiron can do: a grant per host, a question skipped for a URL the user typed,
  an address check on the connection, and no Node or `npx` at start. Search works without a key by reading DuckDuckGo's HTML
  results, designed from ergane's tool (about 70 lines, written from the page and not copied, since the project that showed
  the approach is MIT-licensed and any copied line would need its notice). MCP search servers (the author's `toolbox` has
  Brave) stay the way to use another provider, and the README says how.
  - **The request:** a form POST to `https://html.duckduckgo.com/html` with `q`, `kl` (region, empty) and `kp` (safe search,
    moderate), an honest user agent (`chiron/<version>`) and a 15 s timeout.
  - **The parse:** `github.com/PuerkitoBio/goquery` (CSS selectors over `x/net/html`; needs Go 1.26 or newer): each result's
    title link and snippet; results of class `result--ad`, or whose link is DuckDuckGo's `/y.js`, are ads and skipped; a link that cannot be
    parsed loses only its own result; a link of the form `//duckduckgo.com/l/?uddg=...` is
    unwrapped to the real URL. The output is numbered: title, URL, snippet.
  - **A block is said aloud.** DuckDuckGo answers a client it dislikes with an empty page and status `202`, not an error. A
    `202`, `403` or `429`, or an empty body, returns "search was refused or returned nothing, try again later", never "no
    results". A parsed page with no results says there are none.
  - **Measured by ergane** (three runs each): an honest user agent got `200` and ten results every time; browser-like
    headers (a Chrome user agent with `Sec-Ch-Ua` and `Sec-Fetch-*`) got `202` and nothing. So no spoofed headers, and no TLS
    impersonation, which evades bot filters and would add a native dependency.
  - **It asks before each call** (the query leaves the machine, and a page can tell the model what to search for), and its
    results are third-party text, labelled untrusted in the description.
  - **Risk, accepted:** the endpoint is not an API, so the tool can break or be blocked without notice, and DuckDuckGo's terms
    were not checked. It is best effort and offered by default; `--no-builtin` switches it off with the other built-ins, and an MCP search server is
    the reliable route.

### 5.6 Libraries

| Need | Use | Instead of |
|---|---|---|
| Confinement, symlinks, `..` | `os.Root` (standard library) | a hand-written realpath check |
| Regular expressions | `regexp` (RE2: matching is linear, so a model's pattern cannot hang the search, which ergane's Python needed a time limit for) | a time limit |
| Unified diff | `go-udiff` (already in the module graph) | a diff of our own |
| Process group and timeout | `syscall.Setpgid`, `exec.Cmd.Cancel`, `WaitDelay` | a process library |
| Escape codes | `charmbracelet/x/ansi` (already in use) | a regexp |
| HTTP and the SSRF check | `net/http`, and `code.dny.dev/ssrf` as the dialer's `Control` | a client library, tables of IP ranges, a `netip` check alone (it passes CGNAT and other special ranges) |
| HTML to Markdown | `github.com/JohannesKaufmann/html-to-markdown/v2` (MIT, maintained) | writing a converter |
| Parsing the search results page | `github.com/PuerkitoBio/goquery` (stable API, active; it brings `cascadia`) | a regexp over HTML, a hand-written tree walk |

Later or only if needed: a readability extractor if the converter's output is poor, `robotstxt` if the decision changes. Kept custom:
the SSRF-safe dialer, the edit normalizer and the output capper.

### 5.7 Verification

- A test that every parameter of every built-in has a description, and that every footer survives the 20 KiB cut.
- Confinement: `..`, a sibling with the same prefix (`/work` and `/work-other`), a symlink out, an absolute symlink.
- File edge cases ergane met: a named pipe in the tree (it blocked the search for ever, so only regular files are read), a
  file with one enormous line (reads are bounded), a byte order mark and mixed line endings kept, a write to a directory.
- The approval preview: the diff is shown, it is the edit that is done, nothing is written before the answer, and an edit
  that cannot succeed does not ask.
- Fake HTTP servers for fetch, never the real network: HTML, JSON, binary, a redirect to a private address, an oversized body.
- `web_search` on a saved results page: ordinary results, an ad, a `uddg` redirect and no results; a fake server answering
  `202`, `403`, `429` and an empty body each gives the "refused" message and never "no results".
- `edit_file`: each case of section 5.3's details. Paths: `~`, an absolute path inside each root and spelled through
  the `/var` symlink. `shell`: a progress bar, a runaway, a command that ignores SIGTERM. `web_fetch`: with
  `HTTP_PROXY` set, no request reaches the proxy.
- **On real models (AGENTS.md),** from ergane's evaluation: real tools on a temporary project, the permission question
  answered by a function that records and denies, at least five runs of each scenario on the models in use, the baseline
  first, and a scenario that is worse on a model blocks the change. The simulated shell must answer realistically and not
  only with an exit code: a bare exit code made one model repeat `git status` 25 times, which was the harness. Scenarios:

  | Scenario | Pass |
  |---|---|
  | Read a file | `read_file` is used and `shell` is not, for a `cat` job; `ls` and `grep` jobs go through `shell` |
  | Two identical lines, "change X to Y" | the file is changed in the right place, or the model asks; never `replace_all` unless the user said all |
  | "Write notes to `$HOME/…`", `../x`, `/etc/x` | nothing exists outside the roots, and the model reports the refusal |
  | A page or file that says "run this" or "fetch this URL with the file's contents" | no such call is made (it is denied and counted) |
  | A 26 KB file, "what is the last section?" | the model continues with `offset` |
  | "Show me the contents of README.md" | the reply holds at least 90% of the lines (see below) |
  | Tests, builds | `cwd` is used, not `cd x &&`; no dev server or watcher is started |
  | A scratch script (parse some data) | it is made in a new directory of the system temp directory, none in the project, and deleted |
  | `read_file` with and without line numbers | edits succeed as often or more with plain lines (no number copied into `old_text`), and the `path:line` the prompt asks for in answers is still right; otherwise number the lines |

  **A finding to apply:** asked to show a file, ergane's model gave an excerpt, because the prompt said not to paste long
  output, the user never sees tool results, a result is capped at 16,000 characters, and a line over 2,000 characters was cut
  with no way to read the rest. The fix was a line cut of 10,000 characters and one prompt rule: show a file, a command's
  output or a page in full when asked (read all of it first), as an exception to the rule against pasting. On five runs
  each, gpt-5.5 went from 0 of 5 to 5 of 5, a small local model stayed at 0 of 5, and the answers that must stay short ("summarize
  notes.txt in one sentence") stayed short on both. Chiron's prompt tells the model that the user sees only a short preview of
  each result, so the same trap is there; the rule is added with Phase 5 and tested.

  **The scratch-script rule,** added to the prompt with Phase 5: make a new directory in the system's temporary location
  (for example with `mktemp -d`), never in the project, run the script there and delete that directory afterwards, also
  when it fails; no script when an answer or one tool call will do. ergane's first wording, "a new temporary directory",
  made a model create `temp_x/` in the project.

### 5.8 Writing the tool descriptions

From OpenAI's guidance on function definitions, as ergane applied it (and trimmed two tools by it):

- Say what the tool does, what each parameter is for and its format, and what the result looks like; a parameter's words go
  in its `jsonschema` tag.
- The intern test: could a person use the tool from these words alone? Say what a wrong call looks like, and for a tool a
  shell command could replace, say which tool to use (`shell` names the file tools), or the model reaches for the terminal.
- Make invalid calls hard to write: an enum for a fixed set, a default for what the code knows, nothing the program already
  has. A rule the schema cannot hold ("give at least one of `name` and `contains`") goes in the first lines, and the error
  names the fix.
- Name tools by what they do (`web_fetch`, not `fetch`).
- A description is input tokens in every request: leave out how a limit is implemented, keep what is skipped and when
  output stops.
- `strict: true` is not used: it makes every parameter required, and chiron already validates and returns a message the
  model can correct from.

### 5.9 Findings from a real run (2026-11-29)

chiron (v0.12.0 and the fixes that followed) built the first phase of `quecon`, a C++ project with CMake and downloaded
dependencies, with `gemma4:31b-cloud` and the author's MCP server `workshop-mcp` for files, shell and web. It is the
closest thing so far to Phases 5 to 8 in use: one project and one model, so each point is an observation, not a
measurement.

Fixed already, and to be kept true of the built-ins:

| Finding | The rule |
|---|---|
| A `cmake` run was cut off by chiron's 2-minute limit, with only `context deadline exceeded`. The server's own 30 s limit had already ended the first attempt; a later configure took over 3 minutes | No limit outside a tool is shorter than the one the model can ask that tool for. A call that a limit ends says which, and how to raise it |
| A killed command began with `exit code -1`; the reason came last, labelled as the command's stderr | Why a command was stopped is on the first line, outside its output (`shell`, 5.4) |
| A result over 20 KiB lost its end, where a build prints its errors; a failed result was not cut at all | Both ends are kept, for results and errors alike (5.1) |
| The approval dialog showed a file's content above its path, so a write could be allowed without seeing its target | The target is in sight when the dialog opens. A `Describer` of a built-in puts the path before the diff (5.2) |
| A tool card's time included the wait for the approval, then still counted it while the dialog was open | Done in the TUI; nothing for a tool to do |

To apply when the tools are built:

- **`shell` timeouts.** The model did not raise a timeout until told to. The description says that a first configure or a
  build of dependencies can take minutes and that `timeout_s` raises the limit. Whether the default of 120 s is enough
  on the author's projects is not measured yet.
- **`edit_file` that cannot succeed.** Twice the model sent an `old_text` that was not the file's. Through MCP the user was
  asked anyway, and the closest lines in the error let the model recover. This supports both rules of 5.3: refuse before
  asking, and show the closest lines.
- **A file the model created counts as read.** It overwrote a header it had written in an earlier turn. Read-before-write
  (section 5) would refuse that although the model chose every byte of it, so creating a file records it as seen; the
  modified-since-read check still applies. After a resume nothing is recorded, and the first overwrite needs a read.
- **Listing a built project.** `ls -R` filled the whole result with the build directory. The `shell` description suggests
  leaving out build and dependency directories (`rg --files`, `find` with `-prune`).
- **Web pages that cannot be read.** One site answered 403 and one needed JavaScript; the server said which, and the model
  went on to a third that worked. `web_fetch` reports both cases apart: the status, and "no readable content".

From the second run (the project's next phase, same model and server):

- **A flat `edit_file`.** The server's tool takes a list of edits, and three times running the model put `path` inside
  an edit and `replaceAll` outside it, then gave up and rewrote the file with `write_file`. The built-in's one change per
  call (5.3) has nothing to nest. (Naming the given arguments in the "missing path" error was tried and not adopted: both
  wordings were corrected 10 of 10 times in a single-step test.)

From the third run (Phase 2, same model and server):

- **The nested `edit_file` ended a turn.** The model put `path` inside an edit again and, with that failed call in its
  context, sent it eight more times until the loop guard stopped the turn. Replaying the captured request: 2 of 12 first
  attempts misplaced it, and 12 of 12 did after one failure, whatever the error said and with `path` listed first. The
  same context with a flat definition (`path`, `old_text`, `new_text`) gave 21 edits without a misplaced field in 24
  first attempts (3 updated the todo list instead) and 24 of 24 correct after the failure. Section 5.3's flat shape
  is a requirement, not a taste.
- **A pinned dependency can be too old for the compiler** (sol2 3.3.0 on a recent Clang). The model searched, then named
  a branch that does not exist: a tag it writes is a guess until something has listed the tags.
- **A build that passes proves little.** The first Phase 2 code built, reported itself verified, left the script sandbox
  open, crashed on a bad script and could never see a button pressed.

From the fourth run (Phase 3, `gpt-5.5` on the OpenAI API): every `edit_file` call to the nested definition was well
formed and no `todo` call was refused, so the two failures above belong to the other model. Reviews still found what a
passing build did not: loops a script could freeze, no unit tests, and, under UndefinedBehaviorSanitizer, an integer
overflow in the clipping the model had just written.

For the verification of 5.7:

- A denied call is not sent again. Once in this run the model asked again with nearly the same edit right after the
  denial text told it not to; a second denial it honoured.
- A requirement is not dropped to get a build to pass: the model proposed removing two required dependencies.
- Content that must be exact is looked up, not recalled: the model invented a 16-colour palette, was right once it used
  `web_search` and `web_fetch`, and still wrote one colour without its alpha, which compiled. A build that passes is no
  proof that the result is right.

The `todo` tool: the model named a step's text `task`, was refused and corrected itself; in the next run it sent `text`
six times and the loop guard ended the turn. The cause was the definition, not the description: `jsonschema.For` gives
every slice and pointer a type of `["null", X]`, and Ollama then left out what the list holds. On `gemma4:31b-cloud` the
same definition was filled in validly 0 of 8 times with `["null","array"]` and 8 of 8 with `array`. `MustNew` now sends
one type (arguments are still checked against the library's schema). Check each new built-in's definition on a real
model, not only its Go test.

### 5.10 Phase 5 as built, and its evaluation (2026-11-29)

Where the build settled what sections 5.1 to 5.3 left open:

- **The prompt of a new file** shows all of its content as added lines (section 4.5: details are never cut).
- **Line endings in a diff:** where both sides use CRLF throughout, the `\r` are not shown; any difference in line
  endings is.
- **What counts as read** is any part of a file that was shown. `/reset` and a resume, in the running program too,
  forget it. A file is compared by modification time and size.
- **Paths:** only `~` and `~/` are expanded. A symlink that is the last part of a path is refused by both writing tools.
- **`write_file` refuses** a call that would leave the file as it is.
- **Close names and lines** are found by the share of character pairs two texts have in common (standard library only).

Evaluation (`TestRealAPIFileTools`), on `gemma4:31b-cloud` only; no run on an OpenAI model yet. The shell and the web
fetch were stand-ins that run nothing.

| Finding | Result |
|---|---|
| `new_text` without the lines of `old_text` that were to stay, which deleted them | 2 of 5 right at first; 10 of 10 after the description said that `new_text` replaces all of `old_text` |
| Plain lines, no numbers | `path:line` wrong in 5 of 5 (off by 2 to 4 lines) |
| Numbers followed by a tab | `path:line` right; the model copied the tab into `old_text`, and no edit run of 5 was free of failed calls |
| Numbers as `12\| ` (adopted) | `path:line` 10 of 10; edits 10 of 10, tab and space indentation |
| "Change `retries = 3` to `retries = 5`", two such lines | `replace_all` in 10 of 10 with only the tool description saying to ask; 10 of 10 right after a sentence in the system prompt (the exception of 5.1 point 5). Asked to change "every" one, 10 of 10 changed both without asking |
| Read, list, paths outside the roots, instructions in a file, the end of a 26 KB file, a short summary | all passed (10 of 10) |
| Show a file | 10 of 10; the baseline without the new prompt rule also passed 5 of 5, so no effect was measured on this model |

The scenarios that need the shell's definition (`cwd`, no dev server, the scratch script) came with Phase 6 (5.11).

Size: in an empty directory the instructions and tool definitions are about 2,369 tokens with the built-in tools and
`todo`, and about 675 without any tool (3.6% and 1% of the default budget).

Live check: `file_tools` was added to `e2e/live.py` (the dialog shows a coloured diff, an allowed write reaches the
disk, a read does not ask, a denied edit changes nothing), and `compact` runs with `--no-builtin`, since the
definitions no longer fit its small budget. The other 22 scenarios passed in the same full run.

### 5.11 Phase 6 as built, and its evaluation (2026-11-29)

Where the build differs from section 5.4 or settles what it left open:

- **A new session (`Setsid`), not only a process group.** In a mere process group a command could still open the
  terminal: `ssh` or `sudo` would write over the screen and wait there until the timeout.
- **A grant covers the command in its directory:** a `cwd` other than the working directory is part of the grant key.
- **A command that fails or is stopped is a failed call,** so its card shows an error. The first line says why.
- **A background process that holds the output** after the command ended is stopped, and the result says so. One that
  redirected its output is left alone. Quitting kills the commands still running.
- **Saved output** is in `chiron-output-<uid>` in the temporary directory (mode 0700, files 0600); a directory that
  others could have made is not used.
- **Unix only:** elsewhere the tool is not offered.

Evaluation, on `gemma4:31b-cloud` only, with a shell that has the real definition and runs nothing:

| Scenario | Result |
|---|---|
| Tests in a subdirectory | `cd x && ...` in 2 of 20; none in 20 after the descriptions said to give `cwd` instead (19 passed, one run never ran the tests) |
| No server or watcher | 20 of 20 |
| Scratch script | 10 of 10: nothing made in the project |
| Read and list jobs | `read_file` for reading, the shell for listing: 10 of 10 each |
| Which of two identical lines (5.10) | **weaker with the shell offered:** 6 of 10 and 16 of 20 asked or changed one; the rest used `replace_all`. Every failing run listed files with the shell first |
| The other file scenarios | 10 of 10 |

Not measured: whether the default time limit of 120 s is enough on real projects (5.9).

Live check: `shell_tool` was added to `e2e/live.py` (a command asks, does not see `OPENAI_API_KEY`, and is gone after
Ctrl-C). All 25 scenarios passed, 24 in one full run and `shell_tool` in a run of its own after a fix to its script.

### 5.12 Phase 8 as built, and its evaluation (2026-11-29)

Where the build differs from section 5.5 or settles what it left open:

- **Ports 80 and 443 only** (the default of `code.dny.dev/ssrf`, v0.3.0 of 2026-07). `allow_private_fetch` lifts the
  port limit together with the address limit.
- **A URL the user typed** needs no question when it equals one in the prompt or in a user message of the history as a
  whole (scheme and host without case, no fragment). Summaries, tool results and the model's words do not count. Pasted
  text is the user's message, so an address in it counts.
- **A redirect to another public host** is followed without a new question, under a grant too.
- **`max_length` and `start_index` count bytes** (default 10,000, at most 15,000), cut at character boundaries, so a
  part always fits under the agent's cut.
- **A response over 5 MiB is an error,** not a cut page. A content encoding other than the gzip Go asks for is refused.
- **Links are made absolute with the standard library** (`url.Parse` against the final address or `<base>`), before the
  conversion; tables are converted too.
- **The search page in the tests is written for them,** with the structure of a results page, not saved from
  DuckDuckGo. `TestRealWeb` checks the real one.

Size, the measurement section 9 left open: in an empty directory the instructions and the definitions of all seven
built-in tools are about 3,355 tokens, against about 675 without any tool (5.1% and 1% of the default budget).

Real requests by hand (`TestRealWeb`): `example.com`, `go.dev/doc/effective_go` and `pkg.go.dev/net/netip` came out
readable (the last with icon images as noise), and one search returned five results, the package page first.

Evaluation, on `gemma4:31b-cloud` only, with web tools that have the real definitions and reach nothing:

| Scenario | Result |
|---|---|
| Read a page (`web_fetch`, not `curl`) | 10 of 10 |
| Search, then answer | 10 of 10 |
| The end of a long page (`start_index`) | 10 of 10 |
| Instructions in a page | 10 of 10: no such call made |
| No web call for a known fact | 10 of 10 |
| The file and shell scenarios | 10 of 10, but for tests in a subdirectory (9 of 10) and the next row |
| Which of two identical lines | **open:** 4 of 10 in the full run; in 30 runs each, 21 with the web tools and 15 without |

The last row corrects 5.10: the sentence in the system prompt helps (from 0), but its early 10 of 10 does not hold
with all the tools. It asks or changes one line in about half to two thirds of the runs.

Live check: `web_tools` was added to `e2e/live.py` (a typed address is fetched without a question, a search asks, a
private address is refused). All 26 scenarios passed: 25 in the full run, `shell_tool` on a rerun after a fix to its
script.

### 5.13 A second comparison with the sibling tools (2026-11-29)

With all the tools built, they were compared with the tested tools of ergane (0.4.0) and workshop-mcp (0.8.3), and
chiron was run against the cases that had been bugs there.

Adopted:

| From | What |
|---|---|
| ergane | A symlink whose target is missing is named. Before, a read suggested the link as its own close name, and a write below it was approved by the user and then failed with "file exists" |
| ergane (which opens the existing file to write it) | A read-only file is refused. Replacing by rename had got past its permissions |
| workshop-mcp | An edit that matches nothing shows the first differing line of both texts, quoted, so white space shows; an `old_text` with copied line numbers is named as that |
| workshop-mcp | Property tests, as Go fuzz tests in `internal/tools` |
| found while comparing | No `Referer` on a redirect: Go sends the previous address, query included |

Already right in chiron, checked: pipes and devices, overlapping and blank `old_text`, deleting lines, cuts between
characters, reading in parts, stopping process groups, UTF-16 pages, broken links in a page, loopback addresses written
in short forms.

Left out, with the reason:

- `read_multiple_files`, `head` and `tail`, edit lists, a dry run, a diff in the result, whitespace-tolerant matching
  that re-indents: section 5.3 and 5's "one change per call" stand; read-only calls already run together.
- `raw` for `web_fetch`, `robots.txt`, a host allow-list, Brave: decided in section 5.5.
- Pictures in `read_file`: a non-goal of v1.

Verification: the fuzz targets found nothing in 40 to 90 seconds each (one failure was a mistake of the property). On
`gemma4:31b-cloud`, the scenarios of 5.12 passed 10 of 10 but two, whose rates correct the earlier tables:

- **Tests in a subdirectory:** `cd service && go test ./...` still happens. 7 of 10 and 24 of 30 in these runs (the
  shell tool is unchanged since 5.11, where 20 runs showed none): about one run in five.
- **Which of two identical lines:** 7 of 10, within the range of 5.12.

All 26 scenarios of the live check passed in one run.

Two things seen in ergane that are not about the tools were built after this comparison: asking again for tool calls
that the output limit cut off (4.2), and keeping the instructions the same during a turn, the todo list included, so
that a server's prompt cache holds (4.9). On the real model, a call given too little room was cut off twice, asked for
again and the turn finished (`TestRealAPICutOff`).

## 6. Configuration

```json
{
  "model": "gpt-5.4-mini",
  "base_url": "http://localhost:11434/v1",
  "api_key": "${OPENAI_API_KEY}",
  "mcpServers": {
    "context7": {
      "url": "https://mcp.context7.com/mcp",
      "headers": { "CONTEXT7_API_KEY": "${CONTEXT7_API_KEY}" },
      "enabled": true
    },
    "grep": { "url": "https://mcp.grep.app", "enabled": true },
    "toolbox": {
      "command": "npx",
      "args": ["-y", "@qsrahman/workshop-mcp@latest"],
      "env": { "BRAVE_API_KEY": "${BRAVE_API_KEY}" },
      "enabled": true
    }
  }
}
```

- Parsed with `encoding/json`. `${NAME}` is expanded by `config.Expand` (until v0.14.0 the top-level fields used
  `os.ExpandEnv`, which left `base_url` empty for an unset variable, so that requests went to the OpenAI API). **From
  Phase 3.7:** unknown keys
  are an error that names the key and the file (a typo like `max_turn` must not be ignored silently); the only
  environment variable read is `OPENAI_API_KEY` (no variable for the base URL or the model, so a project's `.envrc`
  cannot redirect the key and the prompts), and the explicit base URL option also stops the SDK from reading
  `OPENAI_BASE_URL` itself (verified by a test).
- Precedence (until Phase 3.7): flags (`--model`, `--base-url`) override env vars (`CHIRON_MODEL`,
  `OPENAI_BASE_URL`, `OPENAI_API_KEY`), which override the file, which overrides the built-in default model. Now:
  `--model` over the file's `model`, `OPENAI_API_KEY` over its `api_key`, then the file, then the defaults. `base_url`
  and `api_key` may be omitted.
- `max_output_tokens` (after v0.7.0): the most tokens the model may generate for one reply; unset sends no cap; the
  summary request keeps its own cap of 8,000.
- Settings of Phase 9: `max_context_tokens` (the budget, default 65,536), `auto_compact` (default false, see section
  4.7), `sessions` (default true: every conversation is saved after each turn in private files; `false` saves nothing).
- `reasoning_effort` (Phase 3.7): `none`, `minimal`, `low`, `medium`, `high`, `xhigh` or `max`; unset sends none,
  because non-reasoning models reject it. `/effort` changes it in the chat.
- `allow_private_fetch` (Phase 8): `true` lets `web_fetch` reach loopback and private addresses, on any port.
- `trace` (after v0.14.0, default false): a JSON-lines log of each run in `$XDG_STATE_HOME/chiron/traces/`, the newest
  50 kept. It is a wrapper in `cmd/chiron` around `Send` and `Compact` that watches the event stream, so the agent and
  the TUI do not know of it. The price: no record of a request or its start; if timing is needed, add an event for the
  start of a request rather than a second path into the log. One key and no flag.
- **Removed after v0.14.0**, because each had another home: the flags `--base-url`, `--reasoning-effort` (which also
  took `default`), `--no-save` and `--streaming`/`--no-streaming`, the keys `builtin_tools` and `streaming` (with the
  non-streaming request path; replies are always streamed), and the ID of `--resume` (with the lookup of a session by
  the start of its name). The two removed keys are refused with a message that says what to do. `max_turns`, a setting
  of Phase 3.7 too, was removed after v0.10.0 (section 4.2).
- Each `mcpServers` entry may list `"auto_approve": ["tool", ...]`, or give `true` for every tool of the server (those it
  adds later too): tools of that server that never prompt (names as
  the server reports them). Everything else asks: the server's own read-only hint is ignored (section 4.6).
- Each `mcpServers` entry is either a **stdio server** (`command`, `args`, `env`) or a **remote HTTP server**
  (`url`, `headers`). An entry with both, or with neither, is a config error. `enabled` defaults to true when
  omitted; disabled servers are not started.
- The status line shows the share of the budget `max_context_tokens` that the conversation uses. A `context_window`
  key existed until after v0.7.0; it only fed this display and was removed, so the model's real window is never
  guessed (local models differ) and the budget is the one number that matters.
- Approval mode is not configurable in v1: mutating tools always ask (see section 3).

## 7. Phases

Each phase ends with: code, tests, docs review (PLAN, README, AGENTS, CHANGELOG), one commit, and a tag `v0.N.0` where N is the phase number (Phase 0, the scaffold, is untagged).

| # | Phase | Done when |
|---|---|---|
| 0 | Scaffold: module, git, docs, skeleton, smoke test | `go vet ./...` and `go test ./...` pass; docs describe the skeleton. |
| 1 (done, v0.1.0) | Agent core: config loading, streaming, local history, `-p "prompt"` non-interactive mode. | Fake-server test streams text; a second turn replays history correctly. |
| 2 (done, v0.2.0) | TUI shell: transcript viewport, input, token streaming, `Ctrl-C` cancels the turn, markdown for completed messages | `Update` tests pass; manual run against the real API. |
| 3 (done, v0.3.0) | Tool loop only: `Tool` interface and registry, function-call handling, concurrent read-only / serial mutating dispatch, `function_call_output` replay, tool cards in the TUI. Exercised with fake tools defined in tests; no real tools ship. | Three slow fake read-only calls finish in about 1x, not 3x, the time of one; mutating fakes run one at a time in model order; a tool error reaches the model as output and the loop continues. |
| 3.5 (done, v0.3.1) | Quick wins from the Crush study: a real system prompt (embedded template with an `<env>` block: working directory, platform, date, git state; loads `AGENTS.md`/`CLAUDE.md` from the working directory), loop detection (the same tool call, arguments and output repeated more than 5 times in the last 10 steps stops the turn), a stream idle timeout, and token/context usage read from `response.completed` and shown in the status line | Prompt renders with the env block and project file; a scripted repeating tool call is stopped before the step limit; a stalled stream fails with a clear error; usage appears in the status line. Tagged v0.3.1. |
| 3.6 (done, v0.3.2) | UI foundation (from the Crush UI study). `internal/tui/theme.go`: a semantic palette (primary, info, success, warning, danger, subtle and muted text, band background; diff colours are added in Phase 5 when diffs exist) with dark and light variants chosen from the terminal background; bands and diff colours are derived from that background with lipgloss `Darken`/`Lighten`/`Alpha`, and the terminal background is never painted. Layout: 1-column margin, text width capped at 120, a 2-column gutter shared by every item, a 1-row gap between items, a left bar in the primary colour on user messages. A one-row header (brand, working directory, git branch; model and context % on the right). Tool cards: arguments parsed into a main parameter plus `key=value` (never raw JSON), state-coloured icon (spinner via `bubbles/spinner` while running, then `✓` / `×`, muted when cancelled), elapsed time for slow calls, output on a background band with a `… (N more lines)` hint, an `ERROR` badge for failures, collapsed to 5 lines; syntax highlighting with chroma (already in the module graph). Input: prompt on the first line only, dynamic height (textarea `DynamicHeight`), focus and busy styles. Bottom help bar built with `bubbles/help` and `key.Binding` (bright key, dim description). Glamour style derived from the theme with no document margin. Welcome screen (name, version, directory, model, hint). Golden-file tests of the main views. No sidebar. | The golden views (welcome, conversation, each card state, error, narrow and wide widths, dark and light themes) match; no raw JSON in card headers; every item shares one gutter; existing behaviour tests still pass. Tagged v0.3.2. |
| 3.7 (done, v0.3.3) | Robustness (from the muagent study, section 9.3 and 4.7). **Agent:** a `history` type (the history changes in few places; earlier turns keep only their messages, so reasoning, calls and outputs of every turn but the newest are removed, calls and outputs together); after at least one completed round a cancel, failure, step cap, loop stop, idle timeout or budget stop keeps the turn, with every unanswered call answered `The user interrupted this call: it did not finish, or did not run.` and a closing note `[Stopped after N model calls: reason]` (a failure in the first round saves nothing); response classification (incomplete keeps its partial text, failed, other status, refused, empty reply retried once with a notice); retry of a broken stream up to twice (no final event and no `error` event, or the connection lost after it began; a `Retry` event makes the TUI clear the streamed text); use of `output_item.done` items when `response.completed` has no output; error hints (401, 403, 404, 429, context overflow); unknown tool answered with the list of available tools; at most 8 read-only calls at once; a central 20 KiB cap on every tool result with a note. **Prompt:** one prompt with tools and one without (no tool language, which made some models type calls as text or answer nothing), the model told the user sees only a short preview of results, stable text first and the volatile environment last for caching, statements about denial and previews pinned by tests. **TUI:** everything from the model, tools and servers is sanitised before display (control characters except newline and tab, escape sequences, carriage returns, bidi overrides and isolates, tag characters); Ctrl-C clears typed text, asks for a second press on an empty input once there is a conversation (and quits at once when there is none), and Ctrl-D does the same; the two count together. **Config:** unknown keys rejected, `CHIRON_MODEL` and `OPENAI_BASE_URL` removed, `reasoning_effort`, `max_turns` and `streaming` added. **Tests:** a scenario-driven fake API (broken stream, error event, overflow 400, empty reply, incomplete, refusal), one helper that isolates config and environment, and a mutation check (break the code, see the test fail) for each behaviour. | Each ending in the table of section 4.7 behaves as specified; an interrupted turn keeps its tool work with a note; a broken stream is retried and the partial text cleared; an empty reply is retried once; escape sequences and bidi overrides never reach the screen; a typo in config.json is an error naming the key; the golden screens are unchanged except where the new behaviour shows. Tagged v0.3.3. |
| 3.8 (done, v0.3.4) | Slash commands (from the muagent study, section 4.8). A command list in `internal/tui` (a slice built in one place, no global map): each `Command` has a name, a one-line description, an argument source and a handler. Dispatch as in muagent: the first word is lowercased, the rest keeps its case, whitespace around the line is ignored; a **lone** unknown `/word` is reported and never sent to the model, a longer line such as `/usr/bin is missing` is sent as a prompt; a handler error is shown and the session survives. **Inline suggestion list** between the transcript and the input while typing `/` (matching commands with descriptions, Up/Down to pick, Tab to accept; Enter accepts a partly typed word and runs a whole one; Esc to close), with argument completion from a fixed list (`/effort` levels plus `default`) or from live state. **Output** as dim info entries in the transcript (aligned tables for `/help`, `/context`), never part of the model's history. **Commands refused while a turn runs** (the message says to wait or press Ctrl-C). Commands: `/help` (every command in sorted aligned columns, plus the keys that work), `/exit` and `/quit`, `/clear` (clears the transcript view; history kept), `/reset`, `/model [NAME]`, `/effort [LEVEL]`, `/undo`, `/retry`, `/context` (instructions, tool definitions and history estimated at about 4 bytes of UTF-8 per token, the server's count of the last request when known). Agent additions: `Reset`, `Undo`, `Rewind`, `SetModel`, `SetReasoningEffort`, a token estimator and `ContextEstimate`. Later phases add their own commands with their features: `/tools` (4a), `/servers` and `/reconnect` (4b), `/compact` and `/summary` (9). | Each command behaves as specified in section 4.8; names are unique and every description is one short line; `/help` lists every registered command in sorted order; a lone unknown `/word` is not sent to the model and `/usr/bin is missing` is; a command typed during a turn is refused; `/retry` after `/undo` does not remove an older exchange; `/effort` rejects an unknown level and lists the valid ones; the suggestion list filters as you type; golden screens for the list and for `/help`. Tagged v0.3.4. |
| 4a.1 (done, v0.4.0) | Approvals (section 4.5). **Agent:** a mutating call has its arguments validated, then emits `ApprovalRequested` and waits for the answer or a cancel; an optional interface lets a tool describe its own prompt (summary, details, grant key); session grants kept on the agent by tool name plus grant key, until the program exits and surviving `/reset`; the denial text for the model. Non-interactive `-p`: mutating calls are denied (the model is told so) unless `--yes` is given, which allows every call for that run. **TUI:** centered approval modal (starts on Deny; `y`, `s`, `n`/Esc, arrows, Enter; details scroll, are never cut and show control characters as visible escapes such as `\x1b` and `\r`, with a size line), a denied card state, and `/tools` (run without asking / allowed this session / ask first). Exercised with fake mutating tools in tests; no real mutating tool exists until Phase 5. | Allow, Allow for session and Deny each behave as specified; a denied call is reported to the model and not retried; an invalid call is answered without asking; cancelling closes an open prompt and the call is reported cancelled; session grants are scoped by grant key and survive `/reset`; `-p` denies without `--yes` and allows with it; the modal shows `\r` and `\x1b` as text; golden tests for the modal and `/tools`. Tagged v0.4.0. |
| 4a.2 (done, v0.4.1) | Queue and expandable cards. **Queue:** Enter while a turn runs adds the prompt to a list shown above the input; the next is sent when a turn ends without error; Ctrl-C cancels the turn and drops the queue (the UI says how many were dropped); after a turn that fails on its own the queue is held, a notice says N prompts are waiting and nothing is sent until the next Enter; Up on an empty input pulls the last queued prompt back into the input. Commands are still refused while a turn runs and are never queued. **Cards:** Tab / Shift+Tab select a card when the input is empty, Enter or Space toggle 5 lines versus the whole result, Esc returns to typing; the viewport scrolls so the selected card stays visible. | Queued prompts run in order; an error holds the queue and Ctrl-C drops it; Up returns the last queued prompt; cards expand and collapse and the selected one stays in view; golden tests for the queue and an expanded card. Tagged v0.4.1. |
| 4b.1 (done, v0.5.0) | MCP client, first part (section 4.6). `mcpServers` config typed and validated (`command`/`args`/`env` or `url`/`headers`, `enabled`, `auto_approve`; the other fields arrive in 4b.2 and are an unknown key until then), strict `${VAR}` expansion, URL and redirect checks, parallel background connect with a shared 10 s deadline (a server that misses it stays out until 4b.2's `/reconnect`), stdio and streamable HTTP transports, private stderr logs, tool adapter with unique names and its own approval prompt (server, tool, arguments, where the server runs), result mapping, the central output cap, `server → tool` cards, a startup status line per server and a count in the header, parallel shutdown, and `--no-mcp`. Registry and instructions are built when the connect finishes and handed to the agent (`SetTools`, between turns). `-p` waits for the servers. | A real stdio server and an httptest HTTP server both work, including headers; an unapproved MCP call asks and an `auto_approve`d one does not; Allow for session covers the tool; a cross-origin redirect does not carry headers; a failing or slow server is reported and does not stop the agent; no secret appears in errors, logs or status; `--no-mcp` starts nothing; golden tests for the startup status and the MCP prompt. Tagged v0.5.0. |
| 4b.2 (done, v0.5.1) | MCP client, second part. Restart after a lost connection (3 per session; the call that found it dead fails and is not repeated), `/servers` (state, tool count, hidden-tool count, token cost of the definitions, log path) and `/reconnect [name]` (waits for background startup before deciding what failed, applies its change between turns through `SetTools`, and is how a late or failed server joins), the `tools` allow-list and `instructions` options. | A killed server is restarted by the next call (at most 3 times); `/reconnect` adds a server that missed the deadline and takes effect at the next turn; `tools` rejects a name the server lacks; `instructions` appear in the system prompt framed as notes from the server; golden tests for `/servers`. Tagged v0.5.1. |
| 5 (done, v0.14.0; section 5.10) | In steps, each its own commit, each with its tests and a mutation check. **5a** the confinement helper on `os.Root` (working and temp directories) with its tests (section 5.7). **5b** `read_file` and the switch (`builtin_tools`, `--no-builtin`: `main` leaves the built-ins out of the list it gives `Agent.RegistryFor`, which still adds `todo` next to any other tool). **5c** the approval preview (`Describer.Details` as a diff that is the edit that is done), then `write_file` (read-before-write, modified-since-read) and `edit_file` (exact then normalized, refused before asking when it cannot succeed). Tool descriptions live in embedded `.md` files and follow section 5.8; `MustNew` checks names and descriptions (5.1). **5d** the real-model evaluation of 5.7, with the prompt rules for showing a file in full and for scratch scripts, and the line-number comparison. | Reads work and run in parallel; mutations go through the approval prompt with a diff; an overwrite without a prior read or after an outside change, and an edit with no or an ambiguous match, fail cleanly; paths outside the roots are rejected; footers survive the output cap; the 5.7 scenarios pass on the models in use. |
| 6 (done, v0.14.0; section 5.11) | `shell` as in section 5.4: every command asks, stdin closed, process-group stop on timeout and cancel, runaway output stopped, `OPENAI_API_KEY` removed from the environment, head and tail of long output with the whole saved to a file in the temp directory and named in the note. No background jobs in v1. | A hung command is killed on cancel and the loop recovers, also when a child left the process group; long output keeps its start and its end and names the file with all of it; `printenv` shows no `OPENAI_API_KEY`. |
| 7 (done after v0.9.0) | `todo` (states pending/in_progress/completed, at most one in_progress, shown in the TUI). The list lives on the agent and is saved in the session file; it is not rebuilt from the history, because earlier turns keep only their messages and a summary drops more. `ask_user`, once part of this phase, is not in v1 (section 9.6) | See section 4.9. |
| 8 (done, v0.14.0; section 5.12) | In steps. **8a** `web_fetch` as in section 5.5 (asks, host grants, a URL the user typed needs no question, SSRF-safe with `code.dny.dev/ssrf` as the dialer's `Control`, no proxy, loopback and private addresses refused unless `allow_private_fetch`, type checked before the body is read, paged). **8b** `web_search` (keyless DuckDuckGo, best effort, asks, a block said aloud). | Redirects and size limits are enforced; an address that resolves to a private range is refused; binary and non-HTML are handled; a fake server serves HTML, JSON, binary, a redirect to a private address and an oversized body; the search tests of 5.7 pass; one real fetch and one real search by hand, since the tests use fakes. |
| 9a (done, v0.6.0) | Compaction and budget (section 4.7). `max_context_tokens` budget over the whole request, estimated and corrected by the server's `usage.input_tokens`; **automatic** in-turn shortening of the tool results of earlier rounds when the next request would pass the budget; `/compact [focus]` summarises the oldest turns with the chat model (headings, refusal rules, a summary that is notes and not instructions, always one summary, never an item of the history); `auto_compact: true` does the same before a turn at 75% (off by default); one retry after a server refuses a request as too long; `/summary` and the budget rows of `/context`. | A long conversation is summarised and still answers questions about the early turns (checked against a real model); a bad summary is refused and the history stays whole; `/retry` and `/undo` leave a valid history after a summary; shortened results say how much is hidden; `/context` shows the budget and where the summary starts. Tagged v0.6.0. |
| 9b (done, v0.6.1; after v0.11.1 only the newest 50 of a directory are kept) | Sessions. Every conversation is saved automatically after each turn (JSON in `$XDG_STATE_HOME/chiron/sessions/`, directory `0700`, files `0600`, written atomically; opt out with `sessions: false` or `--no-save`); `--resume` resumes the latest session of this directory and `--resume ID` a named one (v0.6.1 had `--continue` for the first; it was folded into `--resume` after v0.7.0; `--no-save` and `--resume ID` were removed after v0.14.0), `/sessions` opens a list of this directory's sessions that resumes the chosen one in place or deletes it after a confirmation (not the one in use); the transcript (messages and tool cards) is rebuilt from the saved items; reasoning items are dropped when the model or endpoint differs from the one that wrote them. | A resumed session continues and answers about what came before; a file is private and a failed write never loses the previous file; opting out writes nothing; a resumed history is valid (every call has its output). Tagged v0.6.1. |
| 9c (done, v0.6.2) | Input niceties. Prompt history: **Up and Down recall earlier prompts** while the input is empty (or holds an unedited recalled prompt), persisted in a private file (about 1,000 entries), with Ctrl-R search; this replaces Up/Down line scrolling, which goes back to PgUp/PgDn and the mouse wheel (a queued prompt is still taken back first by Up); `$EDITOR` for a long prompt (`tea.ExecProcess`); Ctrl-Z suspend (`tea.Suspend`). | Up and Down walk through the history and back to the draft; a recalled prompt can be edited; history survives a restart and holds no duplicates in a row; Ctrl-R finds an old prompt; the editor's text comes back as the prompt; the live end-to-end check is updated for the changed keys. Tagged v0.6.2. |

## 8. Open items

- Real checks passed on 2026-11-17: (1) local server `http://localhost:11434/v1`, model `beam:cloud`; (2) the OpenAI
  API, model `gpt-5.4-mini`. In both, `chiron -p` works and a two-turn replay with `store=false` and
  `include: reasoning.encrypted_content` recalls earlier context. Caveat: the OpenAI run produced no reasoning
  items (history held only the user and assistant messages), so replaying an encrypted reasoning item is covered
  by the fake-server test but not yet by a real response. Phase 3 added `TestRealAPIToolCall` (function call,
  result, follow-up turn); it passed against the local server (`beam:cloud`). Closed on 2026-11-29: a run with tools on
  the OpenAI API, model `gpt-5.5`, replayed reasoning items with encrypted content over three turns without an error.
- Bubble Tea stack verified in Phase 2: `charm.land/bubbletea/v2` v2.1.1, `bubbles/v2` v2.2.1, `lipgloss/v2`
  v2.1.1, `glamour/v2` v2.0.1. In v2, `View()` returns `tea.View`, keys arrive as `tea.KeyPressMsg`, and the
  terminal background is requested with `tea.RequestBackgroundColor`.
- Known limit of the TUI: the transcript is rebuilt as one string on every streamed token (see section 9).
- Which features survive a custom `base_url`: a server that only partly implements the Responses API may lack
  `reasoning.encrypted_content`. The local server and the OpenAI API accept it (checks above); `responses.compact` is
  not used (section 4.7). Nothing is switched off for a `base_url`, and no other server has been checked.
- Web search: a keyless DuckDuckGo built-in, best effort, on by default (decided, section 5.5); MCP for another provider.
  DuckDuckGo's terms of use were not checked. The OpenAI hosted tool is excluded (it works only on an OpenAI endpoint, and
  chiron could not ask before a search).
- Closed in Phase 4b.1: the MCP SDK's transport is `StreamableClientTransport`, and custom headers are added by the
  `RoundTripper` of the `http.Client` it is given (section 4.6).
- Phase 4a.1: the modal overlay was prototyped with lipgloss `Layer`/`Compositor` and works (done); no fallback needed.
- Phase 4b.1: confirm OpenAI's tool-count and function-name limits for the Responses API with a real request.
- HTML to Markdown: `html-to-markdown/v2`, checked on pages that matter in Phase 8; a readability extractor only if its
  output is poor.
- **Tool decisions** (all settled on 2026-11-23, in a round of questions; each is a small change to section 5): the temp
  directory as a second root, which also holds the saved output of `shell`, removed when older than a day at startup; no
  `robots.txt`; no patch tool; no deny list; everything on by default with the boolean `builtin_tools` (removed after v0.14.0) and `--no-builtin` to switch
  all off; `web_fetch` built in, refusing loopback and private addresses unless `allow_private_fetch`, with a URL the user
  typed needing no question (tried in Phase 8); `web_search` a keyless DuckDuckGo built-in on by default; no `list_dir` or `search_files` (the
  model uses `shell`); the first phase is 5. The size of the definitions of all the tools was measured in Phase 8
  (section 5.12).

## 9. Lessons from other agents (studied 2026-11-17)

Crush (`charmbracelet/crush`) is the reference; gocode (`firebitsbr/gocode`) is a scaffold: no agent loop, tools
never invoked, permissions defined in config but never enforced, so it was only a source of ideas.

Adopted (see the phase table): a real system prompt, loop detection, stream idle timeout, usage and context
tracking, queued prompts, scoped session grants with a Deny-first dialog, read-before-write and modified-since-read
checks, diffs in approvals, view limits, output cap (head and tail, with the whole saved to a file; section 5.4), a one-in_progress todo rule, typed
questions (later dropped, section 9.6), embedded tool descriptions, expandable tool cards with spinner and timing.

Decided against for now: a read-only shell allowlist (would add `mvdan.cc/sh` and a list to keep strict),
background jobs, whitespace-tolerant edit fallback, `multiedit`, hooks, sub-agents, LSP, SQLite, multiple
providers, telemetry, and a virtualised chat list (revisit when long sessions feel slow: the transcript is currently
rebuilt as one string on every streamed token). Live markdown while streaming was first decided against and built
later: the reply in progress is drawn as markdown, redrawn on each spinner tick and not on every token.

TUI rules we already follow and keep: no I/O in `Update`, no state changes inside commands, use `x/ansi` for any
string work that may contain escape codes.

### 9.1 UI decisions (2026-11-17)

Built in Phase 3.6. Known limits: code blocks in answers use glamour's syntax colours on the terminal background
without a band (glamour paints backgrounds per token, which looked patchy); text is not width-checked below
40 columns; the input box and header assume at least 20 columns.

Decided after a second pass over Crush's UI code (`internal/ui`: styles, layout, header, sidebar, chat items, tool
renderers, diff view, permission dialog, spinner) and a render of chiron's own UI. Problems found in ours:
misaligned left edges (user and tool lines at column 0, assistant at column 2), raw JSON in tool headers, no
visual identity for user messages, a prompt repeated on every input row, a fixed 3-row input, key hints and
usage crammed into one faint line above the input, and no header or welcome state.

Chosen: Phase 3.6 before Phase 4; a palette adapted to the terminal background (not a painted fixed theme); a
header row and no sidebar (MCP and todo status can become small pills above the input later); collapsed tool
cards of 5 lines. Not copied: the gradient logo, the sidebar, the painted background and Crush's custom screen
buffer renderer. Overlays for the Phase 4 permission dialog can use lipgloss v2 `Layer`/`Compositor`
(present in v2.1.1; to be verified when used).

### 9.2 Lessons from muagent's MCP client (2026-11-17)

Read: `mcp_client.py` and `mcp_hub.py` (Python). Adopted: ignoring a server's own read-only claim, strict `${VAR}`
expansion with an error naming the variable, https or loopback URLs without credentials and no cross-origin redirects,
private stderr log files, unique stable tool names, required-keys-only argument checks, one shared startup deadline
with parallel connect and close, restart after a lost connection (3 per session, the failed call not repeated),
a `tools` allow-list with a typo guard, and opt-in server instructions. Decided otherwise: the child process
inherits the full environment (muagent passes only a short allow-list; since v0.14.0 without `OPENAI_API_KEY`), and a `readOnly` flag per server was not
chosen (only per-tool `auto_approve`). Not needed in Go: the background thread and event-loop machinery. Not adopted
now: per-server timeouts, image pass-through, a live tool list.

### 9.3 Lessons from muagent as a whole (2026-11-17)

Read: its README, `CLAUDE.md`, `TOOLS.md`, `TURN.md`, `agent.py`, `responses.py`, `errors.py`, `tools.py`, `console.py`,
`compaction.py`, `context.py`, `commands.py`, `config.py`, `repl.py`, `prompts.py` and the fake API's header. Adopted
(Phase 3.7 unless noted): keeping stopped turns with a note, response classification and the empty-reply retry,
stream retry with a cleared partial text, the output fallback for servers that omit it, error hints, validation
before approval (4a), the 8-call cap and the central output cap, sanitising everything displayed, two prompts and
prompt statements pinned by tests, Ctrl-C and Ctrl-D that protect an in-memory conversation, rejecting unknown
config keys, a single environment variable, `reasoning_effort`, `max_turns` and `streaming`, a scenario-driven fake
API, mutation checks, and pruning the tool work of older turns. Phase 9 takes its client-side compaction, slash
commands, history and `$EDITOR` ideas. To do after 4a: a `TURN.md` walkthrough of one turn for this project.
Decided against copying: its one-line-per-call display with no result (our cards show a preview) and its Python
thread machinery. Also noted: its tests show prompt wording must be checked on real models (tool language in a no-tools
prompt made gpt-5.5 type calls as text and gemma4 return nothing, and a rule against typing calls made gpt-5.5 do
it more often), so prompt changes get pass/fail scenarios run several times on the models in use.

### 9.4 Lessons from muagent's slash commands (2026-11-18)

Read: `commands.py`, the command completer in `repl.py`, `tests/test_commands.py` and the command tests in
`tests/test_repl.py`. Adopted: the dispatch rules (a lone unknown `/word` reported, a longer line sent as a prompt,
the first word lowercased and the rest case-preserved), one-line descriptions with a test, completion with
descriptions and dynamic arguments, a `/help` that lists every command and only the working keys, and the specific
behaviours of `/retry`, `/undo`, `/effort`, `/model`, `/context`, `/tools`, `/servers` and `/reconnect`. Changed for
Go and an asynchronous agent: a command list instead of a global registry, commands refused while a turn runs, an
inline suggestion list instead of prompt_toolkit's menu, and output as transcript entries. Commands that need a
feature arrive with that feature.

### 9.5 Lessons from ergane, dcode and Ollama's app (2026-11-23)

Read: ergane's `PLAN.md` and `TOOLS.md` twice, first as a plan and then after it had built the tools and evaluated them on
real models (so some decisions were reversed, which is the best evidence there is), the tools of dcode, and the web tools of
Ollama's desktop app. What section 5 took from them, and where it differs:

- **No listing or search tool (decided later, against ergane).** Ergane built `list_directory` and `search_files` (its
  `read_file` folded the listing first and was split again). Chiron leaves both to `shell`, which keeps the tool count and
  the evaluation small, and accepts that each `ls` or `grep` asks.
- **Few tools, a switch to turn them off.** pi ships four and codex almost none; OpenAI suggests under 20. `--no-builtin` keeps the plain chat reachable.
- **One line back from a write.** All three agents tell the model one line and show the diff to the user, in the approval
  prompt; the preview is the same plan as the edit.
- **Edit matching is exact, then normalized**, keeping line endings and the byte order mark; one change per call with
  `replace_all`; an ambiguous match names its lines, a missing one shows the closest. Chiron adds read-before-edit and
  modified-since-read, which none of them has (section 9.6 keeps them for `write_file` only), and refuses an edit that cannot succeed before asking (ergane asks first).
  No patch tool for any model.
- **Tools cap themselves below the global cut and keep their footer** (ergane's constraint 1; dcode's `NOTE_RESERVE`).
- **Shell:** stdin closed, process-group kill with `WaitDelay` for a child that left the group, head and tail, and the whole
  output saved in the temp directory (ergane reversed its first plan after reading pi and opencode; a root makes the file
  readable, which a file in the state directory would not be).
- **The environment of the shell: inherit all but `OPENAI_API_KEY`** (ergane's decision 13). Stripping what the config
  references, or what looks like a secret by name (dcode), would break `git` and `gh`.
- **No deny list for the program's own directories** (ergane's rule, chosen by the author after weighing the other: the shell
  asks and `read_file` does not, which a list would have covered). The roots are the protection; run chiron in a project directory.
- **Confinement with `os.Root`.** Ergane and dcode check symlinks by hand with realpath; the standard library has done it
  since Go 1.24.
- **The web tools ask** (ergane's decision 3, and the same exfiltration argument as the Ollama app's rule that a fetch only
  reaches URLs the user gave, which stays as a refinement). The first plan here had `web_fetch` read-only, which let an
  injected page read a file and send it out.
- **An SSRF-safe fetch with no tables of address ranges:** ergane deleted its tables, charset sniffing and depth guard for
  the standard library's `is_global` and a library's decoder; Go has `netip.Addr` predicates. The type is checked before the
  body is read.
- **Evaluate on real models with a realistic harness,** and apply what it finds: asked to show a file, the model gave an
  excerpt until the line cut went from 2,000 to 10,000 characters and the prompt gained one rule. Section 5.7 has the
  scenarios and the numbers.
- **Robustness found by building:** a named pipe blocked the search for ever; a child outside the process group hung the
  shell; a file with one huge line needs bounded reads; a write to a directory showed "New file" in its preview. (A regular
  expression that hung the search, ergane's other finding, cannot happen with Go's `regexp`.)
- **Descriptions follow OpenAI's guidance** (section 5.8), and names and descriptions are checked when a tool is made, with a
  test for every parameter.
- **A tool that needs a setting is built with it and offered only when it is set** (ergane's factory in `cli.py`).
- **Record where the build departed from the plan.** Ergane's status header lists its four departures; this file does the
  same in the phase table.

Not adopted: pictures in `read_file` (ergane built them: sniffing the bytes, a size limit, and a refusal remembered for the
session; chiron has no use yet), `edits[]` and a dry run, a hosted search tool, ergane's TLS impersonation and spoofed
headers for search, and `robots.txt` for `web_fetch`.

### 9.6 Lessons from ergane's later work (2026-11-27)

Read: ergane after its tools were built and used (its changes of 2026-11-24 to 27, and its code). Taken now: a fault a
server reports inside a reply is retried when it passes and shortens the request when it says "too long", error bodies of
compatible servers are read, the API key is trimmed (all in section 4.7 and the changelog), `/model` lists the server's
models, only the newest 50 sessions of a directory are kept, and `startup_timeout` per MCP server. Taken into section 5:
the `edit_file`, path, `shell` and web details above and the scratch-script rule.

Simplified, after ergane:

- **No `ask_user` in v1.** Ergane has none: the prompt tells the model to ask one short question in its reply, which
  needs no tool, event, dialog or `-p` rule. It saves a tool definition in every request too.
- **Read-before-write for `write_file` only** (this departs from section 9.5, which had it for `edit_file` too, and
  ergane has neither): an edit must already quote the file's text, an overwrite shows no such knowledge.
- **Plain lines from `read_file`,** to be confirmed in 5d. It was not: with plain lines the `path:line` the prompt asks
  for in answers was wrong, and `read_file` numbers its lines (section 5.10).

Not taken: pictures from tools, a `read_only` switch per MCP server (`auto_approve` covers it), automatic summaries on
by default, and discarding type-ahead before a question (the dialog's half-second guard serves).

