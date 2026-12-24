# Roadmap

Where the framework is going. Status legend: **planned** (agreed, not
started), **designed** (design complete, awaiting implementation), **idea**
(needs design + sign-off), **future** (on the horizon). What the framework
does today is documented in the README — the running maintenance watcher, for
one, files dependency-currency tasks **hourly by default** (period
configurable via `MAINT_ON_CALENDAR`; see `watchers/maintenance/`) — and its
version-by-version history lives in `CHANGELOG.md`. This page carries only
what comes next.

## Tool-agnostic adapters — future

Make the core free of concrete tool names by routing the capability slots
(board / browser / design) through `adapters/<tool>/` directories and
placeholder-rendered prompts, selected by a tools config. Swapping the task
board (Paca today) for another board tool would become a one-line config
change. The repo's layout already leaves room for an `adapters/` tree; the
board slot is the one still welded to a single product, and nothing here is
implemented yet.

## A dedicated Watcher & daemon screen — planned

The web UI's spawn and daemon controls (run one pass now, restart) live on
the API but not on a screen yet; a dedicated operational screen for them is
planned. Until it lands, those actions are reachable from the CLI and the
API only (see `docs/WEB-UI.md`).

## Broader platform support — future

The framework's cross-platform reach is bounded by its tmux/systemd
coupling, not by its language — the Go binary already cross-compiles to
macOS. A macOS port would still need a service manager other than systemd
(e.g. launchd); Windows would need tmux and systemd replaced outright.
Until then, Linux with a systemd user manager is the supported platform
(README → *Operating systems*).