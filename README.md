# codex-agents

> [!NOTE]
> This project is in the design phase. No installable binary is available yet.

`codex-agents` is a local session manager for Codex CLI. It is designed to make
folder-based sessions easy to find, resume, rename, observe, detach from, and
reattach to without stopping a running agent.

The project also addresses recovery from an active writer left by another Codex
CLI process, including the scenario described in
[openai/codex#38144](https://github.com/openai/codex/issues/38144).

## Planned Experience

- List Codex sessions for the current folder or group all sessions by folder.
- Open a saved session or reattach to a managed Codex CLI process.
- Press `Ctrl+]` to detach from Codex CLI and return to the session overview
  while the agent continues running.
- Rename a session directly from the overview.
- Show agent activity and active-writer ownership as separate status axes.
- Close a verified direct Codex CLI writer after showing its full impact and
  asking for confirmation.

## Quickstart

Implementation has not started. Start with the
[DesignDoc](DesignDoc.md) for the proposed behavior, architecture, safety model,
and compatibility boundary. Implementation work is tracked in the repository's
[issues](https://github.com/tingtt/codex-agents/issues).

## Safety Boundaries

- Stable Codex app-server APIs are the source of truth for session metadata.
- SQLite, rollout JSONL, and writer lock files are never directly modified or
  deleted.
- Shared app-server, Codex Desktop, VS Code, and unknown writer owners are not
  closeable in v1.
- A writer is terminated only after its process identity and complete lock
  impact are revalidated immediately before signaling it.

## v1 Scope

The first release targets macOS and Linux, Codex CLI `0.147.0` or later, and one
read/write attachment per managed session. Windows support and supervisor
restart recovery are outside the v1 scope.

## Key Links

- [DesignDoc](DesignDoc.md)
- [Implementation tracking](https://github.com/tingtt/codex-agents/issues)
- [Upstream active-writer issue](https://github.com/openai/codex/issues/38144)
