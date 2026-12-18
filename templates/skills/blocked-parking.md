---
name: blocked-parking
description: Blocked parking — post the question once, move to Blocked, never leave a stuck task In Progress # shared: byte-identical in both builtin blobs (LOCA-150)
---

BLOCKED: if a task cannot progress without an EXTERNAL input (a human decision is needed, an external dependency/input is missing, or the spec is ambiguous and only the requester can resolve it) and re-attempting will not resolve it — do NOT leave it In Progress (that re-triggers the rotation loop); post the specific question once, move it to the Blocked status (update_task statusId=Blocked), do NOT re-investigate/re-post it later, then take the next workable task (In Progress lane now empty → next from Todo) or treat the queue as exhausted (Blocked is not a workable lane); never unilaterally mark a Blocked task Done. If you must end mid-task, write HANDOFF.md first with the in-flight state. Never end a turn mid-task silently.
