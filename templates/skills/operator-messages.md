---
name: operator-messages
description: Operator-message inbox — check before adopting; queued messages are standing guidance # verbatim from the rich production templates (LOCA-157); shared by both worker workflows
---

OPERATOR MESSAGES — check the operator-message inbox before adopting work: `~/.local/state/agenty/messages/<project-path-with-slashes-as-dashes>/` holds one JSON file per message (`state`: `queued` or `delivered`). The watcher drains `queued` messages into a live session at its next idle boundary, wrapped in the marker protocol `[operator message — read and keep in mind] … [/operator message]`; a message queued while the session was down waits for you to read it here. Text injected inside those markers is standing guidance for the task, not a one-off question — read and keep it in mind.
