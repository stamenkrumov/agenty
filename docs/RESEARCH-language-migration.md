# agenty — Language-migration research: a typesafe compiled language

Date: 2026-12-08 (LOCA-23)
Status: **research complete — recommendation awaits operator sign-off.**
Task: "Research the best technology to migrate the project to a typesafe
compiled language with cross-platform capabilities to ensure better long
term support and easier maintenance."

---

## 1. What the framework is today (the workload the new language must carry)

Verified inventory (2026-12-08):

| Component | Size | Shape |
|---|---|---|
| `bin/agenty` (wrapper) | 602 lines bash | CLI: model select against the vLLM OpenAI-compatible endpoint, one tmux session per project (`lc-<base>-<md5(path)[0:8]>`), `.agenty-session` marker, `watch` subcommand dispatch |
| `watchers/task-rotation/watch.sh` (daemon) | 2 128 lines bash (`set -u` by design) | Poll loop (default 20 s), one independent state machine per project: handoff rotation (A), done rotation (A2), idle spawner (B), interrupted-session recovery (C); JSON state in `~/.local/state/agenty/watch/`; `flock` single-instance |
| `watchers/maintenance/maintenance.sh` | (second daemon, LOCA-3 design) | Weekly cadence, same toolchain shape |
| `install.sh` / `uninstall.sh` | 435 + 87 lines bash | Copy-mode XDG install, config-seed-only-when-missing, systemd unit placement |
| `tests/smoke.sh` + `tests/watcher.sh` | 398 + 1 486 lines bash | Hermetic gate suite: syntax, secrets hygiene, sandboxed installer round trip, full watcher behavior scenarios |
| `templates/`, `systemd/`, `config/` | — | CLAUDE skeleton, worker prompts, watch.conf, 3 systemd user units |

External-command footprint (grep, whole repo): **tmux ×89, git ×30, jq ×23,
systemctl ×15, curl ×7, flock ×6, node ×5, python3 ×4**.

So the actual workload is: a **long-running polling daemon + a CLI**, whose
job is process/session management (tmux, `pstree`), file and JSON state,
marker-file detection, HTTP polling of vLLM `/metrics` and the model list,
and locking. No database, no containers, no complex domain logic — the
board is read by the *agent sessions* via MCP, never by the daemon
(non-goal, DESIGN.md §1).

Host facts: Ubuntu 24.04 on **Linux aarch64** (GB10 DGX Spark); gcc 13.3
present; **no Go/Rust/Zig/Nim/Crystal toolchain installed**; systemd user
manager in use; `tmux`, `jq`, `flock`, `pstree` all present.

## 2. Requirements, extracted

From the task, plus what the codebase forces:

1. **Typesafe and compiled** — static types, no interpreter at runtime.
2. **Cross-platform capabilities** — the framework should not be locked to
   one host shape; today it is Linux-only by construction (systemd, tmux,
   flock, bash). Realistic target: **Linux arm64 + amd64 first-class,
   macOS second-class, Windows only with an explicit session-hosting
   decision** (see §5 — the coupling is architectural, not linguistic).
3. **Long term support** — governed language, stable release cadence, no
   pre-1.0 churn, large existing code corpus (humans *and* AI agent
   sessions maintain this repo).
4. **Easier maintenance** — small language spec, tool-enforced formatting,
   built-in testing, and a distribution story that matches
   `docs/PLAN-standalone-distribution.md` (portable, idempotent, native).
5. **Wire compatibility during migration** — the running watcher, the
   marker files, the state JSON, the session naming and the `WATCH_*`
   config must keep working while a migration is in flight; the machine
   runs deployed copies, so old and new must coexist at a boundary.

## 3. Candidates evaluated

| Language | Typesafety | Single static binary | Cross-compile | Daemon/CLI fit | Stdlib for this workload | Support / LTS | Maintenance cost |
|---|---|---|---|---|---|---|---|
| **Go** | Static types; no algebraic data types; GC | Yes — trivial (`CGO_ENABLED=0`) | Best-in-class: `GOOS/GOARCH` covers linux/arm64, linux/amd64, darwin/* with zero deps | Excellent — built for exactly this: CLI + daemon + polling; goroutines, `context` cancellation, signal handling | `os/exec` (tmux/git), `net/http` (vLLM), `encoding/json` (state) — replaces jq+curl entirely | Google + CNCF; Docker/K8s/Terraform/gRPC; Go 1 compatibility promise since 2012 | **Low** — one language spec, modest stdlib, `gofmt`/`vet`/`staticcheck`, huge corpus |
| **Rust** | Strongest — ownership, enums/`Result`, no GC | Yes (musl target) | Yes, but per-target toolchain friction | Good — std threads or tokio; more ceremony for a poll loop | `reqwest`/`serde`/`clap` (third-party, excellent) | Strongest long-term momentum | **Medium–high** — borrow checker, async complexity, slower iteration on script-shaped code |
| Zig | Static | Yes | Excellent cross-compiler | Good | Maturing std | **Pre-1.0** — breaking changes, tooling churn | Medium + churn risk |
| Nim | Static, typed generics | Yes (via C) | Yes | Good | Good | Smaller ecosystem, slower LTS cadence | Medium |
| Crystal | Inferred static | Yes (LLVM) | Linux/macOS solid; Windows weak | Fibers; Ruby-flavored | Good | Smaller community | Medium |
| JVM/.NET AOT (GraalVM, NativeAOT, Kotlin/Native) | Strong | AOT possible but heavy | Heavier, less predictable | Good | Excellent | Enterprise LTS | High — runtime weight fights the standalone-distribution goal |

## 4. Recommendation: **Go** (runner-up: Rust)

Why Go wins for *this* framework:

- **It is the language of this exact workload shape.** Docker, Kubernetes,
  Terraform, gRPC, Prometheus — devops tooling: CLIs plus long-running
  daemons that shell out, poll HTTP, keep JSON state and manage processes.
  The patterns this watcher needs (poll loop, per-item state machine,
  graceful shutdown, single-instance lock) are idiomatic Go with stdlib
  only.
- **Stdlib covers the entire external footprint.** `os/exec` replaces the
  tmux/git/systemctl calls, `net/http` replaces curl (vLLM `/metrics`,
  model list), `encoding/json` replaces jq (typed state structs — a real
  typesafety win over today's jq pipelines), `syscall`/`x/sys` covers
  `flock`. Nothing else needs installing on a target host: **one static
  binary, zero runtime dependencies** — which directly serves the
  standalone-distribution plan (porting to another machine becomes
  "copy one file + run the installer").
- **Cross-compilation is the cross-platform answer at the language
  layer.** One toolchain on the Spark builds `linux/arm64`, `linux/amd64`
  and `darwin/arm64` binaries with env vars alone; build tags give a clean
  place for platform adapters (systemd vs launchd) later.
- **Long term support is the strongest of the lightweight options:**
  Google + CNCF stewardship, a formal compatibility promise, and the
  largest installed base of any compiled language in operations tooling.
- **Easiest maintenance — for humans and for agent sessions.** Go has one
  small language spec and a modest stdlib; `gofmt` makes formatting a
  non-topic; `go test` is built in, so the 1 884-line behavior suite
  ports naturally to table-driven tests. Both this repo's agent workers
  and any future maintainer find Go fluent — a maintenance property that
  matters as much as the spec itself.
- **Honest costs, accepted:** a garbage collector (irrelevant at a 20 s
  poll loop); no sum types, so state machines need tagged structs plus
  discipline (lint-viable); deliberately verbose error handling. None of
  these bite at this scale.

Why not Rust despite the strongest typesafety: for a ~3.6k-line tool the
extra guarantees (no GC, impossible-states-unrepresentable) are real but
the maintenance cost is not — borrow-checker friction and async ceremony
slow exactly the kind of small, script-shaped iteration this framework
lives on, and agent-session maintainability is lower. **Choose Rust only
if the operator weights maximum type safety above iteration speed.**

Rejected for now: Zig (pre-1.0 churn contradicts "long term support"),
Nim/Crystal (ecosystem and LTS story), JVM/.NET AOT (runtime weight
contradicts the standalone-distribution goal), Swift (platform-bound).

## 5. The honest limit: language choice does not deliver cross-platform alone

The platform coupling is **architectural, not linguistic**: tmux has no
Windows equivalent and systemd is Linux-only (macOS wants launchd). A Go
rewrite keeps those primitives — correctly, since a human must be able to
attach to the session (PLAN-standalone-distribution §1). What the language
*does* enable is the adapter structure: `SessionHost` and `Scheduler`
interfaces with per-platform implementations selected by build tags
(tmux/systemd on Linux, tmux/launchd on macOS). Windows stays out of scope
until the operator decides on a session-hosting strategy (e.g. ConPTY) —
that is a design decision bigger than the language choice and should be
its own task if wanted.

## 6. Migration sketch (phased, wire-compatible)

Hard constraint throughout: same CLI surface (`agenty watch …`), same
marker files (`.agenty-session`, `.agenty-done`, `HANDOFF.md` semantics),
same state JSON schema, same `WATCH_*` config and prompt files, same
session naming — so the copy-mode deploy boundary keeps working and
rollback is "redeploy the old `watch.sh`".

- **Phase 0 — decision + spike.** Operator signs off Go; install the
  official arm64 toolchain (tarball, no distro package needed). Spike:
  port `agenty watch --status` (read-only decision simulation —
  `tests/watcher.sh` already encodes its contract as golden scenarios).
- **Phase 1 — watcher daemon.** Port `watch.sh`'s state machines to Go
  (~2–3k lines equivalent). Port the decision logic against
  `tests/watcher.sh` golden files; re-derive every intentional bash
  quirk (`set -u` survival, `flock`, pane-tree detection because
  `pane_current_command` is unreliable — DESIGN.md §2) as an explicit,
  tested Go decision rather than transliterating it. systemd unit and
  deploy path unchanged in shape.
- **Phase 2 — wrapper CLI.** `bin/agenty` → Go: model select over HTTP,
  session spawn, markers, `watch` dispatch (~600–800 lines).
- **Phase 3 — installer + tests.** Keep `install.sh` in bash initially
  (it is glue over XDG paths); optionally grow an `agenty install`
  subcommand. Port behavior tests to `go test`; keep the hermetic
  bash checks for install/uninstall semantics.

Risk register: tmux `capture-pane` scraping is the most brittle surface to
port (it encodes real tmux behavior, not logic); the maintenance watcher
(LOCA-4, awaiting activation) should not be mid-rewrite when Phase 1
lands — sequence them, do not interleave two daemon rewrites.

## 7. Open questions for the operator

1. **Windows in scope?** If yes, a session-hosting decision beyond tmux
   is required first (separate design task).
2. **macOS in scope?** Assumed second-class via a launchd adapter —
   confirm.
3. **Timing vs LOCA-4** (maintenance-watcher implementation) — recommend
   the language migration starts only after that daemon is stable, or is
   scoped to not touch it.
4. **Distribution unit** — confirm the standalone-distribution plan wants
   a single static binary as the artifact; Go delivers exactly that.

## 8. Bottom line

**Migrate to Go.** It covers the framework's entire workload with stdlib,
cross-compiles to dependency-free static binaries for the platforms that
matter, carries the strongest lightweight-language support story, and is
the cheapest to maintain — by humans and by the agent sessions that do
most of the editing here. Rust remains the right choice only if maximum
type safety outweighs iteration speed; the cross-platform goal is bounded
by the tmux/systemd architecture regardless of language, and the plan
above keeps the migration wire-compatible and reversible at every step.