---
name: project-context
description: Project context digest — read the per-project history summary before adopting; never repeat done work or past mistakes, honour recorded decisions # LOCA-190 — context-aware scans (docs/PLAN-context-aware-scans.md); joins the context-discipline cluster (context-economy, context-window), shared by both worker workflows
---

PROJECT CONTEXT — the framework keeps a per-project **context digest**: a bounded summary of the project's recent history — recently completed tasks, what is in flight or blocked, recent decision-bearing comments, attachment pointers — and of its git history (branch, recent commits, version). Its purpose: you neither repeat done work nor repeat past mistakes, and you understand the decisions already taken on this project. Read it at session start — BEFORE adopting or starting any task — when it exists:

```bash
cat ~/.local/state/agenty/context/$(pwd | sed 's|[/.]|-|g').md
```

The slug is the project root path with `/` and `.` replaced by `-` — the same convention as the agent CLI's session-transcript directories; the watcher refreshes the digest on its scan cycle, so it is at most WATCH_CONTEXT_TTL_MINUTES (default 15) old. Use it: if the work you are about to do was completed by a recent task, read that task's thread before starting; check the in-flight and blocked lists so you do not collide with another session's work; honour the decisions recorded there — an operator ruling in a comment outranks your own judgement about the approach. The digest is advisory and time-bounded: the live board (paca MCP) and git are ground truth — when they disagree, the board wins. A missing file (no digest yet, project unmapped on the board, or WATCH_CONTEXT=off) is not an error: behave as you always have; you can build or refresh it on demand with `agenty context <project-root>` (`--force` rebuilds regardless of age).