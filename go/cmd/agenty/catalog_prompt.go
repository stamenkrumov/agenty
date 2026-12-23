package main

// LOCA-152 — watcher integration: the catalog-backed prompt resolution
// (docs/PLAN-skills-catalog.md §3.4, story LOCA-148). LOCA-158 final form:
// the legacy prompt-file hop is retired — the operator's decision (LOCA-158
// task comment, 2026-12-19) is that a file-based framework like this one
// needs no fallback to legacy prompts: the catalog IS the prompt face.
//
// The rotation watcher's spawn machinery keeps its transport untouched —
// tmux send-keys, markers, settle waits, the prompt FILE the spawn path
// consumes — and only the resolution source changes: the catalog engine
// (LOCA-149) composes the `worker` / `worker-resume` workflows and the
// composed text is written to the prompt file resolvePromptFile used to
// fill with a builtin. The fallback chain is explicit and stays so:
//
//	compose  →  builtin
//
// A compose error (corrupted or missing workflow file, unresolvable
// reference, cycle) or an empty compose result warns — one line to the
// watch log, once per process, since resolution is once per process — and
// falls through to the builtin. An empty prompt never reaches a session:
// that invariant covers the whole chain.
//
// The chain's first hop is gated on the catalog actually being deployed
// (catalogDeployed): a machine with no catalog directory at all — a
// pre-LOCA-151 install, or the parity harnesses' sandbox HOME — falls
// straight to the builtin, SILENT (nothing is misconfigured; the oracle
// behaves the same way on a fresh install, where install.sh no longer seeds
// legacy prompt files), so no warning can leak into a byte-compared
// watch.log.
//
// The bash oracle (watchers/task-rotation/watch.sh) keeps its pre-retirement
// file hop as the parity harness's frozen reference: the oracle is the test
// reference, not the product (the product is this binary since LOCA-24), and
// a fresh install seeds no legacy files, so the hop never fires on a new
// machine. The parity harnesses seed the catalog on the Go side (or the
// legacy file on the oracle side) so both runners type the same bytes.

import (
	"fmt"
	"os"
	"strings"
)

// The rotation worker's workflow binding lives in DATA now (LOCA-214, O1 of
// story LOCA-208): the worker-type registry (workers.go) ships the
// `task-rotation` seed linking pull → worker and resume → worker-resume —
// exactly the two workflows the retired workflowPromptPull /
// workflowPromptResume constants named — and the spawn machinery resolves
// the workflow through the registry (PLAN-worker-workflow-relation §Concept:
// "The spawn machinery asks the registry: for a `task-rotation` pull spawn,
// which workflow? → worker"). A new kind of work is a new worker type (data),
// not a new constant here.

// resolveCatalogPromptFile resolves one worker prompt through the catalog
// engine: the worker type's workflow for the spawn mode comes from the
// registry, and on a compose hit the composed text lands in a temp prompt
// file (the spawn path reads a file — runAgenty and spawnInteractive both
// consume it, trailing newlines stripped/flattened exactly as they always
// did); on any failure the chain falls through to the builtin temp file.
// warn receives one line per fallback (the caller routes it to the watch
// log — "*" base for the daemon, the first steer request for the UI).
func resolveCatalogPromptFile(cat *skillCatalog, workerType, mode, builtin string, warn func(string)) string {
	if catalogDeployed(cat) {
		workflow, err := cat.WorkerWorkflow(workerType, mode)
		if err != nil {
			// The registry is part of the deployed catalog: a worker type
			// that does not resolve (a half-deployed catalog, a binding
			// whose mode is gone) is a real fault worth the warning — the
			// same family as a compose failure, never a silent hop.
			warn(fmt.Sprintf("worker-type resolution failed for %q mode %q: %v — falling back to builtin", workerType, mode, err))
			return builtinPromptTempFile(builtin, "")
		}
		if path, ok := composePromptFile(cat, workflow, warn); ok {
			return path
		}
	}
	return builtinPromptTempFile(builtin, "")
}

// composePromptFile composes the workflow and writes the result to a temp
// prompt file — the same "tmp." basename the oracle's mktemp fallback
// produces (the parity harnesses normalize it). ok=false means the caller
// falls through to the builtin; the warning is already recorded through warn.
func composePromptFile(cat *skillCatalog, workflow string, warn func(string)) (string, bool) {
	text, err := cat.Compose(workflow)
	if err != nil {
		warn(fmt.Sprintf("prompt compose failed for workflow %q: %v — falling back to builtin", workflow, err))
		return "", false
	}
	if strings.TrimSpace(text) == "" {
		// The engine composes an empty string for a bodyless, skill-less
		// workflow (the `single` shape) — for a SPAWN prompt that is a
		// failure, never a sendable prompt.
		warn(fmt.Sprintf("workflow %q composes to empty text — falling back to builtin", workflow))
		return "", false
	}
	f, err := os.CreateTemp("", "tmp.")
	if err != nil {
		warn(fmt.Sprintf("cannot write composed prompt for workflow %q: %v — falling back to builtin", workflow, err))
		return "", false
	}
	f.WriteString(text + "\n")
	f.Close()
	return f.Name(), true
}

// catalogDeployed reports whether ANY catalog directory exists on disk —
// the "the catalog is installed" signal (install.sh deploys the share-tree
// seeds and creates the user dirs together, LOCA-151). A machine without
// one takes the builtin hop silently (see the file header); a deployed
// catalog that fails to compose is a real fault worth the warning. nil is
// the no-catalog case.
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

// builtinPromptTempFile is the chain's tail: the builtin + newline in a
// "tmp." file, so the spawn still sends real text and `basename` shows a
// tmp.* name (the parity harnesses normalize it). failPath when the temp
// file cannot be created (the spawn then fails on the missing file — same
// as the oracle's mktemp failure); "" since LOCA-158 dropped the legacy
// path that used to stand in for it.
func builtinPromptTempFile(builtin, failPath string) string {
	f, err := os.CreateTemp("", "tmp.")
	if err != nil {
		return failPath
	}
	f.WriteString(builtin + "\n")
	f.Close()
	return f.Name()
}
