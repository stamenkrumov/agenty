package main

import (
	"strings"
	"testing"
)

// LOCA-282: the focus-steal gate. The incident (2026-12-31): an agent inside
// a human-created session ran `agenty --help`; the unknown flag fell through
// to the attach path, and switch-client — which in tmux 3.4 falls back to the
// server's CURRENT client when the calling pane has no client of its own —
// dragged the human's client out of the session they were typing in, mid-
// prompt. These pins hold the gate's decision table; the end-to-end pane
// scenario (the tmux semantics themselves) lives in tests/go-wrapper-parity.sh
// (H2), and the reproduction was verified against a sandboxed tmux server.

func TestIsAgentySessionName(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"ag-my-proj-1234abcd", true}, // LOCA-25 naming
		{"lc-my-proj-1234abcd", true}, // pre-rename transitional prefix
		{"ag-", true},
		{"work", false},
		{"", false},
		{"Ag-my-proj", false}, // spawn names are lowercase; the match is case-sensitive
		{"agent-x", false},    // "ag" without the dash is not the prefix
		{"my-ag-proj", false}, // prefix match, not substring
	}
	for _, c := range cases {
		if got := isAgentySessionName(c.name); got != c.want {
			t.Errorf("isAgentySessionName(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCallerIsAutomationFrom(t *testing.T) {
	cases := []struct {
		lcWorker, agentySession, paneSession string
		want                                 bool
	}{
		// Watcher/worker spawn (LOCA-225) — the original gate.
		{"1", "", "", true},
		// Inside an agenty-managed session (the LOCA-282 stamp): an agent's
		// own agenty calls are automation, whoever created the session.
		{"", "1", "", true},
		{"1", "1", "", true},
		// The incident's shape: an agent in a HUMAN-created session (LC_WORKER
		// reads 0, no stamp — pre-fix sessions), pane inside an agenty-named
		// session. The name backstop is what catches it.
		{"0", "", "ag-aiserver-mcp-cd4396fe", true},
		{"", "", "lc-legacy-1234abcd", true},
		// Human at the keyboard: no stamps, pane in a human-named session (or
		// no tmux at all) — the switch must stay available.
		{"", "", "work", false},
		{"0", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		if got := callerIsAutomationFrom(c.lcWorker, c.agentySession, c.paneSession); got != c.want {
			t.Errorf("callerIsAutomationFrom(%q, %q, %q) = %v, want %v",
				c.lcWorker, c.agentySession, c.paneSession, got, c.want)
		}
	}
}

func TestCallerIsAutomationEnvOnly(t *testing.T) {
	// With TMUX empty the pane-session branch cannot run (and must not try):
	// the decision is env-only. This is the shape every hermetic run has.
	t.Setenv("TMUX", "")
	t.Setenv("LC_WORKER", "1")
	t.Setenv("AGENTY_SESSION", "")
	if !callerIsAutomation() {
		t.Error("LC_WORKER=1 must classify as automation")
	}
	t.Setenv("LC_WORKER", "0")
	t.Setenv("AGENTY_SESSION", "1")
	if !callerIsAutomation() {
		t.Error("AGENTY_SESSION=1 must classify as automation")
	}
	t.Setenv("LC_WORKER", "0")
	t.Setenv("AGENTY_SESSION", "0")
	if callerIsAutomation() {
		t.Error("no stamps + no pane → not automation (the human path)")
	}
}

func TestWrapperUsageText(t *testing.T) {
	u := wrapperUsageText()
	for _, want := range []string{
		"usage: agenty",
		"--help",
		"--list-agents",
		"--session NAME",
		"--in-session",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("usage text missing %q", want)
		}
	}
	// The text must end with exactly one newline (the parity harness diffs it
	// byte-for-byte against the bash oracle's heredoc).
	if !strings.HasSuffix(u, "show this help\n") || strings.HasSuffix(u, "\n\n") {
		t.Errorf("usage text must end with a single newline, got %q", u[len(u)-30:])
	}
}
