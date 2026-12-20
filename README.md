# MCP_CODER Claw

**One agent, one MCP server, reachable from Telegram.** A self-hosted MCP server that gives an AI agent working access to your projects (read, edit, search, run commands, follow long builds in real folders on a real machine), with a built-in agent that turns it into an [OpenClaw](https://github.com/openclaw/openclaw)-style assistant you message from your phone.

It is one Go binary with no runtime dependencies. It listens on localhost, publishes itself through a Cloudflare tunnel when a hosted client needs HTTPS, and keeps every file operation inside a list of approved project roots.

Three ways to use it:

| Mode | Who thinks | Who you talk to |
|---|---|---|
| **MCP server** | Your MCP client (Claude, ChatGPT, Cursor, Claude Code, ...) | The client, plus the chat page |
| **MCP + Telegram bridge** | Your MCP client | Telegram: what you write reaches the agent's tool replies, its `chat {say}` comes back to Telegram |
| **Claw mode** (built-in agent) | A model you pick (OpenAI, Anthropic, OpenRouter, Groq, Ollama, any OpenAI-compatible API) | Telegram, the chat page or the terminal: the server answers by itself, always on |

This is the single-agent edition of devspace-go: the multi-agent rooms, the lead, the build-slot queue, worktree seeds and merge trains are gone, so the tool list, the instructions and every answer are shorter. A serverless sibling that runs the same agent on Vercel with a Vercel Sandbox lives at [devspace-claw-vercel](https://github.com/overwrite249-art/devspace-claw-vercel).

## Contents

[Quick start](#quick-start) · [Telegram and Claw mode](#telegram-and-claw-mode) · [Tools](#tools) · [Skills](#skills) · [Chat with the agent](#chat-with-the-agent) · [Built for agents](#built-for-agents) · [Configuration](#configuration) · [Remote access](#remote-access) · [Security](#security) · [Command line](#command-line) · [Building](#building-from-source) · [Development](#development)

---

## Quick start

Nothing is needed at runtime: no Node.js, no Python. Go 1.26 or newer is needed only to build (see [Building](#building-from-source)).

**1. Configure.** The wizard asks for project roots, port and shell. Single settings can be set directly.

```bash
mcp-coder config
mcp-coder config set roots "C:/projects"
```

**2. Run.** A tunnel starts alongside the server once a bearer token is set (`mcp-coder config token new`), unless it is turned off. Without a token the server stays on this machine and says why.

```bash
mcp-coder serve
```

The startup screen shows what is listening, the public URL, whether a token is required, the roots, the shell, the engines found and whether skills are on.

**3. Connect a client.** The MCP endpoint is `/mcp` on the URL the server prints.

```
https://mcp.example.com/mcp        through a tunnel
http://127.0.0.1:7676/mcp          on the same machine
```

For a URL that survives restarts and a token to guard it, see [Remote access](#remote-access).

Responses are gzip-compressed when the client sends `Accept-Encoding: gzip`.

---

## Telegram and Claw mode

**1. Make a bot.** Message [@BotFather](https://t.me/BotFather), send `/newbot`, and copy the token.

**2. Give it to the server, and find your id.**

```bash
mcp-coder config set telegram.token 123456:ABC-your-token
mcp-coder serve
```

Message the bot: it answers strangers with nothing but their Telegram user id. Allow yourself and restart:

```bash
mcp-coder config set telegram.allowedUsers 123456789
```

Now everything you write to the bot is a chat message from you, and everything the agent says in the chat comes back to Telegram. Photos are passed on as chat images (the agent sees them with `chat {image: N}`). A reply keeps what it answers (`(replying to your message "…")`), voice notes, videos, audio, GIFs and stickers arrive as a short note instead of being dropped, and every delivered message gets a 👀 reaction so you can see it reached the chat.

**3. Claw mode: let the server answer by itself.** Pick a model and switch the built-in agent on:

```bash
# OpenAI
mcp-coder config set agent.provider openai
mcp-coder config set agent.model gpt-4.1
mcp-coder config set agent.apiKey sk-...

# or Anthropic
mcp-coder config set agent.provider anthropic
mcp-coder config set agent.model claude-sonnet-4-5
mcp-coder config set agent.apiKey sk-ant-...

# or anything OpenAI-compatible: OpenRouter, Groq, Together, DeepSeek, Ollama, LM Studio, vLLM
mcp-coder config set agent.baseUrl https://openrouter.ai/api/v1
mcp-coder config set agent.model openai/gpt-4.1

mcp-coder config set agent.enabled true
mcp-coder serve
```

The agent is an MCP client of **one** MCP server, by default this one at `http://127.0.0.1:<port>/mcp` with its own bearer token, so it has exactly the tools any other client would: `list_roots`, `open_workspace`, `read`, `edit`, `bash`, background jobs, the TODO list and the chat. Point `agent.mcpUrl` (and `agent.mcpToken`) at another MCP server to give it that server's tools instead.

How a message is answered:

1. You write in Telegram (or on the chat page, or in the server terminal). The message lands in the chat log.
2. The agent takes it, calls the model with the conversation so far and the server's tool list, runs the tool calls the model asks for, and loops until the model answers without a tool call (at most `agent.maxSteps`, 40 by default).
3. A message you send while it works rides on its next tool answer, exactly as it would for any MCP client, so you can steer it mid-task ("not that folder, the other one").
4. The final answer is posted to the chat and sent to Telegram. With `telegram.showTools` (on by default) each tool call is also shown as a short line, like `🔧 bash: go test ./...`, and Telegram shows "typing…" while it works.

The conversation is kept in `agent-session.json` in the state folder, so it survives a restart; old tool outputs are shortened and the oldest turns dropped as it grows.

| Telegram command | What it does |
|---|---|
| `/new` | Forget the conversation and start over |
| `/stop` | Stop the answer in progress (the model call or the tool running) |
| `/status` | Version, uptime, public URL, the agent's state and model, the roots |
| `/id` | Your Telegram user id and the chat's |
| `/help` | What the bot does |

`agent.prompt` is added to the agent's system prompt: give it a name, a tone, standing rules ("always run the tests before you say done").

> **Security.** The bot is a shell on your machine. Only the user ids in `telegram.allowedUsers` are obeyed; the bot token, the model key and the MCP token are kept out of every command the server runs (`secretenv`) and masked in what it sends. Keep the roots narrow, and prefer a dedicated user account or a VM for Claw mode.

## Tools

A session opens one of the configured roots as a workspace. Every later call carries the returned `workspaceId`, and every path is resolved inside that root. `default` and `latest` work in place of an id: the caller's own most recent workspace (with none open, the default root, which only reads may use: `bash`, `write`, `edit`, `move`, `remove`, `mkdir` and `ast_grep` with `apply` refuse it until `open_workspace` names a folder), kept apart per caller, so an agent's work never moves the `latest` of a caller without a key (a joined agent's own is `latest.<tag>`, the tag on its id); the job tools take a `jobId` and ignore the workspace.

| Tool | Purpose |
|---|---|
| `list_roots` | The roots this server accepts, with the git branch of each and the default one |
| `open_workspace` | Open a root; returns a `workspaceId`, the `AGENTS.md` / `CLAUDE.md` found (the root's are included, up to 64 KiB each and only when they stay inside the root; nested ones are listed, up to 50 from the first 20000 files), the [skills](#skills), and the repository's branch and uncommitted files. |
| `read` | One file or up to 20 under one byte budget, with metadata and a continuation line for every partial file. `outline: true` lists declarations instead of content |
| `write` | Create or replace a file, keeping its line endings, mode, group and ACL (a new file follows the umask), optionally only while it still matches a sha256 |
| `download` | Copy a file off the machine in byte ranges (4 MiB by default, 8 MiB at most) as base64 in structured output, with chunk and whole-file sha256 |
| `edit` | Replace exact text blocks, all or nothing, with `replaceAll`, `expectedOccurrences`, `dryRun` and the same sha256 guard |
| `mkdir`, `move` | Create directories; move or rename, creating parents |
| `remove` | Delete a file or directory, with `recursive` and `dryRun` |
| `grep` | Regex search with include glob, context and match cap; reports what was searched, skipped and whether the walk finished. Like `glob`, `code_stats`, `ast_grep` and `open_workspace`'s instruction-file scan it skips VCS folders, `node_modules` and any folder holding a `CACHEDIR.TAG` (Cargo's `target`, whatever `CARGO_TARGET_DIR` names it) unless the search is scoped to it |
| `glob` | Find files by pattern (200 by default, at most 500) |
| `ls` | A stable page of a directory, with totals and `nextOffset` |
| `bash` | Run a shell command with bounded head/tail output, or as a background job |
| `job_status`, `job_kill` | Follow a background job from a cursor; stop it and everything it started. `job_status` without a `jobId` lists the running jobs and the five newest finished ones, and with `wait` follows the caller's one running job or waits for the first of several to end. Each job is listed with its owner, folder, start time and, on Linux and Windows, the memory its live process tree holds. |
| `batch` | Up to 20 tool calls in one request, run in order and answered as numbered sections |
| `recent_changes` | What this server wrote, newest first, cross-checked against the repository's uncommitted files |
| `server_status` | Tunnel state, locked paths, waiting chat messages and the external engines; `help: true` returns a call card |
| `mcp_call` | Call a tool of another MCP server on this machine (loopback only) and get its content back unchanged, images included; the token and port/url come from a workspace file (`configFile`), so they never travel in the call. Without `tool` it lists the server's tools |
| `chat` | Talk with the user: `say` posts a message (to the page, the terminal and Telegram), `ack`/`acks` mark messages read, `wait` blocks up to 60 s for the next message or the end of a background job, `history`, `message` and `image` read back |
| `todo` | The TODO list shared with the user: `add` items, `set` an item's status (`pending`, `working`, `done`), text or note, `remove` items, all in one call; with none of them it lists the items |
| `memory` | Long-term notes that outlive sessions (`memory.json` in the state folder): with no arguments it lists them, pinned first (`query`: every word must match, `tag`); `save` adds one (`tags`, `pinned`; `id` updates that note instead); `forget` deletes one. A fresh memory starts with a pinned note on how to run the Telegram loop, and the built-in agent sees the pinned and recent notes in its system prompt |
| `json_query`, `code_stats`, `ast_grep` | Wrappers for `jq`, `tokei` and `ast-grep` when installed |

`toolMode: minimal` leaves out `grep`, `glob`, `ls`, `json_query`, `code_stats` and `ast_grep`, so search goes through the shell. The tool names are fixed and short; there is no alternative naming scheme.

### Long-running commands

A tool call has to answer while the client is still listening, so a foreground command defaults to 30 seconds and is capped at 120. Anything longer, or likely to be noisy, is a background job:

| Step | Call |
|---|---|
| Start | `bash` with `background: true` returns a `jobId` at once |
| Follow | `job_status {jobId, sinceLine, wait}`; `sinceLine` returns only new output and `wait` blocks up to 25 s for the end; on a run past two minutes it answers at once: the end is told on any later call |
| Hear of the end | Nothing: once a job ends, the next reply to any call starts with `[Background job job_7 exited 0 after 2m 3s: ...]`, once |
| Stop | `job_kill {jobId}` ends the whole process tree (a process group on Linux and macOS, so a backgrounded grandchild is reached even after its shell exited; a job object on Windows, which reaches that grandchild too and what MSYS bash started past a parent that ended; `taskkill /T` with `MCP_CODER_JOBOBJECTS=off`) |
| Review | `job_status` with no `jobId` |

Foreground output is kept as a head and a tail: 32 KiB by default, up to 128 KiB with `maxOutputBytes`, with `outputBytes`, `omittedBytes` and `outputTruncated` saying what was dropped. A `timeout` above 120 s starts a background job instead of failing. A job keeps 1 MB of output (older lines are dropped and counted), stops after an hour unless given up to 24 h, the newest 64 jobs are tracked, and finished ones are forgotten after two hours.

On Windows without job objects a kill follows parent links, so it then also stops the job's orphaned build chains (a shell or cargo whose parent ended, building in the job's worktree, started after it), reads the process table again and says in its reply what it stopped and what still runs. A job never outlives the server unseen. Its shutdown (Ctrl+C, SIGTERM) and a quit at once (a second Ctrl+C) or a failed listener stop every running job before the process ends. For a crash or a `kill -9`, each running job's process group is noted in `jobs-running.json` in the state folder, and the next start, once its port is its own, stops the groups still there before it serves, saying so on its startup screen (Jobs) and in `server_status`: on Linux a group whose leader still runs is stopped only when that leader started when noted (a pid given to another program since is left alone); elsewhere only a group whose leader is gone. The ledger names its server: while that server runs, a second one started on the same state folder stops none of its jobs and keeps no ledger of its own (its startup screen says so). Foreground commands (up to 120 s) are not noted. Windows keeps to its job objects.

### Deleting files

`remove` exists so that deleting does not mean handing `rm -rf` to a shell. It refuses the workspace root and `.git` or anything inside it (also through a symlink, and as `.GIT` where the filesystem folds case; `move` refuses both ends there too), needs `recursive` for a non-empty directory, and reports what would go under `dryRun`. It also handles what makes real deletes fail: read-only files (git objects, `node_modules`) are cleared and retried, a trailing `/` or `\` is accepted, and a path held open by another process is retried briefly and then named. A refusal lists what is in the way, for example `holding 3 entries (src/, go.mod, README.md)`.

A failure that may clear on its own ends with the same sentence: wait 60 seconds and repeat the same call. There is no retry limit while the stated reason still applies; a *change* in the reason is the signal to change approach.

### Path locks and engines

- **Path locks.** `write`, `edit`, `move`, `remove` and an applied `ast_grep` rewrite hold the path for their whole read-modify-write, so parallel calls on one file take turns. `expectedSha256` still catches a write built on a stale read. `server_status` shows what is locked.
- **External engines.** Where a mature tool exists the server uses it and falls back to a native implementation when it is missing. Engines are probed and cached for two minutes; `server_status` (with `refreshEngines`) reports version and path, and why anything is unavailable.

| Engine | Used by | Without it |
|---|---|---|
| `rg` | `grep` | Native walk, same output and limits |
| `fd` | `glob` | Native walk |
| `jq` | `json_query` | The tool says jq was not found |
| `tokei` | `code_stats` | Files and lines per language are counted by the server itself (no comment/code split) |
| `ast-grep` | `ast_grep` | The tool says ast-grep was not found |

Point one at a specific executable with `MCP_CODER_RG_PATH`, `MCP_CODER_FD_PATH`, `MCP_CODER_JQ_PATH`, `MCP_CODER_TOKEI_PATH` or `MCP_CODER_AST_GREP_PATH`. `MCP_CODER_ENGINES=off` forces the built-in implementations.

## Skills

When a workspace root contains a `.skills/` folder, `open_workspace` lists it in the text of its result and tells the agent to read the matching skill before working in that area.

A skill is a folder holding `SKILL.md` (`.skills/<name>/SKILL.md`) or a Markdown file directly in `.skills/`. The description comes from the `description` key of the YAML front matter (plain, quoted, or a folded `>` block), otherwise from the first line of text.

```
Skills in .skills/ (2): before working in an area a skill covers, read its file (...) and follow it.
- golang-cli: Golang CLI application development. Use when building or reviewing a Go CLI tool...
- release-notes.md: How we write release notes.
```

The list is compact: sorted names, descriptions cut at 110 characters, at most 60 entries plus a count of the rest. Hidden entries and folders without a `SKILL.md` are skipped, and a project without the folder sees no change. The listing is in the text result only, not in the structured output.

Skills are a boolean setting: `mcp-coder config set skills false` or `MCP_CODER_SKILLS=0` turns the listing off.

---

## Chat with the agent

The person at the machine and the agent talk in one conversation, kept in `chat/chat.jsonl` under the state folder. A message waits until someone it is for receives it: the server keeps the newest 5,000 messages and, older than those, every one still waiting, up to 20,000 in all. Should more wait than that, the oldest go, and the agent they were for is told how many on its next reply.

**Three ways in.** The chat page at `http://127.0.0.1:7676/chat`: the conversation (Markdown, code blocks with a copy button, day separators, a divider at the first unread reply, per-message Copy, Quote (kept in the item's note when the reply goes on the TODO list) and → TODO, Unsend for a message the agent has not received yet, and a search box that keeps only the messages holding every word typed), a side panel with the [TODO list](#the-todo-list) and the [workspaces](#workspaces-without-a-restart), a line saying what the agent is running right now and which background jobs are going, desktop notifications, an unread count in the tab title, light and dark themes (and no animation when the system asks for less motion), and drafts kept across reloads; on a narrow window the panel becomes a drawer, and on a phone the header takes two rows (the search on its own) so nothing runs off the screen. The keyboard reaches everything: the conversation is one Tab stop whose arrows (and Home, End) go from message to message, showing each one's actions; Enter on a TODO line in the chat shows the item; a TODO item's text and note have Edit and Note buttons; the tab strips take the arrow keys. The server terminal: a typed line is a message, agent replies are printed under the agent's name (with a bell when they are for you, not for asides between agents; a control character in one is shown, never run), and `/history`, `/pending`, `/todo`, `/roots`, `/clear`, `/web` and `/help` cover the rest. And `mcp-coder chat send <text>` from any shell on the machine.

**Clearing.** The 🗑 button on the page (click twice), `/clear yes` in the server terminal or `mcp-coder chat clear` deletes every message, also those the agent has not received yet. The TODO list stays, and message numbers keep counting. Open pages reload with the empty chat.

| You see | Meaning |
|---|---|
| `…` | Waiting for the agent's next tool call |
| `✓` | Delivered: it rode on a tool reply of an agent it is for (in a room, another agent's reply does not count) |
| `✓✓` | Seen: that agent acknowledged it (`ack`, or `history` showing it; or its own inbox said so) |

**Delivery.** A user message rides on the reply of the agent's next tool call, whatever the tool, once per top-level call (a `batch` carries it once). Riding on a reply is not being read: an agent that runs several calls in one script may never look at that answer. So until the agent acknowledges it (`chat` with `ack`, the newest id it read, or `history`, which shows it) the message comes back on every reply as a one-line preview, `chat` with `wait` returns at once with it in full, and the page shows it as not seen yet. The user's TODO list changes are told once. A long wait never holds it back: `job_status` with `wait` and `chat` with `wait` return as soon as the user writes. A reply that took longer than 85 s carries no messages, since the tunnel may already have given up on it; the next reply does. With the default [results](#results) the notice is in the structured content too, so a client that shows only that half still sees it. Clients that keep their own inbox send `_meta["mcp-coder/chat"] = {epoch, since, seen, role}` with each call and get `{epoch, cursor, messages, more, lost}` back in the result's `_meta` (`lost` counts the messages for it that went before it had them, told once); every other client gets the messages as text in front of the answer.

**The agent's side** is the `chat` tool: `say` posts a Markdown message to the page and the terminal, `ack` acknowledges the user's messages up to an id, `wait` blocks for up to 60 seconds for the next message for the agent or the end of one of its own background jobs (so one wait covers a build and the chat), `history` lists recent messages, for example after a context reset (`before: N` pages further back), `message: N` gives message #N in full however old it is, and `image` shows the pictures of a message again.

**Images.** The user can show the agent a picture: paste it into the composer (Ctrl+V), drop it there, or pick it with 📎. The page scales anything larger than 1600 pixels down and uploads it at once, shows a thumbnail to remove before sending, and sends it with the message (up to six). The agent receives each picture as image content on its next reply, right under the message's text (up to four, 4 MB, per reply; the rest wait for `chat {image: N}`). Images are kept in `chat/images/` beside the log, named by their content, and go when the chat is cleared; one uploaded but not sent yet waits an hour for its message, across a restart too.

### The TODO list

Requests made in passing get lost in a long chat, so the user and the agent share a TODO list, kept in the same log. An item has an id (never given twice, not even after the item is deleted and the chat cleared), its text, a status (pending, in work, finished), an optional note, and who made it. The user adds items on the page (the side panel, the pin button or Ctrl+Enter in the composer, or → TODO on any message; the pin button, Ctrl+Enter, the TODO tab's Add and → TODO ask first: Enter adds, Esc cancels), clicks an item's circle to move it along, clicks its text or note to edit it, and deletes it with a second click on Delete; `/todo` does the same in the server terminal. The agent uses the `todo` tool. An item can name the message it came from (`from`; → TODO on a message does it on the page), shown as "from #N", which opens that message however far back the chat it is. `addNote` adds a line under the note, with who and when, where `note` replaces it. The chat tells a note change by what is new: a first note whole (it is the finding), a line added (with `addNote`, or by a `note` that repeats the old one and adds to it) alone, a rewritten note by its length and first line; `todo` lists the whole note. An item given to an agent is told to the room as who has it, and its note to that agent alone. A side item (`side: true` with `add`, or on `set`) is read-only work (a review, a hunt, docs) an agent takes while its build runs: `todo {side: true}` lists the open ones free for the caller (given to it or to nobody), the list and the page mark them.

**The rule for findings and handed-over work**, taught in the join answer, the `todo` description and the server's instructions: each is an item filed by whoever finds or hands it over, the whole finding in its note (file:line, how to show it, the test to write), with `from` and the owner set; the owner marks it working, then done with `addNote` "fixed in <hash>" (or "no change: why"); commits name their item (TODO #N). The `todo` tool holds agents to it: an item given to another agent with no note is refused, and so is done without a note that says how, each refusal quoting the rule. The user, on the page, is never refused.

Every change is also told in the chat as a short line ("Agent: Marked TODO #3 finished: ..."): the agent hears of the user's changes the way it hears of their messages, and the user sees the agent's at once.

### Workspaces without a restart

The allowed roots can change while the server runs. The Workspaces tab of the chat page and `/roots add|remove <folder>` in the server terminal change them at once and save them to `config.json`; so does `mcp-coder roots add|remove <folder>` from any shell, or editing `config.json` by hand, which the running server notices within two seconds (it takes up a changed `results` setting the same way). A server started with `MCP_CODER_ALLOWED_ROOTS` keeps that list over the file's, as it did at the start, until it runs without the variable; one started with `MCP_CODER_RESULTS` keeps its results shape the same way. There the Workspaces tab and `/roots` still change the running list, and save the same change to the file's own list, never the variable's roots. A workspace under a removed root stops working at its next call, with a notice naming another one. Only a root being added has to exist: one already listed that has gone missing (an unplugged drive) stays until it is removed, and does not block other changes; at least one listed root must exist. The agent cannot change the roots.

**Local, unless a password is set.** The page has no token, so it answers only requests from this machine's own browser: loopback connections addressed to `127.0.0.1` or `localhost`, without the headers the tunnel or a proxy adds. Writes also need the page's own origin and headers, so another website cannot post into the chat. Notes left in the old hint inbox are moved into the chat at each start.

**From a phone, on the local network.** A message makes the agents run commands, so the chat from a phone is a shell from a phone: it is served on the home network only, never through the tunnel, and only once a password is set at the PC: `mcp-coder config chat-password` (asked twice, not shown; 12 characters or more) or `--generate` (prints four groups of five letters and digits once), or from the page's Workspaces tab at the PC (a change there needs the current password). Then `mcp-coder config set chat.lan on` opens a listener of its own (port `chat.lanPort`, by default the server's + 1) on the private addresses (RFC 1918, IPv6 ULA) of the adapters whose network Windows rates **Private** (not Public, not a domain's: an office or a VPN; never a virtual switch, tunnel or VPN adapter, loopback, link-local or a wildcard); it opens, moves and closes by itself as networks come and go (checked every 10 s, and a request within a second), and the console says where, with the certificate's fingerprint. HTTPS by default with a self-signed certificate made once (compare its SHA-256 on the phone the first time; an `http://` address typed by mistake is redirected to the `https://` one, nothing else is served over plain HTTP); `chat.lanTLS = off` serves plain HTTP, and opens only with `mcp-coder config chat-totp on`. The listener serves `/chat` alone (the tools stay on loopback); a request must come from a private address inside the network of the address it arrived on, under that address as its `Host`, with no proxy headers. A sign-in keeps the browser signed in 24 hours unused and 7 days at most, with a code 7 and 30 days; over plain HTTP 1 hour and 12 hours whatever else; a session is its device's address's and its mode's (TLS or plain); sessions outlive a restart (the state folder keeps only hashes of their tokens); a new password, `--off`, `chat.lan off` or switching `chat.lanTLS` signs every phone out. Five failed sign-ins from one address (an IPv6 network's /64) make it wait 15 minutes, twenty in an hour from anywhere turn signing in from a phone off until it is reopened at the PC (Workspaces tab: Reopen sign-in), and each failure answers after half a second; a sign-in counts from the moment it starts, so sign-ins sent all at once are held to the same limits. A phone may read, write and search the chat, show pictures (50 a day) and change the TODO list; clearing the chat, the agents, the workspaces, the password and the sign-ins stay at the PC, whose Workspaces tab lists the phones signed in and signs them out. Every sign-in is told in the chat (time, address, browser). The token-protected `/mcp` never takes the chat's cookie.

---

## Built for agents

An agent has no window onto the file system: a tool result is its whole world, and whatever a result leaves out gets filled in by guessing. These behaviours exist so that no guessing is needed.

- **Every result states its scope.** `read` ends with a footer such as `[lines 1-40 of 90; continue with offset 41]` and reports `totalLines`, `nextLine` and `isTruncated`. Past-the-end offsets say so with the real line count. `grep` and `glob` return `complete`, `stopReason`, timeout and error counts, so a capped or interrupted search cannot pass for a complete one.
- **Bounded output.** `read` shares one `maxBytes` budget (32 KiB default, 64 KiB at most), reports a file with a NUL byte in its first 8 KB as binary, and cuts lines over 4 KiB with a `[+N B]` marker. Defaults: `grep` 100 matches, `glob` 200 paths, `ls` 200 entries, each with a hard maximum of 500.
- **Knowing what you wrote.** `recent_changes` answers "what have I changed?" from a journal of every write, and also reads the repository's uncommitted files to report `unexplainedDirtyPaths`: changes this server did not make. `open_workspace` shows the same git state up front, so earlier work is known before the first edit.
- **Editing against a file that moved.** `read`, `write` and `edit` return a `sha256`; `write` and `edit` take `expectedSha256` (the full hash or the 12-character prefix in their messages) or `expectedModifiedAt`, and refuse to overwrite a file that changed.
- **Failed edits say what happened.** `edit` is all or nothing. A failure leads with `file unchanged: no edits were applied`, lists every edit as matched, failed or not attempted, and shows the closest text to the block that did not match.
- **Escape-free content.** `write` takes `contentBase64`; `edit` takes one edit at the top level (`oldText`, `newText`) or `oldTextBase64` / `newTextBase64`, so code full of quotes and backslashes is never JSON-escaped.
- **Forgiving arguments.** Before validation, arguments are repaired against the tool's own schema: arrays or objects sent as strings (even twice-escaped), numbers and booleans sent as strings, `null` for an optional field, `workspace_id` for `workspaceId`, the names other tools use (`file_path` for `path`, `old_string` and `new_string` for `oldText` and `newText`, `cmd` and `cwd` for `command` and `workingDirectory`; `regex` is only suggested, since a glob's pattern is no regex), a whole arguments object sent as a string, one value where a list is expected (`"paths": "a.go"`, `"remove": 3`). A string that is meant to be a string is never touched. What cannot be repaired is said in the tool's words: `read needs workspaceId: From open_workspace.`, or `read has no argument "offest"; did you mean offset?` with the arguments it takes, and the same for an entry of a list (`todo: an entry of set needs id`); any other slip ends with a hint naming the escape-free options.
- <a id="results"></a>**Results every client can read.** Clients differ: some show the model only a result's text content, some only its structured content whenever there is any, some both. By default (`results: merged`) the structured content repeats the text as its first field, `text`, so either half is the whole answer, chat notices included; `split` keeps the text and small metadata apart for clients that show both, and `text` sends no structured content and puts the metadata on one `[meta] {...}` line. One call can ask for another shape with `_meta["mcp-coder/results"]`. `tools/list` is kept under 32 KiB by dropping output schemas from it; tests enforce both.
- **`batch`** edits several files, or edits and reads back, in one round trip: `batch {calls:[{tool:"edit", arguments:{path, oldText, newText}}, {tool:"read", ...}]}`. Calls go through the same repair and attribution as a single call, chat messages ride once on the whole answer, `batch` cannot call itself, and a failure stops the rest unless `continueOnError`. It is not atomic. A batch runs as one agent: the one its own arguments name, else the one its steps name; steps naming different agents are refused, and a step's `as` is dropped for a tool that takes none. The steps' pictures ride on the answer after its text, within one reply's bounds, shared with the chat's.
- **`read` with `outline: true`** returns declarations with line numbers (Go, JS/TS, Python, Rust, Java/Kotlin/C#/Swift, C/C++, Ruby, PHP, Lua, shell, SQL, proto, Markdown headings, TOML/YAML keys): at most 300 entries, then read the part you need. It is pattern based, so it works on half-written code.
- **A call card.** `server_status` with `help: true` returns a 2 KB cheat sheet: how to phrase a call through a generic runner (`{server_name, tool_name, arguments:{workspaceId:"latest", ...}}`), each tool's main arguments, the escape-free forms and `batch`. `server_name` and `tool_name` belong to the runner, not to this server.
- **Windows paths that cannot mean something else.** Reserved device names (`con`, `nul.txt`), alternate data streams, trailing dots or spaces and characters Windows rejects are refused with a plain reason. On every system a backslash separates, so `..\..\x` is the climb it looks like and is refused, not a file name.
- **Failed calls carry only the error text**, no empty structured result.

---

## Configuration

Configuration lives beside the executable, so the folder stays portable:

```
.mcp-coder/config.json          settings, tunnel credentials
.mcp-coder/chat-password        the chat's password for a phone, as a hash (chat-totp: its code's secret)
.mcp-coder-state/               chat log (chat/chat.jsonl), phones signed in (chat/sessions.json), workspace ids (workspaces.json)
```

```json
{
  "host": "127.0.0.1",
  "port": 7676,
  "allowedRoots": ["C:/projects"],
  "publicBaseUrl": "http://127.0.0.1:7676",
  "shell": "auto",
  "toolMode": "full",
  "skillsEnabled": true,
  "authToken": "",
  "tunnel": { "provider": "cloudflared", "cloudflared": "", "credentials": "" }
}
```

Change any of them with `mcp-coder config set <key> <value>`; `mcp-coder config keys` lists the keys and `config show` prints them all. A running server takes `roots` and `results` within a few seconds (unless `MCP_CODER_ALLOWED_ROOTS` or `MCP_CODER_RESULTS` sets them for the run) and the rest at its next start, and `config set` says which. `serve` takes no options: `mcp-coder serve --port 8000` is refused with the `config set port 8000` and `MCP_CODER_PORT=8000` that do it. Secrets are stored in the file and never printed back (`config get` says `set (hidden)`). An environment variable overrides the file, and `config show` lists every override currently in effect. No variable is required.

A `config.json` that cannot be read or does not parse is never taken as the defaults, which have no token and no roots, and which the next save would write over the file. The server refuses to start, and every `config`, `roots` and `tunnel` command refuses to run, with the file, the line and the parser's reason; `config path` still prints where the file is. A running server that sees such an edit keeps its current roots and results shape until the file parses again.

| CLI key | Default | Environment | Meaning |
|---|---|---|---|
| `roots` | none | `MCP_CODER_ALLOWED_ROOTS` | Project folders that may be opened. Everything else is refused |
| `host`, `port` | `127.0.0.1`, `7676` | `MCP_CODER_HOST`, `MCP_CODER_PORT` | Listen address. The bare `HOST` and `PORT` other tools export are not read (`serve` warns when they are set). A host other than this machine (`0.0.0.0`, a LAN address) needs an `authToken`: without one the server refuses to start |
| `publicUrl` | `http://127.0.0.1:7676` | `MCP_CODER_PUBLIC_BASE_URL` | The URL clients use (JSON: `publicBaseUrl`). A named tunnel needs it to name the tunnel's hostname, which `cloudflared` cannot report: left at this machine's address, the tunnel does not start. Its host is one of the names the server answers to (see [Security](#security)) |
| `authToken` | none | `MCP_CODER_AUTH_TOKEN` | Bearer token every request must send |
| `shell` | `auto` | `MCP_CODER_SHELL` | `auto`, `powershell`, `cmd`, `bash` or `sh`, or a full path. On Windows `bash` is Git for Windows' bash; the WSL launcher (`System32\bash.exe`) is used only when no other bash is installed, and `doctor` marks it WSL |
| `toolMode` | `full` | `MCP_CODER_TOOL_MODE` | `full` or `minimal` |
| `results` | `merged` | `MCP_CODER_RESULTS` | How results reach the client: `merged`, `split` or `text` (see [results](#results)) |
| `skills` | `true` | `MCP_CODER_SKILLS` | List the `.skills/` folder on open (JSON: `skillsEnabled`) |
| `tunnel.provider` | `cloudflared` | `MCP_CODER_TUNNEL_PROVIDER` | `cloudflared` or `off` |
| `tunnel.cloudflared` | none | `MCP_CODER_TUNNEL_CLOUDFLARED` | Named tunnel to run, by name or id |
| `tunnel.credentials` | none | `MCP_CODER_TUNNEL_CREDENTIALS` | Credentials file; a relative path sits beside `config.json` |
| `log.level`, `log.format` | `info`, `text` | `MCP_CODER_LOG_LEVEL`, `MCP_CODER_LOG_FORMAT` | Log verbosity; `text` or `json` |
| `log.requests`, `log.toolCalls`, `log.shellCommands`, `log.trustProxy` | `false`, `true`, `false`, `false` | `MCP_CODER_LOG_REQUESTS`, `MCP_CODER_LOG_TOOL_CALLS`, `MCP_CODER_LOG_SHELL_COMMANDS`, `MCP_CODER_TRUST_PROXY` | One line per HTTP request; log each tool call; log shell command lines; trust `X-Forwarded-For` |
| `stateDir` | beside the executable | `MCP_CODER_STATE_DIR` | Where the chat log and other state are kept |
| `telegram.token` | none | `MCP_CODER_TELEGRAM_TOKEN` | Bot token from @BotFather; set, the chat is bridged to Telegram |
| `telegram.allowedUsers` | none | `MCP_CODER_TELEGRAM_ALLOW` | Telegram user ids the bot obeys, comma separated |
| `telegram.showTools` | `true` | `MCP_CODER_TELEGRAM_SHOW_TOOLS` | A short line in Telegram for each tool the built-in agent calls |
| `agent.enabled` | `false` | `MCP_CODER_AGENT` | Claw mode: the built-in agent answers the chat |
| `agent.provider` | `openai` | `MCP_CODER_AGENT_PROVIDER` | `openai` (any compatible API) or `anthropic` |
| `agent.model` | `gpt-4.1` / `claude-sonnet-4-5` | `MCP_CODER_AGENT_MODEL` | The model |
| `agent.baseUrl` | the provider's | `MCP_CODER_AGENT_BASE_URL` | API base, e.g. `https://openrouter.ai/api/v1`, `http://127.0.0.1:11434/v1` |
| `agent.apiKey` | none | `MCP_CODER_AGENT_API_KEY` | The model API's key |
| `agent.mcpUrl`, `agent.mcpToken` | this server | `MCP_CODER_AGENT_MCP_URL`, `MCP_CODER_AGENT_MCP_TOKEN` | The one MCP server whose tools the agent uses |
| `agent.maxSteps` | `40` | `MCP_CODER_AGENT_MAX_STEPS` | Most model calls for one answer |
| `agent.prompt` | none | | Added to the agent's system prompt |

A yes-or-no variable (`MCP_CODER_SKILLS` and the four logging ones) takes `1`, `true`, `on` or `yes`, or `0`, `false`, `off` or `no`, either way over the file; any other value leaves the file's setting. A secret's variable is only said to be set.

A few more variables cover what belongs to the machine: `MCP_CODER_CONFIG_DIR` (where `config.json` lives), `MCP_CODER_HINT_DIR` (the old hint inbox, read at each start so waiting notes move into the chat), `MCP_CODER_ENGINES` and the `MCP_CODER_*_PATH` engine overrides above, and on Windows `MCP_CODER_JOBOBJECTS=off` (on by default: commands run in a job object, so a kill or timeout reaches every process they started, the queue counts a job's builds and memory by the job's processes, not parent links MSYS bash breaks, while a server restart leaves what an agent started on purpose running, as on Unix; if one cannot be resumed, job objects turn off for the run, that command starts again the plain way, and the log says so once).

The interface is English only. Settings that no longer exist (`lang`, `toolNaming`, `skillPaths`, `widgets`, `allowedHosts`, `worktreeRoot`, `agentDir`, `log.assets`) are ignored when an old `config.json` still contains them. So is `configDir`: the config folder is never stored in `config.json`, only chosen by `MCP_CODER_CONFIG_DIR` or the default beside the executable.

Nothing is kept in a database. Open workspaces live in memory, and every `workspaceId` opened is also noted in `workspaces.json` in the state folder, so after a restart an old id reopens its own folder. `open_workspace` never creates a folder: a path that does not exist is an error, and an id whose folder was deleted since is treated like one the server never saw (an agent's is refused, saying the folder is gone). An id the server never saw moves the call to the latest or default root with a notice, except an agent's id (one with a tag, see [rooms](#several-agents-in-one-conversation)): that call is refused, since with several agents the latest folder may be another agent's.

### Upgrading from webcoder or devspace

This version reads only the `MCP_CODER_*` variables and the `.mcp-coder/` and `.mcp-coder-state/` folders. To move an older install, stop the server, then next to the executable:

1. Rename `.webcoder` (or `.devspace`) to `.mcp-coder`, and its `-state` folder to `.mcp-coder-state`.
2. Delete the `.db` file (and any `-wal` / `-shm` beside it) inside the state folder: nothing reads it any more.
3. Run `mcp-coder config unset stateDir`, because the old file stores the absolute path of the old state folder.
4. Rename any `WEBCODER_*` / `DEVSPACE_*` variables to `MCP_CODER_*`.

---

## Remote access

Hosted clients need HTTPS, so the server publishes itself through Cloudflare. `cloudflared` is the only tunnel provider; it is downloaded on demand into `tools/` beside the executable. The server runs a copy from that `tools/` folder, from the executable's own folder, or from `PATH`, and from nowhere else: not a parent folder and not the working directory, which are often a project an agent can write to.

| Mode | URL | Setup |
|---|---|---|
| Named tunnel | Your own hostname, the same every session | `mcp-coder tunnel setup <hostname>` |
| Quick tunnel | A new `trycloudflare.com` URL every session | A token (`mcp-coder config token new`); used when no named tunnel is configured |

**How long it takes.** The server listens at once and starts `cloudflared` right away (the "Starting cloudflared tunnel" lines). The URL is announced (TUNNEL ACTIVE) once `cloudflared` has registered a connection with Cloudflare's edge, so a client can use it from then on; that is usually 1 to 2 seconds. Before it connects, `cloudflared` looks up a DNS TXT record and waits up to 10 seconds for it; on a network that drops plain DNS TXT queries the tunnel is that much later, and the terminal and `server_status` say so. Turning on DNS over TLS or HTTPS in the system resolver removes the wait.

Either needs a bearer token: without one no tunnel opens, whatever the configuration says. The server then answers on this machine only, its startup screen says why, and `server_status` and `/healthz` report the tunnel `off` with the reason in `lastExit`. Set `tunnel.provider` to `off` to stay local on purpose.

### A hostname on Cloudflare

Any domain already on Cloudflare works, including on the free plan:

```bash
mcp-coder tunnel setup mcp.example.com
```

This fetches `cloudflared` if missing, has Cloudflare authorise the machine once in a browser, creates the tunnel, writes its credentials beside the config, points the hostname at it, saves the tunnel with `publicUrl` set to `https://<hostname>` (turning the tunnel on) and generates a bearer token if the file holds none. After that `mcp-coder serve` publishes `https://mcp.example.com/mcp` every session, running `cloudflared` as a child process and stopping it on exit.

Running it again is safe: it reuses the tunnel and repairs a stale DNS route. A record already on the hostname is looked up first: one naming this tunnel is kept, one naming another tunnel is rewritten, and anything else (a website, mail, a record that does not resolve) is left alone and setup stops, unless `--overwrite-dns` says to replace it. A record Cloudflare proxies (the kind `cloudflared` creates) hides its target, so after recreating a tunnel the old record usually needs `--overwrite-dns` too; setup says so (`mcp-coder tunnel setup --overwrite-dns mcp.example.com`). A second argument names the tunnel, which is how another machine adopts an existing one (`mcp-coder tunnel setup mcp.example.com mcp-coder`). `mcp-coder tunnel doctor` checks what the tunnel still needs, link by link (config, credentials, the tunnel, the DNS record, a live connector, the published URL), for the hostname given or else `publicUrl`'s.

| Written | Contents |
|---|---|
| `.mcp-coder/config.json` | `tunnel.*`, `publicBaseUrl`, `authToken` |
| `.mcp-coder/cloudflared-<name>.json` | Tunnel credentials, kept with the app so the folder stays portable |
| `~/.cloudflared/cert.pem` | Cloudflare's one-time authorisation for this machine |

If `~/.cloudflared/config.yml` defines `ingress:` rules, `cloudflared` may route the hostname by that file instead of by this server's port. `tunnel setup` and `serve` name the file when they find it; renaming it fixes the routing.

### When a tunnel dies

A tunnel is a child process on someone else's network: the machine changes IP, sleeps, or the provider drops the connection.

- **The pipes keep being drained** for the whole life of the process. A provider that logs into an unread pipe eventually blocks and stops forwarding traffic, which looks like a dead server while the local port still answers.
- **The exit is noticed.** A stopped tunnel is replaced, with the delay doubling from 2 seconds to a 2-minute ceiling; after a few failed attempts the supervisor gives up. A replacement on a new URL is printed, because a client pinned to the old one must be repointed.
- **The state is reported.** `/healthz` carries a `tunnel` block next to `ok`, and `server_status` returns the same plus the provider's last lines of output:

```json
{ "ok": true, "name": "mcp-coder",
  "tunnel": { "state": "up", "provider": "cloudflared", "url": "https://mcp.example.com",
              "uptime": "12m", "restarts": 1, "lastExit": "exit status 1" } }
```

`state` is `off`, `up`, `restarting`, `down` or `stopped`. `off` with a `lastExit` means a tunnel was configured but not opened, for want of a token. `down` means the supervisor ran out of attempts and the server must be restarted; `stopped` means it was asked to stop. `ok: true` alone only says the local listener is alive.

**Stopping the server.** Ctrl+C or SIGTERM stops it in order. The tunnel goes first, and it starts no replacement. `cloudflared` runs in a process group of its own, so the terminal's Ctrl+C reaches only the server, which then stops `cloudflared` itself. Background jobs are stopped next, since nobody could reach them after a restart. Then the chat closes, which ends waiting page polls, and calls still running get five seconds. A second Ctrl+C quits at once. A tool that panics answers with an error, and the server keeps running.

---

## Security

A tunnel puts this server on the internet, and the token is the difference between a private tool and an open shell.

- **Bearer token.** With `authToken` set, every request must carry `Authorization: Bearer <token>`; only `/healthz` stays open. No tunnel opens without a token (see [Remote access](#remote-access)); `mcp-coder doctor` counts a tunnel without one as a problem, and the configuration wizard offers to make a token before it saves a tunnel without one. Without a token the server answers on this machine only: it opens no tunnel and refuses to start on a `host` beyond it (`0.0.0.0`, a LAN address).
- **DNS rebinding.** A web page can point a name of its own at `127.0.0.1` and have the browser call the tools. So a request that reaches a loopback address must name in its `Host` header this machine (`localhost` or a loopback address), the host of `publicUrl`, the running tunnel's host, or a name under `trycloudflare.com` (a quick tunnel's, new at every start); any other is refused with 403 before the token is checked, on every path but the chat page's, `/healthz` included. `X-Forwarded-Host` does not count. `tunnel setup` writes the hostname into `publicUrl`; a proxy of your own on this machine that passes the public name as `Host` needs `publicUrl` to name it. A 403 `invalid Host header` through a tunnel means `publicUrl` names another host than the one clients use. The chat page has a stricter rule of its own: this machine's names only; a phone signs in on the LAN listener, under its bound address.
- **Path containment.** Every file, search, listing and shell working-directory path is checked lexically and again after resolving symlinks, including targets that do not exist yet below an outside-pointing symlink. `remove` also refuses the roots and anything in `.git`, and `move` will not move in or out of `.git`.
- **The server's own files.** Even inside a root, the file tools never read or change the config folder (token, roots), the state folder (chat log, workspace ids), the tunnel credentials file, the executable or its `tools/` folder; listings, searches (`grep`, `glob`, `code_stats`, `ast_grep`, with or without their engines) skip them, `remove` will not delete a folder that holds them, and `open_workspace` will not open them. `bash` is not limited this way: it runs with the user's rights.
- **The chat from a phone.** Off until a password is set at the PC (the terminal, or the page at the PC with the current password for a change): the config folder keeps it as an argon2id hash (64 MiB, 3 passes) in a file of its own, and the TOTP secret in another (the file tools never read the config folder, but `bash` can, hence the costly hash). The tunnel never serves the chat. A phone counts as one only on the LAN listener (`chat.lan on`), on the adapters of networks Windows rates Private, from a private address inside the network of the address it arrived on, under that address as `Host` (DNS rebinding), with no proxy headers; its writes must come from that address's own origin (and at the PC from `http://`, never https), with the page's headers; over TLS the cookie is `__Host-`, Secure, HttpOnly, SameSite=Strict, over plain HTTP (`chat.lanTLS = off`, only with a TOTP code) `devspace-lan`, HttpOnly, SameSite=Strict, for 12 hours at most. The certificate's key is written owner-only before it holds anything, and a kept key that is not owner-only is replaced (the fingerprint changes). What a phone may do is an allowlist of the page's routes, so a new route stays at the PC until it is added. A password or TOTP secret that changes while the server runs is told in the chat, so one planted through `bash` does not go unnoticed; a stored hash's costs are bounded (at most 256 MiB).
- **Nothing leaves the machine** except to the client that asked for it.
- **Lifetime.** Stopping the server stops the tunnel it started, including processes the provider spawned.

```bash
mcp-coder config token       # print the token for pasting into a client
mcp-coder config token new   # rotate it
```

---

## Command line

| Command | What it does |
|---|---|
| `mcp-coder serve` | Start the server (the default) |
| `mcp-coder config` | Interactive wizard; `show`, `get`, `set`, `unset`, `keys`, `path` and `token [new]` for direct use |
| `mcp-coder config chat-password [--generate \| --off]` | Set (or make, or remove) the password a phone signs in to the chat with; a new one signs every phone out |
| `mcp-coder config chat-totp on\|off` | Ask a phone for a code from an authenticator app as well |
| `mcp-coder tunnel setup [--overwrite-dns] <hostname> [name]` | Create or reuse a named tunnel; `--overwrite-dns` replaces a record that is not a tunnel's |
| `mcp-coder tunnel doctor [hostname]` | Check what the tunnel needs, link by link; the hostname defaults to `publicUrl`'s |
| `mcp-coder chat` | Open the chat page (or say that no server runs); `chat send <text>` sends a message (stdin with `-`), `chat log [n]` prints the last messages under each agent's name, `chat clear [-y]` deletes them all |
| `mcp-coder roots` | List the allowed roots; `roots add <folder>` and `roots remove <folder>` change them, and a running server follows within seconds |
| `mcp-coder doctor` | Check roots, state folder, shells, and a tunnel without a token (exit 1 if anything needs attention) |
| `mcp-coder version`, `help` | Print the build's version; usage |

Every command prints in one style: a title with the version, titled sections, aligned label and value rows, and `ok`, `!!` and `xx` status lines. Lines fit 80 columns (or `COLUMNS` when the shell exports it): a long value wraps under itself, a word such as a path is never cut, and what to type stands on its own `$` line. Colour and Unicode symbols appear only on an interactive terminal. Piped or redirected output is plain ASCII with no escape codes, so it is safe to log. `NO_COLOR` turns colour off and keeps the symbols, `TERM=dumb` gets plain ASCII, and `FORCE_COLOR` turns colour on. On Windows the symbols show in Windows Terminal, VS Code, ConEmu and Git Bash; the old console gets ASCII. `config get`, `config path`, `config keys`, `config token` and `config token new` print the value alone on stdout so scripts can use them (`TOKEN=$(mcp-coder config token)`); notes, warnings and errors go to stderr, and `config token` with no token set prints nothing and exits 1. An unknown command prints to stderr and exits with status 2. A server whose port is taken says by what (an mcp-coder already running there is named, with its chat page) and which `config set port` gives this one another.

### Shells

| OS | Default | Alternatives |
|---|---|---|
| Windows | PowerShell | `cmd`, `pwsh`, `bash` |
| Linux | bash | `sh`, or any shell on `PATH` |
| macOS | bash | `sh`, `zsh` |

The choice is the `shell` setting. The active shell is named in the `bash` tool description, so a client knows which syntax to send.

---

## Building from source

The `Makefile` at the root is the one entry point. It needs GNU make and a POSIX shell (Linux, macOS, WSL, or Git Bash / w64devkit on Windows).

```bash
make build                     # this machine: build/mcp-coder[.exe]
make release VERSION=v1.2.0    # Windows, Linux, macOS Intel and Apple silicon: build/<target>/
make help                      # every target
```

Without make, `go build -o mcp-coder ./cmd/mcp-coder/` does the same for the current platform.

Builds are pure Go with `CGO_ENABLED=0`, so any platform can cross-compile for any other. Targets: Windows x64, Linux x64, macOS Intel and macOS Apple silicon. Pushing a `v*` tag makes the release workflow publish `mcp-coder-<tag>-<os>-<arch>` archives (`.zip` for Windows, `.tar.gz` otherwise).

`mcp-coder version` and the MCP handshake report the version stamped in at link time. `make build VERSION=...` and `make release VERSION=...` stamp it; by hand it is `-ldflags "-X mcp_coder/internal/version.Version=<version>"`.

Without that flag a checkout build reports the commit Go recorded, for example `dev (0b2bd2a)` or `dev (0b2bd2a, modified)`. The version is fixed when the binary is linked; if `version` says less than you expect, you are running an older binary.

---

## Development

```bash
make check     # gofmt, go vet, golangci-lint, race tests
make test      # tests only, no C compiler needed
make fmt-fix   # rewrite files with gofmt
```

The linter is found on `PATH` or in `~/go/bin`; pass `GOLANGCI_LINT=<path>` to point elsewhere.

CI runs gofmt, vet and tests on Linux, Windows and macOS, then cross-compiles the four targets. Line endings are pinned to LF by `.gitattributes`. On Windows, pipe a file through `gofmt` to check formatting if a checkout with CRLF makes `gofmt -l .` noisy.

`Plan.md` lists the work items and `Task.md` the step in flight; `AGENTS.md` has the rules for coding agents working in this repository.

**`.skills/` is local-only.** This repository's own `.skills/` folder is listed in `.gitignore`, in the open, so `git add -A` skips it, while the tools still show and read it. `.githooks/pre-commit` also refuses a forced add. In a fresh clone switch the hook on once:

```bash
make hooks
```

### Layout

```
mcp_coder/
├── cmd/mcp-coder/     CLI: config wizard, tunnel commands, server entry point
├── internal/
│   ├── agent/         The built-in agent: model APIs (OpenAI-compatible, Anthropic), MCP client, the tool loop
│   ├── config/        Portable configuration and defaults
│   ├── logger/        Structured logging
│   ├── server/        HTTP routing, MCP registration, auth, batch, chat tool and page, tunnels, startup screen
│   ├── shells/        Shell detection and argument handling
│   ├── chat/          The chat log: append-only JSONL, cursors, waiting
│   ├── chatauth/      Signing a phone in to the chat: argon2id password, TOTP, sessions, limits
│   ├── tools/         read, write, edit, grep, glob, ls, remove, bash, jobs, journal, engines
│   ├── telegram/      Telegram Bot API client (long poll, send, photos, reactions)
│   ├── memory/        the agent's long-term notes (memory.json)
│   ├── tunnel/        Finds, fetches and runs cloudflared
│   ├── ui/            Terminal styling shared by every CLI screen
│   ├── version/       Version stamped in at build time
│   └── workspace/     Root discovery, path validation, git state, .skills listing
├── Makefile           build, release, test, lint, check, hooks
├── .githooks/         pre-commit: refuses .skills/ in a commit
└── .github/workflows/ Test, cross-compile, release
```
