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
// A later server joins by adding a member: a name to mcpCoreServerNames (the
// never-drop set + the injection order) and, when the framework owns its
// definition, an entry to mcpCoreServerDefs (websearch — LOCA-256 — joins
// this way if it ships with the framework's deploy surface).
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

import "os"

// mcpCoreServerNames is the mandatory core set — the pinned ONE place. Order
// is deterministic and observable: it drives the injection order (framework-
// owned members first, in list order) and the never-drop carry-over order.
var mcpCoreServerNames = []string{"agenty", "paca", "doop"}

// mcpCoreServerDefs holds the framework-owned definitions — the entries the
// framework can guarantee with zero operator setup (no credentials inside).
// Operator-owned members carry NO definition here: a definition the framework
// invented would be a broken promise (a <REPLACE_ME> credential is not a
// server); those are guaranteed by the carry-over and the shared resolution
// instead. Every key MUST be a member of mcpCoreServerNames (pinned by
// TestMcpCoreSetPinned).
var mcpCoreServerDefs = map[string]*oValue{
	"agenty": {kind: 0, object: &oObject{
		keys: []string{"command", "args"},
		vals: []*oValue{
			{kind: 2, str: "agenty"},
			{kind: 1, array: []*oValue{{kind: 2, str: "mcp"}}},
		},
	}},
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
// member that carries a definition here (agenty today), riding the same merge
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
		def, ok := mcpCoreServerDefs[name]
		if !ok {
			continue // operator-owned member — guaranteed by never-drop, not injected
		}
		adds = append(adds, mcpServerAdd{name: name, val: def})
	}
	return adds
}

// mcpCoreLeanMissing answers the freshness question for the core entry: does
// the lean file need a rewrite to carry the framework-owned core entries? It
// is true when the lean file is missing, unreadable or unparseable (nothing
// trustworthy in it), or when it simply lacks a framework-owned definition
// (mcpCoreServerDefs — agenty today). Operator-owned members (paca, doop)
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
		if _, owned := mcpCoreServerDefs[name]; !owned {
			continue // operator-owned member — never forces (see doc)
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
