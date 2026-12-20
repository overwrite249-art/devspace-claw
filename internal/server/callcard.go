package server

import "fmt"

// callCard is the cheat-sheet a model can ask for at any moment: how to phrase
// a call through a generic runner, and what each tool takes. A client that
// lost the instructions, or compacted its context, gets the same lesson back
// for about 2 KB by calling server_status with help set.
//
// The runner's own "input must include server_name and tool_name" error is
// raised by the client before a call reaches this server, so no server-side
// change can remove it; the card and the batch tool keep it rare.
func callCard(names ToolNames) string {
	return fmt.Sprintf(`MCP_CODER call card

CALL SHAPE through a generic runner (mcp_run_tool or similar):
  {server_name: "<this server's name>", tool_name: "<tool>", arguments: {workspaceId: "latest", <tool fields>}}
  Tool fields go inside arguments. server_name and tool_name are the runner's own required fields, not this server's.
  Direct MCP clients send just the arguments object.
START: list_roots, then open_workspace {path} once per folder; it also lists the project's .skills/ folder, so read the matching SKILL.md. workspaceId "latest" or "default" reaches the newest workspace opened without a key (a joined agent's own: "latest.<tag>", the tag on its id).

TOOLS (workspaceId in every one except open_workspace, list_roots, server_status, chat, engines):
  %[1]s {path | paths[<=20], offset, limit, maxBytes, outline, metadataOnly}   outline lists declarations with line numbers: map first, then read a part
  %[2]s {path, content | contentBase64, expectedSha256}   whole file; short confirmation with sha256
  %[3]s {path, oldText, newText | edits[{oldText,newText}], replaceAll, expectedOccurrences, dryRun, expectedSha256}
  %[4]s {pattern, path, include, caseInsensitive, contextLines, maxMatches}   %[5]s {pattern, path, maxResults}   %[6]s {path, details, offset, limit}
  %[7]s {command, workingDirectory, timeout, background}   background job: job_status {jobId, wait, sinceLine} (no jobId lists jobs), job_kill {jobId}
  %[8]s {sourcePath, targetPath}   %[9]s {path, recursive, dryRun}   %[10]s {path}   recent_changes {limit, path, op}

CHAT with the user: chat {say, wait (<=60 s), history}; their messages also arrive on every reply.
ESCAPE-FREE TEXT: write.contentBase64, edit.oldTextBase64 + newTextBase64.
MANY STEPS, ONE CALL: batch {workspaceId, calls: [{tool: "edit", arguments: {path, oldText, newText}}, {tool: "read", arguments: {path}}], continueOnError}
  runs in order, each call checked like a single call, answers numbered; stops at the first failure unless continueOnError; not atomic.
LARGE OUTPUT is clipped: page with offset/limit, narrow grep with path/include, prefer outline for big files.
TRANSIENT FAILURE that says wait: wait 60 s and repeat the same call.
`,
		names.Read, names.Write, names.Edit, names.Grep, names.Glob, names.Ls, names.Bash, names.Move, names.Remove, names.Mkdir)
}
