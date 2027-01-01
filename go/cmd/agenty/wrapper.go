// wrapper.go — the `agenty` wrapper CLI, ported from bin/agenty (LOCA-24
// Phase 2). This is the default path of the single binary: model select
// against the vLLM OpenAI-compatible endpoint, one tmux session per project,
// the .agenty-session marker, and the agent argv construction. LOCA-65:
// every agent-shaped fact (binary, flag strings, env var names, unset list,
// process patterns) comes from the resolved agent adapter — the
// compiled-in claude-code defaults when no agents.json is seeded, the
// registry's answer when one is; the framework keeps the decisions (which
// profile, which tools, which values) and the wire format. The contract is
// wire compatibility with the bash oracle (bin/agenty): same flags, same
// env exports and clamps, same agent argv order, same marker format, same
// session naming (ag-<base>-<md5(path)[0:8]> since LOCA-25; the pre-rename
// lc- form is recognised during the transition, never spawned) — verified by
// tests/go-wrapper-parity.sh, which runs UNMODIFIED against the adapter code.
//
// Line references below are to bin/agenty as it stood at the port.
package main

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// ------------------------------------------------------------------ helpers

// wEnvStrC is bash ${VAR:-def}: unset OR empty falls back to def.
func wEnvStrC(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// wEnvStrS is bash ${VAR-def} (no colon): only an UNSET variable falls back.
// An explicit empty value is preserved (bin/agenty:129 relies on it — an
// explicit AGENTY_TOOLS="" means "pass no --tools at all").
func wEnvStrS(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

// wFlag1 mirrors bash [[ $VAR -eq 1 ]]: "1" (or an expression evaluating to
// 1, e.g. "01") is true. A non-numeric string is false here — bash would do
// an arithmetic variable lookup (almost always 0); operator-set knobs never
// carry garbage, and the divergence is documented rather than emulated.
func wFlag1(key, def string) bool {
	n, err := strconv.Atoi(wEnvStrC(key, def))
	return err == nil && n == 1
}

func wDie(msg string) {
	fmt.Fprintf(os.Stderr, "agenty: error: %s\n", msg)
	os.Exit(1)
}

func wWarn(msg string) {
	fmt.Fprintf(os.Stderr, "agenty: %s\n", msg)
}

// wTTY is bash [[ -t N ]].
func wTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// wBold is bin/agenty:142 bold() — ANSI [1m when stdout is a TTY.
func wBold(s string) string {
	if wTTY(os.Stdout) {
		return "\033[1m" + s + "\033[0m"
	}
	return s
}

// ---------------------------------------------------------------------------
// LOCA-101: the wrapper's brand gate and voice renderers
// (docs/PLAN-cli-ux-guidance.md §2, §3.5). The wrapper is the parity
// surface — go-wrapper-parity.sh D25 byte-pins the tmux pane, and every
// piped smoke pin reads these exact bytes — so everything new here is
// gated twice:
//
//   - wBrand: a SEEDED config drove this launch (agents.json through
//     resolveLaunchAgent, or endpoints.json through endpointsResolve) AND
//     stdout is a terminal. This is the LOCA-68/75 rule applied to the
//     wrapper's whole voice: an unseeded machine — the parity harnesses'
//     world, a bare `env -i` run — renders today's bytes exactly.
//     wrapperMain sets it once, after endpoint resolution and before the
//     first human-facing surface.
//   - colour itself rides cliui (cliui.go), so R4's gate (terminal +
//     NO_COLOR + TERM) covers every coloured span. The NEW lines — the
//     banner, the guide arrow — exist only on a branded terminal run, so
//     no piped surface gains a byte.
// ---------------------------------------------------------------------------

var (
	wBrand       bool // seeded config drove this launch, and stdout is a terminal
	wBannerShown bool // R3 is once-per-run: a surface already showed the banner
)

// wBannerOnce renders the brand banner at most once per run (R3, "discrete").
// The first branded surface that asks for it gets it; every later one — and
// every unbranded one — gets "".
func wBannerOnce() string {
	if !wBrand || wBannerShown {
		return ""
	}
	wBannerShown = true
	return Banner("")
}

// wAmber/wSage/wRed/wDim are the cliui hues behind the brand gate: on an
// unbranded run (parity world, pipe, or plain terminal) they are identity
// functions, so the legacy bytes cannot drift.
func wAmber(s string) string {
	if wBrand {
		return amber(s)
	}
	return s
}

func wSage(s string) string {
	if wBrand {
		return sage(s)
	}
	return s
}

func wRed(s string) string {
	if wBrand {
		return red(s)
	}
	return s
}

func wDim(s string) string {
	if wBrand {
		return dim(s)
	}
	return s
}

// wrapperModelListText renders the served-models list — pickModelPrompt's
// first surface. Unbranded: today's exact text. Branded: the run's one banner
// above the same list (R3); the list itself keeps its bytes, so the numbers
// and the (default) tag stay readable in both worlds.
func wrapperModelListText(models []vllmModel, vllmURL, def string) string {
	lines := []string{fmt.Sprintf("Multiple models served by vLLM at %s:", vllmURL)}
	for i, m := range models {
		tag := ""
		if m.ID == def {
			tag = "   (default)"
		}
		lines = append(lines, fmt.Sprintf("  [%d]  %s%s", i+1, wBold(m.ID), tag))
	}
	body := strings.Join(lines, "\n")
	if banner := wBannerOnce(); banner != "" {
		return banner + "\n\n" + body
	}
	return body
}

// wrapperPickPromptText renders the choice prompt. The operator's words
// survive verbatim in both worlds (R1 — this is the operator's prompt); a
// branded run leads it with the guidance arrow (R2).
func wrapperPickPromptText(n int, def string) string {
	prompt := fmt.Sprintf("Pick a model [1-%d], Enter for default (%s): ", n, def)
	if !wBrand {
		return prompt
	}
	return amber("›") + " " + prompt
}

// wrapperStartedText renders the session-start report. Unbranded: today's
// line. Branded: the run's one banner (if no earlier surface consumed it),
// a sage status dot, and the two facts a person needs after this line —
// how to detach and how to come back (R2, R3).
func wrapperStartedText(session, root, model, mode, mcpTag, maxSub string) string {
	status := fmt.Sprintf("Started tmux session '%s' in %s (model: %s, mode: %s, mcp: %s, subagents<=%s).",
		session, root, wBold(model), mode, mcpTag, maxSub)
	if !wBrand {
		return status
	}
	card := strings.Join([]string{
		sage("●") + " " + status,
		Guide([]string{"Detach with Ctrl-B D — come back any time: " + amber("agenty")}),
	}, "\n")
	if banner := wBannerOnce(); banner != "" {
		return banner + "\n\n" + card
	}
	return card
}

// wrapperAlreadyText renders the already-running report. The information
// survives verbatim in both worlds (the parity harnesses read it
// byte-for-byte); a branded run colours the session name only.
func wrapperAlreadyText(session, root, mDisp, started string) string {
	tail := fmt.Sprintf(" for %s is already running (model: %s, started: %s).", root, mDisp, started)
	if !wBrand {
		return "tmux session '" + session + "'" + tail
	}
	return "tmux session '" + amber(session) + "'" + tail
}

// wrapperNoSessionsText renders the empty-session report. A branded run
// states the next action (R2): there is nothing to attach to, so start one.
func wrapperNoSessionsText() string {
	line := "No active tmux sessions."
	if !wBrand {
		return line
	}
	return line + "\n" + Guide([]string{"Start one: " + amber("agenty")})
}

// bashQuoted quotes one word the way bash's printf %q does — enough for sh
// -c to reparse it into the same argv. Every byte outside the safe set is
// backslash-escaped (bash yields the byte literally after a backslash, so
// over-escaping is safe; under-escaping would corrupt the word). Control
// characters take the $'…' form. bin/agenty:555 uses this for the pane's
// inner command.
func bashQuoted(s string) string {
	if s == "" {
		return "''"
	}
	hasCtrl := false
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			hasCtrl = true
			break
		}
	}
	if hasCtrl {
		var b strings.Builder
		b.WriteString("$'")
		for _, r := range s {
			switch r {
			case '\n':
				b.WriteString("\\n")
			case '\t':
				b.WriteString("\\t")
			case '\r':
				b.WriteString("\\r")
			case '\'':
				b.WriteString("\\'")
			case '\\':
				b.WriteString("\\\\")
			default:
				if r < 0x20 || r == 0x7f {
					b.WriteString(fmt.Sprintf("\\%03o", r))
				} else {
					b.WriteRune(r)
				}
			}
		}
		b.WriteString("'")
		return b.String()
	}
	const safe = "-_.:,/=@%+~"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune(safe, rune(c)) {
			b.WriteByte(c)
		} else {
			b.WriteByte('\\')
			b.WriteByte(c)
		}
	}
	return b.String()
}

// md5Hex8 is `printf '%s' "$s" | md5sum | cut -c1-8` (bin/agenty:500).
func md5Hex8(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}

// markerGet reads the first `key=` line of a marker file (bin/agenty uses
// `sed -n 's/^key=//p' | head -n 1`). Missing file or key → "".
func markerGet(path, key string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, key+"=") {
			return strings.TrimPrefix(line, key+"=")
		}
	}
	return ""
}

// ---------------------------------------------------------------- vLLM

type vllmModel struct {
	ID          string `json:"id"`
	MaxModelLen *int   `json:"max_model_len"`
}

// fetchModelsJSON is bin/agenty:192 fetch_models_json — curl -fsS --max-time 5
// against $VLLM_URL/v1/models; ANY failure (network, non-2xx) yields "" and
// the caller decides what that means. A 200 with an unparseable body is
// returned as-is: the bash oracle dies later in jq, and so does this port
// (with its own message) where the body cannot be understood.
func fetchModelsJSON(vllmURL string) string {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(vllmURL + "/v1/models")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ""
	}
	return string(b)
}

// parseModels decodes the /v1/models envelope. A body that is not a JSON
// object with a data array is an error (the oracle's jq dies on it too).
func parseModels(body string) ([]vllmModel, error) {
	var env struct {
		Data []vllmModel `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		return nil, fmt.Errorf("vLLM model list is not valid JSON")
	}
	if env.Data == nil {
		// jq `.data | to_entries[]` on null dies in the oracle; both ports
		// treat a missing data array as a dead end rather than an empty list.
		return nil, fmt.Errorf("vLLM model list has no data array")
	}
	return env.Data, nil
}

// defaultModelID is bin/agenty:149 default_model_id — the served model with
// the largest max_model_len (first one wins ties). A null/absent
// max_model_len counts as 0. NOTE (mirrored, not fixed): --list-models tags
// the FIRST entry "(default)" regardless of this function (bin/agenty:202) —
// the two agree whenever vLLM serves one model, which is the production
// shape; the divergence is the oracle's, and wire compatibility keeps it.
func defaultModelID(models []vllmModel) string {
	best, bestLen, found := "", 0, false
	for _, m := range models {
		l := 0
		if m.MaxModelLen != nil {
			l = *m.MaxModelLen
		}
		if !found || l > bestLen {
			best, bestLen, found = m.ID, l, true
		}
	}
	if !found {
		return ""
	}
	return best
}

// pickModelPrompt is bin/agenty's pick_model_prompt (LOCA-29, operator
// decision 2026-12-09): prints the numbered list of served models, reads a
// choice from stdin and returns the picked model id. Enter or EOF takes def;
// an invalid entry warns and re-asks (TrimSpace mirrors bash `read`'s IFS
// stripping of leading/trailing whitespace). Degrades safely: fewer than two
// models returns "" and the caller falls back to defaultModelID.
func pickModelPrompt(models []vllmModel, vllmURL, def string) string {
	if len(models) < 2 {
		return ""
	}
	// LOCA-101: the list and the prompt render through the brand gate —
	// an unbranded run (the parity world) prints today's bytes exactly.
	fmt.Println(wrapperModelListText(models, vllmURL, def))
	r := bufio.NewReader(os.Stdin)
	for {
		fmt.Print(wrapperPickPromptText(len(models), def))
		line, rerr := r.ReadString('\n')
		sel := strings.TrimSpace(line)
		if sel == "" {
			return def // bare Enter, or EOF — the default
		}
		if n, perr := strconv.Atoi(sel); perr == nil && n >= 1 && n <= len(models) {
			return models[n-1].ID
		}
		wWarn("invalid selection '" + sel + "'")
		if rerr != nil {
			return def // EOF after junk — don't spin, take the default
		}
	}
}

// ---------------------------------------------------------------- env plumbing

// setEnv replaces-or-appends one KEY=VALUE in an environ slice.
func setEnv(envv []string, k, v string) []string {
	prefix := k + "="
	for i, e := range envv {
		if strings.HasPrefix(e, prefix) {
			envv[i] = prefix + v
			return envv
		}
	}
	return append(envv, prefix+v)
}

func unsetEnv(envv []string, k string) []string {
	out := envv[:0]
	prefix := k + "="
	for _, e := range envv {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return out
}

// sortedEnvKeys returns a map's keys sorted, so applying an adapter's static
// launch-env is deterministic across runs (map iteration order is random).
func sortedEnvKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---------------------------------------------------------------- tmux

func tmuxRun(args ...string) error {
	cmd := exec.Command("tmux", args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

func tmuxOutput(args ...string) (string, error) {
	out, err := exec.Command("tmux", args...).Output()
	return strings.TrimRight(string(out), "\n"), err
}

func sessionAlive(name string) bool {
	return tmuxRun("has-session", "-t", name) == nil
}

// isAgentySessionName reports whether a tmux session name carries the
// framework's own naming: ag-… since LOCA-25, lc-… before the rename.
func isAgentySessionName(name string) bool {
	return strings.HasPrefix(name, "ag-") || strings.HasPrefix(name, "lc-")
}

// agentyPaneSession returns the tmux session the calling pane lives in —
// "" when not inside tmux or when the name cannot be resolved.
func agentyPaneSession() string {
	if os.Getenv("TMUX") == "" {
		return ""
	}
	out, err := tmuxOutput("display-message", "-p", "#{session_name}")
	if err != nil {
		return ""
	}
	return out
}

// callerIsAutomationFrom is the decision table of callerIsAutomation, split
// out so the unit tests can drive every branch without a live tmux.
func callerIsAutomationFrom(lcWorker, agentySession, paneSession string) bool {
	if lcWorker == "1" || agentySession == "1" {
		return true
	}
	return isAgentySessionName(paneSession)
}

// callerIsAutomation reports whether the current agenty invocation comes from
// automation that must never move a human's tmux client (LOCA-282): a
// watcher/worker spawn (LC_WORKER=1 — LOCA-225), anything running inside an
// agenty-managed session (AGENTY_SESSION=1 — the stamp every session the
// wrapper creates carries, so an agent's own agenty calls count as
// automation too), or a pane inside an agenty-named session (the ag-/lc-
// backstop for sessions created before the stamp existed).
func callerIsAutomation() bool {
	return callerIsAutomationFrom(os.Getenv("LC_WORKER"), os.Getenv("AGENTY_SESSION"), agentyPaneSession())
}

// attachSession is bin/agenty:158 attach_session — switch the current tmux
// client if possible, otherwise attach when a TTY is available, otherwise
// report how to attach later. Never returns: every path exits or execs.
func attachSession(s string) {
	// LOCA-225 + LOCA-282: automation must never steal a human's tmux client.
	// The LOCA-225 gate (LC_WORKER=1, both watcher spawn paths) covered
	// watcher spawns only; the incident (2026-12-31, LOCA-282) showed the
	// wider hole: an agent inside a HUMAN-created session ran `agenty
	// --help`, the unknown flag fell through to the attach path, and
	// switch-client — which in tmux 3.4 falls back to the server's CURRENT
	// client when the calling pane has no client of its own (verified:
	// "no current client" only when the server has none at all) — dragged
	// the human's client out of the session they were typing in, mid-prompt.
	// Interactive runs (a human's own terminal, no stamps, human-named pane)
	// keep the switch — the same gating as the model-pick prompt; the attach
	// branch needs no gate (automation never has a TTY on stdout).
	if !callerIsAutomation() && os.Getenv("TMUX") != "" && tmuxRun("switch-client", "-t", s) == nil {
		os.Exit(0)
	}
	if wTTY(os.Stdout) {
		bin, err := exec.LookPath("tmux")
		if err != nil {
			wDie("tmux not found in PATH")
		}
		syscall.Exec(bin, []string{"tmux", "attach-session", "-t", s}, os.Environ())
	}
	fmt.Printf("No TTY to attach to (or no tmux client to switch). Attach later with:  tmux attach -t %s\n", s)
	os.Exit(0)
}

// ---------------------------------------------------------------- main

// defaultEngineURL is the compiled-in engine URL of the unseeded machine —
// the world before the endpoint registry existed. LOCA-73: the wrapper's
// engine URL comes from the resolved endpoint (endpoints.go); this literal is
// only the fallback for a machine with no endpoints.json seeded (the agents
// precedent — an unseeded machine is today's world), and config/endpoints.json
// seeds the same value as its single member.
const defaultEngineURL = "http://localhost:8000"

// wrapperMain is the `agenty` CLI (bin/agenty:86 onward). args is os.Args[1:]
// with NO subcommand stripped.
// sessionMarkerBody is the session marker's wire format (LOCA-222): the six
// fields every spawn has written since the rename, plus — ONLY when the
// caller supplies an agent id (a config-driven spawn; wrapperMain passes the
// resolved agent's id exactly then, the LOCA-68 banner's rule) — an
// `agent=<id>` line pinning the agent this session was spawned under. The
// watcher's liveness judgment reads the pin (probe.go sessionAgentFor), so a
// selection switch can never misjudge the session as dead; markers without
// the line (legacy, or an unseeded machine — the parity harnesses' world)
// fall back to the global selection, and the unseeded output stays
// byte-identical to today.
func sessionMarkerBody(session, projectRoot, model, mode, mcpTag, agentID string) string {
	body := fmt.Sprintf("session=%s\nproject=%s\nmodel=%s\nmode=%s\nmcp=%s\n",
		session, projectRoot, model, mode, mcpTag)
	if agentID != "" {
		body += "agent=" + agentID + "\n"
	}
	return body + fmt.Sprintf("started=%s\n", time.Now().Format("2006-01-02 15:04:05"))
}

// wrapperUsage is the --help surface (LOCA-282): the flags the launch path
// understands, byte-identical to the bash oracle's usage heredoc — the
// parity harness pins the two outputs against each other (H1).
func wrapperUsage() {
	fmt.Print(wrapperUsageText())
}

func wrapperUsageText() string {
	return `agenty — launch an agent session for this project in tmux.

usage: agenty [flags] [agent-args...]

flags:
  --new            force a new session
  --list           list tmux sessions
  --list-models    list models served by the engine
  --list-agents    list the agent catalog
  --session NAME   use NAME as the session name
  --in-session     internal: run inside a managed pane
  -h, --help       show this help
`
}

func wrapperMain(args []string) {
	// ---- env knobs (bin/agenty:88–136)
	skipPerms := wFlag1("AGENTY_SKIP_PERMISSIONS", "1")
	bare := wFlag1("AGENTY_BARE", "0")
	normal := wFlag1("AGENTY_NORMAL", "0")
	excludeDyn := wFlag1("AGENTY_EXCLUDE_DYNAMIC_PROMPT", "1")
	noSkills := wFlag1("AGENTY_NO_SKILLS", "0")
	maxSubagents := wEnvStrC("AGENTY_MAX_SUBAGENTS", "2")
	markerName := wEnvStrC("AGENTY_MARKER", ".agenty-session")
	// ${AGENTY_TOOLS-$DEFAULT_TOOLS} — NO colon: an explicit empty value is
	// preserved and means "pass no --tools at all" (bin/agenty:126-129).
	const defaultTools = "Bash,Edit,Read,Write,Glob,Grep,Task,TaskCreate,TaskUpdate,TaskList,NotebookEdit,WebFetch,LSP,Skill"
	tools := wEnvStrS("AGENTY_TOOLS", defaultTools)
	mcpMode := wEnvStrC("AGENTY_MCP", "on")

	// ---- flag parse (bin/agenty:178–189): everything else goes to the agent.
	inSession, forceNew, listModels, listSessions := false, false, false, false
	listAgents := false
	helpFlag := false
	sessionOverride := ""
	var agentArgs []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--in-session":
			inSession = true
		case "--new":
			forceNew = true
		case "--list-models":
			listModels = true
		case "--list":
			listSessions = true
		case "--list-agents":
			// LOCA-68 (PLAN §9): the catalog view without resolving — works
			// on a refusing or unseeded machine too, exactly like
			// `agenty agents list`. Handled before the resolve below.
			listAgents = true
		case "--help", "-h":
			// LOCA-282: the incident's trigger — an agent inspecting the
			// tool with `--help` used to fall into the unknown-arg path and
			// end up in attachSession. Help is a first-class flag now.
			helpFlag = true
		case "--session":
			if i+1 >= len(args) {
				wDie("--session requires a value")
			}
			i++
			sessionOverride = args[i]
		default:
			agentArgs = append(agentArgs, a)
		}
	}

	// ---- --help (LOCA-282): usage and exit — before any resolve, so help
	// works on a refusing or unseeded machine too, and never touches a
	// session or a tmux client.
	if helpFlag {
		wrapperUsage()
		os.Exit(0)
	}

	// ---- --list-agents (LOCA-68): the agents catalog — same surface as the
	// subcommand, no resolve needed (availability is config-independent).
	if listAgents {
		agentsCmdList(agentsConfDir())
		os.Exit(0)
	}

	// ---- agent adapter (LOCA-65): every agent-shaped fact below comes from
	// the resolved adapter — the compiled-in claude-code defaults when no
	// agents.json is seeded (an unseeded machine is today's world), the
	// registry's answer when one is. A config error or a refusal dies here,
	// naming the reason: a launch surface never guesses. The bool reports a
	// CONFIG-DRIVEN resolution — the startup banner below prints only then.
	agent, configDriven := resolveLaunchAgent()

	// ---- endpoint resolution (LOCA-73, PLAN-llm-api.md §2/§3): THE one
	// resolve call (endpoints.go) — every engine-facing surface below takes
	// its URL, key and model pin from the resolved endpoint, and the
	// adapter's env-roles (the LOCA-64/65 capability) still own the NAMES the
	// values land in: the wrapper never names an agent's variables itself,
	// and there is no agent-id branch anywhere in the path. The env override
	// short-circuits BEFORE any file is read (the parity contract); a config
	// error dies here naming the offending file, like the agent resolve above.
	epOutcome, epErr := endpointsResolve(agentsConfDir(), os.Getenv, defaultEndpointProbe)
	if epErr != nil {
		wDie(epErr.Error())
	}
	var resolvedURL, endpointKey, modelPin string
	switch {
	case epOutcome.Override != nil:
		resolvedURL = epOutcome.Override.BaseURL
		modelPin = epOutcome.Override.Model
	case epOutcome.Endpoint != nil:
		resolvedURL = epOutcome.Endpoint.BaseURL
		modelPin = epOutcome.Endpoint.Model
		if epOutcome.Endpoint.APIKeyEnv != "" {
			// The key is read from the environment variable the endpoint
			// names, here at resolve time — never stored in the file, never
			// written back (PLAN §8: no new exposure surface).
			endpointKey = os.Getenv(epOutcome.Endpoint.APIKeyEnv)
		}
	}
	// LOCA-107 (PLAN-cloud-llm-toggle §4): the instance source decides the
	// spawn's shape. Under harness the registry answered "the agent's own
	// subscription" — the framework injects no endpoint env, fetches,
	// validates or pins no model, and probes nothing; the agent's own
	// environment and login win, untouched. Under endpoint — and on the
	// override or an unseeded machine, where Instance is EMPTY (the mode was
	// not consulted) — every line below stays today's, byte for byte.
	harnessMode := epOutcome.Instance == instanceHarness
	// engineURLFor is the URL engine-facing surfaces talk to. A SEEDED
	// registry that resolved to nothing is a launch-surface refusal: die
	// naming every candidate and why — never silence, never a guess (PLAN
	// §2). An UNSEEDED machine (no endpoints.json) is today's world and keeps
	// the compiled-in default (the agents precedent — agentfacts.go).
	// allowDefault=true is for display surfaces (--list): they degrade with
	// the default exactly as today instead of dying (the --list-agents
	// precedent — a catalog view never resolves).
	engineURLFor := func(allowDefault bool) string {
		if resolvedURL != "" {
			return resolvedURL
		}
		if allowDefault || !fileExists(filepath.Join(agentsConfDir(), "endpoints.json")) {
			return defaultEngineURL
		}
		wDie(epOutcome.Reason)
		return defaultEngineURL // unreachable — wDie exits
	}

	// LOCA-101: the brand gate — set once, here, before the first
	// human-facing surface: a SEEDED config drove this launch and stdout is a
	// terminal. The parity world (unseeded, piped, or pane-captured) keeps
	// today's bytes; a seeded machine's human sees the brand (LOCA-68/75's
	// rule, applied to the wrapper's whole voice).
	wBrand = (configDriven || epOutcome.Endpoint != nil) && wTTY(os.Stdout)

	// ---- --list-models (bin/agenty:196–206)
	if listModels {
		// LOCA-107: under harness there is no endpoint to list — the refusal
		// is honest and names the subscription (PLAN §4): never an empty
		// list, never a probe of the catalog that waits untouched.
		if harnessMode {
			wDie("the agent's subscription serves the sessions — there is no endpoint to list")
		}
		modelsURL := engineURLFor(false)
		body := fetchModelsJSON(modelsURL)
		if body == "" {
			wDie("cannot reach vLLM at " + modelsURL)
		}
		models, err := parseModels(body)
		if err != nil {
			wDie(err.Error())
		}
		fmt.Printf("Models served by vLLM at %s (the first one is the default):\n", modelsURL)
		for i, m := range models {
			line := fmt.Sprintf("  [%d]  %s", i, wBold(m.ID))
			if i == 0 {
				line += "   (default)"
			}
			fmt.Println(line)
		}
		fmt.Println()
		// LOCA-101: the pick-commands ride the brand gate — a piped or
		// unbranded run keeps today's plain bytes.
		fmt.Println("Pick one:  " + wAmber("AGENTY_MODEL=<id> agenty") + "     (or:  " + wAmber("agenty --model <id>") + ")")
		os.Exit(0)
	}

	// ---- --list: tmux session list, interactive pick on a TTY (bin/agenty:210–285)
	if listSessions {
		if len(agentArgs) > 0 {
			wWarn(agent.Binary + " args are ignored with --list: " + strings.Join(agentArgs, " "))
		}
		listTmuxSessions(engineURLFor(true))
		os.Exit(0)
	}

	// ---- model selection (bin/agenty:287–304). Under harness (LOCA-107,
	// PLAN-cloud-llm-toggle §4) this whole stage is SKIPPED: there is
	// nothing to list, no pin to stand in for an explicit AGENTY_MODEL and no
	// served list to validate against — the subscription decides its own
	// model. The operator's own AGENTY_MODEL export passes through untouched
	// (their environment, their choice — the framework neither validates nor
	// overrides it), engineURL stays "" and every engine-facing surface
	// below degrades honestly: nothing is fetched, because there is no
	// engine to fetch from. Under endpoint: today's stage, byte for byte.
	var engineURL string
	var models []vllmModel
	model := wEnvStrC("AGENTY_MODEL", "")
	if !harnessMode {
		engineURL = engineURLFor(false)
		if model == "" && modelPin != "" {
			// LOCA-73: the resolved endpoint's model pin stands in for an
			// explicit AGENTY_MODEL — the operator's configured decision, validated
			// against the served list below exactly like one (never a guess). An
			// explicit AGENTY_MODEL already won over the pin above.
			model = modelPin
		}
		body := fetchModelsJSON(engineURL)
		if body != "" {
			if ms, err := parseModels(body); err == nil {
				models = ms
			}
		}
		if model != "" {
			if body != "" {
				// LOCA-29 quirk-1 FIX (operator decision 2026-12-09): the old oracle
				// validated with `jq -e '.data[].id == $m'`, whose exit status follows
				// its LAST output line — with several served models only the LAST one
				// validated, and this port mirrored that. Both sides now check the
				// WHOLE served list; a valid non-last model is accepted and its own
				// max_model_len drives the caps below.
				served := false
				for _, m := range models {
					if m.ID == model {
						served = true
						break
					}
				}
				if !served {
					wWarn("'" + model + "' is not served by vLLM. Available models:")
					for _, m := range models {
						fmt.Fprintf(os.Stderr, "  - %s\n", m.ID)
					}
					wDie("set AGENTY_MODEL to one of the above (or drop it to use the default)")
				}
			} else {
				wWarn("vLLM at " + engineURL + " unreachable - using AGENTY_MODEL='" + model + "' without validation")
			}
		} else {
			if body == "" {
				wDie("cannot reach vLLM at " + engineURL + " - is it running? (AGENTY_MODEL=<id> bypasses auto-detection)")
			}
			// LOCA-29 (operator decision 2026-12-09): an INTERACTIVE start — TTY on
			// both ends, not watcher-automated (LC_WORKER!=1) — with more than one
			// served model lets the USER pick; everything else stays deterministic
			// (the default large-context model, first wins ties). An explicit
			// AGENTY_MODEL above is already the user's decision and never prompts.
			if len(models) >= 2 && wTTY(os.Stdin) && wTTY(os.Stdout) && os.Getenv("LC_WORKER") != "1" {
				model = pickModelPrompt(models, engineURL, defaultModelID(models))
			}
			if model == "" {
				model = defaultModelID(models)
				if model == "" {
					wDie("vLLM at " + engineURL + " reports no models")
				}
			}
		}
	}

	// ---- model + timeout exports (bin/agenty:309–340). These ride into the
	// agent exec env below; the tmux path passes the subset the pane needs
	// explicitly with -e (a pane inherits the SERVER's environment, VODO-99).
	// LOCA-65: the env NAMES are the adapter's (env-roles); the framework
	// owns the values (the resolved endpoint's URL and key, the resolved
	// model, timeouts) and the export shape — ${VAR:-default} for the URL
	// and key, the resolved model for every model-var. The adapter's static
	// launch-env lands FIRST, so a runtime export always wins on conflict.
	// LOCA-73: the URL and key values come from the resolved endpoint (the
	// one resolve call above) — the mapping follows the registry, never an
	// agent id, and an exported ${VAR} still wins over the resolved value
	// exactly as before (the parity contract).
	// LOCA-107 (PLAN-cloud-llm-toggle §4): under harness the adapter's
	// ENDPOINT env-roles stay UNSET — no base URL, no key, no model vars
	// exported by the framework; the agent's own environment and
	// subscription login win, untouched. The static launch-env above and
	// the unset list below still apply: they sanitize the harness's
	// health, not its endpoint. The timeouts and the caps ride in BOTH
	// modes — under harness the caps' clamp simply has no max_model_len
	// to bite against (mml stays 0): static defaults for unset vars,
	// exported values pass through unclamped.
	envv := os.Environ()
	for _, k := range sortedEnvKeys(agent.LaunchEnv) {
		envv = setEnv(envv, k, agent.LaunchEnv[k])
	}
	er := agent.EnvRoles
	if !harnessMode {
		// The endpoint's key — read from the env var it names, at resolve
		// time — replaces the static placeholder as the ${VAR:-default}
		// fallback; an exported value still wins, and the key travels
		// nowhere else (no new exposure surface, PLAN §8).
		keyFallback := er.APIKeyDefault
		if endpointKey != "" {
			keyFallback = endpointKey
		}
		if er.BaseURLVar != "" {
			envv = setEnv(envv, er.BaseURLVar, wEnvStrC(er.BaseURLVar, engineURL))
		}
		if er.APIKeyVar != "" {
			envv = setEnv(envv, er.APIKeyVar, wEnvStrC(er.APIKeyVar, keyFallback))
		}
		for _, mv := range er.ModelVars {
			envv = setEnv(envv, mv, model)
		}
		// LOCA-235 (operator decision on the LOCA-227 thread, option A): an
		// agent whose model can only arrive through its config document
		// declares a config-content template — the framework renders its
		// three facts into it and exports the result under the declared var.
		// The template is data in meta.json, so env construction stays
		// adapter-generic; an exported value still wins (the parity
		// contract), and harness mode keeps endpoint roles unset (LOCA-107).
		if er.ConfigContentVar != "" {
			rendered := agentConfigContent(er.ConfigContentTemplate, model, engineURL, keyFallback)
			envv = setEnv(envv, er.ConfigContentVar, wEnvStrC(er.ConfigContentVar, rendered))
		}
		// LOCA-236 (the file variant of option A): an agent whose config can
		// only arrive as FILES under a config dir declares config-files — the
		// framework renders its three facts into the declared templates,
		// writes them under the framework-owned dir and exports that dir under
		// the declared var (pi reads PI_CODING_AGENT_DIR). The user's own
		// config is never touched; a write failure warns and skips the export
		// (the session runs on the agent's own defaults), and harness mode
		// keeps endpoint wiring unset (LOCA-107).
		if cf := agent.ConfigFiles; cf.DirVar != "" {
			dir := agentTemplateExpand(cf.Dir, "")
			if wErr := agentWriteConfigFiles(dir, cf.Files, model, engineURL, keyFallback); wErr != nil {
				fmt.Fprintf(os.Stderr, "agenty: warning: config-files: %v\n", wErr)
			} else {
				envv = setEnv(envv, cf.DirVar, wEnvStrC(cf.DirVar, dir))
			}
		}
	}
	mcpTimeout := wEnvStrC("MCP_TIMEOUT", "120000")
	apiTimeoutMS := wEnvStrC("API_TIMEOUT_MS", "1200000")
	envv = setEnv(envv, "MCP_TIMEOUT", mcpTimeout)
	envv = setEnv(envv, "API_TIMEOUT_MS", apiTimeoutMS)

	// ---- context window caps (bin/agenty:359–379): authoritative against
	// the model's max_model_len. An exported value above the model's limit is
	// inherited staleness, not intent — clamp it and warn (the deliberate
	// lowering below the limit is respected). LOCA-65: WHICH vars are caps,
	// where each value comes from (the var itself, a framework knob via
	// env-from, or a model-derived default) and whether it clamps are
	// adapter data (env-roles.caps); the clamp rule and its warning text
	// stay framework code.
	mml := 0
	for _, m := range models {
		if m.ID == model && m.MaxModelLen != nil && *m.MaxModelLen > mml {
			mml = *m.MaxModelLen
		}
	}
	capEnv := make([]string, 0, len(er.Caps)) // "VAR=VAL" per cap, meta order — feeds the tmux -e list below
	for _, c := range er.Caps {
		var val string
		if c.EnvFrom != "" {
			// The framework-knob shape: ${AGENTY_MAX_SUBAGENTS:-2}.
			val = wEnvStrC(c.EnvFrom, c.Default)
		} else {
			cur := os.Getenv(c.Var)
			if cur == "" {
				val = c.Default
				if c.ModelDerived && mml > 0 {
					val = strconv.Itoa(mml - mml/8)
				}
			} else if c.Clamp && mml > 0 {
				if n, err := strconv.Atoi(cur); err == nil && n > mml {
					defShown := c.Default
					if c.ModelDerived {
						defShown = strconv.Itoa(mml - mml/8)
					}
					wWarn(c.Var + "=" + cur + " exceeds max_model_len=" + strconv.Itoa(mml) + " for " + model + "; clamping to " + defShown)
					val = defShown
				} else {
					val = cur
				}
			} else {
				val = cur
			}
		}
		envv = setEnv(envv, c.Var, val)
		capEnv = append(capEnv, c.Var+"="+val)
	}

	// ---- project root + MCP config (bin/agenty:387–398). The bash oracle
	// resolves `git rev-parse --show-toplevel` twice (here and in the tmux
	// section); the value cannot change between the two calls, so compute
	// once.
	projectRoot := gitTopLevel()
	mcpConfig := ""
	if !bare && !normal && mcpMode != "off" {
		switch {
		case os.Getenv("AGENTY_MCP_CONFIG") != "":
			mcpConfig = os.Getenv("AGENTY_MCP_CONFIG")
		case fileExists(filepath.Join(projectRoot, ".agenty-mcp.json")):
			mcpConfig = filepath.Join(projectRoot, ".agenty-mcp.json")
		default:
			cfgHome := wEnvStrC("AGENTY_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config", "agenty"))
			global := filepath.Join(cfgHome, "mcp-keep.json")
			if fileExists(global) {
				mcpConfig = global
			}
		}
		// The oracle's readability check (bin/agenty:397) runs UNCONDITIONALLY
		// inside the gate: when no config resolves anywhere, MCP_CONFIG is the
		// empty string and `[[ -r "" ]]` is false → die. bash -r is access(2)
		// semantics (real-uid aware, ACL aware), not a stat-perm test, and the
		// empty path fails access too — mirror both. R_OK is the literal 4:
		// the syscall package does not export the access constants on every
		// platform (VODO: syscall.W_OK was undefined on linux/arm64).
		if mcpConfig == "" || syscall.Access(mcpConfig, 4) != nil {
			wDie("MCP config '" + mcpConfig + "' is not readable (or set AGENTY_MCP=off)")
		}
	}

	// ---- lean tool trim (bin/agenty:400–443) + the LOCA-168 declared-server
	// merge (plan §3.3): after the effective config is chosen and BEFORE the
	// lean write, each tool server the rotation workflows declare but the
	// allowlist lacks is copied from the agent's MCP-server registration file
	// into the document the lean write consumes — the derived lean config
	// carries the servers. A declared server registered nowhere warns once
	// (wWarn — one line on stderr, never a log value); the spawn proceeds,
	// the fail-safe invariant untouched. Modes carrying the merge: the
	// default trim path with a resolved, readable config; AGENTY_NO_TRIM=1
	// passes the source through (no derived file) and bare/normal/MCP-off
	// pass no config — nothing to align in either. The merge forces a fresh
	// write when it has adds: the lean file's content depends on the
	// catalog, not only on the source's mtime; with no adds the freshness
	// gate is today's.
	disallowCSV := ""
	if !bare && !normal && wEnvStrC("AGENTY_NO_TRIM", "0") != "1" {
		if mcpConfig != "" {
			lean := filepath.Join(wEnvStrC("AGENTY_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config", "agenty")), "mcp-keep.lean.json")
			// LOCA-224: the registration file comes from the RESOLVED LAUNCH
			// adapter — the one the session actually runs under (the lineage
			// override when a respawn carries one) — not the observation
			// selection, which this resolve above already owns.
			declared := mergeDeclaredServersForSpawn(mcpConfig, agentMcpServersFile(agent), wWarn)
			// LOCA-255: the mandatory core set rides the SAME step (LOCA-194
			// plan §4/§5, extended beyond worker spawns) — every agenty-managed
			// session, interactive or watcher-spawned, gets the framework's own
			// server entry with zero operator setup; AGENTY_MCP=off stays the
			// kill switch for all injection; the write path never overwrites an
			// operator-registered entry of the same name. The pinned set, the
			// framework-owned definitions and the never-drop carry-over live in
			// mcp_core.go — one place; websearch (LOCA-256) joined it through
			// the dynamic resolver (its deployed script path resolves at
			// runtime, so the member is present only while the script exists).
			adds := append(declared, mcpCoreServerAdds()...)
			srcNewer := true
			if fi, err := os.Stat(lean); err == nil {
				if si, err2 := os.Stat(mcpConfig); err2 == nil {
					srcNewer = si.ModTime().After(fi.ModTime())
				}
			} else {
				srcNewer = true
			}
			// LOCA-255: the freshness force counts the DECLARED adds only
			// (LOCA-168 semantics) — the core entry must not force a rewrite by
			// its mere presence in the adds list, or the frozen -nt skip the
			// oracle performs on an up-to-date lean file would never fire. The
			// core entry forces a rewrite exactly when the lean file itself
			// lacks a framework-owned core entry (mcpCoreLeanMissing): the
			// derived file must carry the framework's own server, so a lean
			// that lost it (a pre-LOCA-255 artifact) or never had it is
			// refreshed on this spawn. Same harness discipline as the source
			// fixtures carrying `agenty`: go-only behavior stays inert on the
			// frozen path (the D20 sentinel carries the core entry for that
			// reason).
			if srcNewer || len(declared) > 0 || mcpCoreLeanMissing(lean) {
				if err := writeLeanMCPMerged(mcpConfig, lean, adds); err != nil {
					wDie("cannot write lean MCP config " + lean + ": " + err.Error())
				}
			}
			mcpConfig = lean
		}
		tools = strings.ReplaceAll(tools, "NotebookEdit,", "")
		disallowCSV = disallowedToolsCSV
	}

	// ---- LOCA-257: the MCP health pass — a bounded health check over the
	// session's effective MCP config at spawn (mcp_health.go). Every declared
	// server is checked (stdio: command exists + a bounded initialize
	// handshake; http: the endpoint answers) and the registrations
	// --strict-mcp-config hides are reported alongside. The result is the
	// in-session flag (printed on the start surface below) and the durable
	// record (the audit findings store, area mcp). Gated on configDriven —
	// the seeded world, the LOCA-68/75/101 precedent applied to this surface:
	// the unseeded parity-harness world (whose fixtures carry an `agenty`
	// entry that is not on the sandbox PATH) keeps byte-identical output.
	// NOTIFY, NEVER FAIL: the pass never aborts the spawn — a broken MCP
	// degrades the session's tool surface, it does not take the session down.
	var mcpHealth mcpHealthReport
	if configDriven && mcpConfig != "" {
		mcpHealth = mcpHealthPass(mcpConfig, agentMcpServersFile(agent), projectRoot)
		mcpHealthFileFindings(mcpHealthAuditCfg(), mcpHealth, mcpConfig)
	}

	// ---- agent argv (bin/agenty:445–487). Ordering NOTE carried over:
	// --mcp-config and --tools are VARIADIC in Claude Code, so each must be
	// followed by another --flag, never sit directly before the user's args.
	// LOCA-65: every literal here is the adapter's — the binary, the flag
	// strings, the static launch args and the unset list — while the
	// framework keeps the decisions (which profile, which tools, where the
	// MCP config lives) and the ordering contract. An adapter that declares
	// an empty role simply gets no flag for it: no new output, no guessing.
	agentBin, err := exec.LookPath(agent.Binary)
	if err != nil {
		wDie(agent.Binary + " not found in PATH")
	}
	// Never let an inherited env var decide the mode (bin/agenty:446–449,
	// VODO-99 class): e.g. CLAUDE_CODE_SIMPLE is the env form of --bare.
	// One list serves both surfaces — this exec-time unset and the pane's
	// inner shell string below.
	for _, k := range agent.UnsetEnv {
		envv = unsetEnv(envv, k)
	}
	lf := agent.LaunchFlags
	cmd := []string{agentBin}
	cmd = append(cmd, agent.LaunchArgs...)
	if bare {
		if lf.Bare != "" {
			cmd = append(cmd, lf.Bare)
		}
	} else {
		if mcpConfig != "" && lf.MCPStrict != "" && lf.MCPConfig != "" {
			cmd = append(cmd, lf.MCPStrict, lf.MCPConfig, mcpConfig)
		}
		if !normal && tools != "" && lf.Tools != "" {
			cmd = append(cmd, lf.Tools, tools)
		}
		if disallowCSV != "" && lf.DisallowedTools != "" {
			cmd = append(cmd, lf.DisallowedTools, disallowCSV)
		}
	}
	if noSkills && lf.NoSkills != "" {
		cmd = append(cmd, lf.NoSkills)
	}
	if excludeDyn && lf.ExcludeDynamic != "" {
		cmd = append(cmd, lf.ExcludeDynamic)
	}
	if skipPerms && lf.SkipPermissions != "" {
		cmd = append(cmd, lf.SkipPermissions)
	}
	cmd = append(cmd, agentArgs...)

	// ---- direct execution inside the managed pane (bin/agenty:490–492)
	if inSession {
		syscall.Exec(agentBin, cmd, envv)
		wDie("could not exec " + agent.Binary)
	}

	// ---- tmux session management (bin/agenty:495–602)
	base := stripUnsafe(projectRoot)
	if base == "" {
		base = "root"
	}
	pathHash := md5Hex8(projectRoot)
	derivedName := "ag-" + base + "-" + pathHash // LOCA-25: new sessions carry the ag- prefix
	// LOCA-25 transitional: a pre-rename lc- session still running for this
	// project is what plain `agenty` attaches to — never double-spawn beside it.
	legacyDerivedName := "lc-" + base + "-" + pathHash
	session := sessionOverride
	if session == "" {
		session = derivedName
	}

	marker := ""
	if isWritableDir(projectRoot) {
		marker = filepath.Join(projectRoot, markerName)
	} else {
		// read-only project root: the marker lives in the state dir instead
		stateDir := filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty")
		os.MkdirAll(stateDir, 0o755)
		marker = filepath.Join(stateDir, pathHash+".marker")
	}

	markerSession := markerGet(marker, "session")

	// 1) marker points at a live session?  2) derived name live?  3) pre-rename
	// lc- derived name live (LOCA-25 transitional)?  4) override name live?
	if !forceNew {
		for _, cand := range []string{markerSession, derivedName, legacyDerivedName, sessionOverride} {
			if cand == "" {
				continue
			}
			if sessionAlive(cand) {
				attachOrReport(cand, marker, projectRoot, engineURL, agentArgs, agent.Binary)
			}
		}
	}

	// LOCA-25 transitional: --new must not double-spawn beside a live
	// pre-rename session — one session per project is the framework's model.
	if forceNew {
		for _, cand := range []string{session, legacyDerivedName} {
			if sessionAlive(cand) {
				wDie("session '" + cand + "' already exists (drop --new, or pass --session <other>)")
			}
		}
	}

	// Inner command for the new pane: re-run the wrapper with --in-session so
	// the pane re-does model select and exports in ITS OWN environment (a pane
	// inherits the tmux SERVER's env, not this process's). Then report the
	// exit code and hold the pane open (bin/agenty:553–565). $HOME expands
	// here (the oracle's double-quoted string does the same); $PATH stays
	// literal for the pane's shell.
	inner := "agenty --in-session"
	if len(agentArgs) > 0 {
		quoted := ""
		for _, a := range agentArgs {
			quoted += bashQuoted(a) + " "
		}
		inner += " " + quoted
	}
	inner += "; rc=$?; printf '\\n[agenty] " + agent.Binary + " exited with code %s\\n' \"$rc\"; read -rp '[agenty] press Enter to close the pane...' _"
	// The pane's unset prefix is the adapter's list — the same order the
	// exec-time unset above uses, so both surfaces agree.
	unsetPrefix := ""
	if len(agent.UnsetEnv) > 0 {
		unsetPrefix = "unset " + strings.Join(agent.UnsetEnv, " ") + "; "
	}
	inner = unsetPrefix +
		"export PATH=\"" + os.Getenv("HOME") + "/.local/bin:$PATH\"; " + inner

	// A tmux pane inherits the tmux SERVER's environment, not this process's
	// exports; -e passes what the pane needs explicitly (VODO-99,
	// bin/agenty:567–578).
	// LOCA-29: AGENTY_MODEL rides along too — the pane's inner
	// `agenty --in-session` runs the wrapper again and would otherwise
	// re-derive the model from scratch, silently dropping the operator's
	// AGENTY_MODEL or an interactive prompt pick. Passing the resolved model
	// makes this process's choice authoritative end to end (bin/agenty's
	// new-session -e list carries the same variable).
	// LOCA-107: under harness the model is the operator's own export or
	// nothing at all — the framework exports no model to the pane when it
	// has none (an empty -e would OVERRIDE the pane's inherited
	// environment with a guess). Under endpoint the model is always
	// resolved by this point (the stage above dies otherwise), so the
	// entry rides exactly as today — byte for byte.
	newArgs := []string{"new-session", "-d", "-s", session,
		"-e", "MCP_TIMEOUT=" + mcpTimeout,
		"-e", "API_TIMEOUT_MS=" + apiTimeoutMS,
		"-e", "LC_WORKER=" + wEnvStrC("LC_WORKER", "0"),
		// LOCA-282: the automation stamp — every process inside this session
		// (the agent and everything it spawns) counts as automation for the
		// attach gate, even when a human's interactive run created the
		// session (LC_WORKER would read 0 there — the incident's hole).
		"-e", "AGENTY_SESSION=1"}
	if model != "" {
		newArgs = append(newArgs, "-e", "AGENTY_MODEL="+model)
	}
	// The adapter's caps ride along as -e entries (LOCA-65): the values are
	// the ones the exec env above computed — clamp and all — so the pane's
	// inner re-run derives the same numbers from the same inputs.
	for _, ce := range capEnv {
		newArgs = append(newArgs, "-e", ce)
	}
	newArgs = append(newArgs, "-c", projectRoot, inner)
	if err := tmuxRun(newArgs...); err != nil {
		wDie("could not create tmux session '" + session + "' (is the tmux server running?)")
	}
	tmuxRun("set-option", "-t", session, "mode-keys", "vi") // best effort (bin/agenty:579)

	// Which profile this session actually got, so "the tools silently were not
	// loaded" is visible at a glance (bin/agenty:583–589).
	mode := "lean"
	if bare {
		mode = "bare"
	}
	if normal {
		mode = "normal"
	}
	mcpTag := "all"
	if !bare && !normal {
		if mcpConfig != "" {
			mcpTag = "allowlist(" + filepath.Base(mcpConfig) + ")"
		} else {
			mcpTag = "off"
		}
	}

	// LOCA-222: the agent pin rides ONLY on config-driven spawns — an
	// unseeded machine (no agents.json: the parity harnesses' world) keeps
	// today's byte-identical marker, and a seeded machine is exactly the
	// world the 2026-12-22 selection-switch incident lived in.
	agentID := ""
	if configDriven {
		agentID = agent.ID
	}
	markerBody := sessionMarkerBody(session, projectRoot, model, mode, mcpTag, agentID)
	if err := os.WriteFile(marker, []byte(markerBody), 0o644); err != nil {
		wDie("cannot write marker " + marker + ": " + err.Error())
	}

	// LOCA-68: the startup banner — the active agent at session start, so
	// "which agent is running and why" is visible without opening a screen.
	// Only when a SEEDED agents.json drove the resolution: an unseeded
	// machine (no config — the parity harnesses' world) keeps today's
	// byte-identical output. A refusal never reaches here: the resolve above
	// dies naming the reason (the spawn gate's honesty, PLAN §7).
	if configDriven {
		fmt.Printf("agent: %s (%s)\n", agent.ID, agent.DisplayName)
	}
	// LOCA-75: the endpoint banner — the resolved endpoint at session start,
	// beside the agent banner. Only when the SEEDED registry drove the
	// resolution: endpointBannerLine renders nothing for the override or an
	// unseeded machine (the LOCA-68 config-driven rule, applied to endpoints),
	// so those worlds keep today's byte-identical output.
	if line := endpointBannerLine(epOutcome); line != "" {
		fmt.Println(line)
	}
	// LOCA-107: the instance-source banner — under harness the registry's
	// answer IS the instance ("cloud instance — the agent's own
	// subscription"), named beside the agent banner (PLAN-cloud-llm-toggle
	// §4). It renders ONLY when the seeded registry drove the mode: the
	// override and the unseeded machine never consulted it, and under
	// endpoint the endpoint line above already names the resolved
	// instance — today's bytes, unchanged (the LOCA-68 config-driven rule,
	// applied to the instance source).
	if line := instanceBannerLine(epOutcome); line != "" {
		fmt.Println(line)
	}
	// LOCA-101: the run's one brand mark (R3) opens a branded run; on an
	// unbranded run wBannerOnce returns "" and nothing is printed.
	if b := wBannerOnce(); b != "" {
		fmt.Println(b)
		fmt.Println()
	}
	fmt.Println(wrapperStartedText(session, projectRoot, model, mode, mcpTag, maxSubagents))
	// LOCA-257: the MCP health flag rides the start surface — the last thing
	// on screen before the pane attaches, so a server that cannot start (or a
	// registration the session cannot see) is visible to the user, not only in
	// a log. Empty when the pass found nothing (the common case).
	if txt := mcpHealthBannerText(mcpHealth); txt != "" {
		fmt.Println(txt)
	}
	attachSession(session)
}

// gitTopLevel is `git rev-parse --show-toplevel` with the PWD fallback.
func gitTopLevel() string {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err == nil {
		if root := strings.TrimRight(string(out), "\n"); root != "" {
			return root
		}
	}
	cwd, _ := os.Getwd()
	return cwd
}

// stripUnsafe is `basename "$x" | tr -cd 'A-Za-z0-9_-'` (bin/agenty:498).
func stripUnsafe(p string) string {
	base := filepath.Base(p)
	var b strings.Builder
	for i := 0; i < len(base); i++ {
		c := base[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isWritableDir(p string) bool {
	// 0x2 = W_OK on linux and the BSDs (the macOS second-class target).
	return syscall.Access(p, 0x2) == nil
}

// attachOrReport is bin/agenty:518–536 — report a live session and attach.
// Never returns (attachSession exits). LOCA-65: the ignored-args warning
// names the adapter's binary, so the message tracks whichever agent the
// registry resolved.
func attachOrReport(s, marker, projectRoot, vllmURL string, agentArgs []string, agentName string) {
	mInfo := markerGet(marker, "model")
	sInfo := markerGet(marker, "started")
	mDisp := ""
	if mInfo != "" {
		dtag := ""
		if body := fetchModelsJSON(vllmURL); body != "" {
			if models, err := parseModels(body); err == nil && defaultModelID(models) == mInfo {
				dtag = " (default)"
			}
		}
		mDisp = wBold(mInfo) + dtag
	}
	// LOCA-101: the information line survives verbatim (the parity harnesses
	// read it byte-for-byte); a branded run colours the session name only.
	fmt.Println(wrapperAlreadyText(s, projectRoot, orUnknown(mDisp), orUnknown(sInfo)))
	if len(agentArgs) > 0 {
		wWarn("reloading the live session - these " + agentName + " args are ignored: " + strings.Join(agentArgs, " "))
	}
	attachSession(s)
}

func orUnknown(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// listTmuxSessions is bin/agenty:210–285. Interactive selection only on a
// real terminal; returns normally when there is nothing to do.
func listTmuxSessions(vllmURL string) {
	out, err := tmuxOutput("list-sessions", "-F", "#{session_name}\t#{session_windows}\t#{session_created}\t#{session_path}")
	if err != nil || out == "" {
		// LOCA-101: the empty-list report; a branded run adds the next action.
		fmt.Println(wrapperNoSessionsText())
		return
	}
	root := gitTopLevel()
	base := stripUnsafe(root)
	if base == "" {
		base = "root"
	}
	derived := "ag-" + base + "-" + md5Hex8(root)
	// LOCA-25 transitional: a pre-rename lc- session still running is what
	// plain `agenty` attaches to, so it gets the same mark.
	legacyDerived := "lc-" + base + "-" + md5Hex8(root)
	cur, _ := tmuxOutput("display-message", "-p", "#{session_name}")

	defaultModel := ""
	if body := fetchModelsJSON(vllmURL); body != "" {
		if models, err := parseModels(body); err == nil {
			defaultModel = defaultModelID(models)
		}
	}

	lines := strings.Split(out, "\n")
	fmt.Println("Active tmux sessions:")
	i := 1
	for _, line := range lines {
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "\t", 4)
		for len(f) < 4 {
			f = append(f, "")
		}
		name, wins, created, path := f[0], f[1], f[2], f[3]
		// LOCA-101: the marks ride the brand gate (piped and unbranded runs
		// keep today's plain text).
		mark := ""
		if name == derived || name == legacyDerived {
			mark = wAmber(" [this project]")
		}
		if cur != "" && name == cur {
			mark += wSage(" [current]")
		}
		model := ""
		if path != "" && fileExists(filepath.Join(path, ".agenty-session")) {
			if mSess := markerGet(filepath.Join(path, ".agenty-session"), "session"); mSess == name {
				model = markerGet(filepath.Join(path, ".agenty-session"), "model")
			}
		}
		modelDisp := model
		if model != "" {
			dtag := ""
			if model == defaultModel {
				dtag = " (default)"
			}
			modelDisp = wBold(model) + dtag
		}
		fmt.Printf("  %2d. %s%s\n", i, name, mark)
		modelPart := ""
		if modelDisp != "" {
			modelPart = " | model: " + modelDisp
		}
		// LOCA-29 quirk-2 FIX (operator decision 2026-12-09: "fix this"): the
		// old oracle printed "${path/#$HOME/~}" — an identity, because bash
		// tilde-expands the REPLACEMENT of a parameter expansion (~ became
		// $HOME), so --list always showed the raw absolute path. The oracle's
		// fix escapes the tilde; this mirrors it exactly: a path under $HOME
		// renders ~/… (a plain prefix replacement — not path-component aware,
		// exactly bash's ${path/#$HOME/\~}, an empty HOME prepends ~ like the
		// oracle does), anything else stays raw.
		displayPath := path
		if home := os.Getenv("HOME"); strings.HasPrefix(path, home) {
			displayPath = "~" + path[len(home):]
		}
		fmt.Printf("      %s window(s) | started %s | %s%s\n",
			wins, epochToHuman(created), displayPath, modelPart)
		i++
	}

	// interactive selection only when attached to a real terminal
	if !wTTY(os.Stdin) || !wTTY(os.Stdout) {
		return
	}
	fmt.Println()
	attachPrompt := "Attach to session [1-" + strconv.Itoa(i-1) + "], Enter to cancel: "
	if wBrand {
		attachPrompt = amber("›") + " " + attachPrompt
	}
	fmt.Print(attachPrompt)
	sel, rerr := bufio.NewReader(os.Stdin).ReadString('\n')
	if rerr != nil {
		return // EOF — bash's `read … || return 0`
	}
	sel = strings.TrimRight(sel, "\r\n")
	if sel == "" || sel == "q" || sel == "Q" {
		fmt.Println("Cancelled.")
		return
	}
	n, perr := strconv.Atoi(sel)
	if perr != nil || n < 1 || n > i-1 {
		wWarn("invalid selection '" + sel + "'")
		os.Exit(1)
	}
	// re-run the list to pick the nth session name (bash: sed -n "${sel}p")
	out2, _ := tmuxOutput("list-sessions", "-F", "#{session_name}\t#{session_windows}\t#{session_created}\t#{session_path}")
	selName := ""
	j := 1
	for _, line := range strings.Split(out2, "\n") {
		if line == "" {
			continue
		}
		if j == n {
			selName = strings.SplitN(line, "\t", 2)[0]
			break
		}
		j++
	}
	attachSession(selName)
}

// epochToHuman is `date -d "@$epoch" '+%Y-%m-%d %H:%M'` with the '?' fallback.
func epochToHuman(epoch string) string {
	sec, err := strconv.ParseInt(epoch, 10, 64)
	if err != nil {
		return "?"
	}
	return time.Unix(sec, 0).Local().Format("2006-01-02 15:04")
}

// ---------------------------------------------------------------- lean MCP

// disallowedToolsCSV is the lean-mode deny list (bin/agenty:442) — verbatim.
const disallowedToolsCSV = "mcp__paca__add_doc_comment,mcp__paca__add_project_member,mcp__paca__bulk_move_tasks,mcp__paca__complete_sprint,mcp__paca__create_automation,mcp__paca__create_custom_field,mcp__paca__create_project,mcp__paca__create_project_role,mcp__paca__create_sprint,mcp__paca__create_task_link,mcp__paca__create_task_status,mcp__paca__create_task_type,mcp__paca__create_view,mcp__paca__delete_automation,mcp__paca__delete_custom_field,mcp__paca__delete_doc,mcp__paca__delete_doc_comment,mcp__paca__delete_project,mcp__paca__delete_project_role,mcp__paca__delete_sprint,mcp__paca__delete_task_link,mcp__paca__delete_task_status,mcp__paca__delete_task_type,mcp__paca__delete_view,mcp__paca__get_automation,mcp__paca__get_custom_field,mcp__paca__get_my_project_permissions,mcp__paca__get_sprint,mcp__paca__get_view,mcp__paca__list_custom_fields,mcp__paca__list_doc_activities,mcp__paca__list_project_members,mcp__paca__list_project_roles,mcp__paca__list_task_links,mcp__paca__list_task_positions,mcp__paca__list_views,mcp__paca__move_doc,mcp__paca__move_task,mcp__paca__remove_project_member,mcp__paca__reorder_views,mcp__paca__set_default_task_status,mcp__paca__set_default_task_type,mcp__paca__update_automation,mcp__paca__update_custom_field,mcp__paca__update_doc_comment,mcp__paca__update_project,mcp__paca__update_project_member_role,mcp__paca__update_project_role,mcp__paca__update_sprint,mcp__paca__update_task_status,mcp__paca__update_task_type,mcp__paca__update_view,mcp__playwright__browser_drag,mcp__playwright__browser_drop,mcp__playwright__browser_file_upload,mcp__playwright__browser_navigate_back,mcp__playwright__browser_handle_dialog,mcp__playwright__browser_select_option,mcp__playwright__browser_network_request"

// writeLeanMCP reproduces the oracle's python3 step (bin/agenty:430–437):
// load the MCP config, drop the top-level "penpot" server, dump with
// indent=2. Key order, string escaping (ensure_ascii) and number tokens are
// preserved from the source so the lean file stays byte-faithful for
// everything that references it. Written via a .tmp + rename, as the oracle
// does (mv "$_wc.tmp" "$_wc").
func writeLeanMCP(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	root, err := parseOrderedJSON(b)
	if err != nil {
		return err
	}
	return writeLeanFromRoot(root, dst, nil)
}

// mcpServerAdd is one server definition the LOCA-168 declared-server merge
// copies into the effective config (plan §3.3): the server's name and its
// ordered JSON definition, parsed from the agent's MCP-server registration
// file. The definition may carry env secrets — it lands in the same derived
// config location as the lean file always has, so permissions and the
// exposure class are unchanged (no new file location, never a log line).
type mcpServerAdd struct {
	name string
	val  *oValue
}

// writeLeanMCPMerged is the LOCA-168 variant of writeLeanMCP: the adds —
// declared tool servers the effective config lacks, copied from the
// registration file BEFORE the lean write — land in the server map first, so
// the derived lean config carries them. An empty adds slice is byte-identical
// to writeLeanMCP (the parity harnesses' frozen path).
func writeLeanMCPMerged(src, dst string, adds []mcpServerAdd) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	root, err := parseOrderedJSON(b)
	if err != nil {
		return err
	}
	return writeLeanFromRoot(root, dst, adds)
}

// leanServerTarget returns the server map an MCP config document carries:
// the "mcpServers" sub-object when it is a non-empty object, the top level
// otherwise — the oracle's `(d.get("mcpServers") or d)` selection (python:
// {} and null are falsy, so both fall through to d), which the lean write
// pops from and the LOCA-168 merge checks "already present" against.
func leanServerTarget(root *oValue) *oObject {
	if root.kind != 0 {
		return nil
	}
	if ms, ok := lookupKey(root.object, "mcpServers"); ok && ms.kind == 0 && len(ms.object.keys) > 0 {
		return ms.object
	}
	return root.object
}

// writeLeanFromRoot is the shared tail of the two writers above: apply the
// merge adds (when any), pop "penpot", serialize python-faithfully, write
// via .tmp + rename.
func writeLeanFromRoot(root *oValue, dst string, adds []mcpServerAdd) error {
	if root.kind != 0 {
		return fmt.Errorf("MCP config is not a JSON object")
	}
	target := leanServerTarget(root)
	for _, add := range adds {
		if _, exists := lookupKey(target, add.name); exists {
			continue // the source already carries it — the merge never overwrites
		}
		target.keys = append(target.keys, add.name)
		target.vals = append(target.vals, add.val)
	}
	// LOCA-255: the never-drop guarantee — a rewrite must never lose a
	// mandatory core entry the previous lean file held (the shared lean state
	// is not a function of which session type last rewrote it). Core-only:
	// everything else follows the source, as always.
	mcpCoreCarryNeverDrop(target, dst)
	filtered := filterKey(target, "penpot")
	out := root
	if target == root.object {
		out = &oValue{kind: 0, object: filtered}
	} else {
		// rebuild the root with the filtered mcpServers in place
		newRoot := &oObject{keys: append([]string{}, root.object.keys...),
			vals: append([]*oValue{}, root.object.vals...)}
		for i, k := range newRoot.keys {
			if k == "mcpServers" {
				newRoot.vals[i] = &oValue{kind: 0, object: filtered}
			}
		}
		out = &oValue{kind: 0, object: newRoot}
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, []byte(serializePythonJSON(out)), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// ---------------------------------------------------------------------------
// Declared-server merge (LOCA-168, plan §3.3) — spawn alignment
// ---------------------------------------------------------------------------

// mergeDeclaredServersForSpawn computes the declared-server merge for the
// effective MCP config at srcPath: for each tool server the rotation
// workflows declare but the allowlist lacks, the server's definition is
// copied from the agent's MCP-server registration file (regFile) when
// present there. The result feeds writeLeanMCPMerged BEFORE the lean write,
// so the derived lean config carries the servers.
//
// Scope: the union of the two rotation worker workflows ("worker" and
// "worker-resume") — the wrapper spawns ONE session per project but cannot
// know which prompt the watcher will send (interactive mode types it after
// the launch), and the union covers either session. A declared server
// registered nowhere produces exactly one warning line through warn and the
// spawn proceeds — the fail-safe invariant is untouched; the tool is simply
// unavailable, exactly the optional-category semantics the resolver already
// has. A failed declaration walk (cycle, missing entry, parse error — the
// same error family Compose carries) skips that workflow SILENTLY: every
// such fault fails the compose too, and the compose side already warns and
// falls back to the builtin — a second warning here would double-report one
// fault, and a session on the builtin prompt declares nothing to align.
//
// Modes carrying the merge: the default trim path with a resolved, readable
// MCP config (the wrapper's MCP-config step). AGENTY_NO_TRIM=1 passes the
// source config through — no derived file, nothing to align; bare/normal
// mode and AGENTY_MCP=off pass no MCP config at all — likewise nothing to
// align. With no catalog deployed (the parity harnesses' sandbox HOME) the
// merge is silent: nil adds, no warnings, no byte drift.
func mergeDeclaredServersForSpawn(srcPath, regFile string, warn func(string)) []mcpServerAdd {
	cat := skillsCatalogFromEnv()
	if !catalogDeployed(cat) {
		return nil // silent legacy — nothing is misconfigured
	}
	// 1) the declared references: the union of the rotation worker type's
	//    linked workflows, in declaration order (LOCA-214: the registry
	//    resolves them — task-rotation declares pull → worker then
	//    resume → worker-resume, so worker's tree is walked first, then
	//    worker-resume's, exactly the order the constants pinned).
	var refs []declaredToolRef
	wfs, err := cat.WorkerWorkflows(workerTypeTaskRotation)
	if err != nil {
		// silent skip — the compose side owns the fault (see above): the
		// spawn's own prompt resolution warns on the same registry failure.
		return nil
	}
	for _, wf := range wfs {
		decls, err := cat.DeclaredTools(wf)
		if err != nil {
			continue // silent skip — the compose side owns the fault (see above)
		}
		refs = append(refs, decls...)
	}
	if len(refs) == 0 {
		return nil
	}
	// 2) the servers the declarations need: a category contributes every
	//    candidate tool's server (resolution may land on any of them — the
	//    merge must make the whole category usable); a direct tool-id
	//    declaration contributes its one server. Unknown ids are skipped
	//    (compose-time validation owns those; the merge never errors).
	cats := skillsEffectiveCategories(toolsConfDir())
	reg := toolsServerRegistry()
	var needed []string
	seenServer := map[string]bool{}
	for _, d := range refs {
		ids := []string{d.Ref}
		if tools, ok := cats[d.Ref]; ok {
			ids = tools
		}
		for _, id := range ids {
			server, known := reg[id]
			if !known || seenServer[server] {
				continue
			}
			seenServer[server] = true
			needed = append(needed, server)
		}
	}
	if len(needed) == 0 {
		return nil
	}
	// 3) what the effective config already carries (the same target
	//    selection the lean write pops from), and what the registration file
	//    can supply.
	srcBytes, err := os.ReadFile(srcPath)
	if err != nil {
		warn("declared-server merge skipped — effective MCP config unreadable: " + err.Error())
		return nil
	}
	srcRoot, err := parseOrderedJSON(srcBytes)
	if err != nil || leanServerTarget(srcRoot) == nil {
		warn("declared-server merge skipped — effective MCP config is not a JSON object")
		return nil
	}
	target := leanServerTarget(srcRoot)
	var regServers *oObject
	if regFile != "" {
		if rb, rerr := os.ReadFile(regFile); rerr == nil {
			if rv, perr := parseOrderedJSON(rb); perr == nil && rv.kind == 0 {
				if ms, ok := lookupKey(rv.object, "mcpServers"); ok && ms.kind == 0 && len(ms.object.keys) > 0 {
					regServers = ms.object
				}
			}
		}
	}
	// 4) split: already allowed / registered (copy) / registered nowhere.
	var adds []mcpServerAdd
	var absent []string
	for _, name := range needed {
		if _, exists := lookupKey(target, name); exists {
			continue
		}
		var def *oValue
		if regServers != nil {
			def, _ = lookupKey(regServers, name)
		}
		if def == nil {
			absent = append(absent, name)
			continue
		}
		adds = append(adds, mcpServerAdd{name: name, val: def})
	}
	for _, name := range absent {
		warn(fmt.Sprintf("declared tool server %q is registered nowhere — the session still spawns, the tool is unavailable", name))
	}
	return adds
}

// ---------------------------------------------------------------------------
// The mandatory MCP core set (LOCA-255) lives in mcp_core.go — the pinned
// names, the framework-owned definitions, the injection gate and the
// never-drop carry-over, in one place. (LOCA-194's worker-only built-in
// injection lived here; LOCA-255 extended it to every agenty-managed launch
// and moved it to mcp_core.go.)
// ---------------------------------------------------------------------------

// ---- order-preserving JSON (python json.load/dump fidelity) ----

type oValue struct {
	kind   int // 0 object, 1 array, 2 string, 3 number, 4 true, 5 false, 6 null
	str    string
	num    string
	object *oObject
	array  []*oValue
}

type oObject struct {
	keys []string
	vals []*oValue
}

func lookupKey(o *oObject, k string) (*oValue, bool) {
	for i, key := range o.keys {
		if key == k {
			return o.vals[i], true
		}
	}
	return nil, false
}

// filterKey returns a copy of obj without the named key (order preserved).
func filterKey(o *oObject, drop string) *oObject {
	out := &oObject{}
	for i, k := range o.keys {
		if k == drop {
			continue
		}
		out.keys = append(out.keys, k)
		out.vals = append(out.vals, o.vals[i])
	}
	return out
}

func parseOrderedJSON(b []byte) (*oValue, error) {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	v, err := readValue(dec)
	if err != nil {
		return nil, err
	}
	// trailing garbage check
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data after JSON value")
	}
	return v, nil
}

// readValue consumes one value: a scalar, or a container whose body is read
// here (json.Decoder.Token() consumes the opening delimiter, so the object
// and array cases loop on their own bodies — no unread needed).
func readValue(dec *json.Decoder) (*oValue, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			return readObjectBody(dec)
		case '[':
			return readArrayBody(dec)
		}
		return nil, fmt.Errorf("unexpected delimiter %q", t)
	case string:
		return &oValue{kind: 2, str: t}, nil
	case json.Number:
		return &oValue{kind: 3, num: t.String()}, nil
	case bool:
		if t {
			return &oValue{kind: 4}, nil
		}
		return &oValue{kind: 5}, nil
	case nil:
		return &oValue{kind: 6}, nil
	}
	return nil, fmt.Errorf("unexpected token")
}

// readObjectBody reads "key": value pairs until the closing brace (the
// opening brace is already consumed).
func readObjectBody(dec *json.Decoder) (*oValue, error) {
	obj := &oObject{}
	for {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if d, ok := kt.(json.Delim); ok && d == '}' {
			break
		}
		key, ok := kt.(string)
		if !ok {
			return nil, fmt.Errorf("non-string object key")
		}
		val, err := readValue(dec)
		if err != nil {
			return nil, err
		}
		obj.keys = append(obj.keys, key)
		obj.vals = append(obj.vals, val)
	}
	return &oValue{kind: 0, object: obj}, nil
}

// readArrayBody reads elements until the closing bracket (already consumed).
func readArrayBody(dec *json.Decoder) (*oValue, error) {
	var arr []*oValue
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if d, ok := tok.(json.Delim); ok {
			if d == ']' {
				break
			}
			switch d {
			case '{':
				v, err := readObjectBody(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			case '[':
				v, err := readArrayBody(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			default:
				return nil, fmt.Errorf("unexpected delimiter %q in array", d)
			}
			continue
		}
		v, err := scalarValue(tok)
		if err != nil {
			return nil, err
		}
		arr = append(arr, v)
	}
	return &oValue{kind: 1, array: arr}, nil
}

func scalarValue(tok any) (*oValue, error) {
	switch t := tok.(type) {
	case string:
		return &oValue{kind: 2, str: t}, nil
	case json.Number:
		return &oValue{kind: 3, num: t.String()}, nil
	case bool:
		if t {
			return &oValue{kind: 4}, nil
		}
		return &oValue{kind: 5}, nil
	case nil:
		return &oValue{kind: 6}, nil
	}
	return nil, fmt.Errorf("unexpected token in array")
}

func serializePythonJSON(v *oValue) string {
	var b strings.Builder
	serializePythonValue(&b, v, 0)
	return b.String()
}

func serializePythonValue(b *strings.Builder, v *oValue, indent int) {
	pad := strings.Repeat(" ", indent)
	innerPad := strings.Repeat(" ", indent+2)
	switch v.kind {
	case 0: // object
		if len(v.object.keys) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		for i, k := range v.object.keys {
			b.WriteString(innerPad)
			b.WriteString(pyQuoteString(k))
			b.WriteString(": ")
			serializePythonValue(b, v.object.vals[i], indent+2)
			if i < len(v.object.keys)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(pad)
		b.WriteString("}")
	case 1: // array
		if len(v.array) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteString("[\n")
		for i, e := range v.array {
			b.WriteString(innerPad)
			serializePythonValue(b, e, indent+2)
			if i < len(v.array)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(pad)
		b.WriteString("]")
	case 2:
		b.WriteString(pyQuoteString(v.str))
	case 3:
		b.WriteString(v.num) // keep the source token (no floats in MCP configs)
	case 4:
		b.WriteString("true")
	case 5:
		b.WriteString("false")
	case 6:
		b.WriteString("null")
	}
}

// pyQuoteString escapes like python json.dump with ensure_ascii=True: quotes
// and backslash escaped, control chars as \uXXXX short forms, non-ASCII as
// \uXXXX (surrogate pairs beyond the BMP).
func pyQuoteString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '"':
			b.WriteString("\\\"")
			i++
		case c == '\\':
			b.WriteString("\\\\")
			i++
		case c == '\n':
			b.WriteString("\\n")
			i++
		case c == '\r':
			b.WriteString("\\r")
			i++
		case c == '\t':
			b.WriteString("\\t")
			i++
		case c < 0x20:
			fmt.Fprintf(&b, "\\u%04x", c)
			i++
		case c < 0x80:
			b.WriteByte(c)
			i++
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			if r > 0xFFFF {
				r -= 0x10000
				hi, lo := 0xD800+(r>>10), 0xDC00+(r&0x3FF)
				fmt.Fprintf(&b, "\\u%04x\\u%04x", hi, lo)
			} else {
				fmt.Fprintf(&b, "\\u%04x", r)
			}
			i += size
		}
	}
	b.WriteByte('"')
	return b.String()
}
