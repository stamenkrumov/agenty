// Command agenty-watch is the Phase 0 Go port of the task-rotation
// watcher's read-only `--status` view (LOCA-24).
//
// Phase 0 scope: `agenty-watch --status` renders the same decision table as
// the bash oracle (watchers/task-rotation/watch.sh --status) on identical
// fixtures — verified byte-for-byte (after timestamp normalization) by
// tests/go-status-parity.sh — and reproduces its side effects exactly:
// ensure_state creates the per-project state file in the same format, nothing
// else is written, nothing spawns.
//
// The write paths (rotation actions, spawns, board PATCHes, the daemon loop,
// --once) are Phase 1+ and deliberately NOT implemented here: this binary
// accepts --status only. Wire compatibility (same CLI surface, marker files,
// state JSON schema, WATCH_* config, session naming) is preserved by the
// decision machine mirroring watch.sh function for function.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func die(msg string) {
	fmt.Fprintf(os.Stderr, "agenty watch: error: %s\n", msg)
	os.Exit(1)
}

func main() {
	// Flag surface (watch.sh main()): --status is the only Phase 0 mode.
	// Everything else belongs to Phase 1+ (daemon, --once, --pause/--resume
	// write the pause marker; --dry-run still writes state). Refuse loudly
	// rather than fake a decision the binary cannot act on.
	status := false
	dryFlag := false
	project := ""
	for i := 1; i < len(os.Args); i++ {
		a := os.Args[i]
		switch a {
		case "watch", "--watch":
			// accepted no-ops, same as the oracle
		case "--status":
			status = true
		case "--dry-run":
			dryFlag = true // sets DRY=1 before the status branch captures DRY_EFFECTIVE
		case "--project":
			if i+1 >= len(os.Args) {
				die("--project requires a value")
			}
			i++
			project = os.Args[i]
		case "--once", "--pause", "--resume":
			fmt.Fprintf(os.Stderr, "agenty watch: error: '%s' is a Phase 1+ action (this is the read-only Phase 0 port)\n", a)
			os.Exit(1)
		case "-h", "--help":
			fmt.Println("agenty watch (Go port, Phase 0) — usage: agenty-watch --status [--project <dir>] [--dry-run]")
			fmt.Println("Phase 0 implements the read-only decision table only; --once and the")
			fmt.Println("daemon belong to Phase 1+ (LOCA-24). The bash watcher remains the")
			fmt.Println("deployed daemon until the full port lands.")
			os.Exit(0)
		default:
			die("unknown option '" + a + "' (see --help)")
		}
	}
	if !status {
		fmt.Fprintln(os.Stderr, "agenty watch: error: phase 0 (Go port) implements --status only")
		os.Exit(1)
	}
	// The oracle validates the filter dir before the status branch (line 2366).
	if project != "" {
		if st, err := os.Stat(project); err != nil || !st.IsDir() {
			die("project dir not found: " + project)
		}
	}

	w := newWatcher(loadCfg())
	w.cfg.ProjectFilter = project
	// watch.sh main(): mkdir -p "$WATCH_STATE_DIR" before anything else.
	if err := os.MkdirAll(w.cfg.WatchStateDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "agenty watch: error: cannot create state dir: %v\n", err)
		os.Exit(1)
	}

	// watch.sh main() STATUS branch: DRY_EFFECTIVE captures the CONFIGURED
	// dry-run flag (the `live=` header field), then the view forces the
	// simulation: QUIET=1, DRY=1, SIM_STATE=0 (read-only — st_set is gated).
	w.dryEffective = w.cfg.DryRun
	if dryFlag {
		w.dryEffective = 1
	}
	w.dry = 1
	w.simState = 0

	w.onePass()
	w.printStatus()
	os.Exit(0)
}

// ---------------------------------------------------------------------------
// config — precedence: watch.conf > environment > built-ins (watch.sh lines
// 91–215: the ${VAR:-default} chain runs first, `source "$LC_CONF"` last and
// therefore wins). The conf parser covers the documented conf shape (simple
// KEY=VALUE assignments, optional quoting, $HOME expansion in double quotes,
// trailing comments); arbitrary bash in a conf file is a Phase 1 concern.
// ---------------------------------------------------------------------------

type cfg struct {
	// paths
	LCState       string // $HOME/.local/state/agenty
	WatchStateDir string // $LCState/watch
	BoardMCPCfg   string
	BoardMap      string
	VLLMURL       string
	ScanDirs      string
	HandoffName   string

	// --project <dir> filter (a CLI flag, not an env var — watch.sh line 238)
	ProjectFilter string

	// numeric knobs (bash arithmetic ints; a non-numeric conf value reads as
	// 0 here — the oracle would die on the arithmetic instead, which is fine:
	// the conf is operator-controlled)
	Poll               int
	RotateCooldown     int
	RotateGrace        int
	SpawnCooldown      int
	SpawnBackoffMax    int
	IdleSamples        int
	TopIdleSamples     int
	DoneCooldown       int
	StuckMin           int
	StallMin           int
	FastDoneMin        int
	InterruptMin       int
	BoardREST          int
	BoardEmptyCooldown int
	AutoparkStreak     int
	AutoparkRetry      int
	AutoparkRetryMax   int
	Preempt            int
	MinFreeMemKB       int

	// string knobs
	DryRun              int // WATCH_DRY_RUN, used as 0/1
	NewSessionMode      string
	AllowAttached       int
	Priority            string
	PriorityDefault     string
	MaxSessions         string // "auto" or an int
	MaxSessionsFallback string
	BoardAPI            string

	BoardAPIOverridden bool // env/conf set WATCH_BOARD_API (board_work only fills it from the MCP cfg when empty)
}

func envInt(key string, def int) int {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if n, err := atoiSafe(v); err == nil {
			return n
		}
	}
	return def
}

func envStr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

func atoiSafe(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	n := 0
	neg := false
	i := 0
	if s[0] == '-' || s[0] == '+' {
		neg = s[0] == '-'
		i = 1
	}
	if i >= len(s) {
		return 0, fmt.Errorf("no digits")
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-digit in %q", s)
		}
		n = n*10 + int(s[i]-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}

func loadCfg() cfg {
	home := os.Getenv("HOME")
	c := cfg{
		LCState:             filepath.Join(home, ".local", "state", "agenty"),
		BoardMCPCfg:         envStr("WATCH_BOARD_MCP_CFG", filepath.Join(home, ".config", "agenty", "mcp-keep.json")),
		BoardMap:            envStr("WATCH_BOARD_MAP", filepath.Join(home, ".config", "agenty", "paca-projects.json")),
		VLLMURL:             envStr("AGENTY_VLLM_URL", "http://localhost:8000"),
		ScanDirs:            envStr("WATCH_SCAN_DIRS", filepath.Join(home, "work")),
		HandoffName:         envStr("WATCH_HANDOFF_NAME", "HANDOFF.md"),
		Poll:                envInt("WATCH_POLL", 20),
		RotateCooldown:      envInt("WATCH_ROTATE_COOLDOWN", 60),
		RotateGrace:         envInt("WATCH_ROTATE_GRACE", 180),
		SpawnCooldown:       envInt("WATCH_SPAWN_COOLDOWN", 300),
		SpawnBackoffMax:     envInt("WATCH_SPAWN_BACKOFF_MAX", 1800),
		IdleSamples:         envInt("WATCH_IDLE_SAMPLES", 10),
		TopIdleSamples:      envInt("WATCH_TOP_IDLE_SAMPLES", 3),
		DoneCooldown:        envInt("WATCH_DONE_COOLDOWN", 1800),
		StuckMin:            envInt("WATCH_STUCK_MIN", 10),
		StallMin:            envInt("WATCH_STALL_MIN", 120),
		FastDoneMin:         envInt("WATCH_FAST_DONE_MIN", 3),
		InterruptMin:        envInt("WATCH_INTERRUPT_MIN", 10),
		BoardREST:           envInt("WATCH_BOARD_REST", 1),
		BoardEmptyCooldown:  envInt("WATCH_BOARD_EMPTY_COOLDOWN", 900),
		AutoparkStreak:      envInt("WATCH_AUTOPARK_STREAK", 3),
		AutoparkRetry:       envInt("WATCH_AUTOPARK_RETRY", 7200),
		AutoparkRetryMax:    envInt("WATCH_AUTOPARK_RETRY_MAX", 86400),
		Preempt:             envInt("WATCH_PREEMPT", 1),
		MinFreeMemKB:        envInt("WATCH_MIN_FREE_MEM_KB", 8000000),
		DryRun:              envInt("WATCH_DRY_RUN", 0),
		NewSessionMode:      envStr("WATCH_NEW_SESSION_MODE", ""),
		AllowAttached:       envInt("WATCH_ALLOW_ATTACHED_ROTATION", 0),
		Priority:            envStr("WATCH_PRIORITY", ""),
		PriorityDefault:     envStr("WATCH_PRIORITY_DEFAULT", "5"),
		MaxSessions:         envStr("WATCH_MAX_SESSIONS", "auto"),
		MaxSessionsFallback: envStr("WATCH_MAX_SESSIONS_FALLBACK", "3"),
		BoardAPI:            envStr("WATCH_BOARD_API", ""),
	}
	c.WatchStateDir = filepath.Join(c.LCState, "watch")
	if _, ok := os.LookupEnv("WATCH_BOARD_API"); ok && c.BoardAPI != "" {
		c.BoardAPIOverridden = true
	}

	// conf file (sourced last in the oracle → wins over env and defaults)
	confPath := envStr("AGENTY_CONFIG", filepath.Join(home, ".config", "agenty", "watch.conf"))
	if b, err := os.ReadFile(confPath); err == nil {
		applyConf(&c, string(b))
	}
	return c
}

// applyConf parses simple KEY=VALUE assignments (the seeded watch.conf shape)
// and overrides the config. Quoted values keep their content ($HOME is
// expanded in double quotes, as bash does); unquoted values end at a
// whitespace-preceded `#` comment.
func applyConf(c *cfg, text string) {
	vals := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		if !isIdent(key) {
			continue
		}
		vals[key] = confValue(strings.TrimSpace(line[eq+1:]))
	}
	setStrConf(c, vals)
}

func setStrConf(c *cfg, vals map[string]string) {
	s := func(k string, dst *string) {
		if v, ok := vals[k]; ok {
			*dst = v
		}
	}
	i := func(k string, dst *int) {
		if v, ok := vals[k]; ok {
			if n, err := atoiSafe(v); err == nil {
				*dst = n
			} else {
				*dst = 0
			}
		}
	}
	s("WATCH_SCAN_DIRS", &c.ScanDirs)
	s("WATCH_HANDOFF_NAME", &c.HandoffName)
	s("WATCH_NEW_SESSION_MODE", &c.NewSessionMode)
	s("WATCH_BOARD_API", &c.BoardAPI)
	s("WATCH_BOARD_MCP_CFG", &c.BoardMCPCfg)
	s("WATCH_BOARD_MAP", &c.BoardMap)
	s("WATCH_PRIORITY", &c.Priority)
	s("WATCH_PRIORITY_DEFAULT", &c.PriorityDefault)
	s("WATCH_MAX_SESSIONS", &c.MaxSessions)
	s("WATCH_MAX_SESSIONS_FALLBACK", &c.MaxSessionsFallback)
	i("WATCH_ROTATE_COOLDOWN", &c.RotateCooldown)
	i("WATCH_ROTATE_GRACE", &c.RotateGrace)
	i("WATCH_SPAWN_COOLDOWN", &c.SpawnCooldown)
	i("WATCH_SPAWN_BACKOFF_MAX", &c.SpawnBackoffMax)
	i("WATCH_IDLE_SAMPLES", &c.IdleSamples)
	i("WATCH_TOP_IDLE_SAMPLES", &c.TopIdleSamples)
	i("WATCH_DONE_COOLDOWN", &c.DoneCooldown)
	i("WATCH_STUCK_MIN", &c.StuckMin)
	i("WATCH_STALL_MIN", &c.StallMin)
	i("WATCH_FAST_DONE_MIN", &c.FastDoneMin)
	i("WATCH_INTERRUPT_MIN", &c.InterruptMin)
	i("WATCH_BOARD_REST", &c.BoardREST)
	i("WATCH_BOARD_EMPTY_COOLDOWN", &c.BoardEmptyCooldown)
	i("WATCH_AUTOPARK_STREAK", &c.AutoparkStreak)
	i("WATCH_AUTOPARK_RETRY", &c.AutoparkRetry)
	i("WATCH_AUTOPARK_RETRY_MAX", &c.AutoparkRetryMax)
	i("WATCH_PREEMPT", &c.Preempt)
	i("WATCH_MIN_FREE_MEM_KB", &c.MinFreeMemKB)
	i("WATCH_ALLOW_ATTACHED_ROTATION", &c.AllowAttached)
	if v, ok := vals["WATCH_DRY_RUN"]; ok {
		if n, err := atoiSafe(v); err == nil {
			c.DryRun = n
		} else {
			c.DryRun = 0
		}
	}
	if v, ok := vals["WATCH_POLL"]; ok {
		if n, err := atoiSafe(v); err == nil {
			c.Poll = n
		} else {
			c.Poll = 0
		}
	}
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (i > 0 && ch >= '0' && ch <= '9') {
			continue
		}
		return false
	}
	return true
}

func confValue(v string) string {
	home := os.Getenv("HOME")
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') {
		q := v[0]
		if end := strings.IndexByte(v[1:], q); end >= 0 {
			inner := v[1 : 1+end]
			if q == '"' {
				inner = expandHome(inner, home)
			}
			return inner
		}
	}
	// unquoted: strip a whitespace-preceded trailing comment, then $HOME
	if i := strings.Index(v, " #"); i >= 0 {
		v = v[:i]
	}
	v = strings.TrimRight(v, " \t")
	return expandHome(v, home)
}

func expandHome(s, home string) string {
	s = strings.ReplaceAll(s, "$HOME", home)
	s = strings.ReplaceAll(s, "${HOME}", home)
	if strings.HasPrefix(s, "~/") {
		s = home + s[1:]
	}
	return s
}
