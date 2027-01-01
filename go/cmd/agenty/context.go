package main

// LOCA-190 — context-aware watcher scans (docs/PLAN-context-aware-scans.md):
// the per-project CONTEXT DIGEST. One bounded markdown file per watched
// project under $LCState/context/, built from the two sources the task names:
// the board's recent history (recently completed tasks, the in-flight and
// blocked tasks, recent decision-bearing comments, attachment pointers) and
// the project's git history (branch, recent commits, version). The digest is a
// pointer and summary — bounded by a hard cap so reading it costs little
// context — and every read degrades instead of failing: an unmapped project, a
// disabled REST mode, a board outage or a non-git directory each replace their
// section with a one-line note, never aborting the build.
//
// Consumers: the worker sessions (via the project-context skill, which makes
// reading the digest a session-start step — the prompt BYTES stay untouched,
// the frozen-lineage discipline of LOCA-157/194), the maintenance watcher and
// custom-watcher definitions (both through this file's CLI face, `agenty
// context`), and the rotation daemon itself, which keeps every watched
// project's digest fresh on its scan cycle (TTL-gated, silent, best-effort —
// it writes nothing to the watch log and nothing under watch/).
//
// The builder reads only routes the paca MCP client itself uses (confirmed
// against the installed @paca-ai/paca-mcp): the tasks list with a status_id
// filter, /tasks/<id>/activities and /tasks/<id>/attachments. Status lane IDs
// are resolved from the live task-statuses feed by category/name — never
// hardcoded, and never guessed (the LOCA-24 statusId lesson).
//
// LOCA-279 (story LOCA-273, docs/PLAN-bootstrap-autosetup.md §4.5) adds the
// optional THIRD source: the per-project bootstrap state file LOCA-277
// writes ($LCState/bootstrap/<slug>.json, refreshed by `agenty bootstrap
// scan`) — one bounded Bootstrap section (stack, verdict, open gaps, filed
// setup-task count) so a worker session sees the project's quality state
// before adopting. No state file renders no section; corrupt JSON degrades
// the same way — the digest never fails on bootstrap state.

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
	contextDirName        = "context" // $LCState/context/<slug>.md
	contextDefaultTTLMin  = 15        // WATCH_CONTEXT_TTL_MINUTES default
	contextDoneCap        = 8         // Recently completed lines
	contextOpenCapPerLane = 10        // In flight & blocked lines per lane
	contextDecisionTasks  = 3         // tasks whose comment threads feed Decisions
	contextCommentWindowD = 14        // comments older than this fall out
	contextCommentPerTask = 2         // newest comments kept per task
	contextCommentRunes   = 240       // per-comment truncation
	contextTitleRunes     = 120       // per-title truncation
	contextGitCommits     = 15        // git log --oneline depth
	contextHardCapBytes   = 8192      // the whole digest, bytes
	contextTasksPageSize  = 100       // one lane window per query
)

// contextSlug is the project-root → file-name mapping: the same convention as
// the operator inbox (messages/<proj-path-with-slashes-as-dashes>/) and the
// session transcript dirs, so a worker derives the digest path from its own
// project root without being told it.
func contextSlug(projectDir string) string {
	return strings.NewReplacer("/", "-", ".", "-").Replace(projectDir)
}

func contextPath(c cfg, projectDir string) string {
	return filepath.Join(c.LCState, contextDirName, contextSlug(projectDir)+".md")
}

// contextStale reports whether the digest must be rebuilt: missing, or older
// than the TTL. A non-positive TTL falls back to the default — it never reads
// as "never stale" (a 0 would hammer the board on every tick) and never as
// "always fresh" (a stale digest is worse than none).
func contextStale(c cfg, path string, now time.Time) bool {
	st, err := os.Stat(path)
	if err != nil {
		return true
	}
	ttl := c.ContextTTLMin
	if ttl <= 0 {
		ttl = contextDefaultTTLMin
	}
	return now.Sub(st.ModTime()) > time.Duration(ttl)*time.Minute
}

// truncateRunes cuts at a rune boundary (never mid-UTF-8-sequence) and marks
// the cut with an ellipsis.
func truncateRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// flattenBlockNote walks a decoded BlockNote content value and collects every
// "text" field, in document order — the shape-agnostic read of the comment
// content (blocks nest arbitrarily; the walker does not care which).
func flattenBlockNote(raw []byte) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	var parts []string
	var walk func(x any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			for k, val := range t {
				if k == "text" {
					if s, ok := val.(string); ok {
						// chunks carry their own spacing ("hello "); trim and
						// re-join so the result never doubles a space
						if s = strings.TrimSpace(s); s != "" {
							parts = append(parts, s)
						}
						continue
					}
				}
				walk(val)
			}
		case []any:
			for _, el := range t {
				walk(el)
			}
		}
	}
	walk(v)
	return strings.Join(parts, " ")
}

// extractList pulls the item array out of whatever envelope the API wrapped it
// in — the paca client itself tolerates array / {items} / {activities} /
// {data} / {data:{items}} shapes, and the digest reads the same routes, so it
// tolerates the same. nil when no list is present.
func extractList(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case map[string]any:
		for _, k := range []string{"items", "activities", "data", "content"} {
			if sub, ok := t[k]; ok {
				if l := extractList(sub); l != nil {
					return l
				}
			}
		}
	}
	return nil
}

func decodeListBody(body string) []any {
	var v any
	if json.Unmarshal([]byte(body), &v) != nil {
		return nil
	}
	return extractList(v)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func jsonSize(v any) string {
	switch t := v.(type) {
	case float64:
		return humanSize(int64(t))
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64); err == nil {
			return humanSize(n)
		}
	}
	return ""
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func parseContextTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unparseable time %q", s)
}

// ---------------------------------------------------------------------------
// the board half
// ---------------------------------------------------------------------------

// contextBoard is one project's board read: either a note (the board is
// unavailable or unmapped — the digest's only board section) or the three
// lanes plus the bounded per-task feeds.
type contextBoard struct {
	note        string
	done        []boardItem
	doneName    string
	inprog      []boardItem
	inprogName  string
	blocked     []boardItem
	blockedName string
	comments    []string
	attachments []string
}

// contextLane is one resolved status lane: its live ID and display name.
type contextLane struct {
	id   string
	name string
}

// contextResolveLanes resolves the Done / In-Progress / Blocked lanes from the
// live status feed — the same category/name discipline autoparkTarget uses
// (Blocked is name-identified, never category-identified). Lanes the board
// does not have stay empty.
func contextResolveLanes(items []boardItem) (done, inprog, blocked contextLane) {
	for _, it := range items {
		low := strings.ToLower(it.Name)
		switch {
		case it.Category == "done":
			if done.id == "" {
				done = contextLane{it.ID, it.Name}
			}
		case it.Category == "inprogress" && !strings.Contains(low, "blocked"):
			if inprog.id == "" {
				inprog = contextLane{it.ID, it.Name}
			}
		case strings.Contains(low, "blocked"):
			if blocked.id == "" {
				blocked = contextLane{it.ID, it.Name}
			}
		}
	}
	return
}

// contextTasks queries one lane and returns its items newest-number-first.
// Task numbers ascend with the work, so number-desc is the recency order;
// items without a number sort last (they stay visible, never crowding out a
// numbered task).
func (w *watcher) contextTasks(pid string, lane contextLane) ([]boardItem, error) {
	body, err := w.pacaAPI("/api/v1/projects/" + pid + "/tasks?status_id=" + lane.id +
		"&page_size=" + strconv.Itoa(contextTasksPageSize))
	if err != nil {
		return nil, err
	}
	r, ok := decodeBoard(body)
	if !ok {
		return nil, fmt.Errorf("unexpected tasks response shape")
	}
	items := r.Data.Items
	sort.SliceStable(items, func(i, j int) bool {
		ni, nj := items[i].Number, items[j].Number
		if ni == nil {
			return false
		}
		if nj == nil {
			return true
		}
		return *ni > *nj
	})
	return items, nil
}

// contextItemLabel renders a task for the digest lines: "#<number> — <title>"
// with the number prefix when the board carries one (the queue card's
// LOCA-<n> identity is project-specific; the bare number is the framework's
// neutral form).
func contextItemLabel(it boardItem) string {
	title := truncateRunes(firstNonEmpty(it.Title, it.Name), contextTitleRunes)
	if title == "" {
		title = "(untitled)"
	}
	if it.Number != nil {
		return fmt.Sprintf("#%d — %s", *it.Number, title)
	}
	return title
}

// contextNumLabel is the compact form for the per-task feeds (comments and
// attachments ride the task, not the title): "#<number>", or the truncated
// title when the board carries no number.
func contextNumLabel(it boardItem) string {
	if it.Number != nil {
		return "#" + strconv.Itoa(*it.Number)
	}
	return truncateRunes(firstNonEmpty(it.Title, it.Name), contextTitleRunes)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// contextBoardRead is the board half of the digest. A non-empty note means
// the board is unavailable or unmapped: the digest then carries the note as
// its only board section (degrade, never abort). Otherwise the three lanes
// come back sorted, plus the bounded comment/attachment feeds of the top
// tasks.
func (w *watcher) contextBoardRead(proj string, now time.Time) contextBoard {
	var b contextBoard
	if w.cfg.BoardREST != 1 {
		b.note = "board reads disabled (WATCH_BOARD_REST=0) — git history only"
		return b
	}
	pid := w.boardMapPID(proj)
	if pid == "" {
		b.note = "no board mapping for this project (WATCH_BOARD_MAP) — git history only"
		return b
	}
	if _, ok := w.boardAPIURL(); !ok {
		b.note = "board API URL unresolved (WATCH_BOARD_API / PACA_API_URL) — git history only"
		return b
	}
	body, err := w.pacaAPI("/api/v1/projects/" + pid + "/task-statuses")
	if err != nil {
		b.note = "board read failed: " + err.Error()
		return b
	}
	tr, ok := decodeBoard(body)
	if !ok {
		b.note = "board read failed: unexpected status response shape"
		return b
	}
	dl, il, bl := contextResolveLanes(tr.Data.Items)
	if dl.id == "" && il.id == "" && bl.id == "" {
		b.note = "board read failed: no Done / In-Progress / Blocked lane in the status feed"
		return b
	}
	if dl.id != "" {
		if b.done, err = w.contextTasks(pid, dl); err != nil {
			b.note = "board read failed: " + err.Error()
			return b
		}
		b.doneName = dl.name
	}
	if il.id != "" {
		if b.inprog, err = w.contextTasks(pid, il); err != nil {
			b.note = "board read failed: " + err.Error()
			return b
		}
		b.inprogName = il.name
	}
	if bl.id != "" {
		if b.blocked, err = w.contextTasks(pid, bl); err != nil {
			b.note = "board read failed: " + err.Error()
			return b
		}
		b.blockedName = bl.name
	}

	// The decision/attachment feeds ride the most recent tasks across the
	// three lanes (number-desc) — bounded queries, bounded output.
	var top []boardItem
	seen := map[string]bool{}
	for _, lane := range [][]boardItem{b.inprog, b.blocked, b.done} {
		for _, it := range lane {
			if seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			top = append(top, it)
		}
	}
	sort.SliceStable(top, func(i, j int) bool {
		ni, nj := top[i].Number, top[j].Number
		if ni == nil {
			return false
		}
		if nj == nil {
			return true
		}
		return *ni > *nj
	})
	if len(top) > contextDecisionTasks {
		top = top[:contextDecisionTasks]
	}

	type contextNote struct{ date, text string }
	cutoff := now.AddDate(0, 0, -contextCommentWindowD)
	for _, it := range top {
		label := contextNumLabel(it)
		// comments — the decision channel; the activity feed tolerates a 404
		// (a task with no thread) and any shape surprise by skipping.
		if body, err := w.pacaAPI("/api/v1/projects/" + pid + "/tasks/" + it.ID + "/activities"); err == nil {
			var kept []contextNote
			for _, a := range decodeListBody(body) {
				m, ok := a.(map[string]any)
				if !ok {
					continue
				}
				if at, _ := m["activity_type"].(string); !strings.Contains(strings.ToLower(at), "comment") {
					continue
				}
				createdRaw, _ := m["created_at"].(string)
				date := ""
				if created, err := parseContextTime(createdRaw); err == nil {
					if created.Before(cutoff) {
						continue // outside the decision window
					}
					date = created.Format("2006-01-02")
				} // an unparseable timestamp stays in (conservative: never drop on a shape surprise)
				contentRaw, _ := json.Marshal(m["content"])
				text := flattenBlockNote(contentRaw)
				if text == "" {
					continue
				}
				kept = append(kept, contextNote{date, truncateRunes(text, contextCommentRunes)})
			}
			if len(kept) > contextCommentPerTask {
				kept = kept[len(kept)-contextCommentPerTask:]
			}
			for _, k := range kept {
				ds := ""
				if k.date != "" {
					ds = " " + k.date
				}
				b.comments = append(b.comments, fmt.Sprintf("- %s (comment%s): %s", label, ds, k.text))
			}
		}
		// attachments — metadata pointers only, bytes never fetched
		if body, err := w.pacaAPI("/api/v1/projects/" + pid + "/tasks/" + it.ID + "/attachments"); err == nil {
			for _, a := range decodeListBody(body) {
				m, ok := a.(map[string]any)
				if !ok {
					continue
				}
				name := firstString(m, "file_name", "name", "filename")
				if name == "" {
					continue
				}
				size := jsonSize(m["file_size"])
				if size == "" {
					size = jsonSize(m["size"])
				}
				if size != "" {
					b.attachments = append(b.attachments,
						fmt.Sprintf("- %s: %s (%s)", label, name, size))
				} else {
					b.attachments = append(b.attachments, fmt.Sprintf("- %s: %s", label, name))
				}
			}
		}
	}
	return b
}

// ---------------------------------------------------------------------------
// the git half
// ---------------------------------------------------------------------------

// contextGit is the git half: branch, VERSION, the last commits. Every git
// read goes through gitRun (10s timeout, "" on failure); a non-repo or a
// failing git degrades to the one-line note, never aborts the digest.
func contextGit(proj string) string {
	if gitRun(proj, "rev-parse", "--is-inside-work-tree") != "true" {
		return "(no git history)"
	}
	var b strings.Builder
	if s := gitRun(proj, "branch", "--show-current"); s != "" {
		b.WriteString("branch: " + s + "\n")
	} else {
		b.WriteString("branch: (detached)\n")
	}
	if v, err := os.ReadFile(filepath.Join(proj, "VERSION")); err == nil {
		if s := strings.TrimSpace(string(v)); s != "" {
			b.WriteString("version: " + strings.SplitN(s, "\n", 2)[0] + "\n")
		}
	}
	if log := gitRun(proj, "log", "--oneline", "-n", strconv.Itoa(contextGitCommits)); log != "" {
		for _, line := range strings.Split(log, "\n") {
			if line != "" {
				b.WriteString("- " + line + "\n")
			}
		}
	} else {
		b.WriteString("(no commits yet)\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// ---------------------------------------------------------------------------
// assembly + cap
// ---------------------------------------------------------------------------

// capContextDigest assembles header + sections under the hard cap. Sections
// drop bottom-up (the git half and the pointer sections go first — they are
// the cheapest to re-read live); a surviving oversized section is cut at the
// cap, and every capped digest says so.
func capContextDigest(header string, sections []string) string {
	join := func(ss []string) string { return strings.Join(ss, "\n\n") }
	full := header + "\n" + join(sections) + "\n"
	if len(full) <= contextHardCapBytes {
		return full
	}
	marker := "\n…(digest truncated at " + strconv.Itoa(contextHardCapBytes) +
		" bytes — the full history lives in the board and git)\n"
	for keep := len(sections) - 1; keep > 0; keep-- {
		cand := header + "\n" + join(sections[:keep]) + "\n" + marker
		if len(cand) <= contextHardCapBytes {
			return cand
		}
	}
	// even the header + first section + marker exceed the cap: cut the section
	room := contextHardCapBytes - len(header) - 1 - len(marker)
	if room < 0 {
		room = 0
	}
	sec := sections[0]
	if len(sec) > room {
		sec = sec[:room]
	}
	return header + "\n" + sec + "\n" + marker
}

// contextBootstrapSection renders the digest's optional Bootstrap section
// (LOCA-279, docs/PLAN-bootstrap-autosetup.md §4.5): the project's bootstrap
// state file — LOCA-277's per-project record, refreshed by `agenty bootstrap
// scan` — as ONE bounded line: stack, verdict, the open gaps and the COUNT
// of filed setup tasks. The second result is false when there is no state to
// render (no file, unreadable, corrupt JSON, nothing in it): the section is
// simply absent — the digest never fails on bootstrap state, the same
// degrade-never-abort discipline as the board half. The filed-task UUIDs stay
// out of the line by design: they are board internals, and
// `agenty bootstrap --status` is the face that names them.
func contextBootstrapSection(c cfg, proj string) (string, bool) {
	path := filepath.Join(c.LCState, "bootstrap", contextSlug(proj)+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var st bootstrapState
	if err := json.Unmarshal(b, &st); err != nil {
		return "", false
	}
	if st.Stack == "" && st.Verdict == "" {
		return "", false
	}
	line := "stack: " + st.Stack + " — verdict: " + st.Verdict
	switch {
	case len(st.Gaps) == 0:
		line += " — no open gaps"
	default:
		shown := st.Gaps
		trunc := 0
		if len(shown) > 4 {
			trunc = len(shown) - 4
			shown = shown[:4]
		}
		var parts []string
		for _, g := range shown {
			parts = append(parts, g.Prereq+" ("+g.Status+")")
		}
		line += fmt.Sprintf(" — %d open gaps: %s", len(st.Gaps), strings.Join(parts, ", "))
		if trunc > 0 {
			line += fmt.Sprintf(", +%d more", trunc)
		}
	}
	if len(st.FiledTasks) > 0 {
		line += fmt.Sprintf(" — filed setup tasks: %d", len(st.FiledTasks))
	}
	if st.AnalyzedAt != "" {
		line += " — analyzed " + st.AnalyzedAt
	}
	return "## Bootstrap\n" + line, true
}

// buildContextDigest is the builder: board half + git half (+ the optional
// bootstrap half, LOCA-279) → the capped digest markdown. It returns an
// error only for programming faults; every environmental surprise degrades
// into a section note.
func buildContextDigest(w *watcher, proj string, now time.Time) (string, error) {
	var sections []string

	b := w.contextBoardRead(proj, now)
	if b.note != "" {
		sections = append(sections, "## Board\n"+b.note)
	} else {
		var doneLines []string
		for _, it := range b.done {
			if len(doneLines) >= contextDoneCap {
				break
			}
			doneLines = append(doneLines, "- "+contextItemLabel(it)+" (Done)")
		}
		if len(doneLines) == 0 {
			doneLines = []string{"(nothing completed yet — or the Done lane is unreadable)"}
		}
		sections = append(sections, "## Recently completed\n"+strings.Join(doneLines, "\n"))

		var openLines []string
		for _, it := range b.inprog {
			if len(openLines) >= contextOpenCapPerLane {
				break
			}
			openLines = append(openLines, "- "+contextItemLabel(it)+" ("+b.inprogName+")")
		}
		for _, it := range b.blocked {
			if len(openLines) >= 2*contextOpenCapPerLane {
				break
			}
			openLines = append(openLines, "- "+contextItemLabel(it)+" ("+b.blockedName+")")
		}
		if len(openLines) == 0 {
			openLines = []string{"(nothing in flight)"}
		}
		sections = append(sections, "## In flight & blocked\n"+strings.Join(openLines, "\n"))

		if len(b.comments) > 0 {
			sections = append(sections, "## Decisions & notes\n"+strings.Join(b.comments, "\n"))
		}
		if len(b.attachments) > 0 {
			sections = append(sections, "## Attachments\n"+strings.Join(b.attachments, "\n"))
		}
	}

	// LOCA-279 — the optional third source: the project's bootstrap state
	// (LOCA-277's per-project file). Absent file or corrupt JSON renders no
	// section at all; it never fails the build. The section sits with the
	// state half — before Git history — so the 8 KB cap drops the cheaper
	// tail (git + pointer sections) first, keeping the adoption-relevant
	// state (board, in-flight, bootstrap) alive.
	bootstrapSec, hasBootstrap := contextBootstrapSection(w.cfg, proj)
	if hasBootstrap {
		sections = append(sections, bootstrapSec)
	}

	ttl := w.cfg.ContextTTLMin
	if ttl <= 0 {
		ttl = contextDefaultTTLMin
	}
	sources := "Paca board, git"
	if hasBootstrap {
		sources += ", bootstrap"
	}
	header := fmt.Sprintf("# Project context — %s\nBuilt: %s (TTL %dm) — sources: %s",
		proj, now.UTC().Format(time.RFC3339), ttl, sources)
	sections = append(sections, "## Git history\n"+contextGit(proj))
	return capContextDigest(header, sections), nil
}

// writeDigestFile is the atomic write both the daemon refresh and the CLI
// share: temp file in the target dir, then rename (a reader never sees a half
// digest).
func writeDigestFile(c cfg, proj, text string) error {
	path := contextPath(c, proj)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ctx-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

// refreshContextDigest keeps one project's digest fresh: TTL-gated, silent
// and best-effort by contract — it never writes the watch log and never fails
// the caller's pass (the digest is advisory; a failed build retries next
// tick). WATCH_CONTEXT=off short-circuits before anything is read.
func (w *watcher) refreshContextDigest(proj string, now time.Time) {
	if w.cfg.ContextMode == "off" {
		return
	}
	path := contextPath(w.cfg, proj)
	if !contextStale(w.cfg, path, now) {
		return
	}
	text, err := buildContextDigest(w, proj, now)
	if err != nil {
		return
	}
	_ = writeDigestFile(w.cfg, proj, text)
}

// ---------------------------------------------------------------------------
// the CLI face
// ---------------------------------------------------------------------------

const contextUsage = `usage: agenty context [<dir>] [--path|--force|--quiet]

Build (or print) the per-project context digest — the bounded summary of the
board's recent history and the project's git history that worker sessions read
at start. <dir> defaults to the current directory.

  --path    print just the digest file path (builds it when missing)
  --force   rebuild regardless of the TTL
  --quiet   build when stale, print nothing (exit status only)

The digest lives at $HOME/.local/state/agenty/context/<project-slug>.md and is
kept fresh by the watcher's scan cycle (WATCH_CONTEXT_TTL_MINUTES, default 15;
WATCH_CONTEXT=off disables the daemon refresh — an explicit call here always
builds).`

func contextMain(args []string) {
	var dir string
	var showPath, force, quiet bool
	for _, a := range args {
		switch a {
		case "--path":
			showPath = true
		case "--force":
			force = true
		case "--quiet":
			quiet = true
		case "-h", "--help":
			fmt.Println(contextUsage)
			return
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintln(os.Stderr, "agenty context: unknown flag "+a+"\n"+contextUsage)
				os.Exit(2)
			}
			if dir != "" {
				fmt.Fprintln(os.Stderr, "agenty context: one directory at a time\n"+contextUsage)
				os.Exit(2)
			}
			dir = a
		}
	}
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(os.Stderr, "agenty context: "+err.Error())
			os.Exit(1)
		}
		dir = cwd
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agenty context: "+err.Error())
		os.Exit(1)
	}

	w := &watcher{cfg: loadCfg()}
	path := contextPath(w.cfg, abs)
	stale := force || contextStale(w.cfg, path, time.Now())

	if showPath {
		if stale {
			if text, err := buildContextDigest(w, abs, time.Now()); err == nil {
				_ = writeDigestFile(w.cfg, abs, text)
			}
		}
		fmt.Println(path)
		return
	}

	var text string
	if stale {
		text, err = buildContextDigest(w, abs, time.Now())
		if err != nil {
			fmt.Fprintln(os.Stderr, "agenty context: "+err.Error())
			os.Exit(1)
		}
		if werr := writeDigestFile(w.cfg, abs, text); werr != nil {
			fmt.Fprintln(os.Stderr, "agenty context: warning: cannot write "+path+": "+werr.Error())
		}
	} else {
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			fmt.Fprintln(os.Stderr, "agenty context: "+rerr.Error())
			os.Exit(1)
		}
		text = string(b)
	}
	if !quiet {
		fmt.Print(text)
	}
}
