package main

// Unit tests for the LOCA-220 wall-clock-bounded execution primitive.
//
// The incident (2026-12-22): the daemon's poll loop blocked 10–20 min
// inside pstreeHasAgentProc — a wedged child (D-state under memory
// pressure) ignores the context timeout's SIGKILL, and os/exec's Wait
// blocks on the reap forever. The same failure class reproduces hermetically
// with a descendant holding the child's stdout pipe: Cmd.Output() never
// returns even after the direct child is killed. boundedOutput is the fix —
// a deadline the CALLER enforces, so an unreleasable child can never stall
// the loop. These tests pin both halves of that guarantee: abandonment of a
// wedged child, and preservation of the cmd.Output() contract every
// converted call site relies on (partial output on a failing child —
// discoverMarkers depends on it).

import (
	"strings"
	"testing"
	"time"
)

func TestBoundedOutputAbandonsAWedgedChild(t *testing.T) {
	start := time.Now()
	// The direct child is SIGKILLed by the context timeout at 100ms, but the
	// background holder inherits stdout — the probe's output pipe — so
	// cmd.Output() would block forever without the wall deadline.
	out, ok := boundedOutput(100*time.Millisecond, "sh", "-c", "sleep 30 & exec sleep 30")
	elapsed := time.Since(start)
	if ok {
		t.Fatalf("wedged child: expected ok=false, got ok=true (out=%q)", out)
	}
	if out != "" {
		t.Fatalf("wedged child: expected empty output on abandon, got %q", out)
	}
	// Wall = timeout + probeWallGrace (2.1s here). A generous 4s ceiling
	// keeps the test stable on a loaded machine while proving the call
	// returned without waiting out the 30s holder.
	if elapsed > 4*time.Second {
		t.Fatalf("boundedOutput did not abandon within the wall: elapsed %v", elapsed)
	}
}

func TestBoundedOutputContracts(t *testing.T) {
	// Healthy run: exact stdout bytes, ok=true — the conversions must keep
	// the cmd.Output() contract for every call site.
	out, ok := boundedOutput(5*time.Second, "printf", "hello\nworld")
	if !ok || out != "hello\nworld" {
		t.Fatalf("healthy run: got (%q, %v), want (\"hello\\nworld\", true)", out, ok)
	}

	// Failing run with partial output: ok=false, but the captured bytes
	// survive — discoverMarkers uses find's partial output on a non-zero
	// exit, and cwTmux keeps partial output on error; both contracts ride
	// on this behavior.
	out, ok = boundedOutput(5*time.Second, "sh", "-c", "echo partial; exit 3")
	if ok {
		t.Fatalf("failing child: expected ok=false, got ok=true (out=%q)", out)
	}
	if !strings.Contains(out, "partial") {
		t.Fatalf("failing child: expected partial output preserved, got %q", out)
	}
}
