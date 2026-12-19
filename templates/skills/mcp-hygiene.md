---
name: mcp-hygiene
description: Board access through the paca MCP tools only — never bash/curl, no fallback when tools are missing # shared: byte-identical in both builtin blobs (LOCA-150)
---

Use the paca MCP tools for all board operations — NEVER via bash/curl; the only sanctioned exception is the task-attachment upload flow documented in CLAUDE.md (initiate-upload → PUT → complete-upload). If the MCP tools are unavailable, do not fall back to bash: state it and end your turn. If the session's starting directory no longer exists (repo renamed), re-derive the live repo root (the .agenty-session marker's project= field, or git) and use the live path.
