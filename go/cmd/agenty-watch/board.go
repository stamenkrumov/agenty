package main

// Paca REST board check + autopark target lookup (watch.sh lines 472–603).
// Read-only by design in Phase 0: the board writes (park/valve PATCHes and
// the audit comment) belong to Phase 1; the DRY branches below are what the
// --status view exercises.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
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
