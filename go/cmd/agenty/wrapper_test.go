package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The wrapper's contract is wire compatibility with bin/agenty. These unit
// tests pin the helpers where a silent divergence would corrupt behaviour:
// the pane-command quoting, the session-name hash, the model pick and the
// order-preserving lean-MCP rewrite. The differential parity against the bash
// oracle lives in tests/go-wrapper-parity.sh; these are the fast inner loop.

func TestBashQuotedRoundTripsThroughSh(t *testing.T) {
	// The real contract: sh -c must reparse the quoted word into the original
	// string (bin/agenty:555 builds the pane command with printf %q).
	cases := []string{
		"hello",
		"a b",
		"a'b",
		`a"b`,
		"a$b",
		"a`b",
		"*",
		"a;b",
		"",
		"path/to file-name_v1.0:x",
		"tab\there",
	}
	// bash, not sh: tmux runs pane commands with the user's shell (bash here),
	// and the $'…' form for control chars is a bashism — dash would misparse.
	for _, c := range cases {
		q := bashQuoted(c)
		out, err := exec.Command("bash", "-c", "printf '%s' "+q).Output()
		if err != nil {
			t.Fatalf("bashQuoted(%q) = %q: bash failed: %v", c, q, err)
		}
		if string(out) != c {
			t.Errorf("bashQuoted(%q) = %q: bash reparsed to %q", c, q, out)
		}
	}
}

func TestBashQuotedEmptyAndControl(t *testing.T) {
	if bashQuoted("") != "''" {
		t.Errorf("empty must quote to '' (an empty word), got %q", bashQuoted(""))
	}
	q := bashQuoted("a\nb")
	if !strings.HasPrefix(q, "$'") {
		t.Errorf("control chars must take the $'…' form, got %q", q)
	}
	out, err := exec.Command("bash", "-c", "printf '%s' "+q).Output()
	if err != nil || string(out) != "a\nb" {
		t.Errorf("newline round trip failed: %q %v", out, err)
	}
}

func TestMd5Hex8(t *testing.T) {
	// md5sum of the empty string, first 8 chars — the oracle's session-name hash.
	if got := md5Hex8(""); got != "d41d8cd9" {
		t.Errorf("md5Hex8(\"\") = %q, want d41d8cd9", got)
	}
	// project /home/i/work/agenty must hash stably across runs (the watcher's
	// state-file naming uses the same scheme).
	if md5Hex8("/home/i/work/agenty") != md5Hex8("/home/i/work/agenty") {
		t.Error("md5Hex8 not stable")
	}
}

func TestDefaultModelID(t *testing.T) {
	i := func(n int) *int { return &n }
	models := []vllmModel{
		{ID: "small", MaxModelLen: i(131072)},
		{ID: "big", MaxModelLen: i(262144)},
		{ID: "tie2", MaxModelLen: i(262144)},
		{ID: "null"},
	}
	if got := defaultModelID(models); got != "big" {
		t.Errorf("defaultModelID = %q, want big (max, first wins ties)", got)
	}
	if got := defaultModelID(nil); got != "" {
		t.Errorf("defaultModelID(nil) = %q, want empty", got)
	}
}

func TestStripUnsafePath(t *testing.T) {
	// tr -cd 'A-Za-z0-9_-' drops '.' and '!' too — the oracle's exact shape.
	if got := stripUnsafe("/home/i/work/my-proj.v2!"); got != "my-projv2" {
		t.Errorf("stripUnsafe = %q", got)
	}
	// No tilde-substitution test: the oracle's "${path/#$HOME/~}" is an
	// identity no-op (bash tilde-expands the replacement to $HOME), and the
	// differential harness's L1 pin covers the raw-path output end to end.
}

func TestWriteLeanMCPKeepsOrderAndPopsPenpot(t *testing.T) {
	src := `{
  "mcpServers": {
    "playwright": {"command": "pw", "args": ["--headless"]},
    "penpot": {"command": "penpot-mcp"},
    "paca": {"command": "paca", "env": {"PACA_API_KEY": "k"}, "on": true, "n": 3}
  },
  "top": null
}`
	dir := t.TempDir()
	srcPath := dir + "/src.json"
	dstPath := dir + "/lean.json"
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeLeanMCP(srcPath, dstPath); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if strings.Contains(got, "penpot") {
		t.Errorf("penpot must be popped:\n%s", got)
	}
	// key order preserved (playwright before paca), python json.dump indent=2
	wantOrder := strings.Index(got, "playwright") < strings.Index(got, "paca")
	if !wantOrder {
		t.Errorf("key order not preserved:\n%s", got)
	}
	if !strings.Contains(got, "\"on\": true") || !strings.Contains(got, "\"n\": 3") {
		t.Errorf("scalars not preserved:\n%s", got)
	}
	if !strings.Contains(got, "\"top\": null") {
		t.Errorf("null not preserved:\n%s", got)
	}
	// python json.dump(indent=2) shape: no trailing newline, nested 2-space steps
	if strings.HasSuffix(got, "\n") {
		t.Error("python json.dump writes no trailing newline")
	}
	// mcpServers keys at 4, their objects' keys at 6 (python json.dump indent=2)
	if !strings.Contains(got, "\n      \"command\": \"pw\"") {
		t.Errorf("nested indent wrong:\n%s", got)
	}
	// the .tmp intermediate must not survive (oracle: mv tmp dst)
	if _, err := os.Stat(dstPath + ".tmp"); err == nil {
		t.Error("tmp file left behind")
	}
}

func TestPyQuoteStringEscapes(t *testing.T) {
	if got := pyQuoteString("a\"b\\c\nd\te"); got != `"a\"b\\c\nd\te"` {
		t.Errorf("pyQuoteString = %s", got)
	}
	// ensure_ascii=True: non-ASCII becomes \uXXXX (é = U+00E9)
	want := "\"\\u00e9\""
	if got := pyQuoteString("é"); got != want {
		t.Errorf("ensure_ascii missing: got %s want %s", got, want)
	}
}

func TestMarkerGet(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/.agenty-session"
	os.WriteFile(p, []byte("session=lc-x-12345678\nproject=/p\nmodel=m\nmode=lean\nmcp=all\nstarted=2026-12-09 00:00:00\n"), 0o644)
	if got := markerGet(p, "session"); got != "lc-x-12345678" {
		t.Errorf("markerGet session = %q", got)
	}
	if got := markerGet(p, "model"); got != "m" {
		t.Errorf("markerGet model = %q", got)
	}
	if got := markerGet(dir+"/missing", "session"); got != "" {
		t.Errorf("missing marker must read empty, got %q", got)
	}
}
