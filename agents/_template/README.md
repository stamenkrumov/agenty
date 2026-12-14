# _template — copy me to start an agent plugin

This directory is the framework's worked example for a **user agent plugin**
(the full contract: `docs/AGENT-PLUGINS.md`). It is inert where it ships:
a directory whose name starts with `_` is never loaded — neither from the
shipped tree nor from your plugin tree.

To add your own agent:

1. Copy this directory to `~/.config/agenty/agents/<your-id>/`.
2. Edit `meta.json`: set `id` (match the directory name), `display-name`
   and `binary` — the CLI your agent runs. The binary is a PATH check,
   never launched for availability.
3. Fill in the optional keys your agent needs — ready/proc/idle patterns,
   the conversation-log directory, the environment contract. Every field:
   `docs/AGENT-PLUGINS.md`.
4. Add `<your-id>` to the `candidates` list in
   `~/.config/agenty/agents.json` (and optionally pin it as `selected`).
5. Verify: `agenty agents list` (your row: source `plugin`, state `ok`),
   `agenty agents check`, then `agenty agents select <your-id>`.

A plugin may add a new id or override a shipped one — the plugin tree
merges AFTER the shipped tree, so for a given id your meta.json wins.