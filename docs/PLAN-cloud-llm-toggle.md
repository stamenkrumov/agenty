# Plan — Instance source: local endpoint or the agent's own subscription (LOCA-105)

**Status:** planned 2026-12-16; implementation lands through the outcome
tasks it breaks into — LOCA-106 … LOCA-112, verification LOCA-113 (see §8).
**Author:** worker session, 2026-12-16.
**Grounds:** LOCA-105 story text ("allow the users of the framework to use also
their subscription based models using an opt-in toggle on the initial install
and later in the settings on all uis … the option better be at the configuration
stage where the llm endpoint is configured"); the endpoint registry of LOCA-60/72
(`docs/LLM-ENDPOINTS.md`, `docs/PLAN-llm-api.md`); the agent-adapter precedent of
LOCA-59/65; a code survey of the engine seams, recorded below.

## 1. Problem

The framework has exactly one way to answer "where does a session's model come
from": a registered LLM API endpoint. The endpoint registry
(`~/.config/agenty/endpoints.json`) resolves one — the `AGENTY_VLLM_URL` escape
hatch, the selected pin, the first reachable candidate — and the wrapper maps
that endpoint's URL, key and model pin into the agent through the adapter's
env-roles (`wrapper.go:560-735`). Every engine-facing surface is shaped by it:
the wrapper fetches and validates the served-model list, the watcher probes
`/v1/models` and `/metrics` for the capacity gate, and the status screens name
the resolved endpoint.

That covers the **local instance**: an LLM API the operator configured. It does
not cover the other way a harness can reach a model — the agent CLI's **own
subscription**: a Claude Code (or future agent) logged in with the user's
subscription, carrying its own login, its own model and its own quota. On this
machine the harness can do that today, but the framework has no word for it:
spawn always injects an endpoint, so a subscription-backed session is either
impossible (the injection wins) or an accident of environment order. There is
no toggle, no setting, no honest status for it — and nothing that says the two
arrangements are equivalent settings for the same user feature.

## 2. Concept — instance source, one question with two equivalent answers

The story asks for the choice **at the configuration stage where the LLM
endpoint is configured**, so the equivalence is visible where the decision is
made. The feature is therefore one named setting — the **instance source** —
with two values:

| value | user-facing name | what it means |
|---|---|---|
| `endpoint` (default) | **Local instance — configured endpoint** | the sessions talk to an LLM API the operator registered: local vLLM, an OpenAI-compatible gateway, an API behind a key. The framework injects the endpoint at spawn and probes it for engine health. Today's behavior, byte for byte. |
| `harness` | **Cloud instance — agent subscription** | the sessions use the agent CLI's own subscription: its own login, its own model, its own quota. The framework injects no endpoint and probes no engine; the subscription stays entirely the agent's. Opt-in. |

One key, one file, one resolve call: the mode lives in `endpoints.json` next to
the catalog, because it answers the same question the registry answers — where
does the session's model come from — and because one engine-config file keeps
one writer path, one drift guard and one parity contract. The catalog, its pin
and the candidate order are **never touched by a switch**: under `harness` they
wait, untouched, and resume the moment the source flips back.

## 3. The seam — schema, resolution, write path

**Schema.** One new top-level key in `endpoints.json`: `"instance"`, either
`"endpoint"` or `"harness"`. The shipped template (`config/endpoints.json`,
seeded only when missing) gains it explicitly as `"endpoint"`; a machine that
never touches the feature has no key, and **a missing key means `endpoint`** —
today's behavior exactly (the parity contract, §6). The strict-parser rules
carry over unchanged: an unknown top-level key, a non-string or an unknown
value is a config error naming the file. The entry-level schema is untouched.

**Resolution.** `endpointsResolve` grows one step, between the escape hatch and
the catalog (design frame 37):

```
0. AGENTY_VLLM_URL (with AGENTY_MODEL riding along) still wins FIRST —
   the escape hatch is above the mode, as it is above everything.
1. instance == "harness"  → the subscription outcome: no endpoint, no probe,
   no model pin; the reason says the agent's own login serves the sessions.
2. instance == "endpoint" (the default) → today's algorithm untouched:
   selected pin → first reachable candidate → refusal naming every candidate.
```

The outcome carries the instance so every surface can say which world it is in;
under `harness` the refusal path is unreachable — there is no catalog resolve to
fail — and the launch surface never dies on "no endpoint", because none is asked
for.

**Write path.** One shared writer, `endpointsSetInstance(confDir, value)`,
mirroring `endpointsPinSelection`: it validates the value, read-modify-writes
the file preserving every other key, and keeps the file-missing rule (a refusal
naming the path — the wizard remains the one surface allowed to create the
file). The CLI, the wizard and the panel all write through it, so no surface can
write a mode another surface would disagree with.

## 4. Per-surface behavior

**Wrapper spawn (`wrapper.go`).** Under `harness`: the adapter's env-roles for
the endpoint stay unset — no `ANTHROPIC_BASE_URL`, no `ANTHROPIC_API_KEY`, no
model vars exported by the framework (the agent's own environment and login
win, untouched); the served-model fetch, validation and pin are skipped (there
is nothing to list — the subscription decides its own model); the model-derived
context caps lose their clamp (no `max_model_len` to clamp against) while the
static cap defaults still apply; the startup banner names the instance
("cloud instance — the agent's own subscription") beside the agent banner;
`--list-models` refuses honestly ("the agent's subscription serves the
sessions — there is no endpoint to list"). The adapter's static launch-env and
its unset-list still apply — those sanitize the harness's health, not its
endpoint. Under `endpoint`: unchanged, byte for byte.

**Watcher (observation).** `resolveEngineProbe` returns a harness contract: no
probe path, no metrics, an id-less honest state. The capacity gate takes its
existing logged-skip path (the metrics-less flavors already degrade this way);
the engine-reachability spawn gate (`watchers.go:627`, `decide.go:856` — "no
free slot (endpoint unreachable)") **does not apply** under `harness`, logged
as such: there is no engine to reach, and blocking spawns on a probe that can
never succeed would be a fake gate. Session observation — tmux scraping, idle
markers, rotation — is harness-shaped, not endpoint-shaped, and is unchanged.
Status and decision lines name the instance instead of an endpoint. The
watcher resolves once at startup, as today: a mode switch lands on the next
watcher restart.

**CLI (`endpoints_cli.go`).** One new verb in the existing family:
`agenty endpoints instance` prints the current instance, the reason and the
registry's idle state; `agenty endpoints instance endpoint|harness` switches
through the shared writer (an unknown value is a refusal naming the accepted
ones). `agenty endpoints current` gains the instance line. The catalog verbs
(`list`, `add`, `select`, `check`) are unchanged and keep working under either
instance — selecting an endpoint under `harness` pins it for its turn.

**Wizard (`setup_endpoints.go`, GUI twin `setup_gui.go`).** The engine step —
the configuration stage the story names — opens with the instance-source
choice: two equivalent option cards (design frame 33), endpoint marked
"default", subscription marked opt-in, each carrying what it means in one
plain-language paragraph. Picking **subscription** explains the consequences
(no endpoint injected, no engine probe, login and quota stay the agent's),
then writes the mode through the shared writer and finishes the step — the
catalog section renders idle beneath, dimmed, with the note that it resumes on
switch-back. Picking **endpoint** is today's catalog flow, unchanged. The
`--yes` face validates live and refuses rather than writes a guess; the wizard
stays the one surface allowed to create `endpoints.json`. The GUI wizard twin
(setup_gui.go's field family, rendered by the Web UI's wizard face) carries the
same two-card choice.

**Panel and Web UI.** The Endpoints screen (design frame 34) gains an
instance-source banner at the top: a two-option switch over the same writer,
the active mode named in one line, and the catalog beneath dimmed with its idle
badge. The Web UI's settings Engine card (design frame 35) gains an
Instance-source row (the same switch), an Endpoint row that reads idle under
`harness`, and a State row that says "cloud — no local engine to probe" instead
of a liveness probe. The API exposes the mode on `GET /api/endpoints` and takes
it on a new `POST /api/endpoints/instance` through the shared writer — the same
refusals as the CLI's. The Web UI wizard face renders the wizard's two-card
choice (frame 33's idiom).

## 5. Honesty and security rules

- **Nothing of the subscription is stored or copied.** The framework never
  reads the agent's credential store, never migrates a login, never writes a
  token anywhere. The mode is the user's statement that a subscription exists;
  proving it is the harness's own business.
- **No faked facts under `harness`.** No probe result, no metrics, no served
  model list, no capacity number — the status screens name the instance and
  say plainly what there is nothing to measure. The watcher's skips are
  logged skips, never invented zeros (the LOCA-74 precedent).
- **The switch never rewrites the catalog.** Pin, candidates and endpoint
  definitions survive a mode change untouched; switching back is lossless.
- **The override stays above everything.** `AGENTY_VLLM_URL` wins over the
  mode exactly as it wins over the catalog — the escape hatch is the documented
  way out of any config state.
- **The refusal stays honest.** Under `endpoint` nothing changes: a refusal
  still names every candidate and why; under `harness` there is simply no
  refusal, because no resolve is attempted.

## 6. Parity contract

A machine with no `instance` key resolves exactly as today; the unseeded
machine (no `endpoints.json` at all) is untouched; both parity harnesses run
without the key and must pass unmodified. The shipped template gains the key
explicitly (`"instance": "endpoint"`), seeded only when missing, so a fresh
install states its default instead of implying one. The smoke suite gains
checks per outcome task (TDD: red first), and the doc-drift guard
(`TestAgentsEndpointsDocFields`) extends to the new key so guide and schema
cannot drift apart silently.

## 7. Design reference

Doop canvas **"agenty — settings panel"** (`MgQy45lKWS`), frames of this story:

- **33 · Instance source — wizard engine step** — the config-stage choice: two
  equivalent option cards, subscription selected, catalog idle beneath.
- **34 · Instance source — Endpoints screen** — the panel's banner, switch,
  idle catalog and the honest "what changes / what stays" pair.
- **35 · Instance source — Web UI engine card** — the live settings face: the
  switch row, the idle Endpoint row, the honest State badge.
- **36 · Instance source — CLI** — `agenty endpoints instance` and its output.
- **37 · Instance source — resolution flow** — the resolve algorithm with the
  mode step between the escape hatch and the catalog.

## 8. Outcome breakdown (dependency order)

Each item became one paca task in the active sprint's (Web UI) Todo lane,
created in this order on 2026-12-16 as **LOCA-106 … LOCA-113** — task numbers
ascend with pull order; each carries its dependency line and the acceptance
criteria below.

1. **LOCA-106 · Registry schema + resolution — the `instance` key.** §3: schema, strict
   validation, the resolve step, `endpointsSetInstance`, template, drift-guard
   extension, unit tests. *AC:* unknown value/non-string is a config error
   naming the file; missing key = `endpoint`; `harness` outcome short-circuits
   the catalog and is unreachable-by-refusal; override still wins; the write
   path preserves every other key and refuses a missing file by name.
   *Deps:* none.
2. **LOCA-107 · Wrapper spawn under `harness`.** §4 wrapper: no endpoint/model injection,
   no model-list fetch or validation, caps degrade to static defaults, banner
   names the instance, `--list-models` refuses honestly. *AC:* under `harness`
   the spawned agent environment carries none of the adapter's endpoint env
   vars from the framework; under `endpoint` (and unseeded) the invocation is
   byte-identical to today — the parity harnesses pass unmodified.
   *Deps:* 1.
3. **LOCA-108 · Watcher observation under `harness`.** §4 watcher: harness engine
   contract, logged capacity-gate skip, engine-reachability gate does not
   apply, status/decision lines name the instance. *AC:* a seeded `harness`
   config spawns and observes sessions with no engine probe and no spawn
   blocking; the warn-once fallback for a broken registry is unchanged;
   watcher-suite scenarios cover the mode. *Deps:* 1.
4. **LOCA-109 · CLI — `agenty endpoints instance`.** §4 CLI: show/set verb, `current`
   line, help text, smoke checks. *AC:* show prints instance + reason + idle
   registry; set validates and writes through the shared writer; unknown value
   refuses naming the accepted ones; an add/select under `harness` still works.
   *Deps:* 1.
5. **LOCA-110 · Wizard — the instance-source choice at the engine step.** §4 wizard:
   two-card choice (terminal + GUI twin), subscription path writes the mode
   and finishes the step, endpoint path unchanged, `--yes` validates live.
   *AC:* the choice is the step's first question; picking subscription writes
   `instance: harness` and records the step; picking endpoint runs today's
   catalog flow; a resume re-asks nothing already answered. *Deps:* 1, 4.
6. **LOCA-111 · Panel + Web UI — the mode surface.** §4 panel/Web UI: Endpoints-screen
   banner + switch + idle catalog (frame 34), Engine-card rows (frame 35),
   `GET /api/endpoints` carries the mode, `POST /api/endpoints/instance`
   through the shared writer. *AC:* switching on either face writes through the
   shared path and re-renders from the server's answer; the refusals match the
   CLI's; the screens never show a probe fact under `harness`.
   *Deps:* 1, 4.
7. **LOCA-112 · Docs — the feature in every related place.** §5/§7 wording lands:
   `docs/LLM-ENDPOINTS.md` gains the instance-source section, the schema table
   row and the honesty rules; README mentions the toggle and where it lives;
   wizard/panel/CLI help strings match the guide; the drift guard covers the
   new key. *AC:* the guide matches the shipped schema field for field (drift
   guard green); every surface's foot/help text says the same thing about the
   mode. *Deps:* 1–6.
8. **LOCA-113 · Final verification — the story's own gate.** Created last, highest task
   number. *Lifecycle rule:* at its first verification run, if any outcome task
   (1–7) is still open, it posts the outstanding list once on itself and moves
   to **Blocked**; it is re-run once the outcomes land and may then reach Done.
   It is never marked Done while outcome tasks remain open. *Deps:* 1–7.

## Why this shape

The registry already proved the pattern this story reuses: a named catalog,
one resolve call, one writer path, honest refusals, and a parity contract that
keeps an untouched machine byte-identical. The instance source is the same
pattern one level up — the question "which engine?" gains the answer "the
agent's own" — so the operator gets an opt-in that is visible at install,
switchable from every face, and never a lie about what the framework can see.