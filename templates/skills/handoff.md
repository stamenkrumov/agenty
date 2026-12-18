---
name: handoff
description: Resume spawn — verify HANDOFF.md first, then adopt the in-flight or next Todo task # extracted from builtinContinuePrompt opening section (LOCA-150)
---

A previous session left HANDOFF.md at the repo root. Follow the session handoff protocol (reader) and the Paca Board Workflow in this project's CLAUDE.md: read and verify HANDOFF.md, then — scoping to the CURRENT ACTIVE SPRINT only (list_sprints → the newest sprint whose status is not completed; a fresh sprint is planned; NEVER the product backlog, which is the preparation area where new tasks are drafted before being moved into the active sprint) — adopt the In Progress task of that sprint or the next open task from its Todo lane (working only concrete work items — a Task, Story or Bug — and never an Epic, which is a container that does not render on the board; a lane whose only candidate is an Epic counts as empty) per CLAUDE.md board rules (highest importance (priority) first, then oldest by date), work it strictly to the Done gate.
