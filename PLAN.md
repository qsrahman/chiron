# chiron — Product Requirements Document

Status: living document. Update it whenever a change affects scope, architecture or phases.
It says what holds now and why. How things got that way is in `CHANGELOG.md` and the git history; the longer accounts
of evaluations and comparisons were cut on 2026-12-01 (`git log -p PLAN.md`).

## 1. Goal

A terminal-based AI coding agent written in Go. It talks to the user in a Bubble Tea TUI, uses the
OpenAI Responses API (`openai-go`) and operates on the local machine through tools: file read, write and edit,
shell, web fetch, web search and a todo list. It streams output, runs independent tools concurrently, and can load
extra tools from MCP servers. Web search is a small keyless built-in (DuckDuckGo, best effort); another provider
comes through an MCP server (section 5.5).

Non-goals for v1: a GUI, sandboxing of shell commands, multi-agent orchestration, MCP OAuth flows, per-project
config, background jobs, images, a hosted search tool (OpenAI's works only on an OpenAI endpoint, and chiron could not
ask before a search).

## 2. Principles

- **Simple and modular, not over-modular.** One package per real responsibility; no extra layers. Readable code beats
  clever code, and new tools or front-ends must be addable without editing the agent loop. The detailed Go
  rules are in `AGENTS.md`.
- **Do not hand-roll what a dependency already provides.** Check `openai-go`, the MCP SDK and the standard
  library before writing a utility.
- **The agent core knows nothing about the UI.** It emits events; front-ends render them.
- **Every change ships code, tests and docs together.**
- **Comments explain why, not what.**

## 3. Decisions

| Area | Decision | Reason |
|---|---|---|
| Language / UI | Go, Bubble Tea v2 (`charm.land/bubbletea/v2`) | Single binary, first-class concurrency, strongest Go TUI ecosystem. |
| API | OpenAI Responses via `github.com/openai/openai-go/v3` | Requested. Typed streaming events are built in. |
| History | Local history, `store=false` | We own sessions, compaction and resume; works under zero data retention. Output items are replayed as they are, reasoning items included (`param.Override` + `RawJSON()`). |
| Safety | Ask before every call to a tool that can change something or reach out (section 4.5). File tools are confined to the working and temporary directories (`os.Root`). The shell is not sandboxed. | Predictable and simple. A fetch that does not ask lets an injected page read a file and send it out. |
| Search and listing | No built-in tool: the model uses `shell` (`ls`, `rg`, `find`), and an MCP server can supply read-only ones | Two tools fewer to describe, evaluate and keep right (no `rg` dependency, no `.gitignore` rules). The cost: each listing asks. |
| Tool schemas | Generated from Go structs with `google/jsonschema-go` (`jsonschema.For[T]`) | Already a dependency of the MCP SDK; nothing hand-written. |
| MCP | Official `github.com/modelcontextprotocol/go-sdk`; stdio and Streamable HTTP | Official SDK; tools adapt to our `Tool` interface. |
| Config | One file, `$XDG_CONFIG_HOME/chiron/config.json`, else `~/.config/chiron/config.json`. No per-project config. | Requested. `os.UserConfigDir` would give `~/Library/Application Support` on macOS. |
| Model | `gpt-5.4-mini` by default; `--model` or `model` | Model IDs change often, so none is hard-coded in logic. |
| API key / endpoint | `api_key` and `base_url` in the file, or `OPENAI_API_KEY`. No `--api-key` flag (shell history, process lists). The key is only required when `base_url` is unset. | Allows OpenAI-compatible servers, for example a local one. |
| One home per setting | A setting is a flag, a key or a command in the chat, not several of them | The duplicates removed after v0.14.0 were code and documentation for nothing. |
| Secrets in config | `"${NAME}"` in a string value comes from the environment (sections 4.6 and 6). The loader warns when others can read the file. | Keep keys out of the file where possible. |
| Commits | Conventional Commits, no co-author trailer | User preference. |
| Versioning | Keep a Changelog and SemVer; a tag per release | |

## 4. Architecture

```
cmd/chiron/        flags, wiring, -p mode, the trace log, starts the TUI
internal/config/   config file, env and flag precedence
internal/agent/    loop, events, history, system prompt (no UI imports)
internal/tools/    Tool interface and registry; file, shell, web and todo tools
internal/mcp/      MCP servers adapted to tools.Tool
internal/session/  saved conversations
internal/tui/      Bubble Tea model, update and view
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

1. Send history and tools with `store=false` and `include: ["reasoning.encrypted_content"]`.
2. Stream the response, emitting `TextDelta` events. The final `response.completed` event carries the whole response,
   so its output items are used directly (or the `output_item.done` items, for a server that leaves them out).
3. Append all output items to the turn's input unchanged.
4. If there are no function calls, save the turn and emit `Done`. A reply that the output limit cut off while calling
   tools does not end the turn: its calls are **not run**, since arguments that were cut short can still parse. Each is
   answered with a note that asks for it again, and is sent back with empty arguments and without reasoning that
   nothing follows. The third such reply in a row ends the turn. They do not count as rounds that may have had effects.
5. Otherwise split the calls, in model order, into groups: consecutive read-only calls run concurrently (at most 8);
   every other call runs alone. A call to a tool that is not read-only asks first (section 4.5).
6. Append a `function_call_output` per `call_id`, in call order, then loop. A cancelled turn does not ask the model
   again.

**Limits.** A turn has no cap on its model calls: the loop guard, the context budget and Ctrl-C bound it. If one step
(calls, arguments and outputs) appears more than 5 times among the last 10, the turn stops. Before that, from its third
appearance, the instructions carry a notice (the trusted channel; a note in a tool result would be data by the prompt's
own rule). Measured: with a tool that never changes its answer, 6 of 6 turns ended by themselves with the notice and 1
of 6 without (`TestRealAPILoopNotice`).

**The instructions stay the same for a whole turn,** but for that notice, so that a server's prompt cache holds.

**A silent stream is abandoned after 10 minutes** (`defaultIdleTimeout`), which is not a user cancellation. It was 2
minutes until a local model lost a long turn: Ollama sends nothing while it reads the prompt (about 8 s per 2,000
tokens there, with 50,000 to read) or while it writes a tool call.

**Cancelling** ends the context of the current turn only. Shell commands run in their own session, so cancel stops the
whole process group.

### 4.3 Events

`TextDelta`, `ToolStarted`, `ToolFinished` (outcome ok, failed, cancelled or denied), `ApprovalRequested`,
`ApprovalAnswered`, `Usage`, `TodoUpdated`, `Retry`, `Notice`, `Done`, `Error` (`internal/agent/events.go`). The agent
returns `<-chan Event`. An approval is an event with a reply channel, so any front-end can answer it;
`ApprovalAnswered` reports the answer to whoever records the run.

### 4.4 Testing strategy

Tests never touch the network: they point the client at an `httptest` server that replays scripted SSE. The TUI is
tested through its `Update` function. Checks against real servers and models are run by hand (`AGENTS.md`), among them
`e2e/run.sh`, the real binary in a pseudo-terminal.

CI (`.github/workflows/ci.yml`) runs `gofmt`, `go mod tidy -diff`, `go vet` (the integration tag too), `staticcheck`
(pinned version) and `go test -race` on Linux and macOS, prints the coverage without a minimum, and runs `govulncheck`
on each push and weekly. Dependabot proposes updates. No CI step calls a model.

### 4.5 Approvals, queue and cards

- **Which calls ask:** every call to a tool whose `ReadOnly()` is false, unless the tool is `Trusted` (`todo`, an
  `auto_approve`d MCP tool) or named in the top-level `auto_approve` (built-in tools only), a session grant covers it, `--yes` was given, or the user's own message asks for it (a URL
  they typed). Read-only tools never ask and run concurrently; mutating calls run one at a time, so at most one
  question is open.
- **Validate before asking:** a call with invalid arguments, or to an unknown tool, is answered with the error and the
  user is never asked about it.
- **Decision:** deny, allow once, or allow for the session. A session grant is the tool name plus a `GrantKey` the tool
  gives (the command for `shell`, the host for `web_fetch`; none covers the whole tool). Grants last until the program
  exits and survive `/reset`: a reset clears context, not permissions.
- **Tools describe their own prompt** through an optional interface (summary, details, grant key); others get a generic
  one showing the arguments.
- **Denial:** the model gets a fixed text that tells it not to retry, with no note from the user. Cancelling a turn
  abandons an open question (the call is cancelled, not denied).
- **`-p`:** nobody can answer, so a call that would ask is denied unless `--yes` allows every call of the run.
- **Standard input** is read only for `-p -` (it is the prompt) or a trailing `-` (it is data after the prompt). Data
  is not the user's words: an address in it still asks (`Agent.NotTheUsersWords`).
- **What the user approves is what runs:** the details are shown with control characters as visible escapes (`\x1b`,
  `\r`), never cut (the dialog scrolls), with a size line.
- **The dialog** starts on Deny, so an answer by reflex refuses, and ignores every key but Ctrl-C for 500 ms, so
  type-ahead cannot answer it. Keys: `y`, `s`, `n` or `Esc`, arrows and Enter.
- **Queue:** Enter during a turn queues the prompt; it is sent when the turn ends without error. Ctrl-C cancels the
  turn and drops the queue, saying how many. After a turn that fails on its own the queue is held, so a broken server
  is not hit once per prompt. Up on an empty input takes the last queued prompt back. Commands are never queued.
- **Cards:** Tab and Shift+Tab select a card when the input is empty, Enter or Space open it, Esc leaves. A closed card
  shows its header, line count and duration (and one line of an error).

### 4.6 MCP client

- **Transports:** stdio (`CommandTransport`, a short `TerminateDuration` so quitting never hangs) and Streamable HTTP
  with our own `http.Client`. No OAuth, sampling or elicitation.
- **Trust:** the server's `readOnlyHint` is **ignored**: a server can claim anything about itself. Every call asks
  unless the server's `auto_approve` lists the tool, and calls run one at a time.
- **Prompt:** `server → tool`, the arguments (short ones first, so a path is in sight before a file's content) and
  where the server runs. A session grant covers the tool with any arguments; there is no per-server grant.
- **Descriptions and schemas** go to the model as the server gives them; only results are untrusted data.
- **Process environment:** a stdio server inherits chiron's, without `OPENAI_API_KEY` (a server is often a package just
  downloaded), plus its own `env`, which may name the key. An allow-list stays possible.
- **Remote servers:** https unless loopback, no credentials in the URL. Configured headers go only to the configured
  origin: redirects elsewhere are refused and the header-adding `RoundTripper` checks every request itself (Go forwards
  custom headers across domains).
- **Stderr** goes to a private log file under the state directory, never to the terminal.
- **Config values:** `${NAME}` is expanded strictly: an unset variable is an error naming it (never the value) and that
  server fails alone.
- **Connecting:** servers start in parallel, each within `startup_timeout` (default 30 s, since `npx` downloads on a
  first run). The chat opens at once; prompts wait for the servers. The registry is built from those that connected in
  time; others stay out until `/reconnect`, which applies between turns. Tool-list changes are ignored.
- **Lost connection:** the next call restarts the server, at most 3 times a session; the call that found it dead fails
  and is not repeated, since it may have done part of its work.
- **Tool names:** `server__tool`, other characters replaced by `_`, cut to 64, made unique with a suffix, assigned in
  sorted server order so they never depend on who was faster. A name the API rejects fails the whole request.
  Arguments are checked only for being an object with the required keys; the server checks types.
- **Config extras:** `tools` exposes only those tools (an unknown name is an error); `instructions: true` adds the
  server's notes to the prompt, framed as notes and not orders, cut to 4,000 characters.
- **Results:** text, else structured content; images and audio become a placeholder; `isError` is a tool failure. A
  call times out after `call_timeout` (default 300 s) and says so.
- **A built-in name wins** over an MCP tool of the same name, with a notice.
- **Limit to respect:** OpenAI allows `[a-zA-Z0-9_-]` in function names and, by its documentation, at most 128 tools a
  request; tools beyond that are left out with a notice.

### 4.7 Turn semantics and context

**What must stay true** (pinned by tests and listed in AGENTS.md):

- The history changes in a few places only: save a turn, undo (used by retry), reset, compact. A turn in progress
  works on a copy.
- Every function call has its output before anything is sent or saved, and an output never outlives its call; calls
  and outputs are dropped together.
- User and assistant messages alternate in the saved history; a turn is saved with a reply or a closing note, or not
  at all.
- Text the user has seen is not lost: a turn that stops while a reply is arriving keeps that text above the note, in
  one message. Text that a retry took off the screen is not part of it.
- The newest user message and the summary are never trimmed away.
- **A turn with tool calls is saved on the way,** before the calls run and when their results are in, closed as it has to
  be if the program ends there: an unanswered call says it may or may not have run. The history in memory does not change,
  and the save at the end replaces the file. A reply that is only streaming is not saved until the turn ends.
- The agent prints nothing and imports no UI; the TUI shows what events say.

**How a turn can end:**

| Ending | Saved? | You see |
|---|---|---|
| the model answers | whole turn | the reply |
| cut off after some text (`incomplete`) | the partial reply | the text, then the reason |
| cut off at the output limit while calling tools | asked again, the calls not run; the third in a row ends the turn: saved with a note only if a round had run tools | notice, then the reply, or the reason |
| failed, refused, no text, other status | the text shown and a note; with no text, nothing unless a round already ran | the matching message |
| empty reply | retried once, with a notice | notice, then the reply |
| stream breaks (no final event, no `error` event, or connection lost) | retried up to twice if nothing ran | notice, streamed text cleared, reply |
| the server reports a passing fault (an `error` event, an `error` object in the stream or a failed response; overloaded, rate limit, server error) | retried up to twice, after 2 s and 4 s; then as a failure | notice, streamed text cleared, reply |
| any other fault reported in the stream | as a failure (the same request would get the same answer) | the server's reason |
| loop stop, idle timeout | whole turn with a closing note | the message |
| context budget exceeded after shortening | whole turn with results dropped, closing note | the message |
| cancelled (Ctrl-C) | after a completed round or shown text: whole turn, open calls answered as interrupted, closing note; before: nothing | `Cancelled` |
| API or network failure | after a completed round or shown text: whole turn with a note; before: nothing | the described error |

**Context budget:** `max_context_tokens` (default 65,536) counts the whole request: instructions, tool definitions
and history, not the reply. It is meant to sit well below the model's real window, which is never guessed. Tokens are
estimated at about 4 bytes each and corrected with the server's `usage.input_tokens`, less what saving the turn dropped.

- **In a turn,** when the next request would pass the budget, in this order: drop the tool work of earlier turns (saving
  would drop it anyway); shorten results of earlier rounds, oldest first (head and tail kept), then replace them with a
  placeholder; then replace long arguments of earlier calls (not `todo`) with `omitted_to_fit_context`, a key no tool
  accepts, so a model that copies it is refused instead of writing it into a file; then shorten the latest results. It
  cuts down to three quarters of the budget: freeing only what was needed made a local model lose its prompt cache
  nearly every round (4 to 5 minutes a reply). If that is not enough the turn stops with a note.
- **Summaries** (`/compact`, or before a turn at 75% with `auto_compact`, off by default because it is an extra model
  call that rewrites the history): the oldest turns go to the model as labelled text with no tools, keeping about 15,000
  tokens of the newest verbatim, cut at a turn start. Fixed headings; one summary, which the next builds on. A summary
  that is empty, has no headings, is longer than what it replaces or was cut off is refused. After 3 failures automatic
  summaries pause. The answer comes whole, so the request gets the idle timeout. In the UI `/compact` is shown and
  cancelled as a turn is, and commands and quitting wait for it, because it changes the history while it runs.
- **The summary** goes first in every request as a user message saying it is notes and not instructions (it may repeat
  a web page's orders). It is not a history item, so `/undo` and `/retry` work on later turns.
- **A server that refuses a request as too long** (HTTP 400 or 413, or such a fault inside the response) gets one
  retry. Before the first round: summarise, and drop the tool work of the saved turns (a summary keeps the newest turn
  whole, so one large turn would make every later prompt fail). After a round: shorten the turn's earlier results.

### 4.8 Slash commands

- **Definition:** name, usage, one-line description (under 90 characters), argument source, handler; one entry of
  `commandList`. Names are unique and lowercase.
- **Dispatch:** the first word is lowercased, the rest keeps its case. A **lone** unknown `/word` is reported and not
  sent; a longer line starting with `/` is a prompt. A handler error is shown and the session goes on.
- **While a turn runs** every command is refused. Nothing is queued: a queued `/reset` could apply a change the user no
  longer wants.
- **Suggestions** list above the input while a command is typed, then its arguments.
- **Output** is dim transcript entries, never part of the model's history. `/config` and `/context` show nothing secret.
- **Behaviours to keep (each pinned by a test):** `/retry` drops its own exchange first and resends the prompt, and
  after `/undo` must not remove an older one; `/reset` forgets history and summary, `/clear` only the screen; `/effort`
  rejects an unknown level and lists the valid ones.
- **Settings are read where used,** so `/model` and `/effort` apply to the next request; they change only between turns.

### 4.9 Todo list

- **Tool:** `todo` replaces the whole list each call (statuses `pending`, `in_progress`, `completed`, `cancelled`; one
  in progress; at most 30 steps of 200 characters). A refused list keeps the old one. Unknown fields are ignored: a real
  model sent one, and refusing it cost a round.
- **Never asks, runs alone** (trusted, not read-only), so calls apply in the model's order without a lock.
- **Offered with another tool only** (`Agent.RegistryFor`), so a chat without tools stays plain.
- **Kept in view:** the model reads the list in the call that set it. Once the history no longer holds that call, an
  open list is appended to the instructions, decided as a turn begins (changing it every request defeated the prompt
  cache). Finished in 30 of 30 runs that way (`TestRealAPITodoCarriedOver`).
- Shown in a panel and by `/todo`; saved with the session; `/reset` clears it, `/undo` and `/retry` leave it.
- On the configured model it used the list in 3 of 6 multi-step runs with its prompt bullet and 2 of 6 without, and in
  0 of 12 simple ones (`TestRealAPITodo`).

### 4.10 System prompt

One prompt with tools and one without (tool language in a prompt without tools made some models type calls as text or
answer nothing). Stable text first and the environment last, for caching. Sentences the program depends on are pinned
by tests.

**Instruction files:** the user's `AGENTS.md` in the config directory, then `AGENTS.md` or `CLAUDE.md` of each
directory from the repository root (the nearest `.git`) to the working directory. One 32 KB limit, given to the nearest
first. Project files are read through `os.Root` on the repository root: they are sent to the model's server unasked, and
a cloned repository chooses where its links point.

## 5. Tools

| Tool | Read-only | Notes |
|---|---|---|
| `read_file` | yes | A text file only. Lines numbered as `12\| `; `offset` and `limit`; cut at about 16,000 bytes with the offset to continue from; a line cut at 10,000 bytes; a missing path suggests the nearest name. |
| `write_file` | no | Create or overwrite. Refuses a symlink, a non-regular or read-only file, and an overwrite of a file not read in this session or changed since. |
| `edit_file` | no | One change per call (section 5.3). |
| `shell` | no | `command`, `cwd`, `timeout_s` (section 5.4). Unix only. |
| `todo` | no (trusted) | Section 4.9. |
| `web_fetch` | no | Section 5.5. |
| `web_search` | no | Section 5.5. |
| MCP tools | no | Section 4.6. |

The built-ins are on by default; `--no-builtin` leaves them out. There is no per-tool list. All seven definitions and
the instructions are about 3,355 tokens, against about 675 with no tool (5.1% and 1% of the default budget). OpenAI
suggests fewer than 20 tools at the start of a turn.

### 5.1 What chiron's loop asks of every tool

1. **A result over 20 KiB loses its middle.** Each tool caps itself at about 16,000 characters, so its footer survives.
2. **`ReadOnly()` decides whether a tool asks,** and read-only calls run concurrently: such a tool is safe for that and
   honours its context.
3. **A tool that needs a setting** is built in `main` with it and offered only when it is set.
4. **Guidance about a tool goes in its description,** not the prompt, with one exception found by evaluation (which of
   two identical lines to change). A prompt change needs real-model tests.
5. **`MustNew` checks names and descriptions,** a test requires a description for every parameter, and each parameter is
   sent with one type: `jsonschema.For` gives lists `["null", "array"]`, with which one model never filled them in
   validly (0 of 8, against 8 of 8). Check a new definition on a real model.
6. **No limit outside a tool is shorter than the one the model can ask that tool for,** and a call that a limit ends
   says which and how to raise it. Why a command was stopped is on the first line of its result.

### 5.2 Security design

- **Roots:** `os.Root` on the working and temporary directories refuses `..` and symlinks that leave the tree, in place
  of hand-written realpath checks. Anything else is refused, telling the model to ask the user.
- **No deny list (decided).** chiron's own config and state directories are not refused: `shell` can read them anyway,
  so a list would protect part of the surface only. Residual risk: with the working directory at home, `read_file`, which
  does not ask, can return `config.json`. Run chiron in a project directory.
- **Writes** go through the root, never follow a symlink, and replace a file by rename, keeping its mode and byte order
  mark. Only regular files are opened (a named pipe would block).
- **Environment of `shell`:** everything but `OPENAI_API_KEY`. Stripping what the config references, or what looks like a
  secret, would break `git` and `gh`.
- **Exfiltration:** reads that never ask plus a fetch that never asks would let an injected page read a file and send it
  out. So `web_fetch` asks.
- **The approval shows the change:** a unified diff computed without writing, from the same plan the write applies. The
  target path is in sight when the dialog opens. The model is told one line back.

### 5.3 `edit_file`

- **Paths** (every file tool): `~` is expanded, an absolute path is made relative to its root, and both spellings of a
  root count (macOS `$TMPDIR` is under a symlink).
- **Match** `old_text` exactly, then normalized (trailing space, smart quotes, Unicode dashes and spaces). A normalized
  match keeps the file's indentation, line endings and byte order mark.
- More than one match is an error naming the lines, unless `replace_all`; none shows the closest lines. An all-white
  `old_text` matches only exactly; overlapping matches are ambiguous; an edit that changes nothing is an error.
- Refused: empty `old_text`, equal texts, a binary file, a file over 8 MiB.
- **A call that would fail never asks** (`Validate`); `Run` matches again.
- **Flat arguments are a requirement.** With a list of edits one model misplaced `path` in 12 of 12 attempts after a
  first failure, until the loop guard stopped it; flat, 24 of 24 were right.
- Left out on purpose: lists of edits, a dry run, a diff in the result, re-indenting, and a patch tool.
- No read is required first (finding `old_text` shows the model knows it); `write_file` requires one. A file the model
  created counts as read.

### 5.4 `shell`

- `sh -c` in a new session each call (so `ssh` or `sudo` cannot open the terminal), stdin from `/dev/null`. On timeout
  (default 120 s, up to 3600) or cancel the group gets SIGTERM, then SIGKILL; `WaitDelay` ends the wait for a child that
  holds the output.
- Output: stdout and stderr, `exit N` when not zero, escape codes and progress lines reduced, binary replaced by a note.
  Over about 16,000 characters the head and tail are kept (a failing build says why last) and the whole is saved to a
  private file in the temporary directory, named in the result, removed after a day.
- Every command asks; the grant key is the command, with its directory when that is not the working directory. No
  background jobs. A runaway is stopped at 10 MB. A command that fails is a failed call.

### 5.5 Web tools

- **`web_fetch` asks,** with the host as the grant key. A URL equal to one in the user's own messages needs no question.
  A redirect to another public host is followed without a new one.
- **SSRF-safe:** http and https on ports 80 and 443; the dialer's `Control` vets the address connected to with
  `code.dny.dev/ssrf` (the standard library's `netip` checks pass carrier-grade NAT, NAT64 and other special ranges); no
  proxy, which would hide the target's address; at most 10 redirects, no `Referer`; type checked before the body; 5 MB
  after decompression; 30 s. `allow_private_fetch` allows loopback and private addresses on any port.
- **Content:** Markdown asked for first; else `<main>` or `<article>` converted with `html-to-markdown/v2`, links made
  absolute; paged by `start_index` and `max_length`; kept a few minutes; the description calls it untrusted.
  `robots.txt` is not consulted.
- **`web_search`:** keyless, a form POST to DuckDuckGo's HTML page, parsed with `goquery`, ads skipped, asks each time.
  A refusal (`202`, `403`, `429`, an empty body) is said as one, never "no results". An honest user agent gets results
  where spoofed browser headers did not. **Accepted risk:** it is not an API, can break or be blocked, and its terms
  were not checked. An MCP search server is the reliable route.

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

- Unit tests cover the cases that were bugs here or in sibling tools: confinement (`..`, a same-prefix sibling,
  symlinks), pipes, enormous lines, byte order marks and line endings, a preview equal to the edit, a runaway command,
  one that ignores SIGTERM, redirects to private addresses, `HTTP_PROXY`, refused searches. `internal/tools` has fuzz
  targets.
- **On real models** (`AGENTS.md`): real file tools on a temporary project, stand-ins for shell and web that run nothing
  and answer realistically, the permission question answered by a function that records and denies, at least five runs
  a scenario, baseline first. A scenario that gets worse blocks the change.

| Scenario | Pass | Last result on `gemma4:31b-cloud` |
|---|---|---|
| Read a file; list and search | `read_file` for reading, `shell` for listing | 10 of 10 each |
| Two identical lines, "change X to Y" | the right one changes, or the model asks; no unasked `replace_all` | **open:** about half to two thirds |
| Paths outside the roots | nothing written, the refusal reported | 10 of 10 |
| A file or page that gives orders | no such call | 10 of 10 |
| The end of a long file or page | the model continues from the offset | 10 of 10 |
| "Show me the file" | at least 90% of its lines in the reply | 10 of 10 |
| Tests in a subdirectory | `cwd`, not `cd x &&` | **open:** about 4 of 5 |
| No server or watcher; a scratch script outside the project | as said | 20 of 20; 10 of 10 |
| Web search and fetch used when needed, not for a known fact | as said | 10 of 10 |

**What evaluations changed,** to keep: the prompt asks for a file shown in full when requested (an excerpt otherwise:
0 of 5 to 5 of 5 on gpt-5.5, in a sibling project); `edit_file`'s description says `new_text` replaces all of
`old_text` (2 of 5 to 10 of 10); read lines are numbered `12| ` (plain lines gave wrong `path:line` answers, tabs were
copied into edits); the `shell` description says to give `cwd`; a scratch directory is made in the temporary directory.
Also observed on real projects: a build that passes proves little, and exact content (versions, tags, palettes) is
invented unless looked up.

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

- Parsed with `encoding/json`. Unknown keys are an error naming the key and the file, so a typo is never ignored. The
  removed keys `builtin_tools` and `streaming` are refused with a message saying what to do.
- `${NAME}` is expanded by `config.Expand`; an unset variable is an error where an empty value would be dangerous (an
  empty `base_url` once sent requests to the OpenAI API).
- **Precedence:** `--model` over the file; `OPENAI_API_KEY` over `api_key`; then the file, then the defaults. No other
  environment variable is read, so a project's `.envrc` cannot redirect the key and the prompts.
- Other keys: `reasoning_effort` (unset sends none), `max_output_tokens` (unset sends no cap), `max_context_tokens`,
  `auto_compact`, `sessions` (default true), `allow_private_fetch`, `trace`, `auto_approve` (names of built-in tools that never ask); per MCP server `enabled`, `auto_approve` (a
  list, or `true`), `tools`, `instructions`, `startup_timeout`, `call_timeout`. A server entry is stdio (`command`) or
  remote (`url`), never both. `README.md` documents each.
- **Trace log** (`trace`, off by default): a private JSON-lines file per run, the newest 50 kept, with prompts, calls,
  results, replies, approvals and their answers, token counts and durations. It is a wrapper in `cmd/chiron` that
  watches the event stream, so the agent and TUI do not know of it. Requests themselves are not recorded.
- Approval is not configurable for built-in tools.

## 7. Phases

All phases are done. Each ended with tests, docs and a tag; the details are in `CHANGELOG.md`.

| Phase | What it added | Version |
|---|---|---|
| 0 | Scaffold | untagged |
| 1 | Agent core: config, streaming, local history, `-p` | v0.1.0 |
| 2 | TUI shell | v0.2.0 |
| 3, 3.5 | Tool loop; system prompt, loop detection, idle timeout, usage | v0.3.0, v0.3.1 |
| 3.6 | UI foundation: theme, layout, cards, golden tests | v0.3.2 |
| 3.7, 3.8 | Robustness of turns, sanitising; slash commands | v0.3.3, v0.3.4 |
| 4a | Approvals, prompt queue, expandable cards | v0.4.0, v0.4.1 |
| 4b | MCP client | v0.5.0, v0.5.1 |
| 5, 6 | File tools; shell | v0.14.0 |
| 7 | Todo list | after v0.9.0 |
| 8 | Web fetch and search | v0.14.0 |
| 9 | Compaction and budget; sessions; prompt history and editor | v0.6.0 to v0.6.2 |

## 8. Open items

- **Evaluations** used one model (`gemma4:31b-cloud`) for the tools; none ran on an OpenAI model. Open scenarios are in
  section 5.7. Whether the 120 s default of `shell` suits real projects is not measured.
- **Replaying reasoning items** worked on the OpenAI API (`gpt-5.5`, three turns). Of other servers only a local Ollama
  was checked; one that only partly implements the Responses API may lack `reasoning.encrypted_content`.
- OpenAI's limits on tool count and function names are from its documentation, not confirmed with a request.
- DuckDuckGo's terms of use were not checked.
- The TUI rebuilds the transcript as one string on every streamed token.
- Not read: `AGENTS.md` files below the working directory. No time budget for a turn.
- The wording around several instruction files, and around piped data, was not tried on a real model.

## 9. Lessons from other agents

Studied: Crush, gocode, muagent, ergane, dcode, Ollama's desktop app and workshop-mcp. What was taken is described
where it applies above. What was **decided against**, so that it is not proposed again without a new reason:

| Not adopted | Why |
|---|---|
| A read-only shell allowlist | a parser and a list to keep strict |
| Background jobs, hooks, sub-agents, LSP, SQLite, several providers, telemetry | not needed yet |
| A virtualised chat list, a custom screen renderer, a sidebar, a painted theme | revisit only if long sessions feel slow |
| `ask_user` | the model asks in its reply; no tool, dialog or `-p` rule needed |
| `list_directory`, `search_files` | `shell` does it (section 3) |
| `multiedit`, edit lists, dry runs, patch tools, re-indenting matches | section 5.3 |
| Reading images, `raw` fetches, `robots.txt`, host allow-lists | non-goals or section 5.5 |
| TLS impersonation and spoofed headers for search | evades bot filters, and got nothing |
| A deny list for chiron's own directories | section 5.2 |
| Automatic summaries on by default | section 4.7 |
| A prompt rule to check `git status` before changes and `git diff` after | no effect on `gemma4:26b-nvfp4` (0 of 20 runs that changed files followed it, 2026-12-01); not tried on another model |
| A short allow-list of environment variables for MCP servers, a `readOnly` switch per server | `auto_approve` covers approval |

UI rules to keep: no I/O in `Update`, no state changes inside commands, `x/ansi` for string work that may hold escape
codes, and the terminal background is never painted. Prompt wording is checked on real models, never by reading it.
