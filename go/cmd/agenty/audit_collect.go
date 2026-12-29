package main

// The deterministic half of the audit scan (LOCA-249, docs/PLAN-self-monitoring.md
// §2.1): collectors that gather evidence about this box's agenty setup with
// NO model involved. The scan hands the evidence, with the brief
// (templates/audit/scan-prompt.md), to a one-shot agent run — this file only
// produces the evidence.
//
// FAILURE-ISOLATED BY CONSTRUCTION: every collector runs inside the runner's
// recover, so one broken check — a panic, a missing tool, an unreadable tree —
// yields an evidence block carrying the failure and the pass carries on. The
// block's own ok/note fields say what happened; the scan record keeps them
// verbatim (an acceptance criterion: a failing collector's failure is visible
// in the scan record).
//
// The collector list mirrors plan §2.1: script syntax, flow-definition
// validation against the builder schema, config parses, the endpoint registry
// plus its live probe, prompt-surface presence and length, secrets hygiene,
// state-dir sanity and the repo's git state.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// auditEvidenceBlock is one collector's output. Items are human-readable
// evidence lines (one fact per line); Note carries the block-level verdict
// when something went wrong ("collector panicked: ...", "no repository root
// — skipped"). The scan record and the brief both carry the blocks as-is.
type auditEvidenceBlock struct {
	Name  string   `json:"name"`
	OK    bool     `json:"ok"`
	Note  string   `json:"note,omitempty"`
	Items []string `json:"items,omitempty"`
}

// auditCollector is one registered collector: a name (the evidence block's
// identity) and the function that gathers it.
type auditCollector struct {
	Name string
	Fn   func(*auditCollectCtx) auditEvidenceBlock
}

// auditCollectCtx is what every collector reads: the resolved config, the
// config dir (endpoints/agents/flows live there) and the apply root as the
// repository root ("" when no repository resolves — collectors that need one
// then say so instead of guessing).
type auditCollectCtx struct {
	C        cfg
	ConfDir  string
	RepoRoot string // "" = no repository root resolved
}

// auditCollectors is the registry, in plan order. A new collector is a
// deliberate addition here — the scan runs exactly this list.
var auditCollectors = []auditCollector{
	{Name: "scripts-syntax", Fn: auditCollectScriptSyntax},
	{Name: "flows-schema", Fn: auditCollectFlows},
	{Name: "config-parses", Fn: auditCollectConfigs},
	{Name: "endpoint-registry", Fn: auditCollectEndpoints},
	{Name: "prompt-surfaces", Fn: auditCollectPromptSurfaces},
	{Name: "secrets-hygiene", Fn: auditCollectSecrets},
	{Name: "state-dir", Fn: auditCollectStateDir},
	{Name: "repo-git", Fn: auditCollectRepoGit},
}

// auditRunCollectors runs every collector, failure-isolated: a panic in one
// yields its block with the panic as the note and the pass continues. The
// list is a parameter (not the global) so unit tests can inject stubs.
func auditRunCollectors(collectors []auditCollector, ctx *auditCollectCtx) []auditEvidenceBlock {
	out := make([]auditEvidenceBlock, 0, len(collectors))
	for _, col := range collectors {
		block := auditEvidenceBlock{Name: col.Name}
		func() {
			defer func() {
				if r := recover(); r != nil {
					block = auditEvidenceBlock{
						Name: col.Name, OK: false,
						Note: fmt.Sprintf("collector panicked: %v", r),
					}
				}
			}()
			block = col.Fn(ctx)
			if block.Name == "" {
				block.Name = col.Name
			}
		}()
		out = append(out, block)
	}
	return out
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// auditGit runs one git invocation against a root and returns trimmed output.
func auditGit(root string, args ...string) (string, error) {
	full := append([]string{"-C", root}, args...)
	out, err := exec.Command("git", full...).Output()
	return strings.TrimSpace(string(out)), err
}

// auditScriptList is the repo's bash script inventory — the same set the
// smoke suite's syntax pass guards (tests/smoke.sh SCRIPTS), so the audit
// checks what the gate checks.
var auditScriptList = []string{
	"bin/agenty",
	"bin/mcp-doctor",
	"bin/collect-tool-catalog",
	"watchers/task-rotation/watch.sh",
	"watchers/maintenance/maintenance.sh",
	"install.sh",
	"uninstall.sh",
}

// ---------------------------------------------------------------------------
// collectors
// ---------------------------------------------------------------------------

// auditCollectScriptSyntax runs bash -n over the repo's script inventory.
// A script that fails to parse is an item, never a pass-killer.
func auditCollectScriptSyntax(ctx *auditCollectCtx) auditEvidenceBlock {
	b := auditEvidenceBlock{Name: "scripts-syntax"}
	if ctx.RepoRoot == "" {
		b.OK = true
		b.Note = "no repository root — script syntax skipped"
		return b
	}
	scripts := append([]string{}, auditScriptList...)
	// tests/*.sh rides the glob (the suite's own scripts are scripts too).
	if ents, err := os.ReadDir(filepath.Join(ctx.RepoRoot, "tests")); err == nil {
		for _, e := range ents {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".sh") {
				scripts = append(scripts, "tests/"+e.Name())
			}
		}
	}
	bad, checked := 0, 0
	for _, rel := range scripts {
		path := filepath.Join(ctx.RepoRoot, rel)
		if _, err := os.Stat(path); err != nil {
			b.Items = append(b.Items, fmt.Sprintf("MISSING %s", rel))
			continue
		}
		checked++
		if out, err := exec.Command("bash", "-n", path).CombinedOutput(); err != nil {
			bad++
			line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0])
			b.Items = append(b.Items, fmt.Sprintf("FAIL bash -n %s: %s", rel, line))
		}
	}
	b.OK = bad == 0
	if bad > 0 {
		b.Note = fmt.Sprintf("%d of %d script(s) fail bash -n", bad, checked)
	} else {
		b.Items = append([]string{fmt.Sprintf("%d script(s) pass bash -n", checked)}, b.Items...)
	}
	return b
}

// auditCollectFlows validates every flow definition against the builder
// schema (ParseFlow is the schema gate — the same one `agenty flows` and the
// builder run). Both scopes ride (project + global, the builder's own
// resolution).
func auditCollectFlows(ctx *auditCollectCtx) auditEvidenceBlock {
	b := auditEvidenceBlock{Name: "flows-schema"}
	total, bad := 0, 0
	for _, sc := range flowsScopes() {
		if sc.Dir == "" {
			continue
		}
		ents, err := os.ReadDir(sc.Dir)
		if err != nil {
			continue // no scope on this box — not an error
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			total++
			path := filepath.Join(sc.Dir, e.Name())
			if _, err := LoadFlow(path); err != nil {
				bad++
				b.Items = append(b.Items, fmt.Sprintf("FAIL %s: %v", path, err))
			}
		}
	}
	b.OK = bad == 0
	if total == 0 {
		b.Note = "no flow definitions on this box"
		return b
	}
	if bad > 0 {
		b.Note = fmt.Sprintf("%d of %d flow definition(s) fail schema validation", bad, total)
	} else {
		b.Items = append([]string{fmt.Sprintf("%d flow definition(s) validate", total)}, b.Items...)
	}
	return b
}

// auditConfFiles are the conf files the engine reads (plan §2.1) — audit.conf
// joined the list with the audit scheduler (LOCA-250): the scan must check the
// conf that configures the scan. mcp-keep.json is checked as JSON beside them —
// it is config too, just a different shape.
var auditConfFiles = []string{"watch.conf", "maintenance.conf", "notify.conf", "panel.conf", "audit.conf"}

// auditCollectConfigs parses every config file: conf shape (KEY=VALUE lines,
// comments and blanks skipped — the same line rule applyConf documents) and
// the MCP keep-list as JSON. A malformed line is an item naming file:line.
func auditCollectConfigs(ctx *auditCollectCtx) auditEvidenceBlock {
	b := auditEvidenceBlock{Name: "config-parses"}
	bad := 0
	for _, name := range auditConfFiles {
		path := filepath.Join(ctx.ConfDir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				b.Items = append(b.Items, fmt.Sprintf("MISSING %s (not seeded on this box)", name))
				continue
			}
			bad++
			b.Items = append(b.Items, fmt.Sprintf("FAIL %s: unreadable: %v", name, err))
			continue
		}
		// Bash-sourced confs carry multi-line arrays — maintenance.conf's
		// MAINT_TARGETS=( ...) is one line per (repo, ecosystem) by design,
		// and maintenance.sh sources the file as bash. The KEY=VALUE rule below
		// is the shape applyConf documents; an array block (NAME=( ... )) is
		// valid bash config, so its entries and closing paren ride unchecked —
		// a broken array fails bash's own parser, the consumer that matters.
		inArray := false
		for i, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if inArray {
				if strings.HasSuffix(trimmed, ")") {
					inArray = false
				}
				continue
			}
			eq := strings.Index(trimmed, "=")
			if eq <= 0 || !isIdent(strings.TrimSpace(trimmed[:eq])) {
				bad++
				b.Items = append(b.Items, fmt.Sprintf("FAIL %s:%d: not a KEY=VALUE assignment: %s", name, i+1, trimmed))
				continue
			}
			if strings.TrimSpace(trimmed[eq+1:]) == "(" {
				inArray = true // bash array start: NAME=( — entries ride until the closing )
			}
		}
		if inArray {
			bad++
			b.Items = append(b.Items, fmt.Sprintf("FAIL %s: bash array opened but never closed — file ends inside the block", name))
		}
	}
	// The MCP keep-list: JSON-valid when present, honestly missing when not.
	keepPath := filepath.Join(ctx.ConfDir, "mcp-keep.json")
	if raw, err := os.ReadFile(keepPath); err == nil {
		if !json.Valid(raw) {
			bad++
			b.Items = append(b.Items, "FAIL mcp-keep.json: not valid JSON")
		}
	} else if os.IsNotExist(err) {
		b.Items = append(b.Items, "MISSING mcp-keep.json (no MCP allowlist on this box)")
	} else {
		bad++
		b.Items = append(b.Items, fmt.Sprintf("FAIL mcp-keep.json: unreadable: %v", err))
	}
	b.OK = bad == 0
	if bad > 0 {
		b.Note = fmt.Sprintf("%d config problem(s)", bad)
	}
	return b
}

// auditCollectEndpoints runs THE resolve (endpoints.go — the one call every
// engine-facing surface uses) and reports the outcome verbatim: what resolved,
// what was skipped and why. The live probe rides inside the resolve.
func auditCollectEndpoints(ctx *auditCollectCtx) auditEvidenceBlock {
	b := auditEvidenceBlock{Name: "endpoint-registry"}
	outcome, err := endpointsResolve(ctx.ConfDir, os.Getenv, defaultEndpointProbe)
	if err != nil {
		b.OK = false
		b.Note = err.Error()
		return b
	}
	switch {
	case outcome.Override != nil:
		b.OK = true
		b.Items = append(b.Items,
			fmt.Sprintf("env override wins: base_url=%s model=%q (the registry is not consulted)",
				outcome.Override.BaseURL, outcome.Override.Model))
	case outcome.Endpoint != nil:
		b.OK = true
		b.Items = append(b.Items,
			fmt.Sprintf("resolved endpoint %q (%s): base_url=%s model=%q",
				outcome.Endpoint.ID, outcome.Endpoint.Name, outcome.Endpoint.BaseURL, outcome.Endpoint.Model))
	case outcome.Instance == instanceHarness:
		b.OK = true
		b.Items = append(b.Items, "instance=harness: the agent's own subscription serves the sessions")
	default:
		// A seeded registry that resolves to nothing is a finding-shaped fact,
		// not a collector failure — the block stays ok, the reason rides as an
		// item (the scan record keeps it visible).
		b.OK = true
		b.Items = append(b.Items, "nothing resolves: "+outcome.Reason)
	}
	if len(outcome.Skipped) > 0 {
		b.Items = append(b.Items, "skipped candidates: "+strings.Join(outcome.Skipped, ", "))
	}
	return b
}

// auditPromptSizeFloor / auditPromptSizeCeil bracket the advised prompt-surface
// length: a surface under the floor is truncated or corrupted, one over the
// ceiling eats the context window the worker prompts are budgeted against
// (the context-economy rule every worker prompt carries).
const (
	auditPromptSizeFloor = 200
	auditPromptSizeCeil  = 256 * 1024
)

// auditPromptFrontmatterOnly reports whether raw is frontmatter-only catalog
// data: a --- block whose closing --- rides, followed by nothing but blanks
// and comments. Such a surface is complete by shape however small it is — the
// shipped single.md (empty base body on purpose, PLAN-skills-catalog.md §2)
// and task-rotation.md (the worker-type registry entry LOCA-214 resolves
// through catalog data) are exactly this. A surface WITH body content stays
// under the size floor: a chopped body is still the truncation the floor
// exists to catch, and an unclosed frontmatter block is flagged by the same
// rule (the helper returns false when the closing --- never arrives).
func auditPromptFrontmatterOnly(raw string) bool {
	if !strings.HasPrefix(raw, "---\n") {
		return false
	}
	closed := false
	for _, ln := range strings.Split(raw[4:], "\n") {
		t := strings.TrimSpace(ln)
		if !closed {
			if t == "---" {
				closed = true
			}
			continue
		}
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		return false
	}
	return closed
}

// auditCollectPromptSurfaces checks the shipped prompt surfaces: presence and
// length in the repo tree (the source of truth) and the deployed share tree's
// presence (copy mode). Length bounds are the two constants above.
func auditCollectPromptSurfaces(ctx *auditCollectCtx) auditEvidenceBlock {
	b := auditEvidenceBlock{Name: "prompt-surfaces"}
	if ctx.RepoRoot == "" {
		b.OK = true
		b.Note = "no repository root — prompt surfaces skipped"
		return b
	}
	tmpl := filepath.Join(ctx.RepoRoot, "templates")
	// The two frozen lineage anchors first, then every shipped surface under
	// templates/ (workflows, skills, workers, audit) — presence + length.
	roots := []string{"prompt-continue.md", "prompt-pull.md"}
	var walked []string
	for _, sub := range []string{"workflows", "skills", "workers", "audit"} {
		_ = filepath.WalkDir(filepath.Join(tmpl, sub), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
				return nil
			}
			walked = append(walked, p)
			return nil
		})
	}
	bad := 0
	for _, rel := range roots {
		path := filepath.Join(tmpl, rel)
		st, err := os.Stat(path)
		if err != nil {
			bad++
			b.Items = append(b.Items, fmt.Sprintf("MISSING templates/%s", rel))
			continue
		}
		if st.Size() < auditPromptSizeFloor || st.Size() > auditPromptSizeCeil {
			bad++
			b.Items = append(b.Items, fmt.Sprintf("SUSPECT templates/%s: %d bytes (advised %d–%d)", rel, st.Size(), auditPromptSizeFloor, auditPromptSizeCeil))
		}
	}
	for _, path := range walked {
		st, err := os.Stat(path)
		if err != nil {
			continue
		}
		rel, _ := filepath.Rel(ctx.RepoRoot, path)
		suspect := st.Size() < auditPromptSizeFloor || st.Size() > auditPromptSizeCeil
		if suspect && st.Size() < auditPromptSizeFloor {
			// Under the floor: complete frontmatter-only catalog data is not
			// truncation — only a surface with body content, or an unclosed
			// frontmatter block, is suspect down there.
			if raw, rErr := os.ReadFile(path); rErr == nil && auditPromptFrontmatterOnly(string(raw)) {
				suspect = false
			}
		}
		if suspect {
			bad++
			b.Items = append(b.Items, fmt.Sprintf("SUSPECT %s: %d bytes (advised %d–%d)", rel, st.Size(), auditPromptSizeFloor, auditPromptSizeCeil))
		}
	}
	// The deployed share tree — what a copy-mode machine's daemon actually
	// composes from. Presence, not content (the content is the repo's).
	share := filepath.Join(os.Getenv("HOME"), ".local", "share", "agenty")
	for _, sub := range []string{"workflows", "skills"} {
		if _, err := os.Stat(filepath.Join(share, sub)); err != nil {
			b.Items = append(b.Items, fmt.Sprintf("MISSING deployed prompt tree %s (copy-mode install incomplete?)", sub))
		}
	}
	b.OK = bad == 0
	if bad > 0 {
		b.Note = fmt.Sprintf("%d prompt-surface problem(s)", bad)
	}
	return b
}

// auditSecretsRE is the credential-shaped string rule — the same pattern the
// smoke suite's secrets-hygiene pass greps for (tests/smoke.sh), so the audit
// and the gate agree on what a leak looks like.
var auditSecretsRE = regexp.MustCompile(`paca_[A-Za-z0-9]{20,}|BEGIN [A-Z ]*PRIVATE KEY|sk-[A-Za-z0-9]{20,}`)

// auditCollectSecrets greps every TRACKED file for credential-shaped strings.
// Tracked-only (git ls-files) — untracked scratch never rides. Binary files
// (a NUL byte in the first 8 KiB) are skipped like grep -I does.
func auditCollectSecrets(ctx *auditCollectCtx) auditEvidenceBlock {
	b := auditEvidenceBlock{Name: "secrets-hygiene"}
	if ctx.RepoRoot == "" {
		b.OK = true
		b.Note = "no repository root — secrets hygiene skipped"
		return b
	}
	// ls-files -z is NUL-separated (Output's TrimSpace does not touch NULs —
	// they are not unicode space — so the separators survive).
	out, err := auditGit(ctx.RepoRoot, "ls-files", "-z")
	if err != nil {
		b.OK = false
		b.Note = "git ls-files failed: " + err.Error()
		return b
	}
	leaks := 0
	for _, name := range strings.Split(out, "\x00") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		path := filepath.Join(ctx.RepoRoot, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			continue // unreadable tracked file — the git-state collector says so
		}
		if len(raw) > 8192 && strings.ContainsRune(string(raw[:8192]), 0) {
			continue // binary
		}
		if auditSecretsRE.Match(raw) {
			leaks++
			b.Items = append(b.Items, "LEAK possible credential in tracked file: "+name)
		}
	}
	b.OK = leaks == 0
	if leaks > 0 {
		b.Note = fmt.Sprintf("%d tracked file(s) carry credential-shaped strings", leaks)
	} else {
		b.Items = append([]string{"no credential-shaped strings in tracked files"}, b.Items...)
	}
	return b
}

// auditCollectStateDir checks the state directory's sanity: it exists, the
// watcher's log and lock sit where the engine expects them, and the audit
// store's own directory is present or honestly absent (not yet scanned).
func auditCollectStateDir(ctx *auditCollectCtx) auditEvidenceBlock {
	b := auditEvidenceBlock{Name: "state-dir"}
	state := ctx.C.LCState
	st, err := os.Stat(state)
	if err != nil {
		b.OK = false
		b.Note = fmt.Sprintf("state dir %s missing: %v", state, err)
		return b
	}
	if !st.IsDir() {
		b.OK = false
		b.Note = fmt.Sprintf("state dir %s is not a directory", state)
		return b
	}
	b.Items = append(b.Items, "state dir present: "+state)
	// watch.log and the daemon lock both sit at the state root: main.go's
	// LockFile and watch.sh's LOCK_FILE name $LCState/watch.lock.gen2 (the
	// watch/ subdirectory holds session state, not the lock). Checking
	// watch/watch.lock.gen2 here reported a running, logging watcher as one
	// that never ran.
	for _, rel := range []string{"watch.log", "watch.lock.gen2"} {
		p := filepath.Join(state, rel)
		if _, err := os.Stat(p); err != nil {
			b.Items = append(b.Items, "MISSING "+rel+" (watcher never ran on this box?)")
		}
	}
	if _, err := os.Stat(auditDir(ctx.C)); err != nil {
		b.Items = append(b.Items, "audit store not created yet (no scan has run)")
	}
	b.OK = true
	return b
}

// auditCollectRepoGit reports the repository's git state and the version
// agreement: branch, HEAD, dirty count, and VERSION vs the top CHANGELOG
// entry (the deploy gate's own check — the audit sees it too).
func auditCollectRepoGit(ctx *auditCollectCtx) auditEvidenceBlock {
	b := auditEvidenceBlock{Name: "repo-git"}
	if ctx.RepoRoot == "" {
		b.OK = true
		b.Note = "no repository root — git state skipped"
		return b
	}
	branch, err := auditGit(ctx.RepoRoot, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		b.OK = false
		b.Note = "not a git repository (or git failed): " + err.Error()
		return b
	}
	head, _ := auditGit(ctx.RepoRoot, "rev-parse", "--short", "HEAD")
	b.Items = append(b.Items, fmt.Sprintf("branch=%s head=%s", branch, head))
	status, err := auditGit(ctx.RepoRoot, "status", "--porcelain")
	if err != nil {
		b.OK = false
		b.Note = "git status failed: " + err.Error()
		return b
	}
	lines := 0
	if strings.TrimSpace(status) != "" {
		lines = len(strings.Split(strings.TrimSpace(status), "\n"))
	}
	if lines > 0 {
		b.Items = append(b.Items, fmt.Sprintf("working tree carries %d changed/untracked path(s)", lines))
	} else {
		b.Items = append(b.Items, "working tree clean")
	}
	// The baseline verdict: the repo resolved, git ran, the tree was read. The
	// version check below is the only thing that can still flip it (a
	// disagreement sets b.OK = false). Without this line the block rides Go's
	// zero value and a healthy box always reads ok:false — the scan record
	// carried ok:false while every item it listed was clean.
	b.OK = true
	// VERSION vs the top CHANGELOG entry — the version source of truth is the
	// VERSION file; the changelog's top "## x.y.z" must match it.
	versionRaw, vErr := os.ReadFile(filepath.Join(ctx.RepoRoot, "VERSION"))
	changelogRaw, cErr := os.ReadFile(filepath.Join(ctx.RepoRoot, "CHANGELOG.md"))
	if vErr == nil && cErr == nil {
		version := strings.TrimSpace(string(versionRaw))
		top := ""
		for _, ln := range strings.Split(string(changelogRaw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(ln), "## ") {
				top = strings.Fields(strings.TrimSpace(ln))[1]
				top = strings.Split(top, "—")[0]
				top = strings.TrimSpace(top)
				break
			}
		}
		if top == "" {
			b.Items = append(b.Items, "CHANGELOG.md carries no version entry")
		} else if top != version {
			b.OK = false
			b.Items = append(b.Items, fmt.Sprintf("VERSION=%s but CHANGELOG top entry is %s", version, top))
			b.Note = "version disagreement between VERSION and CHANGELOG.md"
		} else {
			b.Items = append(b.Items, fmt.Sprintf("version agreement: VERSION=%s matches CHANGELOG top", version))
		}
	} else {
		b.Items = append(b.Items, "VERSION or CHANGELOG.md unreadable — version agreement not checked")
	}
	return b
}
