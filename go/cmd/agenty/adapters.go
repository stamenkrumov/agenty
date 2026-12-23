package main

// LOCA-41 — adapters registry + prompt rendering (PLAN-pluggable-tools §4–§5).
//
// adapters/<tool-id>/{meta.json,rules.md} are the SOURCE OF TRUTH for the
// known tool ids and for the prose each category renders into worker prompts.
// The templates (templates/prompt-*.md, templates/AGENTS.skeleton.md) carry
// {{TOOLS.<category>}} placeholders instead of hardcoded tool prose, and the
// runners render them at PROMPT-CONSUMPTION time — so a tools.json / MCP
// server change reaches the next session without a redeploy, and user (or
// panel) edits to the live prompt files are never clobbered.
//
// THE RENDER IS A PARITY CONTRACT with the bash oracle's tools_render_file
// (watch.sh): byte-identical output on both sides, pinned by fixture K of
// tests/go-status-parity.sh. The warning strings below are part of the
// contract — change them there too.
//
// Placeholder forms (adapters/README.md):
//
//	block  — a line that is exactly {{TOOLS.<category>}} (after trimming
//	         spaces/tabs): the whole line is replaced by the adapter's
//	         rules.md (trailing newlines trimmed), or omitted.
//	inline — {{TOOLS.<category>}} inside a line, e.g.
//	         "5. {{TOOLS.project-management}}": the substring is replaced;
//	         an unresolved category removes just the substring.
//
// Resolution per category: the effective categories are tools.json's when
// the config is present and valid, else the shipped defaults (a malformed
// config falls back to defaults WITH a warning — at spawn time the LOCA-40
// refusal gate rejects malformed configs before any render, so that path is
// defensive only). The category's ordered list is walked; the first known
// tool whose MCP server is registered in the agent's MCP-registration file
// (the resolved adapter's "mcp-servers-file", LOCA-80) wins and its rules.md
// is rendered. An unresolved OPTIONAL category omits its block silently (the
// normal empty-category case); an unresolved REQUIRED category omits with a
// warning (defensive — the refusal gate wins first). Text without
// "{{TOOLS." is returned unchanged (fast path — exact bytes); the input's
// trailing-newline state is otherwise preserved exactly.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// toolAdapter is one adapters/<id> entry: meta.json + rules.md.
type toolAdapter struct {
	ID        string
	Category  string
	MCPServer string
	Required  bool
	Rules     string // rules.md with trailing newlines trimmed; "" when absent/empty
}

// adaptersBundle is a loaded adapters tree. An empty bundle (found=false)
// means "tree unreachable": callers fall back to the shipped registry
// constant, and rendering omits placeholder blocks with a warning.
type adaptersBundle struct {
	found    bool
	dir      string
	byID     map[string]toolAdapter
	registry map[string]string // id → mcp-server name
}

// toolsAdaptersDir resolves the adapters tree. Lookup order (mirrors the
// bash oracle's tools_adapt_dir):
//
//  1. $AGENTY_ADAPTERS_DIR             explicit override (tests, dev layouts)
//  2. <exe>/../share/agenty/adapters    deployed tree (copy mode: XDG share)
//  3. <exe>/../adapters                 repo dev layout (go/agenty → repo/adapters)
func toolsAdaptersDir() string {
	if d := os.Getenv("AGENTY_ADAPTERS_DIR"); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	base := filepath.Dir(exe)
	for _, cand := range []string{
		filepath.Join(base, "..", "share", "agenty", "adapters"),
		filepath.Join(base, "..", "adapters"),
	} {
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
	}
	return ""
}

// toolsLoadAdapters reads the tree at dir. "" / unreadable / empty → the
// empty bundle. Entry dirs are visited in filename order (os.ReadDir sorts —
// deterministic, mirrors the bash oracle's sorted glob); an entry without a
// parseable meta.json or an id is skipped.
func toolsLoadAdapters(dir string) *adaptersBundle {
	empty := &adaptersBundle{byID: map[string]toolAdapter{}, registry: map[string]string{}}
	if dir == "" {
		return empty
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return empty
	}
	b := &adaptersBundle{byID: map[string]toolAdapter{}, registry: map[string]string{}}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		metaRaw, err := os.ReadFile(filepath.Join(dir, e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var m struct {
			ID        string `json:"id"`
			Category  string `json:"category"`
			MCPServer string `json:"mcp-server"`
			Required  bool   `json:"required"`
		}
		if json.Unmarshal(metaRaw, &m) != nil || m.ID == "" {
			continue
		}
		a := toolAdapter{ID: m.ID, Category: m.Category, MCPServer: m.MCPServer, Required: m.Required}
		if rulesRaw, err := os.ReadFile(filepath.Join(dir, e.Name(), "rules.md")); err == nil {
			a.Rules = strings.TrimRight(string(rulesRaw), "\n")
		}
		b.byID[m.ID] = a
		b.registry[m.ID] = m.MCPServer
	}
	if len(b.byID) == 0 {
		return empty
	}
	b.found = true
	b.dir = dir
	return b
}

// toolsServerRegistry: tool id → MCP server name. The adapters tree is the
// source of truth (LOCA-41); the shipped constant in tools.go is the
// fallback when the tree is unreachable. tests/smoke.sh drift-checks both
// against adapters/*/meta.json.
func toolsServerRegistry() map[string]string {
	ad := toolsLoadAdapters(toolsAdaptersDir())
	if ad.found {
		return ad.registry
	}
	return toolsRegistry
}

// Render warnings — PARITY CONTRACT strings (bash mirror: watch.sh).
const (
	toolsWarnNoAdapters = "tools adapters not found — prompt placeholders omitted"
	toolsWarnMalformed  = "tools config malformed — rendering with shipped default categories"
)

func toolsWarnNoRules(id string) string {
	return fmt.Sprintf("no rules.md for tool '%s' — placeholder omitted", id)
}

func toolsWarnRequired(cat string) string {
	return fmt.Sprintf("required category '%s' unresolved at render — placeholder omitted", cat)
}

var toolsCatRE = regexp.MustCompile(`^[a-z0-9-]+$`)

// toolsPlaceholderCat reports whether s is exactly a block-form placeholder
// and returns its category.
func toolsPlaceholderCat(s string) (string, bool) {
	const pre = "{{TOOLS."
	if !strings.HasPrefix(s, pre) || !strings.HasSuffix(s, "}}") || len(s) <= len(pre)+2 {
		return "", false
	}
	cat := s[len(pre) : len(s)-2]
	if !toolsCatRE.MatchString(cat) {
		return "", false
	}
	return cat, true
}

// renderOutcome is one category's resolution result.
type renderOutcome struct {
	verdict string // "ok" | "norules" | "omit" | "noad"
	id      string
	text    string
}

// toolsRenderPrompt renders {{TOOLS.<category>}} placeholders in prompt
// text. regFile is the agent's MCP-registration file — the resolved
// adapter's "mcp-servers-file" (availability, LOCA-80); confDir locates
// tools.json (effective categories). Returns the rendered text and a
// deduplicated "; "-joined warning ("" when none). See the file header for
// the contract.
func toolsRenderPrompt(text, regFile, confDir string) (string, string) {
	if !strings.Contains(text, "{{TOOLS.") {
		return text, "" // fast path — exact bytes
	}
	ad := toolsLoadAdapters(toolsAdaptersDir())

	// Effective categories: a VALID tools.json wins; a missing file falls back
	// to the shipped defaults silently (feature-inactive semantics); a present
	// but malformed one falls back WITH a warning (defensive — the refusal
	// gate rejects malformed configs before any spawn).
	cats := toolsDefaultCategories()
	malformed := false
	confPath := filepath.Join(confDir, "tools.json")
	if _, statErr := os.Stat(confPath); statErr == nil {
		valid := false
		if raw, err := os.ReadFile(confPath); err == nil {
			var top map[string]json.RawMessage
			if json.Unmarshal(raw, &top) == nil && top != nil {
				if catsRaw, has := top["categories"]; has {
					if p, ok := toolsParseCategories(catsRaw); ok {
						cats, valid = p, true
					}
				}
			}
		}
		malformed = !valid
	}

	servers := toolsServers(regFile)

	resolved := map[string]renderOutcome{}
	var warns []string
	warnAdd := func(w string) {
		for _, x := range warns {
			if x == w {
				return
			}
		}
		warns = append(warns, w)
	}
	if malformed {
		warnAdd(toolsWarnMalformed)
	}
	resolve := func(cat string) renderOutcome {
		if r, ok := resolved[cat]; ok {
			return r
		}
		var r renderOutcome
		if !ad.found {
			r = renderOutcome{verdict: "noad"}
		} else {
			winner := ""
			for _, id := range cats[cat] {
				server, known := ad.registry[id]
				if !known {
					continue // unknown ids are skipped, exactly like the resolver's status
				}
				if servers[server] {
					winner = id
					break
				}
			}
			switch {
			case winner == "":
				r = renderOutcome{verdict: "omit"}
			case ad.byID[winner].Rules != "":
				r = renderOutcome{verdict: "ok", id: winner, text: ad.byID[winner].Rules}
			default:
				r = renderOutcome{verdict: "norules", id: winner}
			}
		}
		resolved[cat] = r
		return r
	}
	// warnFor records the non-"ok" outcomes; emit writes the rules text.
	emitVerdict := func(cat string, r renderOutcome, emit func(string)) {
		switch r.verdict {
		case "ok":
			if emit != nil {
				emit(r.text)
			}
		case "norules":
			warnAdd(toolsWarnNoRules(r.id))
		case "noad":
			warnAdd(toolsWarnNoAdapters)
		case "omit":
			if cat == toolsRequiredCategory {
				warnAdd(toolsWarnRequired(cat))
			}
		}
	}

	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.Trim(line, " \t")
		if cat, ok := toolsPlaceholderCat(trimmed); ok {
			// Block form: the whole line is replaced, or omitted.
			r := resolve(cat)
			if r.verdict == "ok" {
				out = append(out, r.text)
			} else {
				emitVerdict(cat, r, nil)
			}
			continue
		}
		if !strings.Contains(line, "{{TOOLS.") {
			out = append(out, line)
			continue
		}
		// Inline form: replace (or remove) each placeholder substring.
		var b strings.Builder
		rest := line
		for {
			i := strings.Index(rest, "{{TOOLS.")
			if i < 0 {
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:i])
			rest = rest[i+len("{{TOOLS."):]
			j := strings.Index(rest, "}}")
			if j < 0 {
				// No closing braces — leave the remainder literal.
				b.WriteString("{{TOOLS.")
				b.WriteString(rest)
				rest = ""
				break
			}
			cat := rest[:j]
			if !toolsCatRE.MatchString(cat) {
				// Not a valid category — reproduce the occurrence literally.
				b.WriteString("{{TOOLS.")
				b.WriteString(cat)
				b.WriteString("}}")
				rest = rest[j+2:]
				continue
			}
			r := resolve(cat)
			if r.verdict == "ok" {
				b.WriteString(r.text)
			} else {
				emitVerdict(cat, r, nil)
			}
			rest = rest[j+2:]
		}
		out = append(out, b.String())
	}
	warn := ""
	if len(warns) > 0 {
		warn = strings.Join(warns, "; ")
	}
	return strings.Join(out, "\n"), warn
}
