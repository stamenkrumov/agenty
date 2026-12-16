package main

// voice101_test.go — LOCA-101: the remaining terminal surfaces carry the
// framework's voice (docs/PLAN-cli-ux-guidance.md §2, §3.5, §6 outcome 4).
// The rules pin as pure renderers, the same shape as TestPanelVoice
// (LOCA-100) and the cliui voice tests (LOCA-98):
//
//   - the wrapper's brand gate (wBrand): a SEEDED config drove the launch
//     AND stdout is a terminal — the LOCA-68/75 precedent. The parity world
//     (unseeded machine, piped output or the D25 pane) keeps today's bytes
//     exactly; a seeded machine's human sees the brand.
//   - colour is plain when piped (R4's one gate) and carries meaning on a
//     terminal; the new lines (banner, guide rows) exist only on a branded
//     terminal run, so no piped surface gains a byte.
//   - guidance states the next action with its concrete value (R2); the
//     terminal copy never carries internal register (R1).
//   - the watcher's journal copy is never coloured — only the terminal
//     echo of a notice — because watch.log stays byte-identical for every
//     reader (the parity harnesses pin it).

import (
	"strings"
	"testing"
)

// withBrand sets the wrapper's brand gate for one test (and resets the
// one-banner-per-run flag), restoring both afterwards.
func withBrand(t *testing.T, brand bool) {
	t.Helper()
	oldB, oldS := wBrand, wBannerShown
	wBrand, wBannerShown = brand, false
	t.Cleanup(func() { wBrand, wBannerShown = oldB, oldS })
}

func lenPtr(n int) *int { return &n }

func voiceModels() []vllmModel {
	return []vllmModel{
		{ID: "small/131k", MaxModelLen: lenPtr(131072)},
		{ID: "big/262k", MaxModelLen: lenPtr(262144)},
	}
}

// ---------------------------------------------------------------------------
// the wrapper's model-select prompt (frame-29's rule at the picker)
// ---------------------------------------------------------------------------

func TestTerminalVoiceModelPick(t *testing.T) {
	models := voiceModels()

	// The parity world (wBrand false — unseeded or piped): today's bytes,
	// no colour, no banner. D25's pane comparison and every piped pin ride
	// on this exact shape.
	withBrand(t, false)
	withGate(t, true, "", "xterm-256color")
	legacy := wrapperModelListText(models, "http://e/v1", "big/262k")
	if legacy != "Multiple models served by vLLM at http://e/v1:\n"+
		"  [1]  small/131k\n"+
		"  [2]  big/262k   (default)" {
		t.Errorf("unbranded model list drifted from today's text:\n%q", legacy)
	}
	if strings.Contains(legacy, "\033") {
		t.Errorf("unbranded model list carries colour:\n%q", legacy)
	}
	pick := wrapperPickPromptText(2, "big/262k")
	if pick != "Pick a model [1-2], Enter for default (big/262k): " {
		t.Errorf("unbranded pick prompt drifted:\n%q", pick)
	}

	// A branded run (seeded machine, terminal): the banner marks the run,
	// the information is unchanged, and the prompt states itself under the
	// brand arrow.
	withBrand(t, true)
	withGate(t, true, "", "xterm-256color")
	branded := wrapperModelListText(models, "http://e/v1", "big/262k")
	for _, want := range []string{
		"agenty · local agent framework",                 // the banner (R3)
		"Multiple models served by vLLM at http://e/v1:", // the header (R1)
		"  [1]  small/131k",                              // the list keeps its shape
		"  [2]  big/262k   (default)",
	} {
		if !strings.Contains(branded, want) {
			t.Errorf("branded model list missing %q:\n%s", want, branded)
		}
	}
	if !strings.Contains(branded, cliuiAmber) {
		t.Errorf("branded model list carries no colour:\n%q", branded)
	}
	if strings.Contains(branded, "LOCA") {
		t.Errorf("branded model list carries internal register:\n%s", branded)
	}
	// One banner per run: the started card later in the same run must not
	// repeat the mark.
	if second := wrapperModelListText(models, "http://e/v1", "big/262k"); strings.Contains(second, "local agent framework") {
		t.Errorf("banner repeated within one run:\n%s", second)
	}

	// The prompt line on a branded run: the arrow leads, the choice text
	// survives verbatim (the operator's prompt, the operator's words).
	withBrand(t, true)
	withGate(t, true, "", "xterm-256color")
	bpick := wrapperPickPromptText(2, "big/262k")
	if !strings.Contains(bpick, "›") || !strings.Contains(bpick, "Pick a model [1-2], Enter for default (big/262k):") {
		t.Errorf("branded pick prompt lost its arrow or its text:\n%q", bpick)
	}

	// NO_COLOR (or a pipe) on a branded run: the information survives, the
	// colour does not (R4 — the gate is the only implementation).
	withBrand(t, true)
	withGate(t, false, "", "xterm-256color")
	plain := wrapperModelListText(models, "http://e/v1", "big/262k")
	if strings.Contains(plain, "\033") {
		t.Errorf("branded run leaked colour under the closed gate:\n%q", plain)
	}
	if !strings.Contains(plain, "Multiple models served by vLLM") {
		t.Errorf("closed gate dropped the information:\n%q", plain)
	}
}

// ---------------------------------------------------------------------------
// the wrapper's session notices
// ---------------------------------------------------------------------------

func TestTerminalVoiceSessionNotices(t *testing.T) {
	// The start line: today's bytes when unbranded; on a branded run the
	// banner (if the picker did not already show it), a sage status dot and
	// a stated next action.
	withBrand(t, false)
	withGate(t, true, "", "xterm-256color")
	legacy := wrapperStartedText("ag-x", "/p", "m", "lean", "all", "2")
	if legacy != "Started tmux session 'ag-x' in /p (model: m, mode: lean, mcp: all, subagents<=2)." {
		t.Errorf("unbranded started line drifted:\n%q", legacy)
	}

	withBrand(t, true)
	withGate(t, true, "", "xterm-256color")
	started := wrapperStartedText("ag-x", "/p", "m", "lean", "all", "2")
	for _, want := range []string{
		"agenty · local agent framework", // the run's one banner (R3)
		"Started tmux session 'ag-x' in /p (model: m, mode: lean, mcp: all, subagents<=2).",
		"›",        // the guidance arrow (R2)
		"Ctrl-B D", // detach — the concrete next action
		"agenty",   // how to come back
	} {
		if !strings.Contains(started, want) {
			t.Errorf("branded started card missing %q:\n%s", want, started)
		}
	}
	if strings.Contains(started, "LOCA") {
		t.Errorf("branded started card carries internal register:\n%s", started)
	}
	// A second started line in the same run (no picker in front of it, the
	// banner was consumed above): no banner repetition.
	if again := wrapperStartedText("ag-y", "/p", "m", "lean", "all", "2"); strings.Contains(again, "local agent framework") {
		t.Errorf("banner repeated within one run:\n%s", again)
	}

	// The already-running report: the information line survives verbatim
	// (R1/R3 pins R1 in the parity harness read it byte-for-byte); a
	// branded run colours the session name — nothing is added to the pipe.
	withBrand(t, false)
	withGate(t, true, "", "xterm-256color")
	already := wrapperAlreadyText("ag-x", "/p", "m (default)", "2026-01-01 00:00:00")
	if already != "tmux session 'ag-x' for /p is already running (model: m (default), started: 2026-01-01 00:00:00)." {
		t.Errorf("unbranded already-running line drifted:\n%q", already)
	}
	withBrand(t, true)
	withGate(t, true, "", "xterm-256color")
	bAlready := wrapperAlreadyText("ag-x", "/p", "m (default)", "2026-01-01 00:00:00")
	if !strings.Contains(bAlready, "already running (model: m (default), started: 2026-01-01 00:00:00).") {
		t.Errorf("branded already-running line lost its text:\n%q", bAlready)
	}

	// The empty list: the line survives; a branded run states the next
	// action (start a session with agenty).
	withBrand(t, false)
	withGate(t, true, "", "xterm-256color")
	if none := wrapperNoSessionsText(); none != "No active tmux sessions." {
		t.Errorf("unbranded no-sessions line drifted:\n%q", none)
	}
	withBrand(t, true)
	withGate(t, true, "", "xterm-256color")
	bNone := wrapperNoSessionsText()
	if !strings.Contains(bNone, "No active tmux sessions.") || !strings.Contains(bNone, "agenty") || !strings.Contains(bNone, "›") {
		t.Errorf("branded no-sessions block missing the line or its guidance:\n%s", bNone)
	}
}

// ---------------------------------------------------------------------------
// the setup wizard's step voice
// ---------------------------------------------------------------------------

func TestTerminalVoiceSetupStep(t *testing.T) {
	catalog := setupStepCatalog()
	s := catalog[1] // engine — a stable fixture step

	// The title and the header keep today's exact bytes when colour is
	// closed (the piped --yes runs and every smoke pin read them).
	withGate(t, false, "", "xterm-256color")
	title := setupStepTitle(s, len(catalog))
	if title != "Step 2 of 8 — engine · LLM endpoint + model" {
		t.Errorf("plain step title drifted:\n%q", title)
	}
	header := setupStepHeader(s)
	if header != "Step 2 of 8 — engine · LLM endpoint + model\n  why: "+s.Why {
		t.Errorf("plain step header drifted:\n%q", header)
	}

	// A terminal run: the same words plus semantic colour — the step number
	// in the brand amber, the name bold, the why-line faint. The wraps sit
	// BETWEEN the words, so each fragment survives contiguously (the whole
	// line is no longer one byte run — that is what colour is).
	withGate(t, true, "", "xterm-256color")
	bTitle := setupStepTitle(s, len(catalog))
	for _, want := range []string{"Step 2 of 8", "engine", "LLM endpoint + model"} {
		if !strings.Contains(bTitle, want) {
			t.Errorf("branded step title lost %q:\n%q", want, bTitle)
		}
	}
	if !strings.Contains(bTitle, cliuiAmber) || !strings.Contains(bTitle, cliuiBold) {
		t.Errorf("branded step title carries no colour:\n%q", bTitle)
	}
	bHeader := setupStepHeader(s)
	if !strings.Contains(bHeader, "  why: ") || !strings.Contains(bHeader, s.Why) || !strings.Contains(bHeader, cliuiDim) {
		t.Errorf("branded step header lost the why-line or its dim:\n%q", bHeader)
	}
}

// ---------------------------------------------------------------------------
// the watcher's pause / resume notices
// ---------------------------------------------------------------------------

func TestTerminalVoiceWatchNotices(t *testing.T) {
	// Piped (a script, a log): today's bytes exactly — nothing is added.
	withGate(t, false, "", "xterm-256color")
	if got := watchPauseText("/p"); got != "watcher will skip /p — resume with: agenty watch --resume /p" {
		t.Errorf("piped pause notice drifted:\n%q", got)
	}
	if got := watchResumeText("/p"); got != "watcher will manage /p again" {
		t.Errorf("piped resume notice drifted:\n%q", got)
	}

	// A terminal: the resume command leads the eye (amber), the resumed
	// state reads healthy (sage) — same words, colour carries the meaning.
	withGate(t, true, "", "xterm-256color")
	pause := watchPauseText("/p")
	if !strings.Contains(pause, "watcher will skip /p") || !strings.Contains(pause, "agenty watch --resume /p") ||
		!strings.Contains(pause, cliuiAmber) {
		t.Errorf("terminal pause notice lost its text or colour:\n%q", pause)
	}
	resume := watchResumeText("/p")
	if !strings.Contains(resume, "watcher will manage /p again") || !strings.Contains(resume, cliuiSage) {
		t.Errorf("terminal resume notice lost its text or colour:\n%q", resume)
	}
}

// ---------------------------------------------------------------------------
// the watcher's spawn notices — the terminal echo only
// ---------------------------------------------------------------------------

func TestTerminalVoiceNoticeEcho(t *testing.T) {
	withGate(t, true, "", "xterm-256color")
	cases := []struct{ msg, hue, name string }{
		{"[2026-12-16 10:00:00] [proj] spawned PULL (REST board check: ok, load)", cliuiSage, "a spawn"},
		{"[2026-12-16 10:00:00] [proj] INTERRUPTED session detected + auto-recovered: x idle at REPL", cliuiSage, "a recovery"},
		{"[2026-12-16 10:00:00] [proj] repo progress since the last spawn — autopark streak cleared (was 3)", cliuiSage, "a cleared streak"},
		{"[2026-12-16 10:00:00] [proj] PULL: REST board check unavailable (timeout) — spawning unverified", cliuiRed, "a degraded board check"},
		{"[2026-12-16 10:00:00] [proj] spawned session was a no-op (life=4s) — backoff 45s (streak=1)", cliuiRed, "a no-op spawn"},
		{"[2026-12-16 10:00:00] [proj] Watcher autopark (churn guard): parked after 3 consecutive deferral rotations", cliuiRed, "an autopark"},
		{"[2026-12-16 10:00:00] [proj] board empty (REST sprints=a,b) — PULL skipped, recheck 900s", "", "a neutral skip"},
		{"[2026-12-16 10:00:00] [proj] replacement spawn skipped for x — agent \"y\" declares no proc-pattern", "", "an informational skip"},
	}
	for _, c := range cases {
		got := noticeEcho(c.msg)
		if c.hue == "" {
			if strings.Contains(got, "\033") {
				t.Errorf("%s was coloured but should stay plain:\n%q", c.name, got)
			}
			continue
		}
		if !strings.HasPrefix(got, c.hue) || !strings.Contains(got, c.msg[28:]) {
			t.Errorf("%s has the wrong hue or lost the line:\n%q (want hue %q)", c.name, got, c.hue)
		}
	}
}
