---
name: context-window
description: Context-window monitoring — milestone measurements, the 150k/300k bands, compact-or-fresh hygiene # LOCA-160 — the pre-LOCA-159 skeleton's Context Window Monitoring section, adapted for the worker prompt; complements context-economy (turn leanness), shared by both worker workflows
---

CONTEXT WINDOW MONITORING — the assistant has no direct usage tool, but the live session transcript carries per-call `usage` blocks — measure the current window after each **meaningful milestone**: a task marked Done, a bug reproduced, a build/deploy/verification completed, a large diff or build output reviewed, or BEFORE starting the next task. Report one line per milestone in the reply, e.g. `Context: ~116k (39% of the 300k band) after <PREFIX>-7 Done`. Measure from the agent CLI's conversation log (Claude Code: the most-recent `.jsonl` under `~/.claude/projects/<path-slug>/`, where `<path-slug>` is the project path with `/` and `.` replaced by `-` — e.g. `/home/<user>/work/<project>` → `-home-<user>-work-<project>`; if two sessions run in the same project, match the file by `sessionId` instead):

```bash
f=$(ls -t ~/.claude/projects/$(pwd | sed 's|[/.]|-|g')/*.jsonl | head -1)
jq -s '[.[] | select(.type=="assistant") | .message.usage // empty] |
  {tokens: (last | .input_tokens + .cache_read_input_tokens), calls: length}' "$f"
```

**Bands — the hard band is 300k tokens of used context (huge work):** **< 150k** — normal, no action. **150–300k** — tighten context discipline: targeted `grep`/`Read` with `limit` instead of whole files, pipe big outputs through `head`/`tail`, never re-dump a file that's already in context, push long research/build runs to subagents so their output doesn't land in the main context; past ~250k, proactively recommend the user run `/compact` with a focus line (what to keep: current task, working-tree state, open threads). **≥ 300k (huge work)** — recommend the user either `/compact` (if the remaining work is small and the session can still do it cheaply) or end the session FRESH and start a new one. Token usage does NOT trigger the handoff protocol — `HANDOFF.md` is maintained per completed queue task and the board is always accurate, so a fresh session adopts from the handoff or the board with nothing lost. If the runtime context window is hard-capped below 300k (check with `/context`), scale the bands down: hard trigger at 85% of the cap. Constraint: the assistant cannot run `/compact` or `/clear` — the assistant measures, reports, and prepares the handoff; the USER triggers compact/clear.