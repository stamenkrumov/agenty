---
name: session-end-resume
description: Resume spawn session end — rewrite HANDOFF.md per the writer rules, .agenty-done handling, exit protocol # extracted from builtinContinuePrompt (LOCA-150)
---

After the task is Done, rewrite HANDOFF.md per the writer rules and end your turn (the watcher rotates the session at the handoff). If the queue is exhausted (the active sprint has no In Progress / Todo task), delete HANDOFF.md, write the .agenty-done marker at the repo root (untracked, never commit; fields: done=timestamp, last_task=VODO-n-or-none, reason=one line) and EXIT the session with /exit — do not linger at the prompt; the watcher reclaims the pane and schedules the next board check. If .agenty-done exists at session start, delete it — a handoff means work continues; whenever you pick up or resume a task, delete .agenty-done.
