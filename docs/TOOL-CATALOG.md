# The tool catalog (LOCA-42)

The catalog is the framework's **browsing surface for open-source MCP tools**:
a committed, curated list of real projects per tool category (project
management, design, browser) with stars, license, a one-line summary and the
date a human last verified the entry. It answers "what exists that I could
plug in?" — it is **not** part of tool resolution.

## The one contract that matters

**The catalog and its local overlay feed browsing only — never resolution.**
Tool resolution stays exactly as it was: `~/.config/agenty/tools.json` →
an id from the adapters registry (`adapters/<id>/meta.json`) → the MCP-server
registration in `~/.claude.json`. Nothing in the resolver, the watcher's
refusal path or `agenty tools set` reads a catalog file; a catalog id is
never a valid `tools set` value unless the adapters tree also knows it
(pinned by the smoke suite).

## Where things live

| What | Repo | Deployed / runtime |
|---|---|---|
| Committed catalog (curated) | `config/tool-catalog.json` | `~/.local/share/agenty/tool-catalog.json` |
| Collector | `bin/collect-tool-catalog` | `~/.local/bin/collect-tool-catalog` |
| Local overlay (per user) | — | `~/.config/agenty/tool-catalog.local.json` |

Lookup order for the committed catalog (mirrors the adapters tree):
`$AGENTY_TOOL_CATALOG` → `<exe>/../share/agenty/tool-catalog.json` →
`<exe>/../config/tool-catalog.json` (repo dev layout). The collector is
located the same way (`$AGENTY_COLLECT_TOOL_CATALOG` → beside the binary →
repo `bin/` → PATH).

## Using it

```bash
agenty tools catalog            # browse every category (committed + overlay)
agenty tools catalog design     # one category
agenty tools refresh            # re-collect into the LOCAL overlay
agenty tools refresh --category design
```

A missing catalog is a legitimate state (an older framework version): the CLI
prints `tool catalog: none found — run 'agenty tools refresh' …` and exits 0.
An *unreadable* committed catalog is a deploy problem and fails loudly.

`refresh` writes **only** the overlay — the committed catalog in a deploy is
never mutated at runtime. When both sources exist, `catalog` merges per
category: committed entries first in their collected order, an overlay entry
with the same id replaces the committed one in place, overlay-only entries are
appended, and the category is marked `[overlay]`.

## The collector

`bin/collect-tool-catalog` queries the GitHub search API once per category
(`topic:mcp-server` plus the category's search words), ranks by stars, applies
a small per-category keyword filter, dedupes by repo, and writes the catalog
JSON. It is **crude by design** (PLAN-pluggable-tools §11): the search words
are ANDed server-side and the keyword filter is a substring match, so the
committed catalog gets a human curation pass (below) — the collector is the
raw material, not the finished product.

Guarantees pinned by the smoke suite:

- **Offline-clean**: every fetch happens before anything is written; the
  assembled document is validated and moved into place atomically. A failed
  run — offline, rate limit, malformed response — leaves the target exactly
  as it was or uncreated. No partial writes, ever.
- **`verified` carry-forward**: a re-run keeps the `verified` date of entries
  already present in the target (same category + id) and stamps only
  brand-new entries with today. The date marks the last *human* pass, not the
  last collection.
- Entries without a usable license are dropped (`NOASSERTION` / missing —
  an unlicensed project is not something to recommend); `license: null` in
  the file renders as `unknown`.

Environment: `GITHUB_API_BASE` (API root — tests / GitHub Enterprise),
`GITHUB_TOKEN` (optional bearer token, raises the search rate limit).

## Maintenance — the curation pass

When refreshing the **committed** catalog (a maintenance task, not a user
action):

1. Run the collector into the repo file:
   `bin/collect-tool-catalog` (default `--out` is `config/tool-catalog.json`).
2. **Curate by hand.** Read the summaries; drop anything that is not really
   an MCP tool for that category (the keyword filter leaks — e.g. design
   curriculum repos, PCB tools). The established pattern is a jq allowlist
   over the collected file, e.g.:
   `jq --argjson keep '["design-extract","silex",…]' '.categories.design |= map(select(.id as $i | $keep | index($i))' config/tool-catalog.json`
   — or edit the JSON directly; 20 curated entries is a small file.
3. Re-check each kept entry's `verified` date: an entry you actually looked
   at today gets today's date; untouched carry-overs keep theirs. That is
   exactly how staleness shows on `agenty tools catalog`.
4. Commit. The smoke suite re-checks the shape contract and that every
   category in the file is one the collector knows (`TOOL_CATALOG_CATEGORIES`
   is the source of truth for the category set — drift check included).

The watcher never runs the collector automatically; collection is a manual or
maintenance-task action, and it needs network + (ideally) a `GITHUB_TOKEN`.