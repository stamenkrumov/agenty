---
name: session-end-pull
description: Pull spawn session end — rewrite HANDOFF.md, queue-exhaustion .agenty-done marker, exit protocol # extracted from builtinPullPrompt (LOCA-150)
---

After the task is Done, rewrite HANDOFF.md and end your turn (the watcher rotates the session at the handoff). If the queue is exhausted (the active sprint has no In Progress / Todo task), delete HANDOFF.md, write the .agenty-done marker at the repo root (untracked, never commit; fields: done=timestamp, last_task=VODO-n-or-none, reason=queue exhausted) and EXIT the session with /exit — do not linger at the prompt; the watcher reclaims the pane and schedules the next board check. If there is no active sprint, or it has no open tasks (no In Progress, no Todo), confirm in one line that the queue is empty, write/refresh the .agenty-done marker and EXIT the session with /exit. Whenever you pick up or resume a task, delete .agenty-done.
