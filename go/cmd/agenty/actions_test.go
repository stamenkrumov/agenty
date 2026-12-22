package main

// actions_test.go — LOCA-221 unit pins: the submission-verify window's
// per-poll decision rule (subPoll) and the busy channel the shipped opencode
// adapter declares. The behavioral gate is tests/watcher.sh scenario S60 (a
// capability-less adapter with a fast turn delivers its prompt exactly once)
// plus S35 (never-busy → the honest failure line); this section pins the
// pure rule both spawn surfaces share. Red until actions.go / watchers.go
// carry the fix (TDD).

import "testing"

// TestSubmission221PollRule pins the per-poll decision of a submission verify
// window. The LOCA-221 flaw: a capability-less adapter (no conv-log-dir) has
// no conversation evidence, the window always ran out, and the post-window
// guard then judged a turn that had already FINISHED as "Enter lost" — the
// retry re-typed the prompt into a session that already had it (opencode
// received every task prompt twice, 2026-12-22). The rule: the pane's busy
// signal is submission evidence ONLY when there is no conv channel; for an
// adapter with one, the conversation stays the authority and a busy pane
// mid-turn is expected before the conv entry lands.
func TestSubmission221PollRule(t *testing.T) {
	cases := []struct {
		name        string
		convFresh   bool
		busy        bool
		convCapable bool
		want        subPollVerdict
	}{
		{"conv evidence wins even mid-turn", true, true, true, subPollVerified},
		{"conv evidence without busy", true, false, true, subPollVerified},
		// LOCA-221 core: no conv channel + a running turn = the Enter landed.
		{"busy with no conv channel is submission evidence", false, true, false, subPollBusy},
		// Conv channel present: busy alone must NOT cut the window short —
		// breaking on it would replace a verified submission with an inferred
		// one (and lose the "typed + VERIFIED" log shape).
		{"busy with a conv channel is NOT evidence", false, true, true, subPollContinue},
		{"nothing observed, no conv channel", false, false, false, subPollContinue},
		{"nothing observed, with conv channel", false, false, true, subPollContinue},
	}
	for _, c := range cases {
		if got := subPoll(c.convFresh, c.busy, c.convCapable); got != c.want {
			t.Errorf("%s: subPoll(%v, %v, %v) = %v, want %v",
				c.name, c.convFresh, c.busy, c.convCapable, got, c.want)
		}
	}
}

// TestSubmission221OpencodeBusyChannel pins the evidence the fix rides on:
// the shipped opencode adapter — SQLite storage, NO conv-log-dir (the
// capability-less shape that hit the bug) — declares "esc interrupt" as an
// idle marker, so paneIndicators reads the RECORDED mid-work pane (2026-12-14
// live capture, agents_shipped_test.go) as BUSY and the recorded idle pane as
// not. Without a busy channel the in-window poll would be blind for exactly
// the adapter the bug was found on.
func TestSubmission221OpencodeBusyChannel(t *testing.T) {
	a := shippedMeta(t, "opencode")
	if a.ConvLogDir != "" {
		t.Fatalf("opencode must stay capability-less (no conv-log-dir): got %q", a.ConvLogDir)
	}
	if _, busy := paneIndicators(a, ocWorkCapture); !busy {
		t.Errorf("the recorded mid-work opencode pane (esc interrupt on screen) must read BUSY")
	}
	if _, busy := paneIndicators(a, ocIdleCapture); busy {
		t.Errorf("the recorded idle opencode pane must NOT read busy")
	}
	// The decision rule ties the two together: a capability-less adapter with
	// a busy pane mid-turn is a submitted prompt.
	if v := subPoll(false, true, a.ConvLogDir != ""); v != subPollBusy {
		t.Errorf("opencode mid-turn poll verdict = %v, want busy", v)
	}
}
