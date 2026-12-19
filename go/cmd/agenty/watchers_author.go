package main

// Custom watchers — CLI authoring face (LOCA-55, PLAN-custom-watchers §5):
// `agenty watchers add|edit|remove` creates and maintains definitions under
// watchers.d through the SAME validator the engine loads them with
// (cwValidateVals — one validator, both faces; LOCA-56's panel runs through
// it too), so no face can drift from another. Every refusal happens BEFORE
// anything is written: a refused command writes no file and exits 1.
// Scripted (non-TTY) use never prompts — add/edit without a prompt source
// is refused with the usage line (the setup wizard's guard, LOCA-50). Edits
// back up like every other conf-writing face (.bak-pre-cli-*); remove keeps
// the state file for audit.

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// cwCLIBackupTag names the CLI's backups so an operator can tell at a glance
// which face wrote what (panel: .bak-pre-panel-, wizard: .bak-pre-wizard-).
const cwCLIBackupTag = ".bak-pre-cli-"

// cwKnownKeys is the --set allowlist: a key outside it is refused, never
// silently appended — a typo must not create a dead knob.
var cwKnownKeys = []string{"ENABLED", "SCHEDULE", "PROMPT", "DIR", "MODEL", "TIMEOUT_MIN", "MAX_LIVE", "RETRY_MIN"}

// cwRefuse prints the refusal to stderr and returns exit code 1. Nothing is
// written on any refusal path — the caller validates before it writes.
func cwRefuse(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "refused · "+format+"\n", a...)
	return 1
}

// cwRefuseUsage is cwRefuse with the usage line — for the refusals where the
// shape of the command is the problem (no name, missing required flag, no
// prompt source from a script).
func cwRefuseUsage(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "refused · "+format+"\n", a...)
	cwUsage()
	return 1
}

// cwArgs is one parsed authoring command line.
type cwArgs struct {
	pos     []string          // positionals — the watcher name
	vals    map[string]string // flag name (--dir, --schedule, --prompt-file, --prompt) → value
	sets    []string          // --set KEY=VALUE, in order
	unknown string            // first unusable flag ("" when every flag parsed)
}

// cwParseArgs walks args: --flag value or --flag=value both parse; --set is
// collected only when allowSet; everything else is positional. The first
// flag outside the known set (or a value flag missing its value) lands in
// unknown so the caller can refuse it with the usage line.
func cwParseArgs(args []string, allowSet bool) cwArgs {
	a := cwArgs{vals: map[string]string{}}
	valueFlags := map[string]bool{
		"--dir": true, "--schedule": true, "--prompt-file": true, "--prompt": true, "--set": true,
	}
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !strings.HasPrefix(tok, "--") {
			a.pos = append(a.pos, tok)
			continue
		}
		name, val, hasVal := strings.Cut(tok, "=")
		if !valueFlags[name] {
			a.unknown = "unknown flag " + tok
			return a
		}
		if name == "--set" && !allowSet {
			a.unknown = "--set is not valid for this subcommand"
			return a
		}
		if !hasVal {
			if i+1 >= len(args) {
				a.unknown = fmt.Sprintf("%s needs a value", name)
				return a
			}
			// a flag never swallows the NEXT flag as its value ("--dir
			// --schedule 6h" is a missing value, not dir="--schedule");
			// the one flag-ish value that parses, "--prompt -", does not
			// start with "--" so it passes this guard untouched.
			if strings.HasPrefix(args[i+1], "--") {
				a.unknown = fmt.Sprintf("%s needs a value", name)
				return a
			}
			i++
			val = args[i]
		}
		if name == "--set" {
			a.sets = append(a.sets, val)
			continue
		}
		a.vals[name] = val
	}
	return a
}

// cwExpandHome resolves a leading ~ to $HOME — the DIR flag is typed by a
// human; the conf format stores the absolute path bare.
func cwExpandHome(p string) string {
	home := os.Getenv("HOME")
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// cwPromptText resolves the prompt from the sources a face may offer, in
// order: --prompt-file <f>, --prompt - (stdin), $EDITOR on a terminal. It
// returns the text plus the refusal reason ("" when ok); needsUsage marks
// the refusals that also print the usage line — a scripted caller with no
// prompt source is the framework's "never prompts from a script" guard
// (the setup wizard's rule, LOCA-50). The editor branch works on a temp file
// and removes it: nothing is written to watchers.d from this function.
func cwPromptText(fileFlag, stdinFlag string, isTTY bool) (text, reason string, needsUsage bool) {
	if fileFlag != "" && stdinFlag != "" {
		return "", "choose one prompt source — --prompt-file <f> or --prompt -", false
	}
	if fileFlag != "" {
		b, err := os.ReadFile(fileFlag)
		if err != nil {
			return "", fmt.Sprintf("--prompt-file %s: %v", fileFlag, err), false
		}
		if len(strings.TrimSpace(string(b))) == 0 {
			return "", "prompt is empty — nothing written", false
		}
		return string(b), "", false
	}
	if stdinFlag != "" {
		if stdinFlag != "-" {
			return "", "--prompt takes only - (stdin)", false
		}
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Sprintf("stdin: %v", err), false
		}
		if len(strings.TrimSpace(string(b))) == 0 {
			return "", "prompt is empty — nothing written", false
		}
		return string(b), "", false
	}
	if !isTTY {
		return "", "no prompt source — pass --prompt-file <f>, --prompt - (stdin), or run on a terminal for $EDITOR", true
	}
	tmp, err := os.CreateTemp("", "agenty-watcher-prompt-*.md")
	if err != nil {
		return "", fmt.Sprintf("temp prompt: %v", err), false
	}
	tmpName := tmp.Name()
	tmp.Close()
	if err := cwRunEditor(tmpName); err != nil {
		os.Remove(tmpName)
		return "", fmt.Sprintf("%v — nothing written", err), false
	}
	b, err := os.ReadFile(tmpName)
	os.Remove(tmpName)
	if err != nil {
		return "", fmt.Sprintf("temp prompt: %v", err), false
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return "", "prompt is empty — nothing written", false
	}
	return string(b), "", false
}

// cwRunEditor opens path in $EDITOR (then $VISUAL, then vi) with stdio
// inherited — the editor owns the terminal for the whole session.
func cwRunEditor(path string) error {
	cmd := strings.Fields(os.Getenv("EDITOR"))
	if len(cmd) == 0 {
		cmd = strings.Fields(os.Getenv("VISUAL"))
	}
	if len(cmd) == 0 {
		cmd = []string{"vi"}
	}
	c := exec.Command(cmd[0], append(cmd[1:], path)...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("editor: %w", err)
	}
	return nil
}

// cwRenderAddConf renders a fresh definition conf: a dated header comment
// (which face wrote what, the conf convention) plus SCHEDULE and DIR — the
// two keys add requires. Values go through renderConfValue so a DIR with
// spaces lands quoted and a plain one lands bare.
func cwRenderAddConf(name, sched, dir string) (string, error) {
	schedTok, err := renderConfValue(sched)
	if err != nil {
		return "", fmt.Errorf("SCHEDULE: %w", err)
	}
	dirTok, err := renderConfValue(dir)
	if err != nil {
		return "", fmt.Errorf("DIR: %w", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s — custom watcher (agenty watchers add, %s)\n", name,
		time.Now().UTC().Format("2006-01-02"))
	fmt.Fprintf(&b, "SCHEDULE=%s\n", schedTok)
	fmt.Fprintf(&b, "DIR=%s\n", dirTok)
	return b.String(), nil
}

// cwApplySets applies --set KEY=VALUE edits to the conf lines, line-
// preserving: an existing key is rewritten in place (tail comment kept), a
// new key is appended with the author marker. A key outside cwKnownKeys is
// refused — a typo must not create a dead knob. The reason is the refusal
// ("" when every set applied).
func cwApplySets(lines []string, sets []string) ([]string, string) {
	out := lines
	for _, s := range sets {
		key, val, ok := strings.Cut(s, "=")
		if !ok || key == "" {
			return nil, fmt.Sprintf("--set wants KEY=VALUE (got %q)", s)
		}
		known := false
		for _, k := range cwKnownKeys {
			if k == key {
				known = true
				break
			}
		}
		if !known {
			return nil, fmt.Sprintf("unknown key %q — known keys: %s", key, strings.Join(cwKnownKeys, " "))
		}
		var err error
		out, _, err = setConfValueTag(out, key, val, "agenty cli")
		if err != nil {
			return nil, err.Error()
		}
	}
	return out, ""
}

// cwAdd creates <name>.conf + <name>.prompt.md. Every check runs BEFORE the
// first write: name (slug + reserved), --dir/--schedule present, schedule
// parses, DIR exists, no conf yet, prompt source resolved and non-empty.
// The rendered conf is re-validated through cwValidateVals — the one
// validator — before it lands, so a definition this face writes is by
// construction one the engine loads clean.
func cwAdd(c cfg, args []string) int {
	a := cwParseArgs(args, false)
	if a.unknown != "" {
		return cwRefuseUsage("%s", a.unknown)
	}
	if len(a.pos) != 1 {
		return cwRefuseUsage("add takes exactly one watcher name")
	}
	name := a.pos[0]
	if r := cwValidateName(name); r != "" {
		return cwRefuse("%s", r)
	}
	dirFlag := strings.TrimSpace(a.vals["--dir"])
	schedFlag := strings.TrimSpace(a.vals["--schedule"])
	if dirFlag == "" || schedFlag == "" {
		return cwRefuseUsage("--dir and --schedule are required")
	}
	sched, reason := cwParseSchedule(schedFlag)
	if reason != "" {
		return cwRefuse("SCHEDULE: %s", reason)
	}
	dir := cwExpandHome(dirFlag)
	if !filepath.IsAbs(dir) {
		return cwRefuse("DIR must be an absolute path (got %s)", dir)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return cwRefuse("DIR %s does not exist (or is not a directory)", dir)
	}
	wdir := cwWatchersDir(c)
	confPath := filepath.Join(wdir, name+".conf")
	if _, err := os.Stat(confPath); err == nil {
		return cwRefuse("%s already exists — edit it, or remove it first", confPath)
	}
	promptText, pReason, pUsage := cwPromptText(a.vals["--prompt-file"], a.vals["--prompt"],
		wTTY(os.Stdin) && wTTY(os.Stdout))
	if pReason != "" {
		if pUsage {
			return cwRefuseUsage("%s", pReason)
		}
		return cwRefuse("%s", pReason)
	}
	content, err := cwRenderAddConf(name, schedFlag, dir)
	if err != nil {
		return cwRefuse("%s", err.Error())
	}
	// defensive: the one validator runs on exactly what is about to be written
	if _, vreason := cwValidateVals(name, map[string]string{"SCHEDULE": schedFlag, "DIR": dir}, wdir); vreason != "" {
		return cwRefuse("%s", vreason)
	}
	if _, err := writeAtomicModeTag(confPath, content, 0o644, cwCLIBackupTag); err != nil {
		return cwRefuse("write %s: %s", confPath, err.Error())
	}
	promptPath := filepath.Join(wdir, name+".prompt.md")
	if _, err := writeAtomicModeTag(promptPath, promptText, 0o644, cwCLIBackupTag); err != nil {
		return cwRefuse("write %s: %s", promptPath, err.Error())
	}
	now := nowEpoch()
	fmt.Printf("ok · written + validated — watchers.d/%s.conf + %s.prompt.md · first fire %s\n",
		name, name, cwFmtUntil(cwNextAfter(sched, now), now))
	return 0
}

// cwEdit maintains an existing definition. Sources, in priority order:
// --set KEY=VALUE (scriptable, wins over the editor), $EDITOR on a terminal
// (works on a temp COPY — the original is untouched until the edit
// validates), and a prompt source (--prompt-file/--prompt), which updates
// the prompt file alongside — or, from a script with no --set, on its own
// (the conf is untouched). The final conf is re-validated through the one
// validator before anything is written; the conf is written only when it
// actually changed, under the .bak-pre-cli- backup tag.
func cwEdit(c cfg, args []string) int {
	a := cwParseArgs(args, true)
	if a.unknown != "" {
		return cwRefuseUsage("%s", a.unknown)
	}
	if len(a.pos) != 1 {
		return cwRefuseUsage("edit takes exactly one watcher name")
	}
	name := a.pos[0]
	wdir := cwWatchersDir(c)
	confPath := filepath.Join(wdir, name+".conf")
	if _, err := os.Stat(confPath); err != nil {
		return cwRefuse("unknown watcher %q", name)
	}
	isTTY := wTTY(os.Stdin) && wTTY(os.Stdout)

	// the prompt source first: an edit that also carries one updates the
	// prompt file (and, from a script, may be prompt-only).
	havePrompt := a.vals["--prompt-file"] != "" || a.vals["--prompt"] != ""
	var promptText string
	if havePrompt {
		var pReason string
		var pUsage bool
		promptText, pReason, pUsage = cwPromptText(a.vals["--prompt-file"], a.vals["--prompt"], isTTY)
		if pReason != "" {
			if pUsage {
				return cwRefuseUsage("%s", pReason)
			}
			return cwRefuse("%s", pReason)
		}
	}

	lines, err := readConfLines(confPath)
	if err != nil {
		return cwRefuse("read %s: %s", confPath, err.Error())
	}
	origText := renderConfLines(lines)

	newText := origText
	switch {
	case len(a.sets) > 0:
		edited, reason := cwApplySets(lines, a.sets)
		if reason != "" {
			return cwRefuse("%s", reason)
		}
		newText = renderConfLines(edited)
	case isTTY:
		tmp, err := os.CreateTemp("", "agenty-watcher-edit-*.conf")
		if err != nil {
			return cwRefuse("temp conf: %s", err.Error())
		}
		tmpName := tmp.Name()
		tmp.WriteString(origText)
		tmp.Close()
		if err := cwRunEditor(tmpName); err != nil {
			os.Remove(tmpName)
			return cwRefuse("%v — nothing written", err)
		}
		b, err := os.ReadFile(tmpName)
		os.Remove(tmpName)
		if err != nil {
			return cwRefuse("temp conf: %s", err.Error())
		}
		newText = string(b)
	case havePrompt:
		// prompt-only update: the conf is not touched, but it is still
		// validated — a definition the engine refuses is not one to patch.
	default:
		return cwRefuseUsage("no edit source — pass --set KEY=VALUE, --prompt-file <f>, --prompt - or run on a terminal for $EDITOR")
	}

	// revalidate the FINAL conf through the one validator (LOCA-56's panel
	// runs the same check on its saves).
	vals := cwParseConf(newText)
	vd, reason := cwValidateVals(name, vals, wdir)
	if reason != "" {
		return cwRefuse("%s", reason)
	}

	confChanged := newText != origText
	if confChanged {
		if _, err := writeAtomicModeTag(confPath, newText, 0o644, cwCLIBackupTag); err != nil {
			return cwRefuse("write %s: %s", confPath, err.Error())
		}
	}
	if havePrompt {
		promptPath := vd.Prompt
		if !strings.HasPrefix(promptPath, wdir+string(os.PathSeparator)) {
			return cwRefuse("PROMPT %s lives outside watchers.d — refusing to write it", promptPath)
		}
		if _, err := writeAtomicModeTag(promptPath, promptText, 0o644, cwCLIBackupTag); err != nil {
			return cwRefuse("write %s: %s", promptPath, err.Error())
		}
	}
	switch {
	case confChanged && havePrompt:
		fmt.Printf("ok · edited + validated — watchers.d/%s.conf · prompt updated — %s\n", name, filepath.Base(vd.Prompt))
	case confChanged:
		fmt.Printf("ok · edited + validated — watchers.d/%s.conf\n", name)
	case havePrompt:
		fmt.Printf("ok · prompt updated — %s\n", filepath.Base(vd.Prompt))
	default:
		fmt.Printf("ok · no change — watchers.d/%s.conf already has those values\n", name)
	}
	return 0
}

// cwRemove deletes a definition: the conf always, the prompt file when it
// lives inside watchers.d (a PROMPT= override may point elsewhere — that
// file is the operator's, left alone). The state file is KEPT for audit:
// removal must not erase the record of what ran.
func cwRemove(c cfg, args []string) int {
	a := cwParseArgs(args, false)
	if a.unknown != "" {
		return cwRefuseUsage("%s", a.unknown)
	}
	if len(a.pos) != 1 {
		return cwRefuseUsage("remove takes exactly one watcher name")
	}
	name := a.pos[0]
	wdir := cwWatchersDir(c)
	confPath := filepath.Join(wdir, name+".conf")
	if _, err := os.Stat(confPath); err != nil {
		return cwRefuse("unknown watcher %q", name)
	}
	// resolve the prompt from the parsed conf before deleting anything
	promptPath := ""
	if b, err := os.ReadFile(confPath); err == nil {
		vals := cwParseConf(string(b))
		p := strings.TrimSpace(vals["PROMPT"])
		if p == "" {
			p = name + ".prompt.md"
		} else if strings.HasPrefix(p, cwWorkflowPromptPrefix) {
			p = "" // a catalog reference (LOCA-152) — no prompt file to delete
		}
		if p != "" && !filepath.IsAbs(p) {
			p = filepath.Join(wdir, p)
		}
		promptPath = p
	}
	var deleted []string
	if err := os.Remove(confPath); err != nil {
		return cwRefuse("remove %s: %s", confPath, err.Error())
	}
	deleted = append(deleted, filepath.Base(confPath))
	if promptPath != "" && strings.HasPrefix(promptPath, wdir+string(os.PathSeparator)) {
		// a missing prompt file is not an error — the conf is the definition
		if err := os.Remove(promptPath); err == nil {
			deleted = append(deleted, filepath.Base(promptPath))
		}
	}
	statePath := cwStatePath(c, name)
	if _, err := os.Stat(statePath); err == nil {
		fmt.Printf("removed %s — %s deleted; state kept at %s (audit)\n",
			name, strings.Join(deleted, " + "), statePath)
	} else {
		fmt.Printf("removed %s — %s deleted (no state to keep)\n",
			name, strings.Join(deleted, " + "))
	}
	return 0
}
