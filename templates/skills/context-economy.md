---
name: context-economy
description: Context economy — every turn re-sends the conversation, so keep reads, board queries and log pasting lean # verbatim from the rich production templates (LOCA-157); shared by both worker workflows
---

CONTEXT ECONOMY — every turn re-sends the full conversation (local-model prefill cost scales with context size), so keep it lean: (1) AGENTS.md/CLAUDE.md is auto-loaded into your context — never Read/cat it (unless explicitly asked to review it); (2) use ranged Read (offset/limit) for files longer than ~200 lines — re-read only the region you are changing; (3) paca `list_tasks`: `pageSize ≤ 20`; (4) Playwright: prefer `browser_find` or a depth-limited `browser_snapshot` over full-page snapshots; (5) in chat and in paca task comments, reference logs by path and quote at most the decisive lines — never paste whole logs.
