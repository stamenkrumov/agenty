# Plan — Configurable LLM API endpoints (LOCA-60)

**Status:** plan for operator review; implementation lands through the outcome
tasks it breaks into (see §9). **Author:** worker session, 2026-12-14.
**Grounds:** LOCA-60 story text ("add any supported llm api of their choice …
in the settings of all kinds … for the underlying agents to use"); the
LOCA-59 agent-adapter precedent (ordered candidates + selected pin + honest
refusal — `docs/PLAN-plugin-agents.md` §4); the LOCA-39..43 tool-adapter
precedent; a code survey of the engine-config seams, recorded below.

## 1. Problem

The framework talks to exactly one LLM endpoint, and that fact is welded into
every layer — the same shape of problem LOCA-59 solved for the *agent*:

- **One URL, one env var.** The engine is `AGENTY_VLLM_URL` (default
  `http://localhost:8000`), read at `wrapper.go:334`, `main.go:649` (watcher)
  and `bin/agenty:93`. There is no persistent store: the wizard's engine step
  (`setup.go:327-478`) validates a URL and then only *prints* an `export`
  hint — the answer dies with the wizard run unless the user hand-edits
  `~/.bashrc`.
- **vLLM-shaped probing.** The watcher reads `/metrics` (`decide.go:136-140`,
  `probe.go:370-394`) and even `pgrep`s a `vllm serve` process for
  `--max-num-seqs`; a non-vLLM endpoint (a remote OpenAI-compatible gateway,
  an Anthropic-native API) has no `/metrics`, so today's capacity gate and
  status screen simply do not work against it.
- **Agent env mapping inline.** `wrapper.go:463-468` hardcodes the
  `ANTHROPIC_BASE_URL` / `ANTHROPIC_API_KEY` / `ANTHROPIC_MODEL*` block —
  claude-shaped facts welded to one URL. (LOCA-65 moves these behind the
  agent adapter; this story feeds them from a resolved endpoint.)
- **No user surface.** Nothing in the CLI, wizard or panel lets a user *add*
  an endpoint, *pick* one, or *see which* is active; the panel's engine stats
  (`panel_status.go:95-127`) name no endpoint at all.

A user with two endpoints — local vLLM and a remote OpenAI-compatible
gateway — has no supported way to switch between them persistently, and no
way at all to point the agents at the second one.

## 2. Concept — an endpoint registry behind the same pattern as agents

LOCA-59 established the resolution pattern this story reuses verbatim: a
**named catalog**, an **ordered candidate list** resolved to the first
**available** member, and a **refusal with a clear error** when nothing
resolves. An *endpoint* is the same shape, except the member describes **where
an LLM API lives and how to talk to it**, not how to run an agent CLI.

- **`~/.config/agenty/endpoints.json`** — seeded by `install.sh` only when
  missing (the never-overwrite convention), template shipped as
  `config/endpoints.json`. Unlike agents.json (whose members live in
  `agents/<id>/` directories), endpoint members have no directory — their
  definitions live in the file itself:

```json
{
  "$schema-note": "selected pins the active endpoint; candidates = priority order; first reachable wins",
  "candidates": ["local-vllm"],
  "selected": "local-vllm",
  "endpoints": {
    "local-vllm": {
      "name": "Local vLLM",
      "flavor": "vllm",
      "base_url": "http://localhost:8000",
      "api_key_env": "",
      "model": ""
    }
  }
}
```

- **Flavor** — a named probe-and-mapping profile, not a free-text label.
  Shipped flavors:

| flavor | reachability probe | metrics | notes |
|---|---|---|---|
| `vllm` | `GET /v1/models` | `/metrics` (busy, kv) | today's default; the only flavor with a metrics gate |
| `openai` | `GET /v1/models` | none — honest skip | OpenAI-compatible gateways, llama.cpp, Ollama, LM Studio |
| `anthropic` | TCP/TLS connect (no unauthenticated models endpoint) | none — honest skip | Anthropic-native API; reachability is shown as *unprobed*, never faked |

  Adding a flavor is adding a profile (probe path + what it may read); the
  set is extensible, the code branches on the profile, never on a flavor-name
  string sprinkled through call sites (the LOCA-67 capability rule).

- **Keys never live in the file.** `api_key_env` names an environment
  variable that holds the key (the mcp-keep precedent: the repo tracks
  templates with `<REPLACE_ME>` placeholders, never credentials). The smoke
  suite's secrets-hygiene check guards the template; the registry refuses to
  serialize a key-shaped value it did not read from an env reference.
- **Resolution** — at every resolve point (wrapper spawn, watcher, CLI,
  panel, wizard), the same algorithm as agents.json:

```
explicit env override (AGENTY_VLLM_URL / AGENTY_MODEL) wins — backward compat
  and the parity harnesses' contract; documented as the escape hatch
else selected endpoint, if present and reachable → use it
else first reachable candidate
→ none reachable: refusal with a clear error naming each candidate and why
  (unreachable / missing key env / unknown id) — never silence, never a guess
```

- **Model pin.** An endpoint's `model` may be empty (wrapper keeps today's
  behavior: list `/v1/models`, default to the largest `max_model_len`,
  validate `AGENTY_MODEL` against the list) or pin a specific model id.

## 3. Consumers — every surface, one resolve call

| surface | today | after |
|---|---|---|
| wrapper spawn | inline `ANTHROPIC_*` block from `AGENTY_VLLM_URL` (`wrapper.go:463-468`) | resolved endpoint → values handed to the **agent adapter's** endpoint mapping (LOCA-64/65 own the env-var names; the wrapper never names an agent's vars itself) |
| model select / `--list-models` | `/v1/models` on the env URL | `/v1/models` on the resolved endpoint (flavor probe) |
| watcher engine probe | `/metrics` + `pgrep vllm serve`, vLLM-only | flavor profile: `/v1/models` reachability always; `/metrics`-derived busy/kv for `vllm` only; other flavors **degrade honestly** — capacity gate falls back to the configured cap with a logged skip, status shows *metrics unavailable* (the existing `decide.go:189` "kv unreadable" fallback is the precedent) |
| startup banner | none | wrapper prints the active endpoint (id + name + flavor) beside the agent banner (LOCA-68) |
| setup wizard | engine step asks URL+model, prints export hints | engine step becomes **endpoint-aware**: list candidates with reachability, pick, or add a new endpoint (name, flavor, base URL, key env, model) with live `/v1/models` validation; the step's `name` key stays `engine` (display label may change; the catalog pin updates in the same commit if it pins labels) |
| settings panel | engine stats named by no endpoint | new **Endpoints** screen (nav item, new glyph on NavItem) + engine stats on the status screen name the resolved endpoint id |
| CLI | none | `agenty endpoints list / add / select <id> / current / check [--probe]` — the LOCA-68 agents-CLI shape, sharing one resolve call |

Reviewer rule (inherited from LOCA-59 §6): a diff that hardcodes a provider
name or an agent's env-var names outside an adapter/profile fails review.

## 4. User journey

```
agenty endpoints list                  # catalog: id, name, flavor, base url, reachability, selected, model pin
agenty endpoints add <id> --url ... --flavor ... [--key-env VAR] [--model ID] [--name "..."]
agenty endpoints select <id>            # pin selection; validates reachability; refuses unknown id
agenty endpoints current                # resolved endpoint + the resolution reason (override / selected / fallback / refusal)
agenty endpoints check [--probe]       # reachability report per candidate (probe = live /v1/models or flavor probe)
```

The wizard and panel write the same `endpoints.json` the CLI does — one
format, one resolve call, no surface that can disagree with another
(the LOCA-68 rule).

## 5. Design reference (doop)

Canvas **"agenty — settings panel"** (`MgQy45lKWS`), new frames built from
the existing token and component system (dark ground `#100f0d`, brass amber
`#e8a33d`, IBM Plex Mono / Geist):

- **20 · Endpoints — catalog & selection** — panel screen: endpoint rows with
  flavor badge, base URL, reachability badge, the selected mark, an Add
  action, and the fallback explanation (resolution order in plain language).
- **21 · Setup wizard — engine step (endpoint-aware)** — the wizard step with
  a candidate picker and an add-endpoint form.
- **22 · Endpoints — CLI** — `agenty endpoints list/add/select/current/check`
  terminal mock.
- **23 · Endpoint resolution flow** — the §2 algorithm (override → selected →
  first reachable → refusal) as a flow diagram, beside LOCA-59's frame 19.

NavItem gains an `endpoint` glyph (additive component revision, the LOCA-59
`agent`-glyph precedent). The implementation tasks treat these frames as the
reference — the same contract LOCA-39's and LOCA-59's frames carry.

## 6. Defaults and parity

The shipped template seeds exactly one endpoint — `local-vllm` at
`http://localhost:8000`, flavor `vllm`, selected — so a machine that never
touches the feature behaves **byte-identically** to today: same URL default,
same `ANTHROPIC_API_KEY=vllm` placeholder, same model auto-detection. Both
parity harnesses (`tests/go-wrapper-parity.sh`, `tests/go-status-parity.sh`)
must pass **unmodified**; they pin `AGENTY_VLLM_URL` and the `vllm` key, which
the override chain and the shipped default preserve.

## 7. Outcome breakdown (→ paca tasks, this sprint's Todo lane)

Dependency order = creation order = task-number order = pull order (equal
importance 35, so the series pulls after the LOCA-59 series, numbers 64–71 —
which is also what the dependencies require: the mapping task needs the agent
interface and the claude-code extraction that land first). Numbers below are
the intended ones; the board assigns them at creation and this table is
aligned to the real numbers before the story merges. Each task lands with its
smoke checks in the same commit (TDD).

| task | outcome | scope | depends on |
|---|---|---|---|
| LOCA-72 | **endpoint registry + endpoints.json** | the §2 schema (id, name, flavor, base_url, api_key_env, model); `config/endpoints.json` template + `install.sh` seeding (only when missing); load + validation (error names the offending file); the resolution algorithm incl. env-override chain, fallback and refusal; flavor profiles (probe + metrics facts) in one place; smoke checks (schema, resolution: selected / fallback / refusal / unknown id, secrets hygiene) | — |
| LOCA-73 | **endpoint → agent env mapping** | extend the agent interface with the endpoint-mapping capability (adapter declares which env vars the resolved endpoint fills); wrapper spawn injects the resolved endpoint **through the adapter** — the inline `ANTHROPIC_*` block at `wrapper.go:463-468` moves behind it; no agent-id branches in the path; parity harnesses pass unmodified; smoke check with a stub endpoint (key from env, model pin) | LOCA-64, LOCA-65 |
| LOCA-74 | **watcher probing on the resolved endpoint** | watcher resolves the endpoint for the engine URL (override chain intact); `/metrics` reads only for the `vllm` flavor; other flavors degrade honestly — logged skip, configured capacity cap, *metrics unavailable* in status; status/decision lines name the endpoint id; parity harnesses green | LOCA-72 |
| LOCA-75 | **endpoints CLI + startup banner** | the §4 command group (list/add/select/current/check [--probe]) sharing the registry's one resolve call; wrapper startup banner prints the active endpoint beside the agent banner; smoke checks for all five commands | LOCA-72 |
| LOCA-76 | **wizard engine step + panel Endpoints screen** | engine step becomes endpoint-aware (pick / add with live validation; step `name` key unchanged, catalog pin updated in the same commit if labels move); panel Endpoints screen per doop frames 20–21; NavItem `endpoint` glyph; smoke checks for the step and the panel endpoints | LOCA-72, LOCA-75 |
| LOCA-77 | **docs: LLM endpoint guide** | `docs/LLM-ENDPOINTS.md` — flavors, the key-env contract, adding/selecting endpoints, the override chain; the doc matches the shipped schema field for field (the LOCA-70 rule); a fixture smoke check adds an endpoint in a test HOME via the CLI and sees it resolved | LOCA-72 |
| LOCA-78 | **final verification** | end-to-end: a stub second endpoint (fake OpenAI-compatible server in the test sandbox) added, selected, and then wrapper spawn / watcher probe / wizard / panel / CLI all resolve and use it; the default machine behavior is unchanged (parity harnesses unmodified and green); the refusal path names every unreachable candidate | LOCA-72…77 |

LOCA-78 carries the story lifecycle rule (STORY-PROCEDURE §4): at its first
verification run, if any outcome task is still open, it posts the outstanding
list once on itself and moves to **Blocked**; it is re-run once the outcomes
land and may then reach Done. It is never marked Done while outcome tasks
remain open.

## 8. Risks / open questions

- **Parity is the hard proof.** The shipped default must reproduce today's
  behavior byte-for-byte; the harnesses pin the `ANTHROPIC_API_KEY=vllm`
  placeholder and the metrics-stub contract, and any drift shows up there
  first.
- **Key handling.** Keys travel only as env references; a value that looks
  like a credential written into `endpoints.json` is a validation error, not
  a stored secret (secrets hygiene is already a smoke-suite rule). The pane
  receives the key through the tmux `-e` list exactly as today — no new
  exposure surface.
- **Endpoints without metrics.** The capacity gate is vLLM-shaped today;
  for other flavors it falls back to the configured cap **with a logged
  skip** — the honesty rule from LOCA-67 applied to the engine, never a fake
  `busy=0`.
- **The `anthropic` flavor's reachability is a connect check**, not a models
  call — the UI shows *unprobed* rather than inventing a probe. Native-Anthropic
  model listing is out of scope; the agent speaks its own API.
- **Wizard step naming.** The engine step's internal `name` key stays
  `engine` so recorded wizard state and the step catalog do not churn; only
  the display label and behavior change.
- **Relation to LOCA-59.** This story consumes the agent interface (mapping
  capability) but not its catalog: endpoints and agents resolve
  independently — any agent × any endpoint is a valid pair, which is the
  story's "underlying agents" requirement.