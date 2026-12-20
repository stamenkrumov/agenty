package main

// Paca REST board reads + autopark target lookup (watch.sh lines 472–603)
// and the autopark guard's board WRITES (park/valve PATCHes and the audit
// comment — watch.sh 604–731): pacaAPIM, jqStr, autoparkCommentBody and
// decodeBoardItems below.

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// pacaAPI mirrors paca_api(): GET with the paca MCP's auth (X-API-Key +
// optional X-Agent-ID from mcp-keep.json), body on 2xx, error otherwise.
// The key is resolved once and cached, like the bash _PACA_KEY cache.
func (w *watcher) pacaAPI(path string) (string, error) {
	if w.pacaKey == "" {
		w.pacaKey, w.pacaAgent = pacaCreds(w.cfg.BoardMCPCfg)
	}
	if w.pacaKey == "" {
		return "", fmt.Errorf("no PACA_API_KEY")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", w.cfg.BoardAPI+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-API-Key", w.pacaKey)
	if w.pacaAgent != "" {
		req.Header.Set("X-Agent-ID", w.pacaAgent)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 64*1024)
	chunk := make([]byte, 32*1024)
	for {
		n, err := resp.Body.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if err != nil {
			break
		}
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("http %d", resp.StatusCode)
	}
	return string(buf), nil
}

// pacaCreds mirrors the jq reads of mcp-keep.json:
// .mcpServers.paca.env.PACA_API_KEY // empty and …PACA_AGENT_ID // empty.
func pacaCreds(cfgPath string) (key, agent string) {
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		return "", ""
	}
	var v struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(b, &v) != nil {
		return "", ""
	}
	paca, ok := v.MCPServers["paca"]
	if !ok {
		return "", ""
	}
	return paca.Env["PACA_API_KEY"], paca.Env["PACA_AGENT_ID"]
}

// boardItem is one Paca API item (tasks, statuses, sprints, types).
type boardItem struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Category   string `json:"category"`
	Status     string `json:"status"`
	CreatedAt  string `json:"created_at"`
	TaskTypeID string `json:"task_type_id"`
	Title      string `json:"title"`
	// Number is the task's board number (LOCA-88 — the queue card shows
	// "LOCA-<n>", not the UUID); absent on responses that do not carry it.
	Number *int `json:"number,omitempty"`
}

type boardResp struct {
	Success bool `json:"success"`
	Data    struct {
		Items []boardItem `json:"items"`
	} `json:"data"`
}

func decodeBoard(body string) (boardResp, bool) {
	var r boardResp
	dec := json.NewDecoder(strings.NewReader(body))
	if err := dec.Decode(&r); err != nil {
		return r, false
	}
	return r, r.Success
}

// unmappedSkip reports whether a PULL spawn must be skipped because the
// project has NO board mapping (LOCA-176, 2026-12-20): the map file exists
// (the operator opted into board-driven work) but the project is not in it,
// so a spawned worker could never adopt or read a task — the pmaports
// 47-spawns-in-24h waste LOCA-174 surfaced. Fail-open stays for the OTHER
// unknowns: REST disabled (legacy mode) or the map file missing/corrupt —
// those are config errors, not a per-dir verdict (the vodoravno 2026-10-23
// incident: an API failure must never read as "no work"). Mirror:
// watchers/task-rotation/watch.sh (unmapped_skip — same rule, same values).
func (w *watcher) unmappedSkip(proj string) bool {
	if w.cfg.BoardREST != 1 {
		return false
	}
	b, err := os.ReadFile(w.cfg.BoardMap)
	if err != nil {
		return false // no map file — config error, fail open (existing unknown behavior)
	}
	var m map[string]string
	if json.Unmarshal(b, &m) != nil {
		return false // corrupt map — config error, fail open like a missing file
	}
	return m[proj] == "" // key absent OR empty value — there is no board to work from
}

// boardMapPID mirrors the jq lookup `.[$p] // empty` in WATCH_BOARD_MAP.
func (w *watcher) boardMapPID(proj string) string {
	b, err := os.ReadFile(w.cfg.BoardMap)
	if err != nil {
		return ""
	}
	var m map[string]string
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	return m[proj]
}

// boardAPIURL fills WATCH_BOARD_API from the MCP cfg's PACA_API_URL when the
// operator never set it (watch.sh board_work line 527 / autopark_target 569).
func (w *watcher) boardAPIURL() (string, bool) {
	if w.cfg.BoardAPI != "" {
		return w.cfg.BoardAPI, true
	}
	b, err := os.ReadFile(w.cfg.BoardMCPCfg)
	if err != nil {
		return "", false
	}
	var v struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(b, &v) != nil {
		return "", false
	}
	url := v.MCPServers["paca"].Env["PACA_API_URL"]
	if url == "" {
		return "", false
	}
	w.cfg.BoardAPI = url
	return url, true
}

// boardWork mirrors board_work(): "work:.." / "empty:.." / "unknown:.." with
// rc 0/1/2. work = ANY non-completed sprint (walked newest-created-first) has
// >= 1 non-Epic task in a workable lane (todo, or inprogress whose name is
// not Blocked). empty = every query succeeded and every workable lane of every
// non-completed sprint is empty. unknown = any inability to decide — callers
// must keep the old spawn behavior; an API failure never reads as an empty
// board (the vodoravno 2026-10-23 incident).
func (w *watcher) boardWork(proj string) (string, int) {
	if w.cfg.BoardREST != 1 {
		return "unknown:disabled", 2
	}
	if _, err := os.Stat(w.cfg.BoardMap); err != nil {
		return "unknown:no-map-file", 2
	}
	pid := w.boardMapPID(proj)
	if pid == "" {
		return "unknown:unmapped", 2
	}
	if _, ok := w.boardAPIURL(); !ok {
		return "unknown:no-api-url", 2
	}
	body, err := w.pacaAPI("/api/v1/projects/" + pid + "/sprints")
	if err != nil {
		return "unknown:sprints-http", 2
	}
	sr, ok := decodeBoard(body)
	if !ok {
		return "unknown:sprints-shape", 2
	}
	// non-completed sprints, newest created_at first (jq: sort_by(.created_at)
	// — stable — then reverse)
	sps := make([]boardItem, 0, len(sr.Data.Items))
	for _, it := range sr.Data.Items {
		if it.Status != "completed" {
			sps = append(sps, it)
		}
	}
	sort.SliceStable(sps, func(i, j int) bool { return sps[i].CreatedAt < sps[j].CreatedAt })
	for i, j := 0, len(sps)-1; i < j; i, j = i+1, j-1 {
		sps[i], sps[j] = sps[j], sps[i]
	}
	if len(sps) == 0 {
		return "empty:no-active-sprint", 1 // no active sprint = queue exhausted
	}
	body, err = w.pacaAPI("/api/v1/projects/" + pid + "/task-statuses")
	if err != nil {
		return "unknown:statuses-http", 2
	}
	tr, ok := decodeBoard(body)
	if !ok {
		return "unknown:statuses-shape", 2
	}
	var ids []string
	for _, it := range tr.Data.Items {
		if it.Category == "todo" ||
			(it.Category == "inprogress" && !strings.Contains(strings.ToLower(it.Name), "blocked")) {
			ids = append(ids, it.ID)
		}
	}
	if len(ids) == 0 {
		return "unknown:no-workable-lanes", 2
	}
	epic := ""
	if body, err = w.pacaAPI("/api/v1/projects/" + pid + "/task-types"); err == nil {
		if tyr, ok := decodeBoard(body); ok {
			for _, it := range tyr.Data.Items {
				if strings.ToLower(it.Name) == "epic" {
					epic = it.ID
					break
				}
			}
		}
	}
	tried := 0
	for _, sp := range sps {
		for _, st := range ids {
			body, err := w.pacaAPI("/api/v1/projects/" + pid + "/tasks?sprint_id=" + sp.ID +
				"&status_id=" + st + "&page_size=100")
			if err != nil {
				return "unknown:tasks-http", 2
			}
			tkr, ok := decodeBoard(body)
			if !ok || tkr.Data.Items == nil {
				return "unknown:tasks-shape", 2
			}
			n := 0
			for _, it := range tkr.Data.Items {
				if epic != "" && it.TaskTypeID == epic {
					continue
				}
				n++
			}
			tried++
			if n > 0 {
				s := sp.ID
				if len(s) > 8 {
					s = s[:8]
				}
				return fmt.Sprintf("work:sprint=%s lane=%s n=%d", s, st, n), 0
			}
		}
	}
	if tried == 0 {
		return "unknown:no-lanes-queried", 2
	}
	var spList []string
	for _, sp := range sps {
		spList = append(spList, sp.ID)
	}
	return "empty:sprints=" + strings.Join(spList, ","), 1
}

// autoparkTarget mirrors autopark_target(): "pid<TAB>taskid<TAB>title<TAB>blocked_lane"
// when the board holds EXACTLY ONE non-Epic task in an In Progress lane across
// the project's non-completed sprints; ok=false whenever the board cannot
// decide (guard disabled, unmapped, API down, zero or several candidates —
// an ambiguous lane is never guessed).
func (w *watcher) autoparkTarget(proj string) (string, bool) {
	fail := func() (string, bool) { return "", false }
	if w.cfg.BoardREST != 1 {
		return fail()
	}
	if _, err := os.Stat(w.cfg.BoardMap); err != nil {
		return fail()
	}
	pid := w.boardMapPID(proj)
	if pid == "" {
		return fail()
	}
	if _, ok := w.boardAPIURL(); !ok {
		return fail()
	}
	body, err := w.pacaAPI("/api/v1/projects/" + pid + "/task-statuses")
	if err != nil {
		return fail()
	}
	tr, ok := decodeBoard(body)
	if !ok {
		return fail()
	}
	inprog, blocked := "", ""
	for _, it := range tr.Data.Items {
		low := strings.ToLower(it.Name)
		if inprog == "" && it.Category == "inprogress" && !strings.Contains(low, "blocked") {
			inprog = it.ID
		}
		if blocked == "" && strings.Contains(low, "blocked") {
			blocked = it.ID
		}
	}
	if inprog == "" || blocked == "" {
		return fail()
	}
	body, err = w.pacaAPI("/api/v1/projects/" + pid + "/sprints")
	if err != nil {
		return fail()
	}
	sr, ok := decodeBoard(body)
	if !ok {
		return fail()
	}
	sps := make([]boardItem, 0, len(sr.Data.Items))
	for _, it := range sr.Data.Items {
		if it.Status != "completed" {
			sps = append(sps, it)
		}
	}
	sort.SliceStable(sps, func(i, j int) bool { return sps[i].CreatedAt < sps[j].CreatedAt })
	for i, j := 0, len(sps)-1; i < j; i, j = i+1, j-1 {
		sps[i], sps[j] = sps[j], sps[i]
	}
	if len(sps) == 0 {
		return fail()
	}
	epic := ""
	if body, err = w.pacaAPI("/api/v1/projects/" + pid + "/task-types"); err == nil {
		if tyr, ok := decodeBoard(body); ok {
			for _, it := range tyr.Data.Items {
				if strings.ToLower(it.Name) == "epic" {
					epic = it.ID
					break
				}
			}
		}
	}
	for _, sp := range sps {
		body, err := w.pacaAPI("/api/v1/projects/" + pid + "/tasks?sprint_id=" + sp.ID +
			"&status_id=" + inprog + "&page_size=100")
		if err != nil {
			return fail()
		}
		tkr, ok := decodeBoard(body)
		if !ok || tkr.Data.Items == nil {
			return fail()
		}
		var cands []boardItem
		for _, it := range tkr.Data.Items {
			if epic != "" && it.TaskTypeID == epic {
				continue
			}
			cands = append(cands, it)
		}
		if len(cands) > 0 {
			if len(cands) > 1 {
				return fail() // ambiguous lane — never guess which task to park
			}
			title := cands[0].Title
			if title == "" {
				title = cands[0].Name
			}
			return pid + "\t" + cands[0].ID + "\t" + title + "\t" + blocked, true
		}
	}
	return fail()
}

// pacaAPIM mirrors paca_api_m(): the authenticated WRITE half — curl with
// X-API-Key (+ optional X-Agent-ID), the JSON body via --data-binary, -f so a
// 4xx/5xx is a failure. The URL is used AS-IS: only board_work and
// autopark_target fill WATCH_BOARD_API from the MCP cfg, so a caller that
// never went through them fails exactly like the oracle's empty-valve curl.
// The response body goes to stdout (the oracle inherits it into the journal),
// stderr is dropped.
func (w *watcher) pacaAPIM(method, path, body string) bool {
	if w.pacaKey == "" {
		w.pacaKey, w.pacaAgent = pacaCreds(w.cfg.BoardMCPCfg)
	}
	if w.pacaKey == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	args := []string{"-fsS", "--max-time", "8", "-X", method, "-H", "X-API-Key: " + w.pacaKey}
	if w.pacaAgent != "" {
		args = append(args, "-H", "X-Agent-ID: "+w.pacaAgent)
	}
	if body != "" {
		args = append(args, "-H", "Content-Type: application/json", "--data-binary", body)
	}
	args = append(args, w.cfg.BoardAPI+path)
	cmd := exec.CommandContext(ctx, "curl", args...)
	cmd.Stdout = os.Stdout
	return cmd.Run() == nil
}

// jqStr is the hand-rolled jq string escaper the board-write bodies rely on:
// jq escapes " \ and the short forms, control bytes become \u00xx (lowercase)
// and every other byte passes through raw (UTF-8 intact). json.Marshal would
// additionally escape <>& — wrong here, the oracle builds these with jq.
func jqStr(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			b.WriteString("\\\"")
		case c == '\\':
			b.WriteString("\\\\")
		case c == '\b':
			b.WriteString("\\b")
		case c == '\f':
			b.WriteString("\\f")
		case c == '\n':
			b.WriteString("\\n")
		case c == '\r':
			b.WriteString("\\r")
		case c == '\t':
			b.WriteString("\\t")
		case c < 0x20:
			b.WriteString(fmt.Sprintf("\\u%04x", c))
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// autoparkCommentBody mirrors autopark_comment_body(): the BlockNote content
// array the comments endpoint stores — one paragraph element per line, each
// with a fresh block UUID (the kernel's; a sha256-derived fallback when
// /proc/sys/kernel/random/uuid is unreadable). A jq failure in the oracle
// yields an empty body — jqStr cannot fail, so the Go path always produces
// the array.
func autoparkCommentBody(lines ...string) string {
	var els []string
	for _, line := range lines {
		uid := readProcUUID()
		if uid == "" {
			uid = fallbackUUID(line)
		}
		els = append(els, fmt.Sprintf(
			`{"id":%s,"type":"paragraph","props":{"textColor":"default","textAlignment":"left","backgroundColor":"default"},"content":[{"type":"text","text":%s,"styles":{}}],"children":[]}`,
			jqStr(uid), jqStr(line)))
	}
	return "[" + strings.Join(els, ",") + "]"
}

func readProcUUID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/uuid")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// fallbackUUID derives a v4-shaped UUID from the line plus two random bytes —
// the oracle's `$RANDOM | sha256sum` fallback, mirrored.
func fallbackUUID(line string) string {
	b := make([]byte, 2)
	cryptorand.Read(b)
	n := (int(b[0])<<8 | int(b[1])) & 0x7fff
	sum := sha256.Sum256([]byte(line + strconv.Itoa(n)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// decodeBoardItems mirrors the autopark valve's jq read
// (`[.data.items[]? | select(.category == "todo") | .id] | .[0] // empty`
// with 2>/dev/null and NO .success check): items decode whenever the JSON
// parses; a broken body yields nothing, which the caller reads as "no Todo
// lane" — never as an API error.
func decodeBoardItems(body string) ([]boardItem, bool) {
	var r boardResp
	dec := json.NewDecoder(strings.NewReader(body))
	if err := dec.Decode(&r); err != nil {
		return nil, false
	}
	return r.Data.Items, true
}
