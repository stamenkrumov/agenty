package main

// LOCA-152 — watcher integration: the catalog-backed prompt resolution
// (docs/PLAN-skills-catalog.md §3.4, story LOCA-148).
//
// The rotation watcher's spawn machinery keeps its transport untouched —
// tmux send-keys, markers, settle waits, the prompt FILE the spawn path
// consumes — and only the resolution source changes: the catalog engine
// (LOCA-149) composes the `worker` / `worker-resume` workflows and the
// composed text is written to the prompt file resolvePromptFile used to
// fill with a builtin. The fallback chain is explicit and stays so:
//
//	compose  →  legacy prompt file ($PROMPT_DIR/prompt-<kind>.md)  →  builtin
//
// A compose error (corrupted or missing workflow file, unresolvable
// reference, cycle) or an empty compose result warns — one line to the
// watch log, once per process, since resolution is once per process — and
// falls through. An empty prompt never reaches a session: that invariant
// covers the whole chain, down to a legacy file that exists but is empty
// (which today's resolvePromptFile would hand to the spawn as-is).
//
// The chain's first hop is gated on the catalog actually being deployed
// (catalogDeployed): a machine with no catalog directory at all — a
// pre-LOCA-151 install, or the parity harnesses' sandbox HOME — is legacy
// mode and stays SILENT (nothing is misconfigured; the oracle behaves the
// same way), so no warning can leak into a byte-compared watch.log.
//
// The bash oracle (watchers/task-rotation/watch.sh) is not touched: it
// keeps its builtins as the legacy fallback, and the parity harnesses stay
// green because the composed bytes equal the oracle's builtins (the
// LOCA-150 byte-identity contract, pinned by catalog_seeds_test.go).

import (
	"fmt"
	"os"
	"strings"
)

// The two rotation worker workflows the spawn machinery resolves (the
// shipped-workflow table in PLAN §2): a pull spawn composes "worker"
// (builtinPullPrompt's equivalent), a continue spawn — HANDOFF.md present —
// composes "worker-resume" (builtinContinuePrompt's equivalent).
const (
	workflowPromptPull   = "worker"
	workflowPromptResume = "worker-resume"
)

// resolveCatalogPromptFile resolves one worker prompt through the catalog
// engine: on a compose hit the composed text lands in a temp prompt file
// (the spawn path reads a file — runAgenty and spawnInteractive both
// consume it, trailing newlines stripped/flattened exactly as they always
// did); on any failure the chain falls through to resolveLegacyPromptFile.
// warn receives one line per fallback (the caller routes it to the watch
// log — "*" base for the daemon, the first steer request for the UI).
func resolveCatalogPromptFile(cat *skillCatalog, workflow, legacyPath, builtin string, warn func(string)) string {
	if catalogDeployed(cat) {
		if path, ok := composePromptFile(cat, workflow, warn); ok {
			return path
		}
	}
	return resolveLegacyPromptFile(legacyPath, builtin, warn)
}

// composePromptFile composes the workflow and writes the result to a temp
// prompt file — the same "tmp." basename the oracle's mktemp fallback
// produces (the parity harnesses normalize it). ok=false means the caller
// must fall back; the warning is already recorded through warn.
func composePromptFile(cat *skillCatalog, workflow string, warn func(string)) (string, bool) {
	text, err := cat.Compose(workflow)
	if err != nil {
		warn(fmt.Sprintf("prompt compose failed for workflow %q: %v — falling back to legacy prompt file / builtin", workflow, err))
		return "", false
	}
	if strings.TrimSpace(text) == "" {
		// The engine composes an empty string for a bodyless, skill-less
		// workflow (the `single` shape) — for a SPAWN prompt that is a
		// failure, never a sendable prompt.
		warn(fmt.Sprintf("workflow %q composes to empty text — falling back to legacy prompt file / builtin", workflow))
		return "", false
	}
	f, err := os.CreateTemp("", "tmp.")
	if err != nil {
		warn(fmt.Sprintf("cannot write composed prompt for workflow %q: %v — falling back to legacy prompt file / builtin", workflow, err))
		return "", false
	}
	f.WriteString(text + "\n")
	f.Close()
	return f.Name(), true
}

// resolveLegacyPromptFile is the chain's tail: the legacy prompt file when
// it is usable, else the builtin temp file (resolvePromptFile's mirror).
// A legacy file that exists but is EMPTY is not usable — handing it to the
// spawn would send an empty prompt — so it warns and takes the builtin.
func resolveLegacyPromptFile(legacyPath, builtin string, warn func(string)) string {
	if isRegularFile(legacyPath) {
		if b, err := os.ReadFile(legacyPath); err == nil && strings.TrimSpace(string(b)) != "" {
			return legacyPath
		}
		warn(fmt.Sprintf("legacy prompt file %s is empty — using builtin", legacyPath))
		return builtinPromptTempFile(builtin, legacyPath)
	}
	return resolvePromptFile(legacyPath, builtin)
}

// catalogDeployed reports whether ANY catalog directory exists on disk —
// the "the catalog is installed" signal (install.sh deploys the share-tree
// seeds and creates the user dirs together, LOCA-151). A machine without
// one is in legacy mode (silent fallback — see the file header); a
// deployed catalog that fails to compose is a real fault worth the
// warning. nil is legacy mode.
func catalogDeployed(cat *skillCatalog) bool {
	if cat == nil {
		return false
	}
	for _, dir := range []string{cat.userWorkflows, cat.userSkills, cat.seedWorkflows, cat.seedSkills} {
		if dir == "" {
			continue
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

// resolvePromptFile mirrors the oracle's mktemp fallback: a missing (or
// non-regular) prompt file is replaced by a temp file holding the builtin
// prompt + newline, so the spawn still sends real text and `basename` shows
// a tmp.* name. (Moved here from main.go by LOCA-152 — the prompt
// resolution now lives in one place, catalog_prompt.go; behavior unchanged.)
func resolvePromptFile(path, builtin string) string {
	if isRegularFile(path) {
		return path
	}
	return builtinPromptTempFile(builtin, path)
}

// builtinPromptTempFile is resolvePromptFile's temp write, extracted so the
// chain's tail can reuse it verbatim: the builtin + newline in a "tmp."
// file; failPath when the temp file cannot be created (the spawn then fails
// on the missing file — same as the oracle).
func builtinPromptTempFile(builtin, failPath string) string {
	f, err := os.CreateTemp("", "tmp.")
	if err != nil {
		return failPath
	}
	f.WriteString(builtin + "\n")
	f.Close()
	return f.Name()
}
