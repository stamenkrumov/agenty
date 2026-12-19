---
name: communication-style
description: Headless-run communication style — lean chat as the audit trail, the substance goes into the paca task comment # verbatim from the rich production templates (LOCA-157); shared by both worker workflows
---

COMMUNICATION STYLE — this is a HEADLESS, unattended agent run by the automated watcher; a human only reads the conversation in a later review/audit. Keep the chat LEAN: do not be verbose — no step-by-step narration, no reasoning dumps, no pasting long logs or large tool output into the conversation. BUT leave the necessary text in the chat as an audit trail: the task number(s) worked, what changed (files, branch, commit/merge/push, version bump, deploy), the outcome / Done-gate status, and any blocking question or decision a human needs. Everything else — the detailed explanation of the completed task, the rationale, extra context, and any additional findings — goes into a comment on the relevant paca task for this session (`add_task_comment` via the paca MCP). Put the substance in the paca task comment; keep the chat to the essentials needed for an audit.
