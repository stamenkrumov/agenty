---
name: agenty-mcp
description: Agenty MCP awareness — the built-in server is registered for every agenty-managed session; its authoring tools create custom and single-use workflows for complex tasks; guide: the agenty repo's docs/MCP-SERVER.md
---

AGENTY MCP — the agenty MCP server is registered for this session: the framework's built-in `agenty mcp` stdio server (command `agenty`, args `["mcp"]`), injected at spawn into every agenty-managed session, and registerable by hand for any other agent via `agenty mcp --print-config`. Its tools are the framework's operational surface as MCP tools: machine and watcher state (`agenty_status`), the skills and workflow catalogs (`skills_list`, `workflows_list`, …), and workflow authoring — `flows_compile` compiles a saved flow into workflow markdown and `workflows_new` lands it in the catalog. When a complex task calls for a repeatable process, author it through these tools — a custom workflow (a catalog entry sessions can reuse) or a single-use workflow for that task — instead of improvising the process ad hoc. Full guide and tool table: the agenty repo's `docs/MCP-SERVER.md`.
