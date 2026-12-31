// Command agenty — the Go port of the agenty framework (LOCA-24): ONE static
// binary carrying the wrapper CLI (the default path: model select, tmux
// session management, marker files) and the task-rotation watcher (the
// `watch` subcommand). The operator's distribution decision (2026-12-08,
// LOCA-24 sign-off): a single binary.
//
// The watcher half mirrors watch.sh function for function — same CLI, same
// marker files, same jq-format state, same WATCH_* config precedence, same
// log lines — verified byte-for-byte by tests/go-status-parity.sh. The
// wrapper half mirrors bin/agenty — same flags, same env exports, same
// claude argv, same marker format — verified by tests/go-wrapper-parity.sh.
// Wire compatibility throughout: the deployed `agenty watch` entry point
// (systemd agenty-watch.service) and the AGENTY_BIN spawn path keep working
// across the cut-over.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func die(msg string) {
	fmt.Fprintf(os.Stderr, "agenty watch: error: %s\n", msg)
	os.Exit(1)
}

// printBannerOnce leads this run's output with the brand mark (LOCA-114):
// R3's banner once per run on a terminal, nothing at all in a pipe, a log
// file or the journal. cliui.go decides whether the mark renders (its gate
// and once-per-run flag); this emits it — cliui.go itself writes to no
// stream, so the printer lives here, beside the dispatcher. Every
// subcommand main that has no banner of its own calls this as its first
// statement, so usage, lists, notices and the status table all carry the
// mark exactly once. The wrapper is the exception: its start surfaces go
// through wBannerOnce's stricter brand gate (wrapper.go).
func printBannerOnce() {
	if b := cliBannerOnce(); b != "" {
		fmt.Println(b)
		fmt.Println()
	}
}

// main dispatches the two halves of the single binary, mirroring the bash
// wrapper's line-81 rule: a leading `watch`/`--watch` argument runs the
// watcher (the oracle receives the same leading word as a no-op flag), any
// other argv is the wrapper CLI. The watcher keeps parsing its own args
// including the leading word, so `agenty watch --status` reaches it
// identically to how `agenty watch …` execs `watch.sh watch …` today.
func main() {
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "watch" || args[0] == "--watch") {
		watchMain(args)
	}
	// LOCA-30: the settings-panel backend is a Go-only subcommand. The bash
	// oracle has no panel (the parity harnesses never invoke `agenty panel`),
	// so this dispatches here instead of being mirrored into the wrapper —
	// without this branch `agenty panel` would fall through to wrapperMain
	// and be treated as a claude argument.
	//
	// LOCA-35: the `return` is the fix, not decoration. panelMain only comes
	// back after a graceful SIGINT/SIGTERM stop, and the fall-through into
	// wrapperMain then ran the wrapper path on the leftover argv: on a host
	// without `claude` that logged `agenty: error: claude not found in PATH`
	// and exited non-zero right after the panel's stop line — which the LOCA-33
	// unit's Restart=on-failure turned into a restart loop on every clean stop
	// — and on a host WITH `claude` it spawned a session after the panel had
	// already stopped. Pinned by tests/panel.sh's SIGTERM/SIGINT stop cases.
	if len(args) > 0 && args[0] == "panel" {
		panelMain(args[1:])
		return
	}
	// LOCA-40: same Go-only precedent as panel — the pluggable-tools CLI
	// (PLAN-pluggable-tools §7) exists only here; the bash oracle and the
	// wrapper parity harness never invoke `agenty tools`.
	if len(args) > 0 && args[0] == "tools" {
		toolsMain(args[1:])
		return
	}
	// LOCA-49: same Go-only precedent again — the setup wizard (PLAN-config-
	// wizard §3–4) drives the panel's config helpers and exists only here;
	// the bash oracle gains no wizard and the parity harnesses keep ignoring
	// `agenty setup`.
	if len(args) > 0 && args[0] == "setup" {
		setupMain(args[1:])
		return
	}
	// LOCA-54: same Go-only precedent — the custom-watchers engine (PLAN-
	// custom-watchers §3–4) is the generic runner for user-defined watcher
	// definitions; it exists only here, and the parity harnesses keep
	// ignoring `agenty watchers`.
	if len(args) > 0 && args[0] == "watchers" {
		watchersMain(args[1:])
		return
	}
	// LOCA-68: same Go-only precedent — the agents CLI (PLAN-plugin-agents
	// §7) is the operator's terminal surface for the agent registry; it
	// exists only here, and the bash oracle and the parity harnesses keep
	// ignoring `agenty agents`.
	if len(args) > 0 && args[0] == "agents" {
		agentsMain(args[1:])
		return
	}
	// LOCA-75: same Go-only precedent — the endpoints CLI (PLAN-llm-api
	// §3–4) is the operator's terminal surface for the endpoint registry; it
	// exists only here, and the bash oracle and the parity harnesses keep
	// ignoring `agenty endpoints`.
	if len(args) > 0 && args[0] == "endpoints" {
		endpointsMain(args[1:])
		return
	}
	// LOCA-87: same Go-only precedent — the web-UI server (PLAN-web-ui §3)
	// is the operational face of the whole experience; it exists only here,
	// and the bash oracle and the parity harnesses keep ignoring `agenty ui`.
	// The `return` rides the LOCA-35 lesson: uiMain only comes back after a
	// graceful stop, and falling through to wrapperMain afterwards once ran
	// the wrapper path on leftover argv.
	if len(args) > 0 && args[0] == "ui" {
		uiMain(args[1:])
		return
	}
	// LOCA-124: same Go-only precedent — the notification event stream's CLI
	// (PLAN-notifications §2.1) is the operator's terminal face of the stream
	// (`agenty notify emit|tail|kinds`); the bash oracle and the parity
	// harnesses keep ignoring `agenty notify`, and the usage text above stays
	// oracle-verbatim (notify has its own help, never a new usageText line).
	if len(args) > 0 && args[0] == "notify" {
		notifyMain(args[1:])
		return
	}
	// LOCA-153: same Go-only precedent — the skills & workflows catalog CLI
	// (PLAN-skills-catalog.md §3.5, story LOCA-148) is the terminal face of
	// the catalog engine (LOCA-149) the watcher composes through (LOCA-152);
	// the bash oracle and the parity harnesses keep ignoring `agenty
	// workflows` / `agenty skills`, and the usage text above stays
	// oracle-verbatim (each family has its own help, never a usageText line).
	if len(args) > 0 && args[0] == "workflows" {
		workflowsMain(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "skills" {
		skillsMain(args[1:])
		return
	}
	// LOCA-179: same Go-only precedent — the workflow builder's flows CLI
	// (PLAN-workflow-builder.md §3.4, story LOCA-177) is the terminal face
	// of the builder core (list/show/new/delete/compile over the two flow
	// scopes); the bash oracle and the parity harnesses keep ignoring
	// `agenty flows`, and the usage text above stays oracle-verbatim (flows
	// has its own help, never a usageText line).
	if len(args) > 0 && args[0] == "flows" {
		flowsMain(args[1:])
		return
	}
	// LOCA-216: same Go-only precedent — the worker-type CLI (PLAN-worker-
	// workflow-relation.md §Components, story LOCA-208 O3) is the terminal
	// face of the worker-type registry (LOCA-214); the bash oracle and the
	// parity harnesses keep ignoring `agenty workers`, and the usage text
	// above stays oracle-verbatim (workers has its own help, never a
	// usageText line).
	if len(args) > 0 && args[0] == "workers" {
		workersMain(args[1:])
		return
	}
	// LOCA-180: same Go-only precedent — the standalone builder face
	// (PLAN-workflow-builder.md §3.5, story LOCA-177) is the server face of
	// the builder core; the bash oracle and the parity harnesses keep
	// ignoring `agenty builder`, and the usage text above stays
	// oracle-verbatim (builder has its own help, never a usageText line).
	// The `return` rides the LOCA-35 lesson: builderMain only comes back
	// after a graceful stop, and a fall-through into wrapperMain afterwards
	// once ran the wrapper path on leftover argv.
	if len(args) > 0 && args[0] == "builder" {
		builderMain(args[1:])
		return
	}
	// LOCA-191: same Go-only precedent — the agenty MCP server (story
	// LOCA-189, docs/PLAN-mcp-server.md §2) is the framework's protocol
	// face: `agenty mcp` runs the stdio JSON-RPC 2.0 server that exposes
	// the operational surface as tools; the bash oracle and the parity
	// harnesses keep ignoring `agenty mcp`, and the usage text above stays
	// oracle-verbatim (mcp has its own help, never a usageText line).
	if len(args) > 0 && args[0] == "mcp" {
		mcpMain(args[1:])
		return
	}
	// LOCA-190: same Go-only precedent — the context digest CLI (docs/
	// PLAN-context-aware-scans.md §3.2) is the shared face every watcher type
	// calls to build/refresh/read the per-project context digest; the bash
	// oracle and the parity harnesses keep ignoring `agenty context`, and the
	// usage text above stays oracle-verbatim (context has its own help,
	// never a usageText line).
	if len(args) > 0 && args[0] == "context" {
		contextMain(args[1:])
		return
	}
	// LOCA-248: same Go-only precedent — the self-audit CLI (docs/
	// PLAN-self-monitoring.md §2.2–3, story LOCA-247) is the findings
	// store's terminal face; the bash oracle and the parity harnesses keep
	// ignoring `agenty audit`, and the usage text above stays oracle-verbatim
	// (audit has its own help, never a usageText line).
	if len(args) > 0 && args[0] == "audit" {
		auditMain(args[1:])
		return
	}
	// LOCA-277: same Go-only precedent — the bootstrap analysis CLI (docs/
	// PLAN-bootstrap-autosetup.md §4.1, story LOCA-273 outcome 1) is the
	// terminal face of the project quality baseline: `agenty bootstrap <dir>`
	// detects a project's stack, runs its baseline prerequisite checklist and
	// reports the gaps and the honest verdict; the bash oracle and the parity
	// harnesses keep ignoring `agenty bootstrap`, and the usage text above
	// stays oracle-verbatim (bootstrap has its own help, never a usageText
	// line).
	if len(args) > 0 && args[0] == "bootstrap" {
		bootstrapMain(args[1:])
		return
	}
	wrapperMain(args)
}

// initDaemonEnv mirrors watch.sh's source-time PATH block (watch.sh 62–70):
// the daemon runs under a minimal systemd env, so make sure the framework
// bin dir resolves for the daemon itself AND put the newest nvm node dir
// ahead of everything — nvm-managed node is only on the PATH of interactive
// shells, and the daemon's PATH flows into the tmux server and the panes it
// spawns, whose npx-based MCP servers (paca, playwright) need node. The
// oracle self-heals across nvm upgrades instead of relying on the unit
// file's version pin; the port mirrors that — a cutover without this block
// would silently downgrade every spawned pane's PATH to the unit pin.
// Prepend order matches the oracle exactly: nvm-bin : ~/.local/bin : PATH.
func initDaemonEnv() {
	home := os.Getenv("HOME")
	path := os.Getenv("PATH")
	if path == "" {
		// ${PATH:-/usr/local/sbin:...} — the oracle's fallback for an empty PATH
		path = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	newPath := filepath.Join(home, ".local", "bin") + ":" + path
	if nvmBin := newestNVMNodeBin(home); nvmBin != "" {
		newPath = nvmBin + ":" + newPath
	}
	os.Setenv("PATH", newPath)
}

// newestNVMNodeBin returns the newest ~/.nvm/versions/node/<v>/bin directory
// or "". It mirrors the oracle's
//
//	_nvm_node_dir="$HOME/.nvm/versions/node/$(ls ... 2>/dev/null | sort -V | tail -n 1)/bin"
//	[[ -d "$_nvm_node_dir" ]] && export PATH="$_nvm_node_dir:$PATH"
//
// ONE candidate — the sort -V maximum among ALL entries, files included —
// used only when its bin/ is a real directory. The oracle does not fall
// back to the next-newest version when the newest candidate's bin is
// missing; neither does this.
func newestNVMNodeBin(home string) string {
	root := filepath.Join(home, ".nvm", "versions", "node")
	ents, err := os.ReadDir(root)
	if err != nil || len(ents) == 0 {
		return ""
	}
	newest := ""
	for _, e := range ents {
		// keep the MAXIMUM (sort -V tail): replace when the candidate sorts
		// after what we have — verLess(newest, candidate).
		if newest == "" || verLess(newest, e.Name()) {
			newest = e.Name()
		}
	}
	binDir := filepath.Join(root, newest, "bin")
	if st, err := os.Stat(binDir); err == nil && st.IsDir() {
		return binDir
	}
	return ""
}

// verLess is a pragmatic `sort -V` for nvm version dir names (vX.Y.Z): a
// leading 'v' is stripped, dot-separated components compare numerically
// when both sides are numbers and otherwise as strings, and a shorter name
// sorts before its longer extension (v1.0 < v1.0.0). sort -V's full
// semantics (alphabetic suffixes, tildes) do not occur in nvm's version
// dirs; this mirror covers the shapes that do.
func verLess(a, b string) bool {
	a = strings.TrimPrefix(a, "v")
	b = strings.TrimPrefix(b, "v")
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		av, bv := "", ""
		if i < len(as) {
			av = as[i]
		}
		if i < len(bs) {
			bv = bs[i]
		}
		ai, aErr := strconv.Atoi(av)
		bi, bErr := strconv.Atoi(bv)
		if aErr == nil && bErr == nil {
			if ai != bi {
				return ai < bi
			}
			continue
		}
		if av != bv {
			return av < bv
		}
	}
	return false
}

// watchMain is the watcher's CLI (formerly cmd/agenty-watch main): flag
// surface, pause/resume markers, --status/--once/daemon branches.
func watchMain(args []string) {
	// LOCA-114: the brand mark leads the watcher CLI's output — status
	// table, pause/resume notices, registration lines, usage — once per
	// run on a terminal; a piped or daemon run gains no byte.
	printBannerOnce()
	// watch.sh's PATH block runs at SOURCE time (watch.sh 62–70) — before
	// any flag parsing, in every mode including --status. Mirror that placement.
	initDaemonEnv()

	// Flag surface (watch.sh 232–244): accepted no-ops, value flags that die
	// on a missing value, -h printing the oracle's usage text verbatim.
	once, dryFlag, status := false, false, false
	project, pauseTarget, resumeTarget := "", "", ""
	// LOCA-27: positional args are folders to register (`agenty watch <folder>…`).
	var regFolders []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "watch", "--watch":
			// accepted no-ops, same as the oracle
		case "--once":
			once = true
		case "--dry-run":
			dryFlag = true // sets DRY=1 before the status branch captures DRY_EFFECTIVE
		case "--status":
			status = true
		case "--project":
			if i+1 >= len(args) {
				die("--project requires a value")
			}
			i++
			project = args[i]
		case "--pause":
			if i+1 >= len(args) {
				die("--pause requires a value")
			}
			i++
			pauseTarget = args[i]
		case "--resume":
			if i+1 >= len(args) {
				die("--resume requires a value")
			}
			i++
			resumeTarget = args[i]
		case "-h", "--help":
			fmt.Print(usageText)
			os.Exit(0)
		default:
			// LOCA-27: a positional is a folder to register; anything else
			// starting with - is an unknown option (same message as the oracle).
			if strings.HasPrefix(a, "-") {
				die("unknown option '" + a + "' (see --help)")
			}
			regFolders = append(regFolders, a)
		}
	}

	cfg := loadCfg()
	cfg.ProjectFilter = project
	w := newWatcher(cfg)
	w.simState = 1 // the oracle's SIM_STATE defaults to 1 at source time; --status forces 0

	// LOCA-74: derive the engine probe contract ONCE from the registry's ONE
	// resolve call (the watcher consumes resolution, never recomputes it —
	// the LOCA-72 contract). Observation surface: a refusal or a config error
	// warns on stderr and falls back to the compiled-in default, never dies.
	// A registry edit is picked up on watcher restart (watch.conf precedent).
	w.resolveEngine()

	// watch.sh main() line 2339: mkdir -p "$WATCH_STATE_DIR" before anything.
	if err := os.MkdirAll(cfg.WatchStateDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "agenty watch: error: cannot create state dir: %v\n", err)
		os.Exit(1)
	}

	if pauseTarget != "" {
		if st, err := os.Stat(pauseTarget); err != nil || !st.IsDir() {
			die("not a directory: " + pauseTarget)
		}
		// touch — always the new-name marker (the oracle touches it directly).
		if f, err := os.OpenFile(filepath.Join(pauseTarget, ".agenty-watch-pause"), os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.Close()
		}
		fmt.Println(watchPauseText(pauseTarget))
		os.Exit(0)
	}
	if resumeTarget != "" {
		if st, err := os.Stat(resumeTarget); err != nil || !st.IsDir() {
			die("not a directory: " + resumeTarget)
		}
		// LOCA-14 transitional: clear whichever pause marker exists (a
		// pre-rename session may still have written the old-name one).
		if pf := w.markerPath(resumeTarget, "watch-pause"); pf != "" {
			os.Remove(pf)
		}
		fmt.Println(watchResumeText(resumeTarget))
		os.Exit(0)
	}
	if project != "" {
		if st, err := os.Stat(project); err != nil || !st.IsDir() {
			die("project dir not found: " + project)
		}
	}

	// LOCA-27: `agenty watch <folder>…` registers folders for watching and
	// exits — it never runs a pass (the registration takes effect from the
	// next daemon pass / --status on).
	if len(regFolders) > 0 {
		registerFolders(regFolders)
		os.Exit(0)
	}

	// TTY_OUT (watch.sh 247): echo log lines to stdout when it is a terminal.
	if fi, err := os.Stdout.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		w.ttyOut = 1
	}

	// DRY_EFFECTIVE captures the CONFIGURED dry-run flag (the header's live=
	// field) in every mode; --dry-run forces the flag itself. The gates read
	// w.dry (any non-zero counts, like the oracle's (( DRY ))).
	dryRaw := w.cfg.DryRun
	if dryFlag {
		dryRaw = 1
	}
	w.dryEffective = dryRaw
	// The daemon branch must carry the CONFIGURED dry flag too — without this
	// it would run live writes under WATCH_DRY_RUN=1/--dry-run (the oracle's
	// DRY is a source-time global, set by the flag parsing for every mode).
	w.dry = dryRaw

	if status {
		// watch.sh STATUS branch: the read-only view.
		w.quiet = 1
		w.dry = 1
		w.simState = 0
		w.onePass()
		w.printStatus()
		os.Exit(0)
	}

	// Prompt files (watch.sh main() 2341–2349): the spawn path consumes a
	// prompt FILE — a spawn must never send an empty prompt. LOCA-152 made
	// the catalog engine the resolution source; LOCA-158 retired the legacy
	// prompt-file hop, so the chain is compose → builtin (catalog_prompt.go,
	// PLAN-skills-catalog §3.4); the composed text lands in the prompt file
	// the spawn path already consumes, the transport is untouched.
	// Resolution is once per process; fallback warnings go to the watch log
	// under the "*" base.
	//
	// LOCA-172 (2026-12-20, the /tmp leak): this resolution used to sit in
	// the COMMON setup, above the one-shot branches — so every read-only
	// invocation (`watch --status`, --pause/--resume, folder registration)
	// wrote two prompt temp files that nothing ever removed. The parity
	// harnesses' env -i runs carry no TMPDIR, so those files landed in the
	// REAL /tmp and ~24k orphans piled up in days. The one-shots above never
	// read the files (status mode is QUIET — it logs nothing at all), so only
	// the modes that can spawn (--once, the daemon) resolve, here, after
	// those exits.
	promptCat := skillsCatalogFromEnv()
	promptWarn := func(msg string) { w.log("*", msg) }
	// LOCA-214: the workflow comes from the worker-type registry — the
	// task-rotation worker type links pull → worker and resume →
	// worker-resume (templates/workers/task-rotation.md), replacing the
	// retired workflowPromptPull / workflowPromptResume constants.
	w.cfg.PromptContinueFile = resolveCatalogPromptFile(promptCat, workerTypeTaskRotation, workerModeResume, builtinContinuePrompt, promptWarn)
	w.cfg.PromptPullFile = resolveCatalogPromptFile(promptCat, workerTypeTaskRotation, workerModePull, builtinPullPrompt, promptWarn)

	if once {
		// watch.sh ONCE branch: one full pass with the CONFIGURED dry flag
		// and SIM_STATE=1 — the write paths run for real against the state.
		w.dry = dryRaw
		w.simState = 1
		w.onePass()
		w.printStatus()
		os.Exit(0)
	}
	runDaemon(w)
}

// registerFolders is the LOCA-27 opt-in registration: `agenty watch <folder>…`
// appends the folder to WATCH_SCAN_DIRS in the conf — the registration IS the
// scan-dir list, so a folder nobody registered is invisible to every
// discovery path (the 2026-12-08 doop incident). Append semantics: existing
// entries and trailing comments survive; re-registering an already-watched
// folder is a no-op ("already watched"); the conf is only rewritten when
// something was actually added. Byte-for-byte identical to the oracle's
// register_folders() (watch.sh) — the CLI-parity block in
// tests/go-status-parity.sh pins exit codes, stdout and conf bytes: relative
// paths resolve against the cwd, trailing slashes are stripped, a missing
// folder dies BEFORE any write, and the value stays double-quoted with the
// original trailing comment preserved.
// watchPauseText / watchResumeText — the watcher's pause and resume notices
// (LOCA-101). The words stay identical in every world; colour rides R4's one
// gate, so a piped or scripted run reads today's bytes exactly: the command
// that undoes the pause in the action amber, the resumed state in healthy
// sage (docs/PLAN-cli-ux-guidance.md §2 R4).
func watchPauseText(target string) string {
	return fmt.Sprintf("watcher will skip %s — resume with: %s", target, amber("agenty watch --resume "+target))
}

func watchResumeText(target string) string {
	return sage(fmt.Sprintf("watcher will manage %s again", target))
}

func registerFolders(folders []string) {
	home := os.Getenv("HOME")
	confPath := envStr("AGENTY_CONFIG", filepath.Join(home, ".config", "agenty", "watch.conf"))
	norm := make([]string, 0, len(folders))
	for _, f := range folders {
		p := f
		if !strings.HasPrefix(p, "/") {
			wd, err := os.Getwd()
			if err != nil {
				die("not a directory: " + f)
			}
			p = wd + "/" + p
		}
		for len(p) > 1 && strings.HasSuffix(p, "/") {
			p = p[:len(p)-1]
		}
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			die("not a directory: " + f)
		}
		norm = append(norm, p)
	}
	var lines []string
	if b, err := os.ReadFile(confPath); err == nil {
		// mapfile semantics: a trailing newline does not add an empty line.
		lines = strings.Split(string(b), "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
	}
	idx := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "WATCH_SCAN_DIRS=") {
			idx = i
			break
		}
	}
	changed := false
	for _, p := range norm {
		if idx >= 0 {
			line := lines[idx]
			tail := line[len("WATCH_SCAN_DIRS="):]
			var value, rest string
			if strings.HasPrefix(tail, `"`) {
				v := tail[1:]
				if j := strings.Index(v, `"`); j >= 0 {
					value = v[:j]
					rest = tail[1+j+1:] // everything after the closing quote
				} else {
					value = v // unclosed quote — the whole tail is the value
					rest = ""
				}
			} else if j := strings.Index(tail, " "); j >= 0 {
				value = tail[:j]
				rest = tail[j:]
			} else {
				value = tail
				rest = ""
			}
			dup := false
			for _, d := range strings.Fields(value) {
				if d == p {
					dup = true
					break
				}
			}
			if dup {
				// LOCA-101: meta in the faint colour — piped runs stay plain.
				fmt.Printf("already watched: %s\n", dim(p))
				continue
			}
			if value != "" {
				value += " " + p
			} else {
				value = p
			}
			lines[idx] = `WATCH_SCAN_DIRS="` + value + `"` + rest
			changed = true
			fmt.Printf("watching %s\n", sage(p))
		} else {
			// no WATCH_SCAN_DIRS line yet — create one (the first folder wins)
			lines = append(lines, `WATCH_SCAN_DIRS="`+p+`"`)
			idx = len(lines) - 1
			changed = true
			fmt.Printf("watching %s\n", sage(p))
		}
	}
	if changed {
		tmp := confPath + ".tmp." + strconv.Itoa(os.Getpid())
		var buf strings.Builder
		for _, l := range lines {
			buf.WriteString(l)
			buf.WriteString("\n")
		}
		if err := os.WriteFile(tmp, []byte(buf.String()), 0o644); err != nil {
			die("cannot write conf: " + err.Error())
		}
		if err := os.Rename(tmp, confPath); err != nil {
			os.Remove(tmp)
			die("cannot write conf: " + err.Error())
		}
	}
}

// lockWatcherDaemon acquires the daemon's lock file: flock it; when another
// watcher owns it, list the holders and die; on success park the descriptor
// in w.lockFH so the GC keeps it alive for the daemon's whole life. The park
// is load-bearing (LOCA-192): the acquisition local goes dead right after the
// flock, and Go's os.File finalizer closes the descriptor when the object
// becomes unreachable — measured live 2026-12-21 the fd existed at startup
// and was gone within 12 seconds, silently releasing the "another watcher is
// already running" guard.
//
// exec 9>"$LOCK_FILE"; flock -n 9. Go's os.OpenFile sets FD_CLOEXEC, so
// spawned children never inherit the lock (the oracle needs 9>&- for the
// same reason — the VODO-130 fix).
func lockWatcherDaemon(w *watcher) {
	lock, err := os.OpenFile(w.cfg.LockFile, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		die("cannot open lock file: " + w.cfg.LockFile)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		// Distinguish a real second daemon from an orphaned lock holder (e.g. a
		// tmux server that inherited the lock fd from a previous daemon
		// generation): the latter keeps the flock alive after its daemon is
		// gone and blocks every restart. List the holders so the operator can
		// close fd 9 in them (gdb 'call (int)close(9)') or kill the holder.
		var holders strings.Builder
		dirs, _ := filepath.Glob("/proc/[0-9]*/fd")
		sort.Strings(dirs)
		for _, d := range dirs {
			ents, err := os.ReadDir(d)
			if err != nil {
				continue // [[ -r "$d" ]] || continue
			}
			hit := false
			for _, e := range ents {
				if tgt, err := os.Readlink(filepath.Join(d, e.Name())); err == nil && strings.Contains(tgt, "watch.lock") {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			hpid := strings.TrimSuffix(strings.TrimPrefix(d, "/proc/"), "/fd")
			cl, _ := os.ReadFile("/proc/" + hpid + "/cmdline")
			s := strings.ReplaceAll(string(cl), "\x00", " ")
			if len(s) > 60 {
				s = s[:60] // head -c 60
			}
			holders.WriteString(fmt.Sprintf("pid %s (%s), ", hpid, s))
		}
		hs := holders.String()
		if hs == "" {
			hs = "none scannable; held by a process outside /proc access"
		}
		die(fmt.Sprintf("another watcher is already running (lock: %s) — lock holders: %s", w.cfg.LockFile, hs))
	}
	w.lockFH = lock
}

// runDaemon is the oracle's daemon tail (watch.sh 2383–2408): flock the lock
// file, list the holders when another watcher owns it, trap TERM/INT, probe
// the engine ceiling once, log the startup line and loop one_pass.
func runDaemon(w *watcher) {
	lockWatcherDaemon(w)

	// LOCA-175: heal the per-restart prompt-file residue before anything
	// else — the flock above proves the previous run is gone, so its
	// recorded prompt files are safe to remove; this run's own paths are
	// recorded right after the sweep (order matters — see prompt_files.go).
	sweepAndRecordPromptFiles(w, time.Now())

	// trap 'log "*" "watcher stopping (signal)"; exit 0' TERM INT
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		w.log("*", "watcher stopping (signal)")
		os.Exit(0)
	}()

	w.computeSessCap() // so the startup line reports the live ceiling
	mode := w.cfg.NewSessionMode
	if mode == "" {
		mode = "interactive"
	}
	// LOCA-74: the engine tail is shared with the status table — the endpoint
	// field names the resolved registry id (only when one resolved); the
	// override/default paths keep today's byte-identical startup line. The
	// bracket carries its own leading space (statusEngineParts) — no extra
	// separator here, or the default line would grow a double space.
	epField, bracket := w.statusEngineParts()
	w.log("*", fmt.Sprintf("watcher started (poll=%ds dry=%d mode=%s%s concurrency cap=%d%s)",
		w.cfg.Poll, w.dry, mode, epField, w.sessCap, bracket))
	for {
		w.onePass()
		if w.cfg.Poll > 0 {
			time.Sleep(time.Duration(w.cfg.Poll) * time.Second)
		}
	}
}

// ---------------------------------------------------------------------------
// config — precedence: watch.conf > environment > built-ins (watch.sh lines
// 91–215: the ${VAR:-default} chain runs first, `source "$LC_CONF"` last and
// therefore wins). The conf parser covers the documented conf shape (simple
// KEY=VALUE assignments, optional quoting, $HOME expansion in double quotes,
// trailing comments); arbitrary bash in a conf file is a Phase 1 concern.
// ---------------------------------------------------------------------------

type cfg struct {
	// paths
	LCState       string // $HOME/.local/state/agenty (watch.sh 73 — fixed, no env override)
	WatchStateDir string // $LCState/watch
	BoardMCPCfg   string
	BoardMap      string
	VLLMURL       string
	ScanDirs      string
	HandoffName   string
	AgentyBin     string // AGENTY_BIN (71) — the wrapper a spawn execs
	PromptDir     string // AGENTY_CONFIG_DIR (75) — prompt-continue/pull live here
	LogFile       string // $LCState/watch.log (77)
	LockFile      string // $LCState/watch.lock.gen2 (88)

	// resolved in main() from PromptDir (or the builtin-prompt temp fallback)
	PromptContinueFile string
	PromptPullFile     string

	// --project <dir> filter (a CLI flag, not an env var — watch.sh line 238)
	ProjectFilter string

	// numeric knobs (bash arithmetic ints; a non-numeric conf value reads as
	// 0 here — the oracle would die on the arithmetic instead, which is fine:
	// the conf is operator-controlled)
	Poll               int
	RotateCooldown     int
	RotateGrace        int
	SpawnCooldown      int
	SpawnBackoffMax    int
	IdleSamples        int
	TopIdleSamples     int
	DoneCooldown       int
	StuckMin           int
	StallMin           int
	FastDoneMin        int
	InterruptMin       int
	BoardREST          int
	BoardEmptyCooldown int
	AutoparkStreak     int
	AutoparkRetry      int
	AutoparkRetryMax   int
	Preempt            int
	MinFreeMemKB       int
	VerifyFreshWindow  int // WATCH_VERIFY_FRESH_WINDOW (inline default 120, watch.sh 1321)
	SendChunk          int // LC_SEND_CHUNK clamped to [64,12000] (1086–1091)
	MsgRedeliverMin    int // WATCH_MSG_REDELIVER_MIN (default 300) — LOCA-135: the operator-message redelivery backoff floor
	ContextTTLMin      int // WATCH_CONTEXT_TTL_MINUTES (default 15) — LOCA-190: the context digest's staleness window

	// string knobs
	DryRun              int // WATCH_DRY_RUN, used as 0/1
	NewSessionMode      string
	AllowAttached       int
	Priority            string
	PriorityDefault     string
	MaxSessions         string // "auto" or an int
	MaxSessionsFallback string
	BoardAPI            string
	ContextMode         string // WATCH_CONTEXT ("off" = the digest kill switch) — LOCA-190

	sendChunkRaw string // LC_SEND_CHUNK before the clamp
}

func envInt(key string, def int) int {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if n, err := atoiSafe(v); err == nil {
			return n
		}
	}
	return def
}

func envStr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

func atoiSafe(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	n := 0
	neg := false
	i := 0
	if s[0] == '-' || s[0] == '+' {
		neg = s[0] == '-'
		i = 1
	}
	if i >= len(s) {
		return 0, fmt.Errorf("no digits")
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-digit in %q", s)
		}
		n = n*10 + int(s[i]-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}

func loadCfg() cfg {
	home := os.Getenv("HOME")
	c := cfg{
		LCState:             filepath.Join(home, ".local", "state", "agenty"),
		BoardMCPCfg:         envStr("WATCH_BOARD_MCP_CFG", filepath.Join(home, ".config", "agenty", "mcp-keep.json")),
		BoardMap:            envStr("WATCH_BOARD_MAP", filepath.Join(home, ".config", "agenty", "paca-projects.json")),
		VLLMURL:             envStr("AGENTY_VLLM_URL", "http://localhost:8000"),
		ScanDirs:            envStr("WATCH_SCAN_DIRS", filepath.Join(home, "work")),
		HandoffName:         envStr("WATCH_HANDOFF_NAME", "HANDOFF.md"),
		AgentyBin:           envStr("AGENTY_BIN", filepath.Join(home, ".local", "bin", "agenty")),
		PromptDir:           envStr("AGENTY_CONFIG_DIR", filepath.Join(home, ".config", "agenty")),
		Poll:                envInt("WATCH_POLL", 20),
		RotateCooldown:      envInt("WATCH_ROTATE_COOLDOWN", 60),
		RotateGrace:         envInt("WATCH_ROTATE_GRACE", 180),
		SpawnCooldown:       envInt("WATCH_SPAWN_COOLDOWN", 300),
		SpawnBackoffMax:     envInt("WATCH_SPAWN_BACKOFF_MAX", 1800),
		IdleSamples:         envInt("WATCH_IDLE_SAMPLES", 10),
		TopIdleSamples:      envInt("WATCH_TOP_IDLE_SAMPLES", 3),
		DoneCooldown:        envInt("WATCH_DONE_COOLDOWN", 1800),
		StuckMin:            envInt("WATCH_STUCK_MIN", 10),
		StallMin:            envInt("WATCH_STALL_MIN", 120),
		FastDoneMin:         envInt("WATCH_FAST_DONE_MIN", 3),
		InterruptMin:        envInt("WATCH_INTERRUPT_MIN", 10),
		BoardREST:           envInt("WATCH_BOARD_REST", 1),
		BoardEmptyCooldown:  envInt("WATCH_BOARD_EMPTY_COOLDOWN", 900),
		AutoparkStreak:      envInt("WATCH_AUTOPARK_STREAK", 3),
		AutoparkRetry:       envInt("WATCH_AUTOPARK_RETRY", 7200),
		AutoparkRetryMax:    envInt("WATCH_AUTOPARK_RETRY_MAX", 86400),
		Preempt:             envInt("WATCH_PREEMPT", 1),
		MinFreeMemKB:        envInt("WATCH_MIN_FREE_MEM_KB", 8000000),
		VerifyFreshWindow:   envInt("WATCH_VERIFY_FRESH_WINDOW", 120),
		MsgRedeliverMin:     envInt("WATCH_MSG_REDELIVER_MIN", 300),
		ContextTTLMin:       envInt("WATCH_CONTEXT_TTL_MINUTES", 15),
		DryRun:              envInt("WATCH_DRY_RUN", 0),
		NewSessionMode:      envStr("WATCH_NEW_SESSION_MODE", ""),
		AllowAttached:       envInt("WATCH_ALLOW_ATTACHED_ROTATION", 0),
		Priority:            envStr("WATCH_PRIORITY", ""),
		PriorityDefault:     envStr("WATCH_PRIORITY_DEFAULT", "5"),
		MaxSessions:         envStr("WATCH_MAX_SESSIONS", "auto"),
		MaxSessionsFallback: envStr("WATCH_MAX_SESSIONS_FALLBACK", "3"),
		BoardAPI:            envStr("WATCH_BOARD_API", ""),
		ContextMode:         envStr("WATCH_CONTEXT", ""),
		sendChunkRaw:        "6000",
	}
	c.WatchStateDir = filepath.Join(c.LCState, "watch")
	c.LogFile = filepath.Join(c.LCState, "watch.log")
	c.LockFile = filepath.Join(c.LCState, "watch.lock.gen2")
	if v, ok := os.LookupEnv("LC_SEND_CHUNK"); ok && v != "" {
		c.sendChunkRaw = v
	}

	// conf file (sourced last in the oracle → wins over env and defaults)
	confPath := envStr("AGENTY_CONFIG", filepath.Join(home, ".config", "agenty", "watch.conf"))
	if b, err := os.ReadFile(confPath); err == nil {
		applyConf(&c, string(b))
	}

	// LC_SEND_CHUNK clamp (watch.sh 1086–1091 — runs after the conf is
	// sourced, so the conf value clamps too): non-numeric or < 64 → 64,
	// > 12000 → 12000.
	if !isNonNegInt(c.sendChunkRaw) {
		c.SendChunk = 64
	} else {
		n, _ := strconv.Atoi(c.sendChunkRaw)
		if n < 64 {
			n = 64
		}
		if n > 12000 {
			n = 12000
		}
		c.SendChunk = n
	}
	return c
}

// applyConf parses simple KEY=VALUE assignments (the seeded watch.conf shape)
// and overrides the config. Quoted values keep their content ($HOME is
// expanded in double quotes, as bash does); unquoted values end at a
// whitespace-preceded `#` comment.
func applyConf(c *cfg, text string) {
	vals := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		if !isIdent(key) {
			continue
		}
		vals[key] = confValue(strings.TrimSpace(line[eq+1:]))
	}
	setStrConf(c, vals)
	if v, ok := vals["LC_SEND_CHUNK"]; ok {
		c.sendChunkRaw = v
	}
}

func setStrConf(c *cfg, vals map[string]string) {
	s := func(k string, dst *string) {
		if v, ok := vals[k]; ok {
			*dst = v
		}
	}
	i := func(k string, dst *int) {
		if v, ok := vals[k]; ok {
			if n, err := atoiSafe(v); err == nil {
				*dst = n
			} else {
				*dst = 0
			}
		}
	}
	s("WATCH_SCAN_DIRS", &c.ScanDirs)
	s("WATCH_HANDOFF_NAME", &c.HandoffName)
	s("WATCH_NEW_SESSION_MODE", &c.NewSessionMode)
	s("WATCH_BOARD_API", &c.BoardAPI)
	s("WATCH_BOARD_MCP_CFG", &c.BoardMCPCfg)
	s("WATCH_BOARD_MAP", &c.BoardMap)
	s("WATCH_CONTEXT", &c.ContextMode)
	s("WATCH_PRIORITY", &c.Priority)
	s("WATCH_PRIORITY_DEFAULT", &c.PriorityDefault)
	s("WATCH_MAX_SESSIONS", &c.MaxSessions)
	s("WATCH_MAX_SESSIONS_FALLBACK", &c.MaxSessionsFallback)
	i("WATCH_ROTATE_COOLDOWN", &c.RotateCooldown)
	i("WATCH_ROTATE_GRACE", &c.RotateGrace)
	i("WATCH_SPAWN_COOLDOWN", &c.SpawnCooldown)
	i("WATCH_SPAWN_BACKOFF_MAX", &c.SpawnBackoffMax)
	i("WATCH_IDLE_SAMPLES", &c.IdleSamples)
	i("WATCH_TOP_IDLE_SAMPLES", &c.TopIdleSamples)
	i("WATCH_DONE_COOLDOWN", &c.DoneCooldown)
	i("WATCH_STUCK_MIN", &c.StuckMin)
	i("WATCH_STALL_MIN", &c.StallMin)
	i("WATCH_FAST_DONE_MIN", &c.FastDoneMin)
	i("WATCH_INTERRUPT_MIN", &c.InterruptMin)
	i("WATCH_BOARD_REST", &c.BoardREST)
	i("WATCH_BOARD_EMPTY_COOLDOWN", &c.BoardEmptyCooldown)
	i("WATCH_AUTOPARK_STREAK", &c.AutoparkStreak)
	i("WATCH_AUTOPARK_RETRY", &c.AutoparkRetry)
	i("WATCH_AUTOPARK_RETRY_MAX", &c.AutoparkRetryMax)
	i("WATCH_PREEMPT", &c.Preempt)
	i("WATCH_MIN_FREE_MEM_KB", &c.MinFreeMemKB)
	i("WATCH_ALLOW_ATTACHED_ROTATION", &c.AllowAttached)
	i("WATCH_VERIFY_FRESH_WINDOW", &c.VerifyFreshWindow)
	i("WATCH_MSG_REDELIVER_MIN", &c.MsgRedeliverMin)
	i("WATCH_CONTEXT_TTL_MINUTES", &c.ContextTTLMin)
	if v, ok := vals["WATCH_DRY_RUN"]; ok {
		if n, err := atoiSafe(v); err == nil {
			c.DryRun = n
		} else {
			c.DryRun = 0
		}
	}
	if v, ok := vals["WATCH_POLL"]; ok {
		if n, err := atoiSafe(v); err == nil {
			c.Poll = n
		} else {
			c.Poll = 0
		}
	}
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (i > 0 && ch >= '0' && ch <= '9') {
			continue
		}
		return false
	}
	return true
}

func confValue(v string) string {
	home := os.Getenv("HOME")
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') {
		q := v[0]
		if end := strings.IndexByte(v[1:], q); end >= 0 {
			inner := v[1 : 1+end]
			if q == '"' {
				inner = expandHome(inner, home)
			}
			return inner
		}
	}
	// unquoted: strip a whitespace-preceded trailing comment, then $HOME
	if i := strings.Index(v, " #"); i >= 0 {
		v = v[:i]
	}
	v = strings.TrimRight(v, " \t")
	return expandHome(v, home)
}

func expandHome(s, home string) string {
	s = strings.ReplaceAll(s, "$HOME", home)
	s = strings.ReplaceAll(s, "${HOME}", home)
	if strings.HasPrefix(s, "~/") {
		s = home + s[1:]
	}
	return s
}
