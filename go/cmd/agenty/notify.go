package main

// The notification event stream (LOCA-124, docs/PLAN-notifications.md §2.1).
//
// The daemon and the watchers already know when something happened; today
// that knowledge is prose in watch.log and reaches nobody. This file adds the
// stream: ONE JSON line per notable event appended to
// ~/.local/state/agenty/events.log — the single source both delivery
// channels (browser in-tab LOCA-126, email SMTP LOCA-127) read, and that the
// CLI and the web UI can tail.
//
// Every line carries all eight fields, always present (no omitempty — a
// consumer may rely on the key being there, even when the value is ""):
//
//	ts       — RFC3339 UTC, the emission instant
//	kind     — one of the v1 kinds below (the vocabulary both channels filter on)
//	severity — info | warn | critical (defaulted per kind)
//	project  — the project folder's base name, "*" for machine-wide lines
//	task     — LOCA-n when known, "" otherwise
//	title    — short human line
//	detail   — the context (counts, gates, reasons)
//	source   — watch | maintenance | ui | cli
//
// Emission is ADDITIVE and FAILURE-ISOLATED. Every daemon call site drops the
// emitter's error (watcher.notifyEv); a dry-run or --status pass never emits;
// and automatic emission is gated on the config file existing
// (~/.config/agenty/notify.conf — seeded by install.sh, by the panel's config
// API on first read, or by hand): a machine that never opted into
// notifications grows no stream file, which also keeps the Go parity harnesses'
// state snapshots byte-identical to the oracle's (tests/go-status-parity.sh
// hashes every file under $HOME/.local/state). The explicit CLI
// (`agenty notify emit`) is the operator speaking and is never gated.
//
// Rotation: the file is size-capped (1 MiB; AGENTY_NOTIFY_MAX_BYTES overrides)
// and rotated like a journal — at the cap the file becomes events.log.1
// (replacing the previous backup generation) and a fresh one starts, so the
// stream bounds itself at two files. Rotation happens before the append, and
// a failed rename or write never breaks the surrounding decision.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// notifyDefaultMaxBytes is the events.log size cap before rotation.
	notifyDefaultMaxBytes = 1 << 20 // 1 MiB

	// notifyTemplate is the byte-identical mirror of the tracked
	// config/notify.template.conf (go:embed cannot cross the go/ module
	// boundary, so the copy is pinned instead — TestNotifyTemplateMatchesTrackedFile
	// fails the build when the two drift).
	notifyTemplate = `# agenty notifications — machine config (~/.config/agenty/notify.conf)
#
# Seeded from this template by install.sh (and by the panel's config API on
# first read) only when missing — never overwritten. The notification
# channels (browser in-tab, email SMTP) and their shared filter read this
# file; the event stream itself (~/.local/state/agenty/events.log) needs
# no configuration.
#
# Secrets live HERE and only here: the file is mode 0600, this tracked
# template carries <REPLACE_ME:...> placeholders, and the web UI masks the
# password on every read. Never commit a filled-in copy.

# Browser channel — 1 = show in-tab notifications while a web UI tab is open.
NOTIFY_BROWSER_ENABLED=0

# Email channel — 1 = send the filtered events by SMTP (needs the knobs below).
NOTIFY_EMAIL_ENABLED=0
NOTIFY_SMTP_HOST="<REPLACE_ME:smtp host, e.g. smtp.example.com>"
NOTIFY_SMTP_PORT=587
NOTIFY_SMTP_SECURITY=starttls
NOTIFY_SMTP_FROM="<REPLACE_ME:from address, e.g. agenty@example.com>"
NOTIFY_SMTP_TO="<REPLACE_ME:recipients, comma-separated>"
NOTIFY_SMTP_PASSWORD="<REPLACE_ME:smtp password>"

# Comma-separated event kinds the channels deliver (empty = every kind).
# Defaults to the kinds that need a human: blocked tasks, an exhausted
# queue, stalled sessions, engine failures, watcher errors, failed deploys.
NOTIFY_FILTER_KINDS=task.blocked,queue.exhausted,session.stalled,engine.down,watcher.error,deploy.failed
`
)

// notifyEvent is one line of the stream. Field order is the JSON order —
// both channels and the CLI read lines as-is, and the shape is stable for
// them (a pinned line shape lives in notify_test.go).
type notifyEvent struct {
	TS       string `json:"ts"`
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Project  string `json:"project"`
	Task     string `json:"task"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	Source   string `json:"source"`
}

// notifyKindSpec is one kind's fixed severity and what it means.
type notifyKindSpec struct {
	Sev string
	Doc string
}

// notifyKinds is the v1 vocabulary (LOCA-124's acceptance list). Unknown
// kinds are refused by the emitter: a typo in a call site must not silently
// invent a new stream dialect.
var notifyKinds = map[string]notifyKindSpec{
	"task.blocked":      {"critical", "a task sits in Blocked waiting for a human"},
	"task.done":         {"info", "a session completed its task (done marker consumed)"},
	"queue.exhausted":   {"warn", "the board has no workable task for the project"},
	"session.stalled":   {"warn", "a session shows no markers and no conversation activity"},
	"session.reclaimed": {"info", "the daemon reclaimed a stuck or stalled session"},
	"engine.down":       {"critical", "the inference engine stopped answering"},
	"engine.up":         {"info", "the inference engine answers again"},
	"watcher.error":     {"warn", "a watcher engine hit an error it could not recover from"},
	"deploy.failed":     {"critical", "an install/deploy step failed"},
}

// notifySources is the closed set of emitters; "cli" exists for the manual
// `agenty notify emit` and anything an operator scripts against it.
var notifySources = []string{"watch", "maintenance", "ui", "cli"}

func notifyKindKnown(kind string) bool {
	_, ok := notifyKinds[kind]
	return ok
}

func notifySourceKnown(src string) bool {
	for _, s := range notifySources {
		if s == src {
			return true
		}
	}
	return false
}

// notifyConfPath is the gate: automatic emission runs only when this file
// exists (install.sh seeds it; the panel seeds it on first read).
func notifyConfPath() string {
	return filepath.Join(panelConfigDir(), "notify.conf")
}

func notifyEventsPath(c cfg) string {
	return filepath.Join(c.LCState, "events.log")
}

// notifyEngineStatePath is the last-known engine health ("1" up, "0" down),
// so engine.down/up fire only on transitions a human could have observed.
func notifyEngineStatePath(c cfg) string {
	return filepath.Join(c.WatchStateDir, "engine.state")
}

// notifyEnabled reports whether automatic emission is opted in.
func notifyEnabled() bool {
	_, err := os.Stat(notifyConfPath())
	return err == nil
}

// notifyMaxBytes resolves the rotation cap (AGENTY_NOTIFY_MAX_BYTES, positive
// ints only; anything else falls back to the 1 MiB default).
func notifyMaxBytes() int {
	if v := os.Getenv("AGENTY_NOTIFY_MAX_BYTES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return notifyDefaultMaxBytes
}

// notifyEmit appends one event line to the stream. force=true skips the
// config gate (the explicit CLI). The returned error is for the CLI and the
// unit tests only — daemon call sites drop it (failure isolation): a broken
// stream never breaks a rotation.
func notifyEmit(c cfg, ev notifyEvent, force bool) error {
	if ev.Kind == "" {
		return fmt.Errorf("notify: kind is required")
	}
	if !notifyKindKnown(ev.Kind) {
		return fmt.Errorf("notify: unknown kind %q (known: %s)", ev.Kind, strings.Join(notifyKindList(), ", "))
	}
	if ev.TS == "" {
		ev.TS = time.Now().UTC().Format(time.RFC3339)
	}
	if ev.Severity == "" {
		ev.Severity = notifyKinds[ev.Kind].Sev
	}
	if !notifySourceKnown(ev.Source) {
		return fmt.Errorf("notify: unknown source %q (known: %s)", ev.Source, strings.Join(notifySources, ", "))
	}
	if !force && !notifyEnabled() {
		return nil // gated: no config, no stream
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	path := notifyEventsPath(c)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Rotate before appending: at the cap the file becomes the single backup
	// generation and the next append starts a fresh one.
	if st, err := os.Stat(path); err == nil && st.Size() >= int64(notifyMaxBytes()) {
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(string(b) + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// LOCA-127: the email channel consumes the stream at its source — every
	// appended event (a daemon decision, an engine transition, the deploy
	// step's CLI emit) gets its delivery attempt here. Failure-isolated like
	// the stream write itself: notifyEmailDeliver audits its own outcome to
	// watch.log and never returns an error, so a broken mail path cannot
	// turn a successful append into a failed decision.
	notifyEmailDeliver(c, ev)
	return nil
}

// notifyTail returns the last n parsed events, oldest first, plus the count of
// corrupt lines skipped. A crash mid-write can leave one corrupt tail line;
// skipping it honestly beats failing the whole read (the CLI prints the
// count, the UI surfaces it as "skipped"). An absent file is the not-yet-
// eventful state, not an error.
func notifyTail(c cfg, n int) ([]notifyEvent, int, error) {
	b, err := os.ReadFile(notifyEventsPath(c))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	events := make([]notifyEvent, 0, n)
	skipped := 0
	for i := len(lines) - 1; i >= 0 && len(events) < n; i-- {
		ln := strings.TrimSpace(lines[i])
		if ln == "" {
			continue
		}
		var ev notifyEvent
		if json.Unmarshal([]byte(ln), &ev) != nil {
			skipped++
			continue
		}
		events = append(events, ev)
	}
	// events came newest-first; flip to file order (oldest first).
	for l, r := 0, len(events)-1; l < r; l, r = l+1, r-1 {
		events[l], events[r] = events[r], events[l]
	}
	return events, skipped, nil
}

// notifyEngine is the engine-health transition tracker (called from onePass
// after updateIdleRun, with the watcher's vllmUp verdict). engine.down/up fire
// ONLY on flips between known states: the first pass records the state without
// emitting (an unobserved baseline is not news), and a corrupt/absent state
// file resets it. Gated on notify.conf before ANY write — an unconfigured
// machine grows no state file at all.
func notifyEngine(c cfg, up bool) {
	if !notifyEnabled() {
		return
	}
	path := notifyEngineStatePath(c)
	cur := "0"
	if up {
		cur = "1"
	}
	prev := ""
	if b, err := os.ReadFile(path); err == nil {
		prev = strings.TrimSpace(string(b))
	}
	if (prev == "0" || prev == "1") && prev != cur {
		ev := notifyEvent{
			Kind:    "engine.up",
			Project: "*",
			Source:  "watch",
			Title:   "engine answering again",
			Detail:  fmt.Sprintf("the engine health read succeeds again (endpoint %s)", c.VLLMURL),
		}
		if !up {
			ev.Kind = "engine.down"
			ev.Title = "engine unreachable"
			ev.Detail = fmt.Sprintf("the engine health read failed (endpoint %s) — the spawn gate falls back to the configured session cap", c.VLLMURL)
		}
		_ = notifyEmit(c, ev, false)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
		_ = os.WriteFile(path, []byte(cur+"\n"), 0o644)
	}
}

// notifyEv is the daemon's emission helper: the quiet/dry guards live here so
// no call site can forget them, and the error is dropped (failure isolation —
// the decision that found the event is what matters, never the stream write).
func (w *watcher) notifyEv(kind, project, task, title, detail string) {
	if w.quiet == 1 || w.dry == 1 {
		return
	}
	_ = notifyEmit(w.cfg, notifyEvent{
		Kind:    kind,
		Project: project,
		Task:    task,
		Title:   title,
		Detail:  detail,
		Source:  "watch",
	}, false)
}

// notifyMarkerFields reads the done marker's last_task= and reason= fields, so
// a task.done event can name what finished. Best-effort: an unreadable marker
// yields empty strings and the event still fires.
func notifyMarkerFields(path string) (task, reason string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	for _, raw := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(raw)
		if v, ok := strings.CutPrefix(t, "last_task="); ok {
			if v = strings.TrimSpace(v); v != "" && v != "none" {
				task = v
			}
		}
		if v, ok := strings.CutPrefix(t, "reason="); ok {
			reason = strings.TrimSpace(v)
		}
	}
	return task, reason
}

// notifyKindList is the sorted kind vocabulary (usage text, CLI output).
func notifyKindList() []string {
	out := make([]string, 0, len(notifyKinds))
	for k := range notifyKinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// notifyFilterKinds parses the NOTIFY_FILTER_KINDS knob into the effective
// kind list. Empty parts are dropped; an EMPTY LIST means "every kind" — the
// knob's documented contract, which the channels resolve to notifyKindList.
// Unknown kinds stay in the list rather than being refused: the emitter never
// produces them, so a stale entry matches nothing instead of breaking the
// read (the settings screen owns validation of what it writes).
func notifyFilterKinds(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// notifyUsage prints the CLI help and exits (toolsUsage's convention: help on
// stderr, exit 1 — the oracle's usage text is pinned by the parity harnesses
// and stays untouched; notify is a Go-only subcommand like panel/tools/ui).
func notifyUsage() {
	fmt.Fprintln(os.Stderr, `usage: agenty notify <emit|tail|kinds>
  emit   append one event to the stream (never gated — the explicit CLI is
         the operator speaking). Options:
           --kind <k>         required; one of: `+strings.Join(notifyKindList(), ", ")+`
           --severity <s>     info|warn|critical (default: the kind's fixed severity)
           --project <name>    project base name (default "")
           --task <id>         task id when known (default "")
           --title <text>      short human line (default "")
           --detail <text>     context (default "")
           --source <s>        watch|maintenance|ui|cli (default cli)
  tail   print the last N stream lines as JSON, oldest first (default 20;
         corrupt lines are skipped and counted on stderr)
           -n <count>
  kinds  list the event vocabulary with severities`)
	os.Exit(1)
}

func notifyMain(args []string) {
	printBannerOnce()
	if len(args) == 0 {
		notifyUsage()
	}
	switch args[0] {
	case "emit":
		notifyCmdEmit(args[1:])
	case "tail":
		notifyCmdTail(args[1:])
	case "kinds":
		notifyCmdKinds(args[1:])
	case "-h", "--help", "help":
		notifyUsage()
	default:
		fmt.Fprintf(os.Stderr, "agenty notify: unknown subcommand %q\n", args[0])
		notifyUsage()
	}
}

func notifyCmdEmit(args []string) {
	c := loadCfg()
	var kind, severity, project, task, title, detail, source string
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() string {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "agenty notify emit: %s requires a value\n", a)
				os.Exit(2)
			}
			return args[i+1]
		}
		switch a {
		case "--kind":
			kind = val()
			i++
		case "--severity":
			severity = val()
			i++
		case "--project":
			project = val()
			i++
		case "--task":
			task = val()
			i++
		case "--title":
			title = val()
			i++
		case "--detail":
			detail = val()
			i++
		case "--source":
			source = val()
			i++
		default:
			fmt.Fprintf(os.Stderr, "agenty notify emit: unknown option %q\n", a)
			os.Exit(2)
		}
	}
	if kind == "" {
		fmt.Fprintln(os.Stderr, "agenty notify emit: --kind is required")
		os.Exit(2)
	}
	if source == "" {
		source = "cli"
	}
	// notifyEmit validates kind + source and defaults the severity; force=true
	// because the CLI is explicit operator intent, never the gated daemon path.
	if err := notifyEmit(c, notifyEvent{
		Kind: kind, Severity: severity, Project: project, Task: task,
		Title: title, Detail: detail, Source: source,
	}, true); err != nil {
		fmt.Fprintf(os.Stderr, "agenty notify emit: %v\n", err)
		os.Exit(1)
	}
}

func notifyCmdTail(args []string) {
	n := 20
	for i := 0; i < len(args); i++ {
		if args[i] == "-n" && i+1 < len(args) {
			v, err := strconv.Atoi(args[i+1])
			if err != nil || v < 1 {
				fmt.Fprintln(os.Stderr, "agenty notify tail: -n wants a positive integer")
				os.Exit(2)
			}
			n = v
			i++
		} else {
			fmt.Fprintf(os.Stderr, "agenty notify tail: unknown argument %q\n", args[i])
			os.Exit(2)
		}
	}
	c := loadCfg()
	events, skipped, err := notifyTail(c, n)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agenty notify tail: %v\n", err)
		os.Exit(1)
	}
	for _, ev := range events {
		b, _ := json.Marshal(ev)
		fmt.Println(string(b))
	}
	if skipped > 0 {
		fmt.Fprintf(os.Stderr, "agenty notify tail: skipped %d corrupt line(s)\n", skipped)
	}
}

func notifyCmdKinds(args []string) {
	if len(args) > 0 {
		fmt.Fprintf(os.Stderr, "agenty notify kinds: takes no arguments\n")
		os.Exit(2)
	}
	for _, k := range notifyKindList() {
		spec := notifyKinds[k]
		fmt.Printf("%-18s %-9s %s\n", k, spec.Sev, spec.Doc)
	}
}
