package main

// LOCA-42 — the tool catalog: committed data + local overlay, BROWSING ONLY
// (docs/PLAN-pluggable-tools.md §6).
//
// config/tool-catalog.json — committed with the framework, deployed to the
// XDG share dir, produced by bin/collect-tool-catalog — is the discovery
// surface: real open-source MCP tools per category with stars, license and
// a `verified` date, so a user can browse what exists instead of being
// limited to the shipped adapters. The local overlay
// (~/.config/agenty/tool-catalog.local.json) is what `agenty tools refresh`
// writes: a fresh collection for a user on an older framework version.
//
// THE OVERLAY FEEDS BROWSING ONLY — NEVER RESOLUTION. Resolution stays
// tools.json → adapters-tree id → MCP-server registration in the agent's
// MCP-registration file (LOCA-80)
// (PLAN §6: "The overlay never changes resolution — only the catalog data").
// Nothing in tools.go's resolver or the watchers' refusal path reads either
// catalog file; `agenty tools set` keeps validating ids against the adapters
// registry alone.
//
// Committed-catalog lookup mirrors toolsAdaptersDir (adapters.go):
//
//	1. $AGENTY_TOOL_CATALOG            explicit override (tests, dev layouts)
//	2. <exe>/../share/agenty/tool-catalog.json   deployed tree (copy mode)
//	3. <exe>/../config/tool-catalog.json           repo dev layout
//
// The refresh collector is located the same way: $AGENTY_COLLECT_TOOL_CATALOG,
// next to the executable (copy mode deploys it beside the binary), the repo's
// bin/ (dev layout), then PATH.
//
// Merge rule for browsing: per category, the committed entries come first in
// their collected (stars-descending) order; an overlay entry with the same id
// REPLACES the committed one in place, an overlay-only entry is appended.
// Categories are the union of both sources, sorted by name.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// catalogEntry is one committed/overlay catalog entry (the collector's shape).
type catalogEntry struct {
	ID        string  `json:"id"`
	Repo      string  `json:"repo"`
	Stars     int     `json:"stars"`
	MCPServer string  `json:"mcp-server"`
	Summary   string  `json:"summary"`
	License   *string `json:"license"` // null = no license detected → "unknown"
	Verified  string  `json:"verified"`
}

// catalogDoc is a parsed tool-catalog.json.
type catalogDoc struct {
	Generated  string                    `json:"generated"`
	Categories map[string][]catalogEntry `json:"categories"`
}

// toolsCatalogPath resolves the committed catalog ("" when none is found).
func toolsCatalogPath() string {
	if p := os.Getenv("AGENTY_TOOL_CATALOG"); p != "" {
		return p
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
		filepath.Join(base, "..", "share", "agenty", "tool-catalog.json"),
		filepath.Join(base, "..", "config", "tool-catalog.json"),
	} {
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	return ""
}

// toolsCatalogOverlayPath is the local overlay `refresh` writes and `catalog`
// browses — next to tools.json so AGENTY_CONFIG_DIR keeps them together.
func toolsCatalogOverlayPath(confDir string) string {
	return filepath.Join(confDir, "tool-catalog.local.json")
}

// toolsCollectorPath locates bin/collect-tool-catalog ("" when nowhere).
func toolsCollectorPath() string {
	if p := os.Getenv("AGENTY_COLLECT_TOOL_CATALOG"); p != "" {
		return p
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
		filepath.Join(base, "collect-tool-catalog"),              // copy mode: beside the binary
		filepath.Join(base, "..", "bin", "collect-tool-catalog"), // repo dev: go/agenty → repo/bin
	} {
		if st, err := os.Stat(cand); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return cand
		}
	}
	if p, err := exec.LookPath("collect-tool-catalog"); err == nil {
		return p
	}
	return ""
}

// toolsLoadCatalog reads and parses a catalog file. Entries without an id or
// a repo are dropped defensively (they could never be displayed or picked).
func toolsLoadCatalog(path string) (*catalogDoc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc catalogDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if doc.Categories == nil {
		doc.Categories = map[string][]catalogEntry{}
	}
	for cat, entries := range doc.Categories {
		kept := make([]catalogEntry, 0, len(entries))
		for _, e := range entries {
			if e.ID != "" && e.Repo != "" {
				kept = append(kept, e)
			}
		}
		doc.Categories[cat] = kept
	}
	return &doc, nil
}

// toolsCatalogView is the merged browsing view of both sources.
type toolsCatalogView struct {
	CommittedPath string // "" when no committed catalog exists
	OverlayPath   string // the overlay path (whether or not it loaded)
	Committed     *catalogDoc
	Overlay       *catalogDoc // nil when absent or unreadable
	Categories    []string    // union of both sources, sorted by name
	OverlayCats   map[string]bool
	ByCat         map[string][]catalogEntry
}

// toolsCatalogBuild merges committed + overlay per the file header's rule.
func toolsCatalogBuild(committedPath, overlayPath string, committed, overlay *catalogDoc) *toolsCatalogView {
	v := &toolsCatalogView{
		CommittedPath: committedPath,
		OverlayPath:   overlayPath,
		Committed:     committed,
		Overlay:       overlay,
		OverlayCats:   map[string]bool{},
		ByCat:         map[string][]catalogEntry{},
	}
	names := map[string]bool{}
	if committed != nil {
		for name := range committed.Categories {
			names[name] = true
		}
	}
	if overlay != nil {
		for name := range overlay.Categories {
			names[name] = true
		}
	}
	for name := range names {
		v.Categories = append(v.Categories, name)
	}
	sort.Strings(v.Categories)
	for _, name := range v.Categories {
		var base []catalogEntry
		if committed != nil {
			base = committed.Categories[name]
		}
		if overlay == nil {
			v.ByCat[name] = base
			continue
		}
		ov, hasOv := overlay.Categories[name]
		if !hasOv {
			v.ByCat[name] = base
			continue
		}
		v.OverlayCats[name] = true
		merged := make([]catalogEntry, 0, len(base)+len(ov))
		atID := map[string]int{}
		for _, e := range base {
			atID[e.ID] = len(merged)
			merged = append(merged, e)
		}
		for _, e := range ov {
			if idx, ok := atID[e.ID]; ok {
				merged[idx] = e // overlay replaces the committed entry in place
				continue
			}
			atID[e.ID] = len(merged)
			merged = append(merged, e)
		}
		v.ByCat[name] = merged
	}
	return v
}

// toolsCatalogLicense renders the license cell ("unknown" when null).
func toolsCatalogLicense(e catalogEntry) string {
	if e.License == nil || *e.License == "" {
		return "unknown"
	}
	return *e.License
}

// toolsCatalogLines renders the browse output. onlyCat "" → every category
// (plus the union summary line); a named category → that block only.
func toolsCatalogLines(v *toolsCatalogView, onlyCat string) []string {
	var out []string
	if v.Committed != nil {
		out = append(out, fmt.Sprintf("tool catalog: %s (generated %s)", v.CommittedPath, v.Committed.Generated))
	}
	if v.Overlay != nil {
		out = append(out, fmt.Sprintf("tool catalog overlay: %s (generated %s)", v.OverlayPath, v.Overlay.Generated))
	}
	if onlyCat == "" {
		if len(v.Categories) == 0 {
			out = append(out, "categories: (none)")
		} else {
			out = append(out, "categories: "+strings.Join(v.Categories, ", "))
		}
		out = append(out, "")
	}
	for _, name := range v.Categories {
		if onlyCat != "" && name != onlyCat {
			continue
		}
		entries := v.ByCat[name]
		mark := ""
		if v.OverlayCats[name] {
			mark = " [overlay]"
		}
		out = append(out, fmt.Sprintf("%s%s (%d entries):", name, mark, len(entries)))
		if len(entries) == 0 {
			out = append(out, "  (no entries)")
			continue
		}
		for _, e := range entries {
			out = append(out, fmt.Sprintf("  %s  stars=%d  license=%s  verified=%s  mcp-server=%s",
				e.ID, e.Stars, toolsCatalogLicense(e), e.Verified, e.MCPServer))
			detail := "    " + e.Repo
			if e.Summary != "" {
				detail += " — " + e.Summary
			}
			out = append(out, detail)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// CLI — `agenty tools catalog [category]` / `agenty tools refresh` (Go-only)
// ---------------------------------------------------------------------------

// toolsCmdCatalog browses the committed catalog plus the local overlay.
// A missing catalog is a legitimate state (an older framework version) — it
// prints the refresh hint and exits 0; an unreadable committed catalog is a
// deploy/repo problem and fails loudly.
func toolsCmdCatalog(confDir, onlyCat string) {
	committedPath := toolsCatalogPath()
	overlayPath := toolsCatalogOverlayPath(confDir)
	var committed *catalogDoc
	if committedPath != "" {
		doc, err := toolsLoadCatalog(committedPath)
		switch {
		case err == nil:
			committed = doc
		case os.IsNotExist(err):
			// No committed catalog (a deploy that lost it, or an env override
			// pointing nowhere) — the overlay-only path below or the
			// "none found" refresh hint handles it.
		default:
			fmt.Fprintf(os.Stderr, "agenty tools: error: tool catalog unreadable: %v\n", err)
			os.Exit(1)
		}
	}
	var overlay *catalogDoc
	if st, err := os.Stat(overlayPath); err == nil && !st.IsDir() {
		doc, err := toolsLoadCatalog(overlayPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "agenty tools: warning: overlay unreadable (%v) — ignoring it\n", err)
		} else {
			overlay = doc
		}
	}
	if committed == nil && overlay == nil {
		fmt.Printf("tool catalog: none found — run 'agenty tools refresh' to collect a local one\n")
		return
	}
	v := toolsCatalogBuild(committedPath, overlayPath, committed, overlay)
	if onlyCat != "" {
		found := false
		for _, name := range v.Categories {
			if name == onlyCat {
				found = true
				break
			}
		}
		if !found {
			fmt.Fprintf(os.Stderr, "agenty tools: error: no such category '%s' (known: %s)\n",
				onlyCat, strings.Join(v.Categories, ", "))
			os.Exit(1)
		}
	}
	for _, line := range toolsCatalogLines(v, onlyCat) {
		fmt.Println(line)
	}
}

// toolsCmdRefresh re-runs the collector into the local overlay — the overlay
// feeds browsing only, never resolution (file header).
func toolsCmdRefresh(confDir string, args []string) {
	category := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--category" {
			if i+1 >= len(args) {
				toolsUsage()
			}
			category = args[i+1]
			i++
		} else {
			toolsUsage()
		}
	}
	overlayPath := toolsCatalogOverlayPath(confDir)
	collector := toolsCollectorPath()
	if collector == "" {
		fmt.Fprintf(os.Stderr, "agenty tools: error: refresh needs 'collect-tool-catalog' (not found beside the binary, in the repo bin/ or on PATH; override with AGENTY_COLLECT_TOOL_CATALOG)\n")
		os.Exit(1)
	}
	cmdArgs := []string{"--out", overlayPath}
	if category != "" {
		cmdArgs = append(cmdArgs, "--category", category)
	}
	cmd := exec.Command(collector, cmdArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "agenty tools: error: refresh failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("refreshed: %s (browsing only — never affects resolution)\n", overlayPath)
}
