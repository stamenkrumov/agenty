# LLM endpoints — the registry the framework resolves against

The framework used to talk to exactly one LLM engine, welded in as a single
URL. It now talks to a **registry**: every LLM API endpoint you may use
lives in `~/.config/agenty/endpoints.json`, and every surface that needs an
engine — the wrapper's spawn, the watcher's probes, the CLI, the setup wizard
and the settings panel — asks the same one resolution call "which endpoint?"
and gets the same answer. This guide is the operator's face of the feature:
what the file holds, what a flavor is, how to add, select and switch
endpoints, and the honesty rules that decide what the framework will and
will not claim about an endpoint.

Set `AGENTY_CONFIG_DIR` to move the whole config directory (the registry
follows it, like every other config file).

## The registry file

`~/.config/agenty/endpoints.json` is seeded by `install.sh` **only when
missing** (the never-overwrite convention) from the repo template
`config/endpoints.json`, which carries exactly one endpoint — `local-vllm`
at `http://localhost:8000`, selected. A machine that never touches the
feature behaves exactly as it did before: same engine, same defaults.

Top-level keys (an unknown key is a config error naming the file — a typo
can never pass unnoticed):

| key | what it is |
|---|---|
| `$schema-note` | optional free-text note about the file (the shipped template uses it to say what the file means) |
| `instance` | the instance source — `"endpoint"` (the default: the registry below serves the sessions) or `"harness"` (the agent CLI's own subscription serves them — no endpoint injected, no engine probed; the catalog waits untouched). A missing key means `endpoint` |
| `candidates` | the ordered candidate list — priority order; the first reachable member wins when the pin falls through |
| `selected` | the pin — the endpoint resolution prefers when it is present, key-set and reachable |
| `endpoints` | the catalog: an object of endpoint definitions keyed by id |

Every endpoint definition carries exactly these five fields — all required,
all strings:

| field | what it is |
|---|---|
| `name` | the display name (shown in the banner, the catalog and the panel; never empty) |
| `flavor` | the probe-and-mapping profile — one of the shipped flavors below; an unknown flavor is refused |
| `base_url` | an absolute `http://` or `https://` URL — everything is probed against it |
| `api_key_env` | the **name** of the environment variable holding the API key — `""` when the endpoint needs no key; never a key value (see below) |
| `model` | `""` = auto-detect (the wrapper lists the served models and defaults to the largest), or a pinned model id |

## Flavors — what each endpoint type can be probed for

A flavor is a named probe-and-mapping profile, defined in one place
(`endpointFlavorProfiles`); the code branches on the profile's fields, never
on a flavor-name string at a call site. Adding a flavor is adding a profile.
The three shipped flavors:

| flavor | reachability probe | metrics | notes |
|---|---|---|---|
| `vllm` | `GET /v1/models` (2xx = reachable) | `/metrics` — the only flavor with a capacity gate | today's default; the local vLLM server |
| `openai` | `GET /v1/models` (2xx = reachable) | none — an honest skip | OpenAI-compatible gateways, llama.cpp, Ollama, LM Studio |
| `anthropic` | TCP connect of the host (no HTTP probe) | none — an honest skip | the Anthropic-native API |

Why `anthropic` shows **unprobed** instead of a probe result: there is no
unauthenticated models endpoint to call, so the only honest reachability fact
is a connect check — and the UI says *unprobed* rather than inventing a probe
or faking a result. The same honesty applies to metrics: a flavor without a
metrics path degrades with a **logged skip** (the watcher's capacity gate
falls back to the configured cap; the status screen reports that metrics are
unavailable) — never a fabricated `busy=0`.

## The key contract

`api_key_env` names an environment variable; **the key itself never lives in
the file** — the same contract as the MCP allowlists, where the repo tracks
templates with placeholders and never credentials. The value is read from the
environment at resolve time and handed to the agent through the adapter's
endpoint mapping; nothing is written back, and the registry refuses any value
in `api_key_env` that is not a valid env var name or looks like a credential
(`sk-…`, `paca_…`, a private key block) — a credential-shaped value is a
validation error, not a stored secret.

The key gate runs **before** the probe: an endpoint whose named env var is
unset is reported `missing` (by name) and is never probed, never selected.

## Resolution — one algorithm, every surface

```
1. the env override wins FIRST — AGENTY_VLLM_URL (see below); the registry
   is not even read
2. else the instance source decides — `instance: harness` → the agent CLI's
   own subscription serves the sessions: no endpoint, no probe, no model
   pin, and no refusal (there is no catalog resolve to fail);
   `instance: endpoint` (the default — a missing key means `endpoint`) →
   the algorithm below, untouched
3. else the selected pin, if present, key-set and reachable → it wins
4. else the first reachable candidate wins — the reason states why the pin
   fell through, so you see the whole story
5. else → a refusal naming EVERY candidate and why (unreachable / missing
   key env / unknown id) — never silence, never a guess
```

The honesty rules around the edges: an unknown id in `selected` is a hard
config error (the pin names nothing the registry knows) — under
`instance: endpoint`; under `instance: harness` the catalog waits untouched,
so the pin is not consulted at all and a stale pin cannot block a
subscription session (the hard error returns with the mode when it flips
back); an unknown id in `candidates` is reported and skipped, never fatal; a
missing `endpoints.json` is a refusal naming the path (the installer seeds
it) — never a silent default. A launch surface (the wrapper's spawn) dies on a
refusal, naming every candidate; an observation surface (the watcher) warns
once and falls back to its default.

Who reads when: the wrapper resolves on **every spawn**; the CLI, panel and
wizard read **on demand**; the watcher resolves **once at startup** — a
registry edit reaches it on the next watcher restart, not mid-pass.

## The override chain — the escape hatch that always wins

`AGENTY_VLLM_URL` short-circuits everything: it wins before any file is read,
works on a machine with no `endpoints.json` at all, and a broken registry can
never block it. `AGENTY_MODEL` rides along when set (the model to use at that
URL). Under the override the startup banner stays silent — the registry did
not drive the resolution — and the watcher keeps its vLLM-shaped probe at the
override URL, byte-identical to the pre-registry world. Use it for a one-off
engine, a CI box, or to get out from under a bad registry.

## Adding, selecting and switching endpoints

The everyday path is the CLI — `agenty endpoints`:

```
agenty endpoints list                # the catalog: id, name, flavor, base URL,
                                     # reachability, the selected mark, the model pin
agenty endpoints add <id> --url <URL> --flavor <f> \
    [--name N] [--key-env VAR] [--model ID]
                                     # validates the shape, probes the endpoint
                                     # LIVE (reporting the served model count),
                                     # then adds it — the key is stored as the
                                     # env var NAME only; an add never selects
agenty endpoints select <id>         # pin the selection — validates the id and
                                     # its usability first; refuses unknown and
                                     # unreachable ids; a missing file is a
                                     # refusal naming the path, never a create
agenty endpoints current              # the resolved endpoint, the resolution
                                     # reason, the key source and the model pin
agenty endpoints check [--probe]     # reachability per endpoint; --probe adds
                                     # the served model count and the metrics
                                     # fact per flavor
```

**Switching** is `select` (or its wizard/panel twins): the pin moves, the
candidate order keeps its meaning, and every surface picks the new answer up
by its own read cadence above.

The **setup wizard** (`agenty setup`) engine step is the registry's face in
the guided flow: it lists the catalog with live reach states, lets you pick
one or add a new endpoint (name, flavor, base URL, the env var holding the
key, optional model pin) with live validation, and pins through the same
write path the CLI uses. It is the ONE surface allowed to create
`endpoints.json` — writing the file is its job; the CLI and the panel keep
the refusal-naming-the-path rule.

The **settings panel** carries an Endpoints screen over the same resolve and
write path: catalog rows with flavor badge, base URL, reachability badge
(the honest *unprobed* for dial-only flavors), the selected mark, an add
action validated live before it saves, and the fallback explanation in plain
language. Its foot says what the CLI foot says: `agenty endpoints select
<id>` does exactly the same.

## What the resolved endpoint drives

- **Wrapper spawn** — the resolved endpoint's URL, key (from the env var it
  names) and model pin are handed to the agent through the adapter's
  endpoint mapping; the wrapper never names an agent's variables itself. The
  startup banner names the active endpoint (id + name + flavor) beside the
  agent banner — but ONLY when the seeded registry drove the resolution.
- **Watcher** — one resolve call at startup derives the engine contract: the
  probe path, the metrics path (or none), and whether the probe response is
  the served model list. Status and decision lines name the endpoint id;
  a flavor without metrics degrades with the logged skip described above.

## The honesty rules, in one place

- A key is named as an environment variable, never stored in the file.
- A flavor without metrics degrades with a logged skip — never a fake load.
- A dial-only flavor (`anthropic`) is *unprobed* — never a faked probe.
- A refusal names every candidate and why; nothing is ever silent, guessed
  or invented.
- A broken or missing registry is an error naming the offending file — the
  override chain is the documented way out.

The guide matches the shipped schema field for field; a drift guard
(`TestAgentsEndpointsDocFields`) fails the build when either side moves
without the other — the same rule the agent-plugin guide carries.