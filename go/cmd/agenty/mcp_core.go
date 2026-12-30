package main

// LOCA-255 — the mandatory MCP core set, pinned in ONE place.
//
// The set: the framework's own server (agenty), the board (paca), the design
// tool (doop). Every agenty-managed session — interactive or watcher-spawned —
// must carry it in its effective MCP config, and the derived lean file (shared
// state, rewritten on spawn) must never drop it.
//
// How each member is guaranteed:
//   - Framework-owned members (agenty today): the definition lives HERE, and
//     mcpCoreServerAdds rides the spawn-time lean merge for every launch with
//     the MCP gate open. The entry lands only when absent — an
//     operator-registered entry of the same name always wins.
//   - Operator-owned members (paca, doop — credentials the framework cannot
//     fabricate): the source config carries them (the template ships their
//     shape), every launch type resolves the same source, and the never-drop
//     carry-over below keeps them across rewrites.
//
// A server joins by adding a member: a name to mcpCoreServerNames (the
// never-drop set + the injection order) and, when the framework owns its
// definition, either an entry to mcpCoreServerDefs (static — agenty) or a
// dynamic resolver in mcpCoreServerDef (websearch — LOCA-256: its command
// carries the deployed script path, which only resolves at runtime).
//
// The gate (mcpCoreInjectOn) replaces LOCA-194's worker-only injection: the
// LC_WORKER=1 requirement was a parity-harness shield, and the task now
// demands interactive coverage, so the shield moves to the harness fixtures —
// they carry an `agenty` entry in their source configs, which makes the Go
// side's injection a no-overwrite no-op there and keeps the frozen oracle
// path byte-identical (tests/go-wrapper-parity.sh; the write-side pin is
// TestSpawnMcpCoreParityByteIdentity). AGENTY_MCP=off stays the kill switch
// for ALL injection: the spawn's config-resolution step passes no MCP config
// at all when it is set, and the gate re-checks it here so the kill switch is
// pinned in one place (and testable) instead of living only in the caller's
// structure.

import (
	"os"
	"path/filepath"
)

// mcpCoreServerNames is the mandatory core set — the pinned ONE place. Order
// is deterministic and observable: it drives the injection order (framework-
// owned members first, in list order) and the never-drop carry-over order.
// websearch joined through LOCA-256 (the SearXNG-backed research server).
var mcpCoreServerNames = []string{"agenty", "websearch", "paca", "doop"}

// mcpCoreServerDefs holds the STATIC framework-owned definitions — the entries
// the framework can guarantee with zero operator setup (no credentials
// inside). Operator-owned members carry NO definition here: a definition the
// framework invented would be a broken promise (a <REPLACE_ME> credential is
// not a server); those are guaranteed by the carry-over and the shared
// resolution instead. Every key MUST be a member of mcpCoreServerNames (pinned
// by TestMcpCoreSetPinned). A member whose definition cannot be static —
// websearch (LOCA-256): its command carries the DEPLOYED script path, which
// only resolves at runtime — is resolved by mcpCoreServerDef instead.
var mcpCoreServerDefs = map[string]*oValue{
	"agenty": {kind: 0, object: &oObject{
		keys: []string{"command", "args"},
		vals: []*oValue{
			{kind: 2, str: "agenty"},
			{kind: 1, array: []*oValue{{kind: 2, str: "mcp"}}},
		},
	}},
}

// websearchServerScript resolves the deployed SearXNG server script (LOCA-256).
// Lookup order mirrors the adapters tree (adapters.go toolsAdaptersDir):
//
//  1. $AGENTY_SEARXNG_MCP             explicit override (tests, dev layouts)
//  2. <exe>/../share/agenty/mcp/searxng/server.py   deployed tree (copy mode)
//  3. <exe>/../mcp-servers/searxng/server.py        repo dev layout
//
// "" when no candidate exists — the websearch member then stays out of the
// injection, the freshness force and the carry-over: a missing script must
// never produce a broken entry, and never force a rewrite-on-every-spawn
// loop (mcpCoreLeanMissing only forces for members whose definition
// resolves). The script ships with the framework's deploy surface
// (mcp-servers/searxng/server.py → install.sh seeds it into the share tree,
// LOCA-256); on a deployed machine candidate 2 is the one that resolves.
func websearchServerScript() string {
	if p := os.Getenv("AGENTY_SEARXNG_MCP"); p != "" {
		return p
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	base := filepath.Dir(exe)
	for _, cand := range []string{
		filepath.Join(base, "..", "share", "agenty", "mcp", "searxng", "server.py"),
		filepath.Join(base, "..", "mcp-servers", "searxng", "server.py"),
	} {
		if fileExists(cand) {
			return cand
		}
	}
	return ""
}

// mcpCoreWebsearchDef builds the websearch entry when its script resolves:
// command python3 (the server is stdlib-only Python 3), args the resolved
// script path — the server honors SEARXNG_URL from its environment (default
// http://127.0.0.1:8081, the host's SearXNG), so the entry carries no env of
// its own. nil when the script is missing (see websearchServerScript).
func mcpCoreWebsearchDef() *oValue {
	script := websearchServerScript()
	if script == "" {
		return nil
	}
	return &oValue{kind: 0, object: &oObject{
		keys: []string{"command", "args"},
		vals: []*oValue{
			{kind: 2, str: "python3"},
			{kind: 1, array: []*oValue{{kind: 2, str: script}}},
		},
	}}
}

// mcpCoreServerDef resolves the framework-owned definition for a core member:
// the static map first (agenty), then the dynamic websearch resolution
// (LOCA-256 — present only while its deployed script resolves). Operator-owned
// members (paca, doop) resolve to nil. This is the single "is this member
// framework-owned AND available right now" test the injection, the freshness
// flag and the carry-over all ride.
func mcpCoreServerDef(name string) *oValue {
	if def, ok := mcpCoreServerDefs[name]; ok {
		return def
	}
	if name == "websearch" {
		return mcpCoreWebsearchDef()
	}
	return nil
}

// mcpCoreInjectOn is the injection gate. The core set rides every agenty-
// managed launch with the MCP gate open (the caller — the wrapper's MCP-config
// step — only reaches the injection inside the gate; the re-check here keeps
// the kill switch pinned in one place and testable). AGENTY_MCP=off removes
// ALL injection, every launch kind.
func mcpCoreInjectOn() bool {
	return wEnvStrC("AGENTY_MCP", "on") != "off"
}

// mcpCoreServerAdds is the framework-owned part of the core set — one add per
// member whose definition resolves (agenty always; websearch while its script
// is deployed, LOCA-256), riding the same merge
// step and lean write as the declared servers, so it inherits the
// config-resolution order (AGENTY_MCP_CONFIG → .agenty-mcp.json → global
// mcp-keep.json) and the write path's no-overwrite semantics: an
// operator-registered entry of the same name in the source config wins; the
// core entry only lands when absent.
func mcpCoreServerAdds() []mcpServerAdd {
	if !mcpCoreInjectOn() {
		return nil
	}
	var adds []mcpServerAdd
	for _, name := range mcpCoreServerNames {
		def := mcpCoreServerDef(name)
		if def == nil {
			continue // operator-owned (never-drop guarantees it), or framework-owned but unavailable (websearch: no script)
		}
		adds = append(adds, mcpServerAdd{name: name, val: def})
	}
	return adds
}

// mcpCoreLeanMissing answers the freshness question for the core entry: does
// the lean file need a rewrite to carry the framework-owned core entries? It
// is true when the lean file is missing, unreadable or unparseable (nothing
// trustworthy in it), or when it simply lacks a framework-owned definition
// (mcpCoreServerDef — agenty always; websearch while its script resolves,
// LOCA-256). Operator-owned members (paca, doop)
// never force: the framework has no definition to check them against, and
// forcing on their absence would rewrite the lean file on every spawn for any
// operator who never registered them — the carry-over is their guarantee,
// not this flag. The spawn's force condition uses it so a stale lean (a
// pre-LOCA-255 artifact, or one that lost the entry) is refreshed on the
// next spawn, while an up-to-date lean keeps the frozen -nt skip semantics.
func mcpCoreLeanMissing(dst string) bool {
	b, err := os.ReadFile(dst)
	if err != nil {
		return true // no lean file — a rewrite is needed anyway
	}
	root, err := parseOrderedJSON(b)
	if err != nil || root.kind != 0 {
		return true // unparseable — self-healing refresh
	}
	target := leanServerTarget(root)
	if target == nil {
		return true
	}
	for _, name := range mcpCoreServerNames {
		if mcpCoreServerDef(name) == nil {
			continue // operator-owned, or framework-owned but unavailable (websearch: no script) — never forces
		}
		if _, exists := lookupKey(target, name); !exists {
			return true // the lean lost a framework-owned entry — refresh
		}
	}
	return false
}

// mcpCoreCarryNeverDrop is the never-drop half of the guarantee: when a
// rewrite is about to replace the lean file, every core name the PREVIOUS
// lean holds and the new document would lose is carried over (definition
// intact), so the shared lean state never silently drops a mandatory entry —
// the acceptance criterion "a source-config edit newer than the lean file
// cannot cause a rewrite that drops a mandatory entry". Names the new
// document already carries (from the source or an add) are left untouched —
// the source stays authoritative for everything it has.
//
// Failure-isolated by construction: a missing, unreadable or unparseable
// previous lean (first write, a corrupt file) skips the carry-over silently —
// the rewrite proceeds, the spawn never fails on the guarantee. The carry is
// core-only: entries outside the set follow the source, as always. An
// operator who genuinely wants a core entry gone removes the derived lean
// file (~/.config/agenty/mcp-keep.lean.json) — the next spawn rebuilds it
// from the source alone; AGENTY_MCP=off is the broader kill switch.
func mcpCoreCarryNeverDrop(target *oObject, dst string) {
	b, err := os.ReadFile(dst)
	if err != nil {
		return // no previous lean (first write) — nothing to carry
	}
	root, err := parseOrderedJSON(b)
	if err != nil || root.kind != 0 {
		return // unparseable previous lean — the rewrite proceeds without the carry
	}
	old := leanServerTarget(root)
	if old == nil {
		return
	}
	for _, name := range mcpCoreServerNames {
		// LOCA-256: websearch is the one dynamic member — mandatory (and so
		// carried) only while its deployed script resolves; a gone script lets
		// the entry drop instead of stranding a dead one. Operator-owned
		// members (paca, doop) and static framework-owned members (agenty) are
		// always carried — the carry-over IS their guarantee.
		if name == "websearch" && mcpCoreServerDef(name) == nil {
			continue
		}
		if _, exists := lookupKey(target, name); exists {
			continue // the new document carries it — nothing to fill
		}
		v, ok := lookupKey(old, name)
		if !ok {
			continue // the previous lean never held it either
		}
		target.keys = append(target.keys, name)
		target.vals = append(target.vals, v)
	}
}
