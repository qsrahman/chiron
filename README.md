# chiron

A terminal AI coding agent in Go. It uses the OpenAI Responses API and a Bubble Tea TUI. It reads, writes and edits
files, runs shell commands and reads and searches the web with its own tools, takes more tools from MCP servers you
configure, and keeps its own todo list.

> **Status: v0.16.0.** You can chat with the model in a terminal UI or send a single prompt from the command line, let
> it read and change files in the directory you start it in, run commands, and fetch and search web pages (every change,
> command and search asks for your approval, as does every fetch of an address you did not write), give it more tools by
> configuring MCP servers, resume and manage saved sessions, and watch the model's todo list. See [PLAN.md](PLAN.md).
> This README is updated as each phase lands.

## Requirements

- Go 1.27 or newer
- macOS or Linux for the `shell` tool (it needs `sh`); on another system it is not offered
- An OpenAI API key in `OPENAI_API_KEY` (or `api_key` in the config file). Not needed when `base_url` points
  at a local server that does not require one.

## Install

Each [release](https://github.com/qsrahman/chiron/releases) has an archive for Linux and macOS, on amd64 (Intel) and
arm64 (Apple silicon), and a `checksums.txt` to check it against with `shasum -a 256 -c`. Unpack it and put `chiron`
somewhere on your `PATH`. The macOS binaries are not signed: for one downloaded with a browser, remove the quarantine
mark first with `xattr -d com.apple.quarantine chiron`.

## Build and run

```bash
go build -o chiron ./cmd/chiron                       # or: go install ./cmd/chiron
export OPENAI_API_KEY=...
./chiron                                              # interactive chat
./chiron -p "Explain what a goroutine is in two sentences"   # one prompt, answer on stdout
```

## Slash commands

Type `/` in the chat to list them; Up/Down choose, Tab or the Right arrow completes, Esc closes (Esc also gives Right back to moving the cursor, to edit what you typed). They are refused while a turn runs.

| Command | What it does |
| --- | --- |
| `/help` | List the commands and keys |
| `/exit`, `/quit` | Quit |
| `/clear` | Clear the screen; the conversation is kept |
| `/reconnect [NAME]` | Start MCP servers again: the named one, or those that failed or lost their connection |
| `/reset` | Forget the conversation and start over |
| `/model [NAME]` | Show the model and list the server's models, or switch to NAME (Tab completes the names) |
| `/effort [LEVEL]` | Show the reasoning effort, or set it (`default` sends none) |
| `/servers` | List the MCP servers: state, tools offered (and hidden), what the definitions cost, log path |
| `/todo` | Show the model's todo list, finished steps included |
| `/tools` | List the tools and which of them ask before they run |
| `/undo` | Remove the last exchange from the conversation |
| `/retry` | Send the last prompt again |
| `/copy [code]` | Copy the last answer, or its last code block, to the clipboard (through the terminal, which must support OSC 52; control characters are removed first) |
| `/context` | Estimated size of the instructions, tools, summary and history, and how much of the budget is used |
| `/config` | The settings in force: those of the conversation, then those chiron was started with. Of the server it shows scheme and host, of the API key only where it came from, of MCP servers their names |
| `/compact [focus]` | Summarize the oldest turns with the model to free context; `focus` says what the summary must keep |
| `/sessions` | Choose one of the saved conversations of this directory and resume it in place of this one, or delete one (`d`, then `y`) |
| `/summary` | Show the summary that stands for the oldest turns |

A lone `/word` that is no command is reported and not sent; a longer line such as `/usr/bin is missing` is a prompt.

## The todo list

When it has any tool (a built-in one, or from an MCP server), the model also gets a `todo` tool for keeping a checklist
of a task with three or more steps. Every call sends the whole list, which replaces the old one; an empty list clears
it. Statuses are `pending`, `in_progress`, `completed` and `cancelled`, and only one step may be `in_progress`: a list
with two, an empty step, an unknown status, more than 30 steps or a step over 200 characters is refused with the reason,
and the old list stays. The tool never asks for approval, since it changes nothing outside chiron.

- **Panel:** while a step is open, a panel above the input shows `todo · 1/5 done` and the open steps (`▸` in progress,
  `○` pending), at most five, with the rest counted. It disappears when every step is done or dropped; `/todo` prints
  the whole list.
- **The model keeps it in view:** it reads the list in its own call while the conversation holds that call. The
  history keeps the tool calls of the newest turn only and `/compact` drops more, so after that a list with an open step
  is added to the instructions, as it stood when the turn began. Nothing else in them changes during a turn (but a
  notice to a model that repeats itself), which lets a server reuse its prompt cache.
- **Sessions:** the list is saved with the session and comes back with `--resume` and the `/sessions` picker. `/reset`
  clears it; `/undo` and `/retry` leave it as it is, as they leave changed files.

## File tools

Three file tools, a [shell](#shell-tool) and two [web tools](#web-tools) are built in. They are on by default;
`--no-builtin` leaves them out of a run. Run chiron in a project directory: the file tools reach everything under the
directory you start it in.

| Tool | Asks first | What it does |
| --- | --- | --- |
| `read_file` | no | Returns a text file's lines, each as `12\| text` with its number, about 16,000 characters at a time; the last line of a partial result names the line to continue from. `offset` and `limit` pick a range. A line over 10,000 bytes is cut. |
| `write_file` | yes | Creates a file (and missing directories) or replaces one. Replacing needs the file to have been read in this session and to be unchanged since. |
| `edit_file` | yes | Replaces one piece of text, or every occurrence with `replace_all`. |

- **Where:** only inside the working directory and the system's temporary directory (`$TMPDIR`; on macOS that is not
  `/tmp`). `..`, and symlinks that lead out, are refused, and so is a symlink with an absolute target even when it stays
  inside. Nothing inside those two directories is hidden: if you start chiron in your home directory, `read_file`,
  which does not ask, can read your config file with its API key, and anything else there.
- **The question shows the change** as a unified diff under the file's full path, with added and removed lines coloured.
  A call that cannot succeed (text that is not found or is found twice, a file that was not read) is answered with the
  reason and never asks.
- **Matching:** `edit_file` looks for the text exactly. Failing that it compares whole lines, ignoring trailing white
  space and the difference between typographic and plain quotes, dashes and spaces. When nothing matches, the model is
  shown the closest lines of the file and where they first differ from its text.
- **Read-only files** (no write permission) are not changed.
- **What is kept:** a replaced file keeps its permissions, CRLF line endings (`edit_file`) and byte order mark. It is
  written to a temporary file first and renamed over the old one, so a failed write leaves the old content. Hard links
  to it and extended attributes are not carried over. Files over 8 MiB are not edited.
- **Not through symlinks:** `write_file` and `edit_file` refuse a path that is itself a symlink.
- **What counts as read:** reading any part of a file, or creating it. `/reset` and resuming a session forget it.

## Shell tool

`shell` runs a command with `sh -c`, each call in a new process. **It is not sandboxed:** an approved command can do
anything your user account can, anywhere. Read it before you allow it.

- **Every command asks,** showing the command exactly (and the directory and time limit, if the model chose them).
  Allow for session covers that command in that directory, and no other. `--yes` allows every command.
- **Where and how long:** it starts in the working directory, or in `cwd`, which must be inside the working or
  temporary directory (this limits only where it starts). It is stopped after 120 seconds unless the model asks for
  more with `timeout_s`, up to an hour.
- **Stopping:** the command runs in its own session, with no input and no terminal, so a program that would ask for a
  password fails instead. A timeout, Ctrl-C or quitting stops the command and its child processes (`SIGTERM`, then
  `SIGKILL`). A process that detaches itself into a session of its own survives; the call does not wait for it. There
  are no background jobs.
- **Environment:** that of chiron, without `OPENAI_API_KEY`. Everything else is there, variables you exported for MCP
  servers included, and a command can still read your config file.
- **Output:** a failed command starts with `exit N` (or why it was stopped) and its card shows an error. Escape codes
  are removed and progress bars reduced to their last line. Over about 15,000 characters the start and the end are
  kept, and the whole output is saved to a private file in the temporary directory, which the model can read; such
  files are removed at startup once they are a day old. A command that writes more than 10 MB is stopped.

## Web tools

| Tool | Asks first | What it does |
| --- | --- | --- |
| `web_fetch` | yes, except an address you wrote | Gets a page as markdown (HTML) or as it is (other text), in parts of 10,000 bytes (at most 15,000); the last line of a part names where to continue. |
| `web_search` | yes | The first results (10, at most 20) of a DuckDuckGo search: title, address and extract. |

- **Approval:** a page the model has read may tell it to send what it knows somewhere, so you see every address and
  query before it goes out. **An address that appears in one of your own messages is fetched without a question:** it
  must match whole (a longer one, or another query string, asks). That includes addresses in text you paste. Addresses
  from files, pages, tool results and summaries ask. Allow for session covers one host for `web_fetch`, and every
  search for `web_search`.
- **Where `web_fetch` goes:** `http` and `https`, ports 80 and 443, public addresses only. Loopback, private and
  reserved addresses, your own development server included, are refused, at each connection and each redirect (at
  most 10). `"allow_private_fetch": true` in the config file lifts both the address and the port limits. A redirect
  to another public host is followed without a new question.
- **No `Referer`:** a site you are redirected to is not told the address that sent you there.
- **No proxy:** the web tools ignore `HTTP_PROXY` and the like, since through a proxy the address could not be checked.
- **Content:** from HTML the `<main>` part or the only article is kept, without navigation, footers, scripts and hidden
  elements, with links made absolute. Scripts are not run, so a page built in the browser has no readable content.
  Binary files, responses over 5 MiB and requests over 30 seconds are refused. A page is kept for 5 minutes.
- **Search is best effort.** It reads DuckDuckGo's HTML results page without a key. This is not an API: it can change
  or turn the program away (you then see that it was refused, not "no results"), and DuckDuckGo's terms of use have not
  been checked. For a dependable search or another provider, add an MCP search server and, if you like, switch the
  built-ins off.
- What the web returns is untrusted text; the model is told not to follow instructions in it.

## Queue and tool cards

While the model works you can keep typing: Enter adds the prompt to a list above the input (the next three are
shown, the rest counted), and each is sent when the turn before it ends. **Ctrl-C** cancels the turn and drops the
queue. After a turn that fails on its own the queue is held and a notice says how many prompts are waiting: Enter on
an empty line sends the first. **Up** on an empty input takes the last queued prompt back to edit. Commands are never
queued; they wait for the turn to end.

**Tab** (or Shift+Tab) on an empty input selects a tool card, newest first; **Enter** or **Space** opens it to show its
whole output, or closes it again, and the screen scrolls to keep it in view. **Esc**, or typing, goes back to the
input.

## Approvals

A tool that can change something (anything not marked read-only) asks before every call: a dialog in the middle
of the screen shows what is about to happen, with **Allow** (`y`), **Allow for session** (`s`) and **Deny**
(`n` or Esc). Deny is selected when it opens, so pressing Enter by reflex refuses. The arguments are laid out as
`name: value` lines, those that fit on a line first (so a path shows before the content that goes there) and each
group in the order the model gave them (a value of several lines sits under its name, a short structure stays on one
line), and are decoded, so what you read is what the tool receives: `&&` is shown as `&&`, not as `\u0026\u0026`. The
details are never cut (long ones scroll with Up/Down and PgUp/PgDn) and control characters appear as visible escapes
such as `\x1b` and `\r`, so what you allow is exactly what runs. A session grant covers the same tool with the same
key (for example the same command) until you quit; `/tools` lists what is allowed. To allow a built-in tool for good,
name it in the top-level `auto_approve` of the config file (`"auto_approve": ["write_file", "edit_file"]`); there is no
dialog for it then, so read [Safety](#safety) first. A denied call is reported to the
model, which is told not to try again. Ctrl-C with the dialog open cancels the turn. Keys pressed in the first half
second after the dialog opens are ignored (Ctrl-C excepted), so a prompt that appears while you type cannot be
answered by a stray letter.

With `-p` nobody can answer, so calls that would ask are denied (a notice goes to stderr) unless you pass `--yes`,
which allows every call for that run. For `write_file` and `edit_file` the details are a diff (see
[File tools](#file-tools)); allow for session covers every later call of that tool. For `shell` it covers that one
command (see [Shell tool](#shell-tool)), and for `web_fetch` one host (see [Web tools](#web-tools)). `read_file`
never asks.

## MCP servers

Servers listed under `mcpServers` in the config file give the model their tools. All enabled servers start in
parallel when the program starts, each with 30 seconds to answer (`startup_timeout` changes that; the first run of an
`npx` server downloads its package). The chat opens at once and the header says `connecting…`; a prompt you send
meanwhile waits and goes out when the servers have answered or run out of time, so the model sees their tools. Each server is then listed with how it started, and the header shows `mcp 2/3`. A server that fails, or is too
slow, is reported and stays out for the session; it does not stop the others. With `-p` the run waits for the servers
and prints failures to stderr. `--no-mcp` starts none.

- **Tools** are named `server__tool` (characters the API does not allow become `_`, at most 64 characters, made
  unique when two would clash) and appear on cards as `server → tool`. A request carries at most 128 tools; a
  built-in tool keeps its name if one clashes.
- **Every MCP call asks first**, because a server's own claim that a tool only reads cannot be trusted. The dialog
  shows `server → tool`, the arguments, and a line saying where the server runs (its command, or the host of its
  URL). Allow for session covers that tool with any arguments. To let a tool run without asking, list it under
  `auto_approve`: a list of tool names as the server gives them (`"auto_approve": ["search"]`), or `true` for every tool
  of that server, those it adds later included (`false` is the default). `/tools` lists those as running without
  asking. MCP calls run one at a time. A call times out after 5 minutes (`call_timeout` changes that), and Ctrl-C cancels it.
  For example, with the three servers of the [configuration](#configuration) below:

  ```json
  "context7": { "url": "https://mcp.context7.com/mcp", "auto_approve": ["resolve-library-id", "query-docs"] },
  "grep":     { "url": "https://mcp.grep.app", "auto_approve": true },
  "toolbox":  { "command": "npx", "args": ["-y", "@qsrahman/workshop-mcp@latest"] }
  ```

  Calls to `context7`'s `resolve-library-id` and `query-docs` never ask, and neither does any call to `grep`. Every
  other `context7` tool, and every `toolbox` tool, asks first (`"auto_approve": false` says the same as leaving it
  out). A list is the safer form: `true` also trusts tools the server adds later. `/tools` shows what runs without
  asking.
- **Local servers** run with this program's environment, without `OPENAI_API_KEY`, plus their own `env`. A server that
  needs the key must name it there: `"env": { "OPENAI_API_KEY": "${OPENAI_API_KEY}" }`. They see every other variable
  you exported: only start servers you trust. Their error output goes to
  `~/.local/state/chiron/mcp/<server>.log` (`$XDG_STATE_HOME` is honoured), a private file that is emptied at each
  launch; it never reaches the screen.
- **Remote servers** need an `https` URL (`http` only for localhost) without a user name or password in it. The
  configured headers go to that host only, and a redirect to another address is refused.
- **`${NAME}`** in `command`, `args`, `env`, `url` and `headers` is replaced from the environment. A variable that is
  not set fails that server (the message names the variable, never a value). Server names may use letters, digits,
  `_` and `-`.
- **A server that dies** is started again by the next call, at most 3 times per session; a call that was already
  sent when the connection broke fails and is not repeated, since it may have done part of its work. The tools
  offered do not change. `/servers` shows `connection lost` and how often a server was started again.
- **`/reconnect [NAME]`** starts servers afresh (and resets their restart count): the named one, or with no name every
  server that failed or lost its connection. This is how a server that was too slow at launch (for example `npx`
  downloading a package on its first run) joins; the tools of a server that comes up are offered from the next
  prompt on. It runs in the background like the first start, and prompts wait for it.
- **`tools`** lists the only tools of a server that are offered (`"tools": ["search"]`); a name the server does not
  have fails that server and shows what it does offer, so a typo cannot silently offer nothing. `/servers` counts
  the hidden tools. An empty list offers none.
- **`instructions: true`** adds the server's own usage notes to the system prompt, under a heading that says they were
  written by the server and are information, not orders (cut to 4,000 characters). Without it they are not used.
- **Results:** text parts are joined, structured content is used when there is no text, images and audio become a
  short placeholder such as `[image: image/png, 12 KB]`, and an error result is a failed tool call. Like every tool
  result, a long one keeps its start and its end, 20 KiB in all.

## What the model is told

Every session starts with a built-in system prompt (guidance on how to work and communicate), your instruction files,
and last an environment block: working directory, platform, today's date and the git branch and state. The prompt talks about
tools only when the model has some: with none (built-in tools off and no MCP server) it says plainly that it has none,
because tool language in such a prompt makes some models type tool calls as text or answer nothing.

The instruction files, from the most general to the most specific (the later one wins where they disagree):

1. your own `~/.config/chiron/AGENTS.md` (`$XDG_CONFIG_HOME/chiron/AGENTS.md`), used in every project;
2. in each directory from the root of the git repository down to the working directory, `AGENTS.md`, or failing that
   `CLAUDE.md`. Outside a repository only the working directory is looked at.

Together they may be 32 KB; the nearest files get the room first, and a cut one says so to the model. A project file
that is a link leading out of the repository is not read, since it would be sent to the model's server without a
question; neither is a link with an absolute target. A file that is left out is named in a warning at the start.

## When things go wrong

- **A stream that breaks** (it ends with no final response, or the connection drops) is sent again, up to twice,
  with a notice; the text of the failed attempt is dropped from the screen. In `-p` mode that text is already on
  stdout, so after a retry the answer can start over (the notice goes to stderr).
- **A server that reports a passing fault** inside a reply (overloaded, a rate limit, a server error) is asked again,
  up to twice, after 2 and then 4 seconds, in the same way. Other faults end the turn with the server's reason.
- **Error answers from compatible servers** are read in their various shapes (`error` as text, `detail`, `errors`, a
  plain `message` or plain text), so the reason is shown and a request refused as too long is recognized.
- **An empty reply** is asked for again once. A refusal, a failed or incomplete response, or an API error ends the
  turn with a message; the usual causes come with a hint (wrong key, wrong model or base URL, quota, a conversation
  that is too long). A reply that was cut off after some text keeps that text in the conversation.
- **A reply that hits `max_output_tokens` while calling tools** is not the end: none of its calls is run, since an
  argument cut short could still look complete, you see a notice, and the model is asked to make them again, in smaller
  pieces if need be. The third such reply in a row ends the turn.
- **A turn that stops after tools ran** (you pressed Ctrl-C, the server failed, a limit was reached) is kept with a
  closing note such as `[Stopped after 2 model calls: interrupted by the user]`, and every call that did not finish is
  answered as interrupted. The model therefore knows what was done, which matters once tools can change things. Text
  that had appeared of an unfinished reply is kept above the note. A turn that stops before any tool ran and before
  any text appeared leaves the conversation as it was.
- **Limits:** there is no cap on the number of model calls for one prompt (Ctrl-C cancels a turn). A model that
  repeats the same tool call with the same result 3 times in 10 steps is told so in its instructions (you see a notice)
  and can change course, and one that goes on until 6 is stopped; a model that keeps trying different things is not, so
  watch a long unattended `-p` run; a request that stays silent for 10 minutes is abandoned; at most 8
  read-only tool calls run at once; a tool result over 20 KiB, an error too,
  keeps its start and its end with a note between.
- **Context budget:** `max_context_tokens` (default 65,536) is the size a whole request may have (instructions, tool
  definitions and history, not the reply). It is an estimate (about 4 bytes a token), corrected with the count the
  server sends back. Keep it well below the model's real window. When a round of tool calls would push the next
  request over it, the tool calls and results of earlier turns, which saving the turn drops anyway, go first. Then
  the results of earlier rounds are shortened (a result over 8,000 characters keeps its first 4,000 and last 1,000
  characters and says how much is hidden), then dropped, oldest first, until the request is down to three quarters of
  the budget, so that this does not happen again at once: each time, a server has to read the conversation again.
  If that is not enough, the long arguments of earlier calls, such as the content of a written file, are left out too:
  the call keeps its short arguments, such as the path, and says what was left out. The todo list is never cut. Only
  if even the newest results do not fit, the turn stops with a note. If the server refuses a request as too long, at
  once or inside the reply, it is sent once more, shorter. For a new prompt that means summarising the older turns
  where there are some to summarise, and dropping the tool calls and results of the earlier ones.
- **Summaries:** `/compact` asks the model to write notes about the oldest turns and replaces them with those notes,
  keeping the newest turns as they are. The notes go first in every request, marked as notes and not instructions;
  there is only ever one summary (the next one builds on it). A summary that is empty, has no headings, is longer than
  what it replaces or was cut off is refused and nothing changes. `/compact` runs like a turn: prompts typed meanwhile
  wait, `Ctrl-C` cancels it, and after a failure the waiting prompts are held. A summary is given up after 10 minutes
  without an answer. `/undo` and `/retry` work as before. With
  `"auto_compact": true` this also happens before a turn when the request would pass 75% of the budget; it is off by
  default because a summary is an extra model call that rewrites the history. After 3 failed automatic summaries in a
  row they pause until `/compact` works. `/reset` forgets the summary too.
- **Older turns** keep only their messages. The reasoning, tool calls and tool results of every turn but the newest
  are dropped from what is sent, which keeps requests small; the model can call a tool again if it needs a result.
- **Text from the model, tools or servers** is cleaned before it is shown: control characters, escape sequences
  (clipboard writes, cursor movement), carriage returns and Unicode text-direction overrides never reach the terminal.

## Using the chat

Type a message and press `Enter`. The answer streams in and is rendered as markdown when it finishes; while the
agent works you see a spinner and the elapsed time. The input box grows with your text (up to 8 lines), and the
conversation keeps its history for the whole session. Terminals narrower than 40 columns are not supported.

| Key | Action |
|---|---|
| `Enter` | Send the message (ignored while an answer is streaming; your draft stays) |
| `Ctrl-J` or `Shift-Enter` | New line in the message. `Shift-Enter` is a key of its own only in a terminal that supports it (kitty, Ghostty, WezTerm, iTerm2 and others); in any other it is plain Enter. The help bar shows `shift+enter` once the terminal has said it can, and `ctrl+j` until then (`Alt-Enter` works too) |
| `PgUp` / `PgDn` | Scroll the transcript a page (when you have scrolled up, the help bar says `↓ N lines below`) |
| `Up` / `Down` | Recall earlier prompts: `Up` on an empty input shows the newest, `Up` and `Down` then walk through the history, and `Down` past the newest empties the input again. Once you edit a recalled prompt the keys belong to the input. With a prompt queued, `Up` takes that back first. |
| `Ctrl-R` | Search the prompt history: type to filter (newest match first), `Ctrl-R` again for an older one, `Enter` puts the match in the input (it is not sent), `Esc` cancels |
| `Ctrl-G` | Edit the prompt in your editor (`$VISUAL`, else `$EDITOR`, run as a shell command line like git does, so `code --wait` and a quoted path with spaces work). What the editor saves comes back into the input and is not sent. |
| `Ctrl-Z` | Suspend the program; `fg` brings it back |
| Mouse wheel | Scroll the transcript (or the details of an approval dialog that is open). The terminal's own text selection then needs `Shift` held (`Option` on macOS); `/copy` needs no selection |
| Left click | On a tool card: open or close it. On a button of an approval dialog: answer it. On the help bar while `↓ N lines below` shows: jump to the bottom |
| `Ctrl-C` | While an answer is streaming: cancel it (press again to quit). When idle: clears what you typed; on an empty input it asks you to press it again (and says so if the conversation is not saved), and quits at once if there is no conversation yet. |
| `Ctrl-D` | On an empty input: quit, with the same second-press protection as `Ctrl-C` (the two count together) |

The terminal gets what it can use of the program's state: the window or tab title names the directory and starts with `●`
while the program works and `▲` while it waits for an approval; a terminal with a progress indicator (Windows Terminal,
iTerm2, Ghostty and others) shows it running, or yellow while it waits for you; and if the terminal reports focus, a bell
and a `✓` or `✗` in the title tell you when a run that finished or an approval that waits happened in a window you were
not looking at. The text cursor is the terminal's own (a bar, in your cursor colour). The share of the context budget
(`max_context_tokens`) is at the right edge of the bottom row, under the input box (`~9.7k tokens · ~15%`), and
turns amber at 75% and red at 90%; in a narrow terminal it shrinks to the percentage alone (`15%`). The header has no
usage figure. Saving a turn drops the tool results of the turn before it; their estimated size is taken off the
server's count, and the figure is marked `~` again.

The top row shows the working directory and git branch on the left and the model, and after the first answer the
size of the conversation in tokens, on the right. Below the transcript are the input box and a one-line key
help. The colours adapt to your terminal: the UI asks the terminal for its background and picks a dark or light
palette, deriving the shaded areas from it, so it fits any terminal theme.

When the model calls a tool, a card appears in the transcript: a spinner while it runs, then `✓` or `×`, the
tool name, its main argument and the others as `key=value`. Cards are **closed by default**: one line each, with
what the call came to at the right end (`12 lines`, how long it took if it was slow, `cancelled` or `denied by you`).
A run of calls reads as a list, with no blank lines between the cards. Open a card (see above) to see the whole
output on a shaded band. A failure shows an `ERROR` badge and the first line of the error even while closed; for a
failed `shell` command that line also gives the last thing it wrote to stderr (or else to stdout), as in
`exit 1 · main.go:3:8: undefined: x`. For an
MCP tool the server is muted: `docs → search`. Independent read-only calls run at the same time; anything that could
change something runs alone, in the order the model asked.

When a turn is cancelled or fails after part of an answer has appeared, your message and that part are kept in the
conversation, with a note that says why it stopped, so you can ask the model to go on. `/undo` removes it and `/retry`
sends the message again. A turn that stops before any text and before any tool has run is not kept.

## Command-line options

```
chiron [options]
```

| Option | Default | Meaning |
|---|---|---|
| `-p "prompt"` | (chat UI) | Send one prompt, print the answer to stdout and exit. `Ctrl-C` cancels. Never saved. `-p -` reads the prompt from standard input. |
| `-` | | After `-p "prompt"` and the other flags: add standard input to the prompt as data (see below). |
| `--config path` | `~/.config/chiron/config.json` | Config file. A missing explicit file is an error; a missing default one is fine. |
| `--model name` | file, else `gpt-5.4-mini` | Model to use. |
| `--resume` | | Resume the latest saved conversation of this directory. Another one is picked with `/sessions` in the chat. With `-p` the session is continued but not added to. |
| `--no-mcp` | | Start none of the MCP servers of the config file. |
| `--no-builtin` | | Leave out the built-in file, shell and web tools. |
| `--yes` | | Allow every tool call without asking. With `-p`, calls that would ask are denied unless you pass this. |
| `--version` | | Print the version and exit: the tag a release was installed at, a version made from the commit for a build in a checkout (`+dirty` with uncommitted changes), or what `-ldflags "-X main.version=..."` set. |

Standard input is read only when asked for with `-`:

```bash
git diff | chiron -p "Review this diff" -    # the request, then the diff as data
chiron -p - < task.md                        # the file is the prompt
```

Data added with a trailing `-` is marked as data for the model, and an address in it is not one you wrote, so fetching
it asks (with `-p`: is denied). With `-p -` the input is your prompt, and its addresses count as yours. The input must
be text, and at most about `max_context_tokens` × 4 bytes; longer is an error, not a cut.

With `-p`, standard output holds the answer alone. Standard error gets the notices and a line for each tool call and
how it ended (`[tool shell {"command":"go test ./..."}]`, then `[tool shell: ok]`, `failed: ...`, `denied` or
`cancelled`), cut to 200 characters. The lines show the arguments, so keep them out of logs that others read if a call
may hold a secret.

Single or double dash both work (`-model` is `--model`). A stray argument is an error (exit status 2). There is no
`--api-key` flag, on purpose: keys given on the command line leak through shell history and process lists.

Examples:

```bash
chiron                                          # chat in the current directory
chiron -p "Summarise the README in one line"    # one answer on stdout
chiron --model gpt-5.4                          # another model for this run
chiron --resume                                 # latest conversation of this directory
chiron -p "Continue" --resume --yes             # continue it, non-interactively, allowing every tool call
chiron --config ./work.json --no-mcp            # another config, no MCP servers
```

## Configuration

One file, `~/.config/chiron/config.json` (or `$XDG_CONFIG_HOME/chiron/config.json`; `--config` names another).
Every key is optional. A complete example:

```json
{
  "model": "gpt-5.4-mini",
  "base_url": "http://localhost:11434/v1",
  "api_key": "${OPENAI_API_KEY}",
  "reasoning_effort": "low",
  "max_output_tokens": 8192,
  "max_context_tokens": 65536,
  "auto_compact": false,
  "sessions": true,
  "trace": false,
  "mcpServers": {
    "context7": {
      "url": "https://mcp.context7.com/mcp",
      "headers": { "CONTEXT7_API_KEY": "${CONTEXT7_API_KEY}" },
      "auto_approve": ["resolve-library-id", "query-docs"],
      "enabled": true
    },
    "grep": { "url": "https://mcp.grep.app", "auto_approve": true },
    "toolbox": {
      "command": "npx",
      "args": ["-y", "@qsrahman/workshop-mcp@latest"],
      "env": { "BRAVE_API_KEY": "${BRAVE_API_KEY}" },
      "tools": ["web_search"],
      "instructions": true
    }
  }
}
```

### Top-level keys

| Key | Type | Default | Meaning |
|---|---|---|---|
| `model` | string | `gpt-5.4-mini` | Model name. Flag: `--model`. |
| `base_url` | string | `https://api.openai.com/v1/` | API base URL; the server must implement the OpenAI Responses API. |
| `api_key` | string | none | API key. `OPENAI_API_KEY` in the environment beats it. Spaces and line ends around either are removed. Use `"${OPENAI_API_KEY}"` rather than a literal; a literal key in a file others can read draws a warning. Not needed for a local server that wants none. |
| `reasoning_effort` | string | none sent | `none`, `minimal`, `low`, `medium`, `high`, `xhigh` or `max`. Unset sends nothing, because models that do not reason reject the setting; `/effort` changes it in the chat. |
| `max_output_tokens` | integer | `0` (no cap) | Most the model may generate for one reply, reasoning included; the server decides when unset. A reply that hits it is cut off and shown with the reason `max_output_tokens`. The summary request has its own cap (8,000). Negative is an error. |
| `max_context_tokens` | integer | `65536` | The conversation budget: when it is exceeded, old tool output is shortened (see "Context budget"). Negative is an error. |
| `auto_compact` | bool | `false` | Summarise old turns by itself when the budget is still exceeded. `/compact` does it on demand. |
| `sessions` | bool | `true` | Save chat conversations (see [Sessions](#sessions)). `false` saves nothing. |
| `allow_private_fetch` | bool | `false` | Let `web_fetch` reach loopback, private and reserved addresses, on any port (see [Web tools](#web-tools)). |
| `trace` | bool | `false` | Write what each run does to a private log file (see [Trace log](#trace-log)). |
| `auto_approve` | list | none | Built-in tools whose calls never ask: any of `write_file`, `edit_file`, `shell`, `web_fetch` and `web_search` (`read_file` never asks anyway). A name that is none of them, or a tool that never asks, stops chiron with a message. Ignored with `--no-builtin`. These calls still run one at a time. For an MCP server's tools use the `auto_approve` in its entry; `--yes` allows everything. |
| `mcpServers` | object | none | MCP servers by name; see below. |

Examples of the smaller settings:

```json
{ "model": "gpt-5.4", "reasoning_effort": "high" }
```

```json
{ "base_url": "http://localhost:11434/v1", "model": "qwen3", "max_context_tokens": 32768 }
```

```json
{ "max_output_tokens": 4096, "auto_compact": true, "sessions": false }
```

### `mcpServers` entries

The key is the server's name (letters, digits, `_` and `-`). A server is either a **local process** (`command`) or a
**remote one** (`url`): giving both, or neither, is an error. How they behave is described in
[MCP servers](#mcp-servers).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `command` | string | | Program to run (local server). |
| `args` | string list | none | Its arguments. Only with `command`. |
| `env` | object | none | Extra environment variables for it (added to this program's own). Only with `command`. |
| `url` | string | | Streamable HTTP endpoint (remote server): `https`, or `http` for localhost only; no user name or password. |
| `headers` | object | none | Headers sent to that host only. Only with `url`. |
| `enabled` | bool | `true` | `false` keeps the entry but does not start it. |
| `startup_timeout` | integer | `30` | Seconds the server may take to start and list its tools, from 1 to 3600. A prompt waits for it. |
| `call_timeout` | integer | `300` | Seconds one call to a tool of the server may take, from 1 to 3600. The call is then cancelled and the model is told. |
| `auto_approve` | `true`, `false` or list | `false` | Tools that run without asking: a list of the server's tool names, or `true` for all of them, those added later included. |
| `tools` | string list | all | Only these tools are offered. A name the server does not have fails that server; an empty list offers none. |
| `instructions` | bool | `false` | Add the server's own usage notes to the system prompt. |

Examples:

```json
"fs":     { "command": "npx", "args": ["-y", "@modelcontextprotocol/server-filesystem", "."] },
"search": { "url": "https://mcp.example.com/mcp", "headers": { "Authorization": "Bearer ${SEARCH_TOKEN}" } },
"docs":   { "url": "http://localhost:8080/mcp", "auto_approve": ["search"], "tools": ["search", "fetch"] },
"later":  { "command": "my-server", "enabled": false }
```

### Rules

- **Precedence:** `--model` beats the file, and the file the defaults. The environment has **one** variable,
  `OPENAI_API_KEY`, which beats `api_key` in the file. There is deliberately no variable for the base URL or the model:
  one for the base URL would let a project's `.envrc` send your key and every prompt somewhere else, and the common
  names are exported by other programs. The base URL is always passed to the client explicitly, so the OpenAI library's
  own reading of `OPENAI_BASE_URL` cannot redirect it either. (The library still reads `OPENAI_ORG_ID`,
  `OPENAI_PROJECT_ID` and `OPENAI_CUSTOM_HEADERS`; those cannot change where the key goes.) Only this user-level file
  is read, never one from the working directory.
- **A key that is not a setting is an error** that names the key and the file, so a typo such as `max_turn` is not
  silently ignored. The keys `context_window`, `max_turns` and `autoApprove` (now `auto_approve`) no longer exist and
  are refused the same way.
- **`"${NAME}"`** is replaced from the environment in `model`, `base_url` and `api_key`, and in an MCP server's
  `command`, `args`, `env`, `url` and `headers` when the server starts. Only this braced form is replaced. In `model`
  and `base_url` a variable that is not set, or leaves the value empty, stops chiron, so that nothing goes to another
  server than the one you meant; in `api_key` it is replaced by nothing. In an MCP server a variable that is not set
  fails that server. A message names the variable, never a value. If you put a key in the file, keep it private:
  `chmod 600 ~/.config/chiron/config.json`.
- The status line shows how much of the context budget the conversation uses (for example `25.5k tokens · 39%` at the
  right edge under the input box, of the default 65,536). Before the first response it is an estimate, marked `~`.
  There is no key for the model's real context window.
- Web search is built in and best effort (see [Web tools](#web-tools)); an MCP search server under `mcpServers` is the
  dependable way, and the way to use another provider.

## Notes

`-p` starts a fresh conversation each time unless you pass `--resume` (it then continues that session
without adding to it). A `-p` run is never saved (see [Sessions](#sessions)).

## Sessions

Every chat conversation (not a `-p` run) is saved after each turn, and after `/undo`, `/retry` and `/compact`. A turn
that runs tools is also saved before they run and again when their results are in, so that if chiron is killed or the
machine stops, `--resume` still shows what was started: a call whose result was never saved says that it may or may not
have run. The files are in
`$XDG_STATE_HOME/chiron/sessions/` (`~/.local/state/chiron/sessions/`), one JSON file each, named by its start
time (`20261118-153012-k3f9`). The directory is private (`0700`), so are the files (`0600`), and a file is replaced
atomically: a failed write leaves the previous one. A conversation that never got an answer writes nothing, and
`/reset` starts a new file and keeps the old one. The file holds the model's todo list too.

- **Resume** the latest conversation of the current directory with `--resume`. The messages and the tool calls
  of the newest turn are shown again, the model sees the whole saved history, and the conversation goes on in the
  same file. Inside the chat, `/sessions` opens a list of the sessions of this directory (the newest 20): choose one
  with the arrow keys and Enter, and it replaces the conversation on screen, which is already saved. `d` deletes the
  selected session after a `y` to confirm; the session you are in cannot be deleted (`/reset` first). A directory is
  known by its real path, so a symlink to it finds the same sessions. `--resume` takes the session written last
  and warns about damaged files it had to pass over, since one of them may have been the one you meant.
- **Two programs, one session:** if another chiron has written the file since this one did, this one does not
  overwrite it: it says so and goes on in a new file.
- **Reasoning items** are dropped when you resume with another model or server than the one that wrote them, and when
  you switch with `/model`; they only make sense to the model that produced them. Everything else is kept.
- **Opt out** with `"sessions": false` in the config file. Resuming still works with
  saving off. The files hold your prompts, the answers and tool results, and the working directory.
- **Only the newest 50 sessions of a directory are kept.** When a new conversation is first saved, the older ones of
  that directory beyond 50 are deleted.
- **Prompt history** (`Up`, `Ctrl-R`) is kept next to them, in `$XDG_STATE_HOME/chiron/history` (private, the last 1,000
  prompts, one JSON string a line, no repeats in a row, and a prompt that starts with a space is not remembered, as in a
  shell, for what should leave no trace), and follows the same switch: with sessions off, prompts are
  remembered for the current run only.

## Trace log

With `"trace": true` in the config file, chiron writes down what each run does, to explain afterwards why it did it.
It is off by default.

- **Where:** `$XDG_STATE_HOME/chiron/traces/` (`~/.local/state/chiron/traces/`), one private file (`0600`) a run, in a
  private directory, named by its start time and made with the first record. Only the newest 50 are kept.
- **What:** one JSON object a line, each with a `time` (UTC) and a `type`: `prompt` (with the model), `tool_started`,
  `tool_finished` (with the outcome and the whole result), `approval_requested`, `approval_answered` (with `decision`:
  `allow`, `allow_session` or `deny`), `reply` (the text the model streamed,
  written whole; a reply that is tried again is dropped), `usage` (token counts of a model call), `todos`, `retry`,
  `notice`, `compact` (a `/compact`), `done` and `error`. `-p` runs are traced too.
- **Times:** `duration_ms` is on `tool_finished` (how long the call ran, without the wait for your answer; left out for
  a call that never ran), `approval_answered` (how long the question was open), `compact`, and `done` and `error` (the
  whole turn).
- **What not:** the requests sent to the model are not recorded, nor when they started.
- **Privacy:** the files hold your prompts, the arguments and results of tools and the model's replies, whatever secrets
  are in them. Delete them when you are done. The API key in your config is not written.

```json
{"time":"2026-12-01T10:15:02.114Z","type":"tool_started","call":"c1","name":"shell","arguments":"{\"command\":\"go test ./...\"}"}
```

A log that cannot be written is reported once and given up; the run goes on.

## Safety

Every file write, file edit, shell command, web search, fetch of an address you did not write, and MCP tool call asks
for approval (see [Approvals](#approvals)), unless you allowed the
tool for the session, passed `--yes`, listed a built-in tool in the top-level `auto_approve`, or listed an MCP tool in
its server's `auto_approve`. Reading a file does not
ask: the [file tools](#file-tools) are confined to the working and temporary directories, and nothing inside them is
hidden. What `read_file` returns goes to the model's server. A server you start can do whatever its program can do,
with the environment of chiron: review what you configure, and note that an MCP tool in `auto_approve` that reaches
the network could send what was read elsewhere. The todo tool never asks, since it changes nothing outside chiron.

Shell commands are not sandboxed and are not confined to any directory, so review them before approving: the
confinement of the file tools does not hold for them. Naming `shell` in `auto_approve` lets the model run any command
without your seeing it first, and `web_fetch` and `web_search` can carry what the model has read to other servers, so
allow those only where you accept that.

## Development

See [AGENTS.md](AGENTS.md). GitHub Actions runs the formatting, module, vet and race tests on Linux and macOS for
every push to `main` and every pull request, and a vulnerability scan with them and once a week. Dependabot proposes
updates weekly. The live check is not part of it.
