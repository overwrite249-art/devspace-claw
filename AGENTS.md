# AGENTS.md

Instructions for any coding agent working in this repository (MCP_CODER Claw, Go module `mcp_coder`, a single-agent MCP server for local coding workspaces, with a Telegram bridge and a built-in agent).

## Start here

1. Read `README.md` for what the server does, then the package you are about to change.
2. Keep a short `Task.md` while you work if the task spans sessions: it is the recovery point after a lost session.

## Layout

- `cmd/mcp-coder/` - CLI entry point, config/tunnel subcommands.
- `internal/server/` - MCP server: tool registration (`server.go`), caller middleware (`callers.go`), tunnels, status.
- `internal/tools/` - tool implementations (`tools.go`, `edit.go`, `jobs.go`, ...); `internal/chat/` - the chat log and the TODO list kept in it; the chat page is `internal/server/chatui/` (one HTML, CSS and JS file, no build step).
- `internal/workspace/` - roots, workspace registry, path security, git state.
- `internal/agent` (the built-in agent), `internal/telegram` (Bot API client), `internal/config`, `internal/ui` (terminal styling for every CLI screen), `internal/logger`, `internal/version`, `internal/tunnel`, `internal/shells`, `internal/secretenv` (the server's secrets kept from every program it runs).
- `.skills/` - Go engineering skills. Read the matching `SKILL.md` before changing that area (testing, error-handling, safety, performance, code-style, lint, concurrency, ...).

## Commands (bash; Git Bash on Windows)

```bash
make check               # gofmt, go vet, golangci-lint, race tests: all must pass
make test                # quick tests; use `make race` when touching concurrency
make build               # build/mcp-coder (mcp-coder.exe on Windows), or go build -o build/mcp-coder ./cmd/mcp-coder
make help                # every target
```

Never stop or replace the running server process; build into `build/` and let the user restart it.

## Rules

- This edition serves one agent: no rooms, leads, build slots, seeds or trains. Do not add them back through the tool surface (`internal/server/solo.go` is the advertised schema).
- Telegram and the built-in agent live in `internal/telegram`, `internal/agent` and `internal/server/telegram.go`; their tests fake the Bot API and the model, never the network.
- The chat page is checked in a headless browser with a profile of its own against a test server started from your `build/` (its own `MCP_CODER_CONFIG_DIR`, `MCP_CODER_STATE_DIR` and port), never against the running server or in the user's browser.
- Every change ships with a test in the same package. Prefer table-driven tests; no network in tests.
- Tool results are the agent's only view of the machine. Say what was truncated, skipped or not applied. Never report success that did not happen.
- Do not duplicate content across the text result and structured output in a handler. Text carries the human/agent-readable answer; structured output carries small machine-usable metadata. What reaches the client is decided once, in `internal/server/results.go` (`results`: merged copies the text into the structured content for clients that show only that half).
- Path handling goes through `internal/workspace` resolution. Never join user paths by hand.
- Wrap errors with context (`fmt.Errorf("...: %w", err)`); error text should tell the caller what to do next.
- Keep tool descriptions short and factual; they are paid for on every session start.
- Keep line endings as pinned by `.gitattributes`; do not reformat unrelated files.
- Update `README.md` when a tool is added, removed or changes its arguments.
- `.skills/` is local-only: it is gitignored and `.githooks/pre-commit` rejects it. Never `git add -f` it. In a fresh clone run `make hooks` once to switch the hook on.
- Commit only when asked. Conventional-style messages (`feat:`, `fix:`, `docs:`) match history.
