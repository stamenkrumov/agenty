package main

// LOCA-230 — the conversation-verify channel is format-aware.
//
// The incident (LOCA-210, 2026-12-23): the spawn verify loop's only
// in-window evidence, convPromptFresh, matched claude-code's JSONL shape
// ({"type":"user","message":{"content":"<string>"}}) and nothing else. Pi
// records a turn as {"type":"message","message":{"role":"user","content":[…text items…]}}
// — the line never matched, every verify window expired with "not confirmed",
// and one framework spawn produced TWO identical user messages and TWO model
// answers in the pi transcript (evidence: .mcp/loca210/). The steered-message
// path (messages.go) shares convPromptFresh and never confirmed for pi either.
//
// These tests pin:
//   - a pi-format user line IS positive evidence for convPromptFresh and
//     cwConvPromptFresh (a claude-format-only matcher fails them);
//   - the claude-code shape keeps matching exactly as before — string content
//     yes, array content (tool results) no — so claude/opencode behavior is
//     unchanged;
//   - pi bookkeeping lines (session / model_change / …) and pi assistant
//     lines are never user evidence;
//   - the timestamp freshness window still gates a timestamped match.
//
// The shared seam is convUserEvidence (transcript.go): the format-aware
// matcher both verify paths use, and the envelope decode LOCA-231's
// transcript-reader fix builds on.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	conv230Prompt  = "Reply with exactly this line: PI-FMT-OK framework conv-verify regression (LOCA-230)."
	conv230StaleTS = "2026-12-20T14:00:00Z" // days old — outside any sane window
)

// conv230Fresh is a timestamp INSIDE the verify window (30 s ago vs a 60 s
// window) — computed per test so the freshness check runs against the real
// clock, never a frozen constant that ages out of the window.
func conv230Fresh() string {
	return time.Now().UTC().Add(-30 * time.Second).Format(time.RFC3339)
}

// piConv230 renders a pi-format conversation line (type:"message" +
// message.role; content as given — a string or an array of blocks).
func piConv230(role, contentJSON, ts string) string {
	line := map[string]any{
		"type":      "message",
		"id":        "f65149e2",
		"parentId":  "a80008af",
		"timestamp": ts,
		"message":   json.RawMessage(`{"role":` + jsonQuote(role) + `,"content":` + contentJSON + `}`),
	}
	raw, err := json.Marshal(line)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func piTextItems230(text string) string {
	b, _ := json.Marshal([]map[string]any{{"type": "text", "text": text}})
	return string(b)
}

// conv230Setup seeds the agent registry with a pi-like adapter declaring a
// conversation-log dir under a throwaway HOME, and returns the conversation
// dir the fixtures write into.
func conv230Setup(t *testing.T) (conf, home, convDir string) {
	t.Helper()
	home = t.TempDir()
	conf = t.TempDir()
	meta := baseAgentMeta("pitest")
	meta["conv-log-dir"] = "{{HOME}}/convs"
	writeMetaJSON(t, filepath.Join(conf, "agents", "pitest"), meta)
	agentsJSON := `{"candidates":["pitest"],"selected":"pitest"}`
	if err := os.WriteFile(filepath.Join(conf, "agents.json"), []byte(agentsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	stubPath(t, "pitest") // availability is a PATH fact (agents_test.go)
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_CONFIG_DIR", conf)
	t.Setenv("AGENTY_AGENTS_DIR", t.TempDir()) // shipped tree: empty
	old := processAgent
	t.Cleanup(func() { processAgent = old })
	refreshAgent()
	convDir = filepath.Join(home, "convs")
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return conf, home, convDir
}

func writeConv230(t *testing.T, convDir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(convDir, name), []byte(body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// conv230Only isolates a case: the verify channel globs EVERY *.jsonl in the
// conversation dir, so each case must see only its own fixture — a leftover
// valid line from an earlier case would verify the next one regardless.
func conv230Only(t *testing.T, convDir, name, body string) {
	t.Helper()
	ents, err := os.ReadDir(convDir)
	if err == nil {
		for _, e := range ents {
			os.Remove(filepath.Join(convDir, e.Name()))
		}
	}
	writeConv230(t, convDir, name, body)
}

// --- the shared matcher (transcript.go) -------------------------------------

func TestConvUserEvidencePiFormat(t *testing.T) {
	fresh := conv230Fresh()
	// pi user line, text-array content — THE incident shape: positive evidence.
	text, ts, ok := convUserEvidence([]byte(piConv230("user", piTextItems230(conv230Prompt), fresh)))
	if !ok || text != conv230Prompt || ts != fresh {
		t.Errorf("a pi text-array user line must be positive evidence: ok=%v text=%q ts=%q", ok, text, ts)
	}
	// pi user line, bare-string content — also accepted (the task: string OR array).
	text, _, ok = convUserEvidence([]byte(piConv230("user", jsonQuote(conv230Prompt), fresh)))
	if !ok || text != conv230Prompt {
		t.Errorf("a pi string-content user line must be positive evidence: ok=%v text=%q", ok, text)
	}
	// Multi-item text arrays concatenate (faithful to what the agent wrote).
	multi, _ := json.Marshal([]map[string]any{{"type": "text", "text": "Hello "}, {"type": "text", "text": "world"}})
	text, _, ok = convUserEvidence([]byte(piConv230("user", string(multi), fresh)))
	if !ok || text != "Hello world" {
		t.Errorf("multi-item text arrays must concatenate: ok=%v text=%q", ok, text)
	}
}

func TestConvUserEvidenceRejects(t *testing.T) {
	fresh := conv230Fresh()
	cases := []struct {
		name string
		line string
	}{
		{"pi assistant line", piConv230("assistant", piTextItems230(conv230Prompt), fresh)},
		{"pi system line", piConv230("system", jsonQuote(""), fresh)},
		{"pi bookkeeping session", `{"type":"session","version":3,"id":"x","timestamp":"` + fresh + `"}`},
		{"pi bookkeeping model_change", `{"type":"model_change","id":"f","timestamp":"` + fresh + `","provider":"vllm"}`},
		{"claude assistant line", `{"type":"assistant","message":{"content":"` + conv230Prompt + `"},"timestamp":"` + fresh + `"}`},
		{"claude array content (tool result — never the typed prompt)", `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"y"}]},"timestamp":"` + fresh + `"}`},
		{"garbage line", `not json at all`},
		{"empty line", ``},
	}
	for _, tc := range cases {
		if _, _, ok := convUserEvidence([]byte(tc.line)); ok {
			t.Errorf("%s must carry no user evidence", tc.name)
		}
	}
}

func TestConvUserEvidenceClaudeFormatUnchanged(t *testing.T) {
	fresh := conv230Fresh()
	// The claude-code shape keeps matching exactly as before: a bare-string
	// user message is evidence, with its timestamp passed through raw.
	line := `{"type":"user","uuid":"u1","message":{"content":"` + conv230Prompt + `"},"timestamp":"` + fresh + `"}`
	text, ts, ok := convUserEvidence([]byte(line))
	if !ok || text != conv230Prompt || ts != fresh {
		t.Errorf("a claude-format user line must stay positive evidence: ok=%v text=%q ts=%q", ok, text, ts)
	}
}

// --- convPromptFresh (the rotation-surface verify channel) ------------------

func TestConvPromptFreshPiFormatEvidence(t *testing.T) {
	_, _, convDir := conv230Setup(t)
	proj := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	w := &watcher{cfg: cfg{VerifyFreshWindow: 60}}
	fresh := conv230Fresh()

	// THE regression pin: a pi-format user line in a fresh conversation file
	// is positive evidence. A claude-format-only matcher returns false here.
	conv230Only(t, convDir, "sess-1.jsonl",
		`{"type":"session","version":3,"id":"s1","timestamp":"`+fresh+`","cwd":"`+proj+`"}`+"\n"+
			piConv230("user", piTextItems230(conv230Prompt), fresh))
	if !w.convPromptFresh(proj, conv230Prompt, "", 60) {
		t.Errorf("a pi-format user line must verify the spawn (LOCA-230)")
	}

	// The claude shape still verifies — behavior unchanged.
	conv230Only(t, convDir, "sess-2.jsonl",
		`{"type":"user","uuid":"u1","message":{"content":"`+conv230Prompt+`"},"timestamp":"`+fresh+`"}`)
	if !w.convPromptFresh(proj, conv230Prompt, "", 60) {
		t.Errorf("a claude-format user line must keep verifying")
	}

	// A pi ASSISTANT line is never user evidence.
	conv230Only(t, convDir, "sess-3.jsonl",
		piConv230("assistant", piTextItems230(conv230Prompt), fresh))
	if w.convPromptFresh(proj, conv230Prompt, "", 60) {
		t.Errorf("a pi assistant line must not verify the spawn")
	}

	// Bookkeeping-only files carry no evidence.
	conv230Only(t, convDir, "sess-4.jsonl",
		`{"type":"model_change","id":"f","timestamp":"`+fresh+`","provider":"vllm"}`)
	if w.convPromptFresh(proj, conv230Prompt, "", 60) {
		t.Errorf("a bookkeeping-only file must not verify the spawn")
	}

	// The timestamp window still gates a timestamped match: a stale user line
	// is not fresh evidence.
	conv230Only(t, convDir, "sess-5.jsonl",
		piConv230("user", piTextItems230(conv230Prompt), conv230StaleTS))
	if w.convPromptFresh(proj, conv230Prompt, "", 60) {
		t.Errorf("a stale-timestamped user line must not verify the spawn")
	}
}

// --- cwConvPromptFresh (the custom-watcher verify channel) ------------------

func TestCwConvPromptFreshPiFormatEvidence(t *testing.T) {
	_, _, convDir := conv230Setup(t)
	proj := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	def := cwDef{Name: "t", Dir: proj}
	fresh := conv230Fresh()

	// THE regression pin on the custom-watcher channel: pi-format evidence.
	conv230Only(t, convDir, "cw-1.jsonl",
		piConv230("user", piTextItems230(conv230Prompt), fresh))
	if !cwConvPromptFresh(def, conv230Prompt, "", 60) {
		t.Errorf("a pi-format user line must verify on the custom-watcher channel (LOCA-230)")
	}

	// The claude shape still verifies — behavior unchanged.
	conv230Only(t, convDir, "cw-2.jsonl",
		`{"type":"user","uuid":"u1","message":{"content":"`+conv230Prompt+`"},"timestamp":"`+fresh+`"}`)
	if !cwConvPromptFresh(def, conv230Prompt, "", 60) {
		t.Errorf("a claude-format user line must keep verifying on the custom-watcher channel")
	}

	// A pi assistant line is never user evidence.
	conv230Only(t, convDir, "cw-3.jsonl",
		piConv230("assistant", piTextItems230(conv230Prompt), fresh))
	if cwConvPromptFresh(def, conv230Prompt, "", 60) {
		t.Errorf("a pi assistant line must not verify on the custom-watcher channel")
	}
}
