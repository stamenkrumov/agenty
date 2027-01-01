// agenty panel — app logic (LOCA-31).
//
// Plain ES2020, zero dependencies, zero network fetches beyond this
// origin's own API. The shell document (index.html) carries the login
// card and the app scaffold; this file picks one against /api/session and
// renders the six screens into <main id="view">. Every control round-trips
// through the panel API — nothing is saved locally, nothing is faked:
// what a screen shows is what the server answered, and a save that the
// server says needs a restart says so.

(() => {
'use strict';

// ---------------------------------------------------------------- DOM kit
const $ = (sel, el) => (el || document).querySelector(sel);

const h = (html) => {
  const t = document.createElement('template');
  t.innerHTML = html.trim();
  return t.content.firstElementChild;
};

const esc = (s) => String(s === undefined || s === null ? '' : s)
  .replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

// ------------------------------------------------------- instance source
// LOCA-111 (PLAN-cloud-llm-toggle §4, design frames 34/35): the instance
// source — one question, two equivalent answers. The switch below is the
// only control that changes the mode: it POSTs to the API's one write path
// (POST /api/endpoints/instance, which runs the same shared writer the CLI's
// `endpoints instance` uses) and then re-renders the current screen from the
// server's answer via go() — never from a client-side guess. Under harness
// no screen shows a probe fact, a model list or a capacity number: the State
// row says plainly there is no local engine to probe.
const CLOUD_STATE_LINE = 'cloud — no local engine to probe';
const INSTANCE_MODES = [
  { value: 'endpoint', label: 'Configured endpoint — local instance' },
  { value: 'harness', label: 'Agent subscription — cloud instance' },
];

function instanceSwitchHtml(current) {
  return '<div class="inst-switch" role="group" aria-label="Instance source">' +
    INSTANCE_MODES.map((m) =>
      `<button class="inst-opt${m.value === current ? ' inst-opt-on' : ''}" type="button"` +
      ` data-inst="${esc(m.value)}">${esc(m.label)}</button>`).join('') +
    '</div>';
}

// wireInstanceSwitch binds every switch inside scope: a click writes the
// mode and re-renders from the server's answer; a refusal (unknown value,
// missing registry) lands on the card that asked, in the CLI's own words.
function wireInstanceSwitch(scope, onFailure) {
  scope.querySelectorAll('[data-inst]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      if (btn.classList.contains('inst-opt-on')) return;
      btn.disabled = true;
      const rr = await api('/api/endpoints/instance', { method: 'POST', body: { instance: btn.dataset.inst } });
      btn.disabled = false;
      if (!rr.ok) { onFailure(rr); return; }
      go(document.body.dataset.screen);
    });
  });
}

// idleEndpointRow is the Endpoint row under harness: the pinned id (if any)
// kept waiting untouched — a registry fact, never a probe fact.
function idleEndpointRow(sel) {
  return `<span class="mono dim">${esc(sel) || '—'} — idle while the subscription instance is on</span>`;
}

// --------------------------------------------------------------- API call
async function api(path, opts) {
  opts = opts || {};
  const init = { method: opts.method || 'GET', credentials: 'same-origin' };
  if (opts.body !== undefined) {
    init.headers = { 'Content-Type': 'application/json' };
    init.body = JSON.stringify(opts.body);
  }
  const res = await fetch(path, init);
  let body = null;
  try { body = await res.json(); } catch (e) { body = null; }
  if (res.status === 401 && path !== '/api/session' && path !== '/api/login') {
    showLogin('session expired — sign in again');
    throw new Error('unauthenticated');
  }
  return { ok: res.ok, status: res.status, body: body || {} };
}

// ----------------------------------------------------------------- views
function showLogin(msg) {
  $('#app').hidden = true;
  $('#login').hidden = false;
  document.body.dataset.screen = '';
  if (msg) $('#login-err').textContent = msg;
}

function showApp() {
  $('#login').hidden = true;
  $('#app').hidden = false;
}

async function go(screen) {
  document.body.dataset.screen = screen;
  const v = $('#view');
  v.innerHTML = '';
  v.appendChild(h('<div class="loading">loading…</div>'));
  try {
    await renderers[screen](v);
  } catch (e) {
    if (e && e.message === 'unauthenticated') return; // login view is up
    v.innerHTML = '';
    v.appendChild(h(`<section class="card"><div class="card-body">
      <p class="err-text">Could not load this screen: ${esc(e && e.message ? e.message : e)}</p>
    </div></section>`));
  }
}

// ------------------------------------------------------- shared builders
const badge = (tone, text) => `<span class="badge badge-${tone}">${esc(text)}</span>`;

const statCard = (tone, label, value, note) =>
  `<div class="statcard statcard-${tone}">
     <div class="stat-label">${esc(label)}</div>
     <div class="stat-value">${esc(value)}</div>
     <div class="stat-note">${esc(note)}</div>
   </div>`;

function screenHeader(title, sub, actionsHtml) {
  return h(`<header class="screen-head">
    <div>
      <h1 class="screen-title">${esc(title)}</h1>
      <p class="screen-sub">${sub}</p>
    </div>
    <div class="screen-actions">${actionsHtml || ''}</div>
  </header>`);
}

function card(title, desc, bodyHtml, opts) {
  opts = opts || {};
  return h(`<section class="card${opts.cls ? ' ' + opts.cls : ''}">
    <header class="card-head">
      <div><h2>${esc(title)}</h2>${desc ? `<p>${desc}</p>` : ''}</div>
      ${opts.actions ? `<div class="card-actions">${opts.actions}</div>` : ''}
    </header>
    <div class="card-body ${opts.tight ? 'tight' : ''}">${bodyHtml}</div>
    ${opts.foot ? `<div class="card-foot">${opts.foot}</div>` : ''}
  </section>`);
}

function settingRow(label, desc, controlHtml) {
  return `<div class="setting-row">
    <div><div class="setting-label">${esc(label)}</div>
         ${desc ? `<div class="setting-desc">${desc}</div>` : ''}</div>
    <div class="setting-control">${controlHtml}</div>
  </div>`;
}

const fieldInput = (id, label, value, hint, type) =>
  `<label class="field" for="${esc(id)}">
     <span class="field-label">${esc(label)}</span>
     <input class="input" id="${esc(id)}" type="${esc(type || 'text')}"
            value="${esc(value)}" spellcheck="false" autocomplete="off">
     ${hint ? `<span class="field-hint">${hint}</span>` : ''}
   </label>`;

function toggleRow(id, label, desc, on) {
  return `<label class="toggle" for="${esc(id)}">
    <input type="checkbox" id="${esc(id)}"${on ? ' checked' : ''}>
    <span class="toggle-track"><span class="toggle-thumb"></span></span>
    <span class="toggle-text">
      <span class="toggle-label">${esc(label)}</span>
      ${desc ? `<span class="toggle-desc">${esc(desc)}</span>` : ''}
    </span>
  </label>`;
}

const stateBadge = (state) => {
  if (state === 'RUNNING') return badge('ok', 'RUNNING');
  if (!state || state === '?') return badge('neutral', '—');
  return badge('info', state);
};

const fmtUptime = (secs) => {
  if (!secs || secs <= 0) return '—';
  const d = Math.floor(secs / 86400), hh = Math.floor((secs % 86400) / 3600),
        mm = Math.floor((secs % 3600) / 60);
  if (d > 0) return `${d}d ${hh}h`;
  if (hh > 0) return `${hh}h ${mm}m`;
  return `${mm}m`;
};

const fmtAgo = (iso) => {
  if (!iso) return '';
  const t = new Date(iso);
  return isNaN(t.getTime()) ? '' : `paused ${t.toLocaleString()}`;
};

// statusLine writes the inline save result inside a card.
function statusLine(cardEl, msg, good) {
  let el = cardEl.querySelector('.save-note');
  if (!el) {
    el = h('<p class="save-note"></p>');
    $('.card-body', cardEl).appendChild(el);
  }
  el.className = 'save-note ' + (good ? 'ok-text' : 'err-text');
  el.textContent = msg;
}

async function mustStatus() {
  const r = await api('/api/status');
  if (!r.ok || !r.body.ok) throw new Error((r.body && r.body.error) || `status failed (${r.status})`);
  return r.body;
}

function logTailCard(st) {
  const lines = (st.last_log || []).filter(Boolean);
  return card('Watcher — last pass', 'the tail of watch.log, exactly as the daemon writes it',
    lines.length
      ? `<pre class="logtail">${esc(lines.join('\n'))}</pre>`
      : '<p class="empty">No log lines yet — the watcher has not written to watch.log.</p>');
}

// ---------------------------------------------------------------- overview
async function renderOverview(v) {
  // LOCA-111: the mode rides along, so the engine facts below can be honest
  // about what there is to probe under harness (no probe facts, no model
  // list, no capacity number on any screen).
  const [st, epRes] = await Promise.all([mustStatus(), api('/api/endpoints')]);
  const harness = epRes.ok && epRes.body && epRes.body.instance === 'harness';
  v.innerHTML = '';
  v.appendChild(screenHeader('Overview',
    harness
      ? `${esc(st.machine.hostname)} · instance cloud — ${CLOUD_STATE_LINE} · refreshed ${esc(new Date().toLocaleTimeString())}`
      : `${esc(st.machine.hostname)} · engine ${st.engine.up ? 'reachable' : 'DOWN'} · refreshed ${esc(new Date().toLocaleTimeString())}`,
    '<button class="btn btn-secondary btn-sm" id="ov-refresh" type="button">Refresh</button>'));

  const running = st.projects.filter((p) => p.state === 'RUNNING').length;
  v.appendChild(h(`<div class="stat-grid">
    ${harness
      ? statCard('info', 'Engine', 'cloud instance', "the agent's own subscription serves the sessions — nothing faked")
      : statCard(st.engine.up ? 'ok' : 'danger', 'Engine', st.engine.up ? 'reachable' : 'down',
                 st.engine.model || st.engine.url)}
    ${statCard(running ? 'accent' : 'ink', 'Sessions', String(running),
               `cap ${st.engine.cap} · free ${st.engine.free_slot}`)}
    ${statCard(st.watcher.live ? 'ok' : 'info', 'Watcher', st.watcher.live ? 'live' : 'dry-run',
               `${esc(st.watcher.mode)} · poll ${st.watcher.poll}s`)}
    ${statCard('ink', 'Projects', String(st.projects.length),
               `${st.watcher.scan_dirs.length} registered folder(s)`)}
  </div>`));

  const rows = st.projects.length
    ? st.projects.map((p) => {
        const chips = [];
        if (p.paused) chips.push(badge('info', 'paused'));
        if (p.attached) chips.push(badge('neutral', 'attached'));
        if (p.external) chips.push(badge('neutral', 'external'));
        return `<tr>
          <td class="num">${esc(p.base)} ${chips.join(' ')}</td>
          <td class="num">${esc(p.prio)}</td>
          <td>${stateBadge(p.state)}</td>
          <td class="num dim">${esc(p.session) || '—'}</td>
          <td class="dim">${esc(p.next) || '—'}</td>
        </tr>`;
      }).join('')
    : '';
  const projCard = card('Projects', 'registered folders and the watcher\'s view of each',
    st.projects.length
      ? `<div class="table-wrap"><table class="table">
           <thead><tr><th>Project</th><th>Prio</th><th>State</th><th>Session</th><th>Next action</th></tr></thead>
           <tbody>${rows}</tbody>
         </table></div>`
      : `<p class="empty">No projects discovered — scanning: ${esc(st.watcher.scan_dirs.join(' ') || '(nothing registered)')}.</p>`,
    { foot: 'Full path per row lives in the Watcher screen.' });
  v.appendChild(projCard);

  // Under harness the engine facts are absent by choice, not by failure: the
  // Endpoint row reads idle and the State row says there is no local engine to
  // probe — no URL, no served model, no capacity number (PLAN §5).
  v.appendChild(card('Engine', harness ? "the model source the sessions run on — the agent's own subscription" : 'the endpoint the sessions talk to',
    (harness
      ? settingRow('Endpoint', 'the resolved registry endpoint — the AGENTY_VLLM_URL override wins when set',
                   idleEndpointRow(epRes.body && epRes.body.selected)) +
        settingRow('State', 'liveness of the engine — honest about what there is to probe',
                   badge('info', CLOUD_STATE_LINE))
      : settingRow('Endpoint', 'the resolved registry endpoint — the AGENTY_VLLM_URL override wins when set',
                   st.engine.endpoint_id
                     ? `<span class="mono dim">${esc(st.engine.endpoint_id)}</span>` +
                       (st.engine.flavor ? ` <span class="dim">· ${esc(st.engine.flavor)}</span>` : '')
                     : '<span class="dim">—</span>') +
        settingRow('URL', 'the endpoint URL the wrapper exports (AGENTY_VLLM_URL)',
                   `<span class="mono dim">${esc(st.engine.url)}</span>`) +
        settingRow('State', 'liveness probe of the endpoint',
                   st.engine.up ? badge('ok', 'reachable') : badge('danger', 'down')) +
        settingRow('Served model', 'what /v1/models answers with',
                   `<span class="mono dim">${esc(st.engine.model) || '—'}</span>`) +
        settingRow('KV cache concurrency', 'live engine metric (kv_cache_max_concurrency)',
                   `<span class="mono dim">${esc(st.engine.kv_max) || '?'}</span>`) +
        settingRow('Max sequences', 'engine cap (--max-num-seqs)',
                   `<span class="mono dim">${esc(st.engine.kv_seqs) || '?'}</span>`)),
    { foot: 'The catalog and the pin live on the Endpoints screen; the engine environment stays the watcher\'s.' }));

  v.appendChild(logTailCard(st));
  $('#ov-refresh').addEventListener('click', () => go('overview'));
}

// ----------------------------------------------------------------- general
async function renderGeneral(v) {
  const [cfgRes, st, wizRes] = await Promise.all(
    [api('/api/config/panel'), mustStatus(), api('/api/setup')]);
  if (!cfgRes.ok) throw new Error((cfgRes.body && cfgRes.body.error) || 'panel config failed');
  const keys = cfgRes.body.keys || {};
  const val = (k, dflt) => (keys[k] && keys[k].value !== undefined ? keys[k].value : dflt);

  v.innerHTML = '';
  v.appendChild(screenHeader('General', 'panel settings, engine view, notifications and build info'));

  // --- setup wizard entry (doop frame 12): the same state file the engine
  // writes, so this card never drifts from what the wizard considers done.
  if (wizRes.ok && wizRes.body.entry && wizRes.body.entry.rows) {
    const entry = wizRes.body.entry;
    const rows = entry.rows.map((r) =>
      `<div class="gen-row">
         <span class="gen-dot gen-dot-${esc(r.tone)}"></span>
         <span class="gen-row-label">${esc(r.label)}</span>
         <span class="gen-row-mid ${r.value ? 'mono' : ''} dim">${esc(r.value || r.hint)}</span>
         ${badge(r.badgeTone, r.badge)}
       </div>`).join('');
    v.appendChild(card('Setup wizard',
      'First time here, or something changed? One guided pass over engine, board, watcher and panel — every value validated before it is written.',
      rows + `<div class="gen-foot">
         <a class="btn btn-primary" href="/ui/setup">Run setup wizard</a>
         <span class="gen-resume mono dim">${esc(entry.resume)}</span>
       </div>`,
      { actions: entry.unset ? badge('info', `${entry.unset} unset`) : badge('ok', 'all set') }));
  }

  // --- panel knobs (editable; port/bind changes need a restart)
  const panelCard = card('Panel', `the settings server itself — currently listening on ${esc(cfgRes.body.listen)}`,
    settingRow('Port', 'where the panel listens', fieldInput('g-port', 'port', val('PANEL_PORT', '8420'), 'A second panel on a taken port refuses to start.', 'number')) +
    settingRow('Bind', 'which interface accepts connections',
      `<label class="field"><span class="field-label">bind</span>
         <select class="input" id="g-bind">
           <option value="127.0.0.1"${val('PANEL_BIND', '127.0.0.1') === '127.0.0.1' ? ' selected' : ''}>127.0.0.1 — this machine only</option>
           <option value="0.0.0.0"${val('PANEL_BIND', '127.0.0.1') === '0.0.0.0' ? ' selected' : ''}>0.0.0.0 — every interface</option>
         </select>
         <span class="field-hint">Binding beyond loopback exposes the login to the network — keep 127.0.0.1 unless you have a reason.</span>
       </label>`) +
    settingRow('Session lifetime', 'how long a signed-in session stays valid',
      fieldInput('g-ttl', 'minutes', val('PANEL_SESSION_MINUTES', '480'), '1 minute to 43200 (30 days).', 'number')),
    { actions: '<button class="btn btn-primary btn-sm" id="g-save" type="button">Save</button>',
      foot: esc((cfgRes.body.note) || 'changes apply on the next panel start') });
  v.appendChild(panelCard);

  // --- engine (read-only: environment-only config)
  v.appendChild(card('Engine', 'read-only — engine settings live in the watcher\'s environment',
    settingRow('URL', 'AGENTY_VLLM_URL in the watcher environment',
                `<span class="mono dim">${esc(st.engine.url)}</span>`) +
    settingRow('Served model', 'best-effort read of /v1/models',
                `<span class="mono dim">${esc(st.engine.model) || '—'}</span>`) +
    settingRow('State', null,
                st.engine.up ? badge('ok', 'reachable') : badge('danger', 'down')),
    { foot: 'To change the engine, set AGENTY_VLLM_URL / AGENTY_MODEL in the watcher\'s environment and restart the watcher — there is no engine config file for the panel to write.' }));

  // --- notifications (LOCA-125, doop frame 40): the honest read-only card is
  //     gone — the browser and email channels and their shared filter have a
  //     screen of their own now, and this card is the link to it.
  v.appendChild(card('Notifications', 'the browser and email channels, and the filter list they share',
    settingRow('Where', 'the channel settings and the event filter have a screen of their own',
                badge('info', 'settings screen')),
    { foot: '<a class="btn btn-primary" href="/ui/notifications">Open notifications settings</a>' }));

  // --- about
  v.appendChild(card('About', 'what is running',
    settingRow('Framework version', 'the agenty version (VERSION), stamped at build time', `<span class="mono dim">${esc(document.body.dataset.fwversion || '') || '—'}</span>`) +
    settingRow('Build', 'git revision stamped at build time', `<span class="mono dim">${esc(document.body.dataset.buildrev || '') || '—'}</span>`) +
    settingRow('Go runtime', 'the toolchain that built this binary', `<span class="mono dim">${esc(document.body.dataset.goversion || '') || '—'}</span>`) +
    settingRow('Config dir', 'watch.conf, allowlist, panel.conf, the catalog dirs', `<span class="mono dim">${esc(document.body.dataset.confdir || '') || '—'}</span>`) +
    settingRow('Panel uptime', 'since this process started', `<span class="mono dim">${fmtUptime(st.panel.uptime_s)}</span>`),
    { foot: 'Settings are stored under the config dir above; every panel write leaves a *.bak-pre-panel-* backup beside the file it changed.' }));

  // --- wiring
  const portIn = $('#g-port'), bindIn = $('#g-bind'), ttlIn = $('#g-ttl');
  $('#g-save').addEventListener('click', async () => {
    const btn = $('#g-save');
    btn.disabled = true;
    const r = await api('/api/config/panel', {
      method: 'PUT',
      body: {
        PANEL_PORT: portIn.value.trim(),
        PANEL_BIND: bindIn.value,
        PANEL_SESSION_MINUTES: ttlIn.value.trim(),
      },
    });
    btn.disabled = false;
    if (!r.ok) { statusLine(panelCard, (r.body && r.body.error) || `save failed (${r.status})`, false); return; }
    let msg = r.body.changed && r.body.changed.length
      ? `saved: ${r.body.changed.join(', ')}`
      : 'no changes — the file is untouched';
    if (r.body.restart_required) msg += ' — restart the panel for port/bind changes to take effect';
    statusLine(panelCard, msg, true);
    // reflect the new effective values in the header line
    const p = $('.card-head p', panelCard);
    if (p && r.body.listen) p.innerHTML = esc(`the settings server itself — currently listening on ${r.body.listen} (restart for changes to apply)`);
  });
}

// ---------------------------------------------------------------- watcher
async function renderWatcher(v) {
  const [st, wk] = await Promise.all([mustStatus(), api('/api/config/watch')]);
  if (!wk.ok) throw new Error((wk.body && wk.body.error) || 'watch knobs failed');

  v.innerHTML = '';
  v.appendChild(screenHeader('Watcher',
    `${st.watcher.live ? 'live' : 'dry-run'} · ${esc(st.watcher.mode)} mode · ${st.projects.length} project(s) discovered`,
    '<button class="btn btn-secondary btn-sm" id="wa-refresh" type="button">Refresh</button>'));

  // --- registry: registered folders, their live state, the pause valve
  const regRows = st.watcher.scan_dirs.length
    ? st.watcher.scan_dirs.map((d) => {
        const p = st.projects.find((x) => x.project === d || x.project.startsWith(d.replace(/\/$/, '') + '/'));
        const paused = p ? p.paused : false;
        return `<tr>
          <td class="num">${esc(d)}<div class="faint">${p ? esc(p.base) : 'no marker yet'}</div></td>
          <td class="num">${p ? esc(p.prio) : '—'}</td>
          <td>${p ? stateBadge(p.state) : badge('neutral', 'idle')}</td>
          <td>${paused ? badge('info', 'paused') : badge('ok', 'watched')}</td>
          <td>${p ? (paused
                ? `<button class="btn btn-secondary btn-sm" data-resume="${esc(d)}" type="button">Resume</button>`
                : `<button class="btn btn-danger btn-sm" data-pause="${esc(d)}" type="button">Pause</button>`)
              : '<span class="faint">—</span>'}</td>
        </tr>`;
      }).join('')
    : `<tr><td colspan="5" class="empty">Nothing registered — the watcher manages only folders added here.</td></tr>`;
  const regCard = card('Registry', 'the WATCH_SCAN_DIRS folders the watcher manages',
    `<div class="table-wrap"><table class="table">
       <thead><tr><th>Folder</th><th>Prio</th><th>State</th><th>Valve</th><th></th></tr></thead>
       <tbody>${regRows}</tbody>
     </table></div>`,
    { foot: 'Pause writes .agenty-watch-pause in the folder; resume removes it — the same markers `agenty watch --pause/--resume` touch.' });
  v.appendChild(regCard);

  // --- register a new folder
  const regForm = card('Register a folder', 'same effect as running <span class="mono">agenty watch &lt;folder&gt;</span> in a terminal',
    fieldInput('wa-folder', 'folder', '', 'An existing directory the watcher should manage. It is appended to WATCH_SCAN_DIRS.', 'text'),
    { actions: '<button class="btn btn-primary btn-sm" id="wa-register" type="button">Register</button>' });
  v.appendChild(regForm);

  // --- thresholds
  const keys = wk.body.keys || {};
  const kv = (k, dflt) => (keys[k] && keys[k].value !== undefined ? keys[k].value : dflt);
  const thCard = card('Thresholds', 'the timing knobs in watch.conf',
    settingRow('Poll interval', 'seconds between watcher passes', fieldInput('w-poll', 'WATCH_POLL', kv('WATCH_POLL', '20'), '', 'number')) +
    settingRow('Rotate cooldown', 'seconds before a rotated session may be replaced again', fieldInput('w-rot', 'WATCH_ROTATE_COOLDOWN', kv('WATCH_ROTATE_COOLDOWN', '60'), '', 'number')) +
    settingRow('Spawn cooldown', 'seconds between spawns into the same project', fieldInput('w-spawn', 'WATCH_SPAWN_COOLDOWN', kv('WATCH_SPAWN_COOLDOWN', '300'), '', 'number')) +
    settingRow('Stuck threshold', 'minutes without progress before a session counts as stuck', fieldInput('w-stuck', 'WATCH_STUCK_MIN', kv('WATCH_STUCK_MIN', '10'), '', 'number')) +
    settingRow('Stall threshold', 'minutes of engine silence before reclamation', fieldInput('w-stall', 'WATCH_STALL_MIN', kv('WATCH_STALL_MIN', '120'), '', 'number')) +
    settingRow('Max sessions', '"auto" derives the cap from the engine; an integer pins it', fieldInput('w-cap', 'WATCH_MAX_SESSIONS', kv('WATCH_MAX_SESSIONS', 'auto'), '"auto" or an integer', 'text')) +
    settingRow('Preemption', 'WATCH_PREEMPT — let the top-priority project take a free slot first',
      `<div style="text-align:right">${badge(kv('WATCH_PREEMPT', '1') === '1' ? 'ok' : 'neutral', kv('WATCH_PREEMPT', '1') === '1' ? 'on' : 'off')}</div>`),
    { actions: '<button class="btn btn-primary btn-sm" id="wa-save" type="button">Save</button>',
      foot: 'Saves are line-preserving edits of watch.conf — comments and quoting stay as they are; a *.bak-pre-panel-* backup is left beside the file.' });
  v.appendChild(thCard);

  // --- rotation policy (LOCA-158, doop frame 52): the two real policy knobs
  // plus the always-on behaviors stated plainly. They moved here from the
  // retired Agent & Prompts screen — the watcher screen owns how sessions
  // move around.
  const policyCard = card('Rotation policy', 'how the watcher moves sessions around',
    toggleRow('wp-attached', 'Rotate while attached',
      'WATCH_ALLOW_ATTACHED_ROTATION — also rotate a session someone is looking at in tmux (off by default)',
      kv('WATCH_ALLOW_ATTACHED_ROTATION', '0') === '1') +
    toggleRow('wp-dry', 'Headless mode',
      'WATCH_DRY_RUN — compute every decision, act on nothing',
      kv('WATCH_DRY_RUN', '0') === '1') +
    '<div class="setting-row"><div><div class="setting-label">Rotate at task boundaries</div>' +
    '<div class="setting-desc">always on — a session whose task reached Done hands over and is replaced</div></div>' +
    '<div class="setting-control">' + badge('ok', 'always on') + '</div></div>' +
    '<div class="setting-row"><div><div class="setting-label">Recover orphaned panes</div>' +
    '<div class="setting-desc">always on — a live tmux session without a marker is adopted, never duplicated</div></div>' +
    '<div class="setting-control">' + badge('ok', 'always on') + '</div></div>',
    { actions: '<button class="btn btn-primary btn-sm" id="wa-policy-save" type="button">Save</button>',
      foot: 'These write straight to watch.conf — the running watcher picks them up on its next pass.' });
  v.appendChild(policyCard);

  // --- pause valve summary + last pass
  const paused = st.projects.filter((p) => p.paused);
  v.appendChild(card('Pause valve', 'folders the watcher will not rotate',
    paused.length
      ? paused.map((p) => `<div class="setting-row"><div><div class="setting-label">${esc(p.base)}</div>` +
          `<div class="setting-desc mono dim">${esc(p.project)}</div></div>` +
          `<div class="setting-control"><div class="faint">${esc(fmtAgo(p.paused_since))}</div>` +
          `<button class="btn btn-secondary btn-sm" data-resume="${esc(p.project)}" type="button">Resume</button></div></div>`).join('')
      : '<p class="empty">Nothing paused — the watcher rotates freely.</p>',
    { tight: true }));
  v.appendChild(logTailCard(st));

  // --- wiring
  $('#wa-refresh').addEventListener('click', () => go('watcher'));

  const folderOp = async (op, folder) => {
    const r = await api(`/api/watcher/${op}`, { method: 'POST', body: { folder } });
    return r;
  };
  v.querySelectorAll('[data-pause]').forEach((btn) => btn.addEventListener('click', async () => {
    btn.disabled = true;
    await folderOp('pause', btn.dataset.pause);
    go('watcher');
  }));
  v.querySelectorAll('[data-resume]').forEach((btn) => btn.addEventListener('click', async () => {
    btn.disabled = true;
    await folderOp('resume', btn.dataset.resume);
    go('watcher');
  }));

  $('#wa-register').addEventListener('click', async () => {
    const btn = $('#wa-register');
    const folder = $('#wa-folder').value.trim();
    if (!folder) { statusLine(regForm, 'a folder path is required', false); return; }
    btn.disabled = true;
    const r = await folderOp('register', folder);
    btn.disabled = false;
    if (!r.ok) { statusLine(regForm, r.body.error || `register failed (${r.status})`, false); return; }
    if (r.body.already) { statusLine(regForm, 'already watched — the conf is untouched', true); return; }
    $('#wa-folder').value = '';
    go('watcher');
  });

  $('#wa-save').addEventListener('click', async () => {
    const btn = $('#wa-save');
    btn.disabled = true;
    const r = await api('/api/config/watch', {
      method: 'PUT',
      body: {
        WATCH_POLL: $('#w-poll').value.trim(),
        WATCH_ROTATE_COOLDOWN: $('#w-rot').value.trim(),
        WATCH_SPAWN_COOLDOWN: $('#w-spawn').value.trim(),
        WATCH_STUCK_MIN: $('#w-stuck').value.trim(),
        WATCH_STALL_MIN: $('#w-stall').value.trim(),
        WATCH_MAX_SESSIONS: $('#w-cap').value.trim(),
      },
    });
    btn.disabled = false;
    statusLine(thCard, r.ok
      ? (r.body.changed && r.body.changed.length ? `saved: ${r.body.changed.join(', ')}` : 'no changes — the file is untouched')
      : (r.body.error || `save failed (${r.status})`), r.ok);
  });

  $('#wa-policy-save').addEventListener('click', async () => {
    const btn = $('#wa-policy-save');
    btn.disabled = true;
    const r = await api('/api/config/watch', {
      method: 'PUT',
      body: {
        WATCH_ALLOW_ATTACHED_ROTATION: $('#wp-attached').checked ? '1' : '0',
        WATCH_DRY_RUN: $('#wp-dry').checked ? '1' : '0',
      },
    });
    btn.disabled = false;
    statusLine(policyCard, r.ok
      ? (r.body.changed && r.body.changed.length ? `saved: ${r.body.changed.join(', ')}` : 'no changes')
      : (r.body.error || `save failed (${r.status})`), r.ok);
  });
}

// -------------------------------------------------------------------- mcp
async function renderMcp(v) {
  const r = await api('/api/config/mcp');
  if (!r.ok) throw new Error((r.body && r.body.error) || 'mcp failed');
  const servers = r.body.servers || {};
  const names = Object.keys(servers).sort();

  v.innerHTML = '';
  v.appendChild(screenHeader('MCP Servers',
    'the mcp-keep.json allowlist — which MCP servers sessions may reach', ''));

  const maskedFor = (name) => (r.body.masked_paths || []).filter((p) => p.startsWith(name + '.')).length;
  const typeOf = (srv) => (srv.url || srv.type === 'http' ? 'http' : 'stdio');
  const targetOf = (srv) => {
    if (srv.url) return srv.url;
    if (srv.command) return [srv.command].concat(srv.args || []).join(' ');
    return '—';
  };

  const rows = names.length
    ? names.map((name) => {
        const srv = servers[name] || {};
        const mc = maskedFor(name);
        return `<tr data-mcp-row="${esc(name)}">
          <td class="num">${esc(name)}</td>
          <td>${badge(srv.type === 'http' || srv.url ? 'info' : 'neutral', typeOf(srv))}</td>
          <td class="num dim" style="max-width:340px;word-break:break-all">${esc(targetOf(srv))}</td>
          <td>${mc ? badge('info', mc + ' masked') : '<span class="faint">—</span>'}</td>
          <td><button class="btn btn-ghost btn-sm" data-mcp-edit="${esc(name)}" type="button">Edit</button>
              <button class="btn btn-ghost btn-sm" data-mcp-remove="${esc(name)}" type="button" style="color:var(--color-danger)">Remove</button></td>
        </tr>`;
      }).join('')
    : `<tr><td colspan="5" class="empty">No servers in the allowlist — sessions start without MCP access.</td></tr>`;

  const listCard = card('Allowlist', 'every server a session may be handed',
    `<div class="table-wrap"><table class="table">
       <thead><tr><th>Name</th><th>Type</th><th>Target</th><th>Secrets</th><th></th></tr></thead>
       <tbody>${rows}</tbody>
     </table></div>
     <div id="mcp-editor-slot"></div>`,
    { actions: '<button class="btn btn-primary btn-sm" id="mcp-add" type="button">Add server</button>',
      foot: 'Secrets are masked everywhere. Sending ******** back keeps the stored value; a new value rotates it and is never echoed. The watcher spawns these servers inside sessions — the panel stores the allowlist, it does not health-check it.' });
  v.appendChild(listCard);

  // --- the editor (one server at a time; full-document PUT on save)
  const slot = $('#mcp-editor-slot');
  const closeEditor = () => { slot.innerHTML = ''; };

  const openEditor = (name) => {
    const isNew = !name;
    const srv = isNew ? {} : (servers[name] || {});
    const envPairs = (obj) => Object.keys(obj || {}).sort().map((k) => `${k}=${obj[k]}`).join('\n');
    slot.innerHTML = '';
    const ed = h(`<div class="mcp-editor">
      <div class="field-label" style="margin-bottom:8px">${isNew ? 'new server' : `editing ${esc(name)}`}</div>
      ${isNew ? fieldInput('mcp-name', 'name', '', 'the key this server is stored under', 'text') : ''}
      <label class="field"><span class="field-label">type</span>
        <select class="input" id="mcp-type">
          <option value="stdio"${typeOf(srv) === 'stdio' ? ' selected' : ''}>stdio — a command</option>
          <option value="http"${typeOf(srv) === 'http' ? ' selected' : ''}>http — a url</option>
        </select>
      </label>
      <div id="mcp-cmd-wrap">${fieldInput('mcp-command', 'command', srv.command || '', 'executable the session runs', 'text')}</div>
      <div id="mcp-args-wrap">${fieldInput('mcp-args', 'args', (srv.args || []).join(' '), 'space-separated arguments', 'text')}</div>
      <div id="mcp-url-wrap" hidden>${fieldInput('mcp-url', 'url', srv.url || '', 'endpoint the session connects to', 'text')}</div>
      <label class="field"><span class="field-label">env (KEY=VALUE per line)</span>
        <textarea class="textarea" id="mcp-env" spellcheck="false" style="min-height:90px">${esc(envPairs(srv.env))}</textarea>
        <span class="field-hint">a value of ******** keeps the stored secret; replace it to rotate.</span>
      </label>
      <div id="mcp-headers-wrap" hidden>
        <label class="field"><span class="field-label">headers (KEY=VALUE per line)</span>
          <textarea class="textarea" id="mcp-headers" spellcheck="false" style="min-height:70px">${esc(envPairs(srv.headers))}</textarea>
          <span class="field-hint">http servers only — same sentinel rules as env.</span>
        </label>
      </div>
      <div class="mcp-editor-actions">
        <button class="btn btn-primary btn-sm" id="mcp-save" type="button">${isNew ? 'Add server' : 'Save'}</button>
        <button class="btn btn-ghost btn-sm" id="mcp-cancel" type="button">Cancel</button>
      </div>
    </div>`);
    slot.appendChild(ed);
    const typeSel = $('#mcp-type');
    const syncType = () => {
      const http = typeSel.value === 'http';
      $('#mcp-cmd-wrap').hidden = http;
      $('#mcp-args-wrap').hidden = http;
      $('#mcp-url-wrap').hidden = !http;
      $('#mcp-headers-wrap').hidden = !http;
    };
    typeSel.addEventListener('change', syncType);
    syncType();
    $('#mcp-cancel').addEventListener('click', closeEditor);
    $('#mcp-save').addEventListener('click', async () => {
      const target = isNew ? ($('#mcp-name').value.trim() || '').replace(/\s+/g, '') : name;
      if (!target) { statusLine(listCard, 'a server name is required', false); return; }
      if (!isNew && target !== name && servers[target]) {
        statusLine(listCard, `"${target}" already exists — cancel and edit it instead`, false); return;
      }
      // KEY=VALUE-per-line parser; a bad line names its shape, never the
      // whole pasted blob (the value could be a secret the operator
      // mis-pasted — same principle the server's error bodies follow).
      const parsePairs = (elId) => {
        const out = {};
        for (const line of $(elId).value.split('\n')) {
          const t = line.trim();
          if (!t || t.startsWith('#')) continue;
          const eq = t.indexOf('=');
          if (eq <= 0) return { err: `${elId === '#mcp-env' ? 'env' : 'headers'} line is not KEY=VALUE (line ${Object.keys(out).length + 1})` };
          out[t.slice(0, eq).trim()] = t.slice(eq + 1);
        }
        return { out };
      };
      const envR = parsePairs('#mcp-env');
      if (envR.err) { statusLine(listCard, envR.err, false); return; }
      const entry = {};
      if ($('#mcp-type').value === 'http') {
        entry.type = 'http';
        entry.url = $('#mcp-url').value.trim();
        if (!entry.url) { statusLine(listCard, 'a url is required for http servers', false); return; }
        const hdrR = parsePairs('#mcp-headers');
        if (hdrR.err) { statusLine(listCard, hdrR.err, false); return; }
        if (Object.keys(hdrR.out).length) entry.headers = hdrR.out;
      } else {
        entry.command = $('#mcp-command').value.trim();
        if (!entry.command) { statusLine(listCard, 'a command is required for stdio servers', false); return; }
        const args = $('#mcp-args').value.trim();
        if (args) entry.args = args.split(/\s+/);
      }
      if (Object.keys(envR.out).length) entry.env = envR.out;
      // full-document semantics: the submission IS the new allowlist —
      // edit the in-memory copy, send every server, drop the removed one.
      const next = {};
      for (const n of names) if (n !== target || isNew) next[n] = servers[n];
      next[target] = entry;
      const saveBtn = $('#mcp-save');
      saveBtn.disabled = true;
      const put = await api('/api/config/mcp', { method: 'PUT', body: { servers: next } });
      saveBtn.disabled = false;
      if (!put.ok) { statusLine(listCard, put.body.error || `save failed (${put.status})`, false); return; }
      closeEditor();
      go('mcp'); // re-render from the server's masked answer — never from local state
    });
  };

  v.querySelectorAll('[data-mcp-edit]').forEach((btn) =>
    btn.addEventListener('click', () => openEditor(btn.dataset.mcpEdit)));
  v.querySelectorAll('[data-mcp-remove]').forEach((btn) =>
    btn.addEventListener('click', async () => {
      const name = btn.dataset.mcpRemove;
      if (!confirm(`Remove "${name}" from the allowlist? Sessions will no longer be handed this server.`)) return;
      btn.disabled = true;
      const next = {};
      for (const n of names) if (n !== name) next[n] = servers[n];
      const put = await api('/api/config/mcp', { method: 'PUT', body: { servers: next } });
      if (!put.ok) {
        btn.disabled = false;
        statusLine(listCard, put.body.error || `remove failed (${put.status})`, false);
        return;
      }
      go('mcp');
    }));
  $('#mcp-add').addEventListener('click', () => openEditor(''));
}

// ------------------------------------------------------------------- tools
// LOCA-43 — tool categories + the browsing catalog. Every control
// round-trips: adding a tool PUTs the category's new ordered list and the
// screen re-renders from the server's answer. The catalog's Add buttons are
// gated on the adapters' known ids — catalog data is browsing only and never
// implies an id is configurable (the panel honors the same contract the CLI
// enforces: `tools set` validates against the adapters registry alone).
async function renderTools(v) {
  const [t, c] = await Promise.all([api('/api/tools'), api('/api/tools/catalog')]);
  if (!t.ok) throw new Error((t.body && t.body.error) || 'tools failed');
  if (!c.ok) throw new Error((c.body && c.body.error) || 'catalog failed');
  // Required category first (the design's order), then alphabetical.
  const cats = (t.body.categories || []).slice()
    .sort((a, b) => ((b.required ? 1 : 0) - (a.required ? 1 : 0)) || a.name.localeCompare(b.name));
  const known = t.body.known_ids || [];
  const knownSet = new Set(known);

  v.innerHTML = '';
  v.appendChild(screenHeader('Tools',
    'Categories name the capabilities the framework needs; each category holds an ordered tool list — the first available tool is what new sessions get. Swaps apply to the next spawn, no restart.'));

  const chipState = (status) => (status === 'ok' ? 'ok' : status === 'missing' ? 'missing' : 'unknown');
  const ARROW = '<svg class="chip-arrow" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 3.5L10.5 8 6 12.5"></path></svg>';
  const fmtStars = (n) => (n >= 1000 ? (Math.round(n / 100) / 10).toFixed(1).replace(/\.0$/, '') + 'k' : String(n));

  let topNote = '';
  if (t.body.refusal) topNote = `<p class="err-text">${esc(t.body.refusal)}</p>`;
  else if (t.body.unreadable) topNote = '<p class="err-text">tools.json is unreadable — fix or remove it before saving from the panel.</p>';
  else if (!t.body.active) topNote = '<p class="note">No tools.json yet — the feature is inactive; saving any change seeds the shipped defaults.</p>';
  else if (t.body.not_configured) topNote = '<p class="note">tools.json exists but carries no categories — saving seeds the shipped defaults.</p>';

  const noteFor = (cat) => {
    if (cat.tools.length === 1) return 'single tool — no fallback configured';
    if (cat.resolved) return `fallback when ${cat.resolved} is unavailable`;
    return 'no available tool yet';
  };

  const catBlock = (cat) => {
    let row;
    if (!cat.tools.length) {
      row = `<span class="empty-note">${cat.required
        ? 'Required category is empty — new sessions are refused until a tool resolves.'
        : 'No tool configured — optional categories may stay empty; their prompt block is omitted.'}</span>`;
    } else {
      const parts = [];
      cat.tools.forEach((tool, i) => {
        if (i) parts.push(ARROW);
        parts.push(`<span class="tool-chip" data-state="${chipState(cat.statuses[i])}"><span class="chip-dot"></span>${esc(tool)}</span>`);
      });
      parts.push(`<span class="note">${esc(noteFor(cat))}</span>`);
      row = parts.join('');
    }
    return `<div class="cat-block" data-cat="${esc(cat.name)}">
      <div class="cat-block-head">
        <span class="cat-name">${esc(cat.name)}</span>
        ${badge(cat.required ? 'info' : 'neutral', cat.required ? 'required' : 'optional')}
        <span class="grow"></span>
        <button class="btn btn-ghost btn-sm" data-add-tool="${esc(cat.name)}" type="button">Add tool</button>
      </div>
      <div class="chip-row">${row}</div>
      <div class="add-slot"></div>
    </div>`;
  };

  const catCard = card('Tool categories', '~/.config/agenty/tools.json — order is priority; resolved at every spawn',
    topNote + cats.map(catBlock).join(''),
    { actions: badge('neutral', `${cats.length} categories`) });
  v.appendChild(catCard);

  // --- catalog: one row per entry, grouped by the catalog's categories
  const rows = [];
  for (const cat of c.body.categories || []) {
    for (const e of cat.entries || []) {
      const canAdd = knownSet.has(e.id);
      rows.push(`<div class="cat-row">
        <span class="cat-name" title="${esc(e.summary || e.id)}">${esc(e.id)}</span>
        <span class="cat-repo" title="${esc(e.repo)}">${esc(e.repo)}</span>
        <span class="cat-cat">${esc(cat.name)}</span>
        <span class="cat-stars">${esc(fmtStars(e.stars))} ★</span>
        <span class="cat-license">${esc(e.license || 'unknown')}</span>
        <span class="cat-verified">${e.verified ? 'verified ' + esc(e.verified) : '—'}</span>
        ${canAdd
          ? `<button class="btn btn-ghost btn-sm" data-cat-add="${esc(e.id)}" data-cat-add-to="${esc(cat.name)}" type="button">Add</button>`
          : '<button class="btn btn-ghost btn-sm" disabled type="button" title="browsing only — no registered adapter for this entry">Add</button>'}
      </div>`);
    }
  }
  const gen = (c.body.overlay_present && c.body.overlay_generated) || c.body.committed_generated || '';
  const catalogCard = card('Catalog — open-source tools',
    'Curated entries committed with the framework; refresh your local copy when it is old',
    (rows.length
      ? rows.join('')
      : '<p class="empty">No catalog found — run Refresh catalog to collect a local one.</p>') +
    (rows.length
      ? `<p class="cat-foot">collected ${esc(gen || 'unknown date')} · github search ranked by stars · entries carry the date a human last verified them · <code>agenty tools refresh</code> re-collects locally${c.body.overlay_present ? ' · local overlay in use' : ''}</p>`
      : ''),
    { actions: '<button class="btn btn-ghost btn-sm" id="tools-refresh" type="button">Refresh catalog</button>' });
  v.appendChild(catalogCard);

  // --- the two explainer cards (design: grid-2 of info cards)
  const grid = h('<div class="grid-2"></div>');
  grid.appendChild(card('How fallback works', 'First available tool in priority order wins',
    '<p>At spawn the framework walks each category\'s list top to bottom and names the first tool whose MCP server is configured in ~/.claude.json. Reorder with <code>agenty tools set design doop,figma-context-mcp</code> — the next session gets the new primary, mid-flight sessions keep theirs.</p>',
    { cls: 'info-card' }));
  grid.appendChild(card('Required vs optional', 'project-management must resolve',
    '<p>Without a resolvable board tool the watcher refuses to spawn new sessions and the panel says why. design and browser may stay empty — their prompt block is simply left out of new sessions.</p>',
    { cls: 'info-card' }));
  v.appendChild(grid);

  // --- wiring: adding a tool to a category
  const catOf = (name) => cats.find((x) => x.name === name);
  const putAdd = async (catName, tools, btn) => {
    btn.disabled = true;
    const r = await api('/api/tools', { method: 'PUT', body: { category: catName, tools } });
    if (!r.ok) {
      btn.disabled = false;
      return r;
    }
    go('tools'); // re-render from the server's answer — never from local state
    return r;
  };

  v.querySelectorAll('[data-add-tool]').forEach((btn) => btn.addEventListener('click', () => {
    const catName = btn.dataset.addTool;
    const cat = catOf(catName);
    const slot = $('.add-slot', btn.closest('.cat-block'));
    if (!cat || !slot) return;
    if (slot.childElementCount) { slot.innerHTML = ''; return; } // toggle closed
    const options = known.filter((id) => !cat.tools.includes(id));
    slot.innerHTML = options.length
      ? `<div class="add-picker">
           <select class="input" id="add-sel">
             ${options.map((id) => `<option value="${esc(id)}">${esc(id)}</option>`).join('')}
           </select>
           <button class="btn btn-primary btn-sm" id="add-go" type="button">Add to ${esc(catName)}</button>
           <button class="btn btn-ghost btn-sm" id="add-no" type="button">Cancel</button>
         </div>`
      : '<p class="note">Every known tool is already in this category.</p>';
    const cancel = $('#add-no', slot);
    if (cancel) cancel.addEventListener('click', () => { slot.innerHTML = ''; });
    const addBtn = $('#add-go', slot);
    if (addBtn) addBtn.addEventListener('click', async () => {
      const r = await putAdd(catName, cat.tools.concat([$('#add-sel', slot).value]), addBtn);
      if (!r.ok) statusLine(catCard, (r.body && r.body.error) || `save failed (${r.status})`, false);
    });
  }));

  // --- wiring: a catalog entry the adapters registry knows
  v.querySelectorAll('[data-cat-add]').forEach((btn) => btn.addEventListener('click', async () => {
    const id = btn.dataset.catAdd;
    const catName = btn.dataset.catAddTo;
    const cat = catOf(catName);
    if (!cat) {
      statusLine(catalogCard, `category "${catName}" is not in tools.json — configure it with the CLI first`, false);
      return;
    }
    if (cat.tools.includes(id)) {
      statusLine(catalogCard, `"${id}" is already in ${catName}`, false);
      return;
    }
    const r = await putAdd(catName, cat.tools.concat([id]), btn);
    if (!r.ok) statusLine(catalogCard, (r.body && r.body.error) || `save failed (${r.status})`, false);
  }));

  // --- wiring: refresh the local catalog copy (collector runs server-side)
  $('#tools-refresh').addEventListener('click', async () => {
    const btn = $('#tools-refresh');
    btn.disabled = true;
    btn.textContent = 'Collecting…';
    const r = await api('/api/tools/refresh', { method: 'POST', body: {} });
    if (!r.ok) {
      btn.disabled = false;
      btn.textContent = 'Refresh catalog';
      statusLine(catalogCard, (r.body && r.body.error) || `refresh failed (${r.status})`, false);
      return;
    }
    go('tools'); // the new overlay shows up in the re-rendered catalog
  });
}

// ------------------------------------------------------------ setup wizard
// LOCA-51: the browser face of the setup engine. Everything on this screen
// is engine state serialized by /api/setup — the rail is the catalog with
// outcomes, the card is the viewed step's input schema, and the buttons post
// to the same apply layer the CLI runners use. The screen never decides what
// is valid: a refusal comes back as the engine's own message, and nothing is
// written when a refusal comes back.
async function renderSetup(v) {
  const first = await api('/api/setup');
  if (!first.ok || !first.body || !first.body.ok) {
    throw new Error((first.body && first.body.error) || `setup state failed (${first.status})`);
  }
  let doc = first.body;
  const steps = doc.steps || [];
  const byName = {};
  for (const s of steps) byName[s.name] = s;
  let view = doc.view || doc.current || (steps[0] && steps[0].name) || '';

  v.innerHTML = '';
  const root = h(`<div class="wiz">
    <header class="screen-head">
      <div>
        <div class="screen-over" id="wiz-over"></div>
        <h1 class="screen-title">Get the framework running</h1>
        <p class="screen-sub">Eight guided steps from a fresh install to a working system — engine, agent, board, design tool, watcher and panel. Every value is validated before it is written; <code>agenty setup</code> re-runs any time to reconfigure.</p>
      </div>
    </header>
    <div class="wiz-body">
      <nav class="wiz-rail" aria-label="wizard steps" id="wiz-rail"></nav>
      <div class="wiz-main">
        <div id="wiz-slot"></div>
        <div class="wiz-foot">
          <button class="btn btn-secondary" id="wiz-back" type="button">Back</button>
          <span class="faint wiz-note">saved · resumable</span>
          <button class="btn btn-ghost" id="wiz-skip" type="button">Skip step</button>
          <button class="btn btn-primary" id="wiz-next" type="button">Continue</button>
        </div>
        <p class="err-text" id="wiz-err" hidden></p>
      </div>
    </div>
  </div>`);
  v.appendChild(root);
  const railEl = $('#wiz-rail', root);
  const slot = $('#wiz-slot', root);
  const overEl = $('#wiz-over', root);
  const errEl = $('#wiz-err', root);
  const backBtn = $('#wiz-back', root);
  const skipBtn = $('#wiz-skip', root);
  const nextBtn = $('#wiz-next', root);
  let finished = false;

  const showError = (msg) => { errEl.textContent = msg; errEl.hidden = false; };

  function railHtml() {
    let html = '<div class="wiz-rail-label">Steps</div>';
    for (const s of steps) {
      let cls = 'wiz-step', dot = String(s.num);
      if (s.name === view) cls += ' wiz-step-active';
      else if (s.status === 'done') { cls += ' wiz-step-done'; dot = '✓'; }
      else if (s.status === 'skipped') { cls += ' wiz-step-done wiz-step-skipped'; dot = '–'; }
      html += `<button class="${cls}" type="button" data-wstep="${esc(s.name)}">` +
        `<span class="wiz-dot">${dot}</span>` +
        `<span class="wiz-step-label">${esc(s.rail || s.title)}</span></button>`;
    }
    return html;
  }

  function fieldHtml(f) {
    const id = 'wiz-f-' + f.key;
    const hint = f.hint ? esc(f.hint) : '';
    if (f.type === 'select') {
      const opts = (f.options || []).map((o) =>
        `<option value="${esc(o)}"${o === f.value ? ' selected' : ''}>${esc(o)}</option>`).join('');
      return `<label class="field" for="${esc(id)}">
        <span class="field-label">${esc(f.label)}</span>
        <select class="input" id="${esc(id)}">${opts}</select>
        ${hint ? `<span class="field-hint">${hint}</span>` : ''}
      </label>`;
    }
    if (f.type === 'mapping') {
      return `<label class="field" for="${esc(id)}">
        <span class="field-label">${esc(f.label)}</span>
        <textarea class="textarea" id="${esc(id)}" rows="3" spellcheck="false"
                  placeholder='{"~/work/repo": "paca-project-id"}'>${esc(f.value || '')}</textarea>
        ${hint ? `<span class="field-hint">${hint}</span>` : ''}
      </label>`;
    }
    if (f.type === 'agents') {
      // LOCA-69: one radio per registry agent, availability and pin marked
      // (doop frame 17). The hidden input carries the pick so collect() —
      // which reads wiz-f-<key>.value — stays generic; wireAgentPick keeps
      // it in sync with the radios.
      const rows = (f.choices || []).map((a) => {
        const dis = a.available ? '' : ' disabled';
        const chk = (a.id === f.value && a.available) ? ' checked' : '';
        const state = a.available ? badge('ok', 'ok') : badge('danger', 'missing');
        const why = a.available ? '' : ` <span class="field-hint">${esc(a.why)}</span>`;
        return `<label class="agent-pick-row"><input type="radio" name="wiz-f-agent-radio" value="${esc(a.id)}"${chk}${dis}>
          <span class="mono">${esc(a.id)}</span> · ${esc(a.name)} ${state}${a.selected ? ' ' + badge('neutral', 'selected') : ''}${why}</label>`;
      }).join('');
      return `<div class="field">
        <span class="field-label">${esc(f.label)}</span>
        <div class="agent-pick" id="wiz-agent-pick">${rows || '<p class="empty">No agents in the registry.</p>'}</div>
        <input type="hidden" id="${esc(id)}" value="${esc(f.value || '')}">
        ${hint ? `<span class="field-hint">${hint}</span>` : ''}
      </div>`;
    }
    if (f.type === 'endpoints') {
      // LOCA-76: one radio per registry endpoint with its live reach state
      // (doop frame 21). The states are honest: "unprobed" is the dial-only
      // flavor's fact, never dressed up as ok. The hidden input carries the
      // pick so collect() stays generic; wireEndpointPick keeps it in sync.
      const rows = (f.endpoint_rows || []).map((r) => {
        const chk = (r.id === f.value) ? ' checked' : '';
        let reach;
        if (r.reach === 'ok') reach = badge('ok', 'ok');
        else if (r.reach === 'unreachable' || r.reach === 'missing') reach = badge('danger', r.reach);
        else reach = badge('neutral', 'unprobed');
        const marks = [r.selected ? badge('neutral', 'selected') : '',
          (r.id === f.value && f.value) ? badge('info', 'default') : ''].filter(Boolean).join(' ');
        return `<label class="agent-pick-row"><input type="radio" name="wiz-f-endpoint-radio" value="${esc(r.id)}"${chk}>
          <span class="mono">${esc(r.id)}</span> · ${esc(r.name)} ${reach} ${marks}
          <span class="field-hint">${esc(r.note)}</span></label>`;
      }).join('');
      return `<div class="field">
        <span class="field-label">${esc(f.label)}</span>
        <div class="agent-pick" id="wiz-endpoint-pick">${rows || '<p class="empty">No endpoints registered yet — add one below.</p>'}</div>
        <input type="hidden" id="${esc(id)}" value="${esc(f.value || '')}">
        ${hint ? `<span class="field-hint">${hint}</span>` : ''}
      </div>`;
    }
    if (f.type === 'instance') {
      // LOCA-111 (frame 33): the choice renders as the two option cards the
      // terminal wizard shows — title, one-paragraph meaning, default/opt-in
      // tag — not a bare select. The hidden input carries the pick so
      // collect() stays generic; wireInstancePick keeps it in sync.
      const cards = (f.cards || []).map((c) => {
        const chk = c.value === f.value ? ' checked' : '';
        const tag = c.value === f.value ? badge('ok', 'selected') : badge('neutral', c.tag || '');
        return `<label class="inst-card">
          <input type="radio" name="wiz-f-instance-radio" value="${esc(c.value)}"${chk}>
          <span class="inst-card-head"><span class="inst-card-title">${esc(c.title)}</span> ${tag}</span>
          <span class="inst-card-meaning">${esc(c.meaning)}</span>
        </label>`;
      }).join('');
      return `<div class="field">
        <span class="field-label">${esc(f.label)}</span>
        <div class="inst-pick" id="wiz-inst-pick">${cards || '<p class="empty">The instance-source choice is unavailable.</p>'}</div>
        <input type="hidden" id="${esc(id)}" value="${esc(f.value || '')}">
      </div>`;
    }
    return fieldInput(id, f.label, f.value || '', hint, f.type === 'password' ? 'password' : 'text');
  }

  function cardBody(step) {
    const fields = doc.view === step.name ? (doc.fields || []) : [];
    let html = '';
    // LOCA-76: the probe strip belongs to the override world's URL field —
    // the registry world (endpoint catalog) has no URL to probe.
    if (step.name === 'engine' && fields.some((f) => f.key === 'url')) {
      html += '<div class="wiz-probe" id="wiz-probe"><span class="faint">probe the URL for the served models</span></div>';
    }
    for (const f of fields) html += fieldHtml(f);
    if (step.name === 'finish') {
      html += '<p class="empty">No inputs — Continue runs the read-only health checks and prints the summary.</p>';
    } else if (!fields.length && step.name !== 'engine') {
      html += '<p class="empty">No inputs for this step — Continue records it and moves on.</p>';
    }
    return html;
  }

  function renderCard(step) {
    slot.innerHTML = card(step.title,
      `<span class="faint">why:</span> ${esc(step.why || '')}`,
      cardBody(step)).outerHTML;
  }

  async function load(viewName) {
    const q = viewName ? '?step=' + encodeURIComponent(viewName) : '';
    const res = await api('/api/setup' + q);
    if (!res.ok || !res.body || !res.body.ok) {
      showError((res.body && res.body.error) || `setup state failed (${res.status})`);
      return;
    }
    doc = res.body;
    view = doc.view || viewName || '';
    finished = false;
    errEl.hidden = true; errEl.textContent = '';
    const step = byName[view] || steps[0];
    overEl.textContent = doc.complete
      ? 'SETUP WIZARD — COMPLETE'
      : `SETUP WIZARD — STEP ${step.num} OF ${doc.total}`;
    railEl.innerHTML = railHtml();
    railEl.querySelectorAll('[data-wstep]').forEach((b) =>
      b.addEventListener('click', () => load(b.dataset.wstep)));
    if (doc.complete && !viewName) {
      slot.innerHTML = card('Setup complete',
        'every step recorded — re-run <code>agenty setup</code> in a terminal to reconfigure any of it',
        '<p class="empty">The rail still shows each step; clicking one re-runs just that step.</p>').outerHTML;
    } else {
      renderCard(step);
    }
    const idx = steps.findIndex((s) => s.name === view);
    backBtn.disabled = idx <= 0;
    skipBtn.disabled = doc.complete;
    nextBtn.disabled = doc.complete && !viewName;
    if (step.name === 'engine' && !doc.complete) {
      // probeEngine() no-ops without the URL field (the registry world has
      // none); wireEndpointPick is that world's radio sync; wireInstancePick
      // is the LOCA-111 choice's radio sync (frame 33's cards).
      probeEngine();
      wireEndpointPick();
      wireInstancePick();
    }
    if (step.name === 'agent' && !doc.complete) wireAgentPick();
  }

  // wireAgentPick keeps the hidden agent input in sync with the radio group
  // (collect() reads wiz-f-agent.value like any other field).
  function wireAgentPick() {
    const hidden = document.getElementById('wiz-f-agent');
    const pick = document.getElementById('wiz-agent-pick');
    if (!hidden || !pick) return;
    pick.querySelectorAll('input[type="radio"]').forEach((r) =>
      r.addEventListener('change', () => { if (r.checked) hidden.value = r.value; }));
  }

  // wireEndpointPick is the LOCA-76 twin: the hidden endpoint input follows
  // the catalog's radio group (collect() reads wiz-f-endpoint.value).
  function wireEndpointPick() {
    const hidden = document.getElementById('wiz-f-endpoint');
    const pick = document.getElementById('wiz-endpoint-pick');
    if (!hidden || !pick) return;
    pick.querySelectorAll('input[type="radio"]').forEach((r) =>
      r.addEventListener('change', () => { if (r.checked) hidden.value = r.value; }));
  }

  // wireInstancePick is the LOCA-111 twin: the hidden instance input follows
  // the two option cards' radio group (collect() reads wiz-f-instance.value).
  function wireInstancePick() {
    const hidden = document.getElementById('wiz-f-instance');
    const pick = document.getElementById('wiz-inst-pick');
    if (!hidden || !pick) return;
    pick.querySelectorAll('input[type="radio"]').forEach((r) =>
      r.addEventListener('change', () => { if (r.checked) hidden.value = r.value; }));
  }

  async function probeEngine() {
    const urlEl = document.getElementById('wiz-f-url');
    const modelEl = document.getElementById('wiz-f-model');
    const probeEl = document.getElementById('wiz-probe');
    if (!urlEl || !probeEl) return;
    const doProbe = async () => {
      probeEl.innerHTML = '<span class="faint">probing…</span>';
      try {
        const res = await api('/api/setup/probe', { method: 'POST', body: { url: urlEl.value } });
        const b = res.body || {};
        if (res.ok && b.ok) {
          probeEl.innerHTML = badge('ok', `${b.count} models · ${b.ms} ms`);
          if (modelEl) {
            const cur = modelEl.value;
            const ids = b.models || [];
            modelEl.innerHTML = ids.map((m) => `<option value="${esc(m)}">${esc(m)}</option>`).join('');
            if (cur && ids.includes(cur)) modelEl.value = cur;
          }
        } else {
          probeEl.innerHTML = badge('danger', b.error || 'unreachable');
        }
      } catch (e) {
        probeEl.innerHTML = badge('danger', 'probe failed');
      }
    };
    urlEl.addEventListener('change', doProbe);
    if (urlEl.value) doProbe();
  }

  function collect() {
    const answers = {};
    for (const f of (doc.fields || [])) {
      const el = document.getElementById('wiz-f-' + f.key);
      if (el) answers[f.key] = el.value;
    }
    return answers;
  }

  nextBtn.addEventListener('click', async () => {
    nextBtn.disabled = true;
    try {
      const res = await api('/api/setup/answer', {
        method: 'POST', body: { step: view, answers: collect() } });
      if (res.ok && res.body && res.body.ok) {
        if (res.body.summary) {
          slot.innerHTML = card('Setup summary', 'what the wizard recorded, in plain language',
            `<pre class="logtail">${esc(res.body.summary)}</pre>`).outerHTML;
          overEl.textContent = 'SETUP WIZARD — COMPLETE';
          errEl.hidden = true;
          finished = true;
          skipBtn.disabled = true; backBtn.disabled = true; nextBtn.disabled = true;
        } else {
          await load('');
        }
      } else {
        showError((res.body && res.body.error) || `step refused (${res.status})`);
      }
    } catch (e) {
      showError('step refused — ' + (e && e.message ? e.message : e));
    } finally {
      nextBtn.disabled = finished;
    }
  });

  skipBtn.addEventListener('click', async () => {
    skipBtn.disabled = true;
    try {
      const res = await api('/api/setup/skip', { method: 'POST', body: { step: view } });
      if (res.ok && res.body && res.body.ok) await load('');
      else showError((res.body && res.body.error) || `skip failed (${res.status})`);
    } catch (e) {
      showError('skip failed — ' + (e && e.message ? e.message : e));
    } finally {
      skipBtn.disabled = false;
    }
  });

  backBtn.addEventListener('click', () => {
    const idx = steps.findIndex((s) => s.name === view);
    if (idx > 0) load(steps[idx - 1].name);
  });

  await load('');
}

// ------------------------------------------------------ custom watchers
// LOCA-56 (doop frame 13): the browser face over watchers.d. The panel
// holds no state of its own — every row is one definition as /api/watchers
// serializes it, every refusal is the validator's message, and every write
// lands through the same cwValidateVals the CLI and the engine run.
async function renderCustomWatchers(v) {
  const r = await api('/api/watchers');
  if (!r.ok || !r.body.ok) throw new Error((r.body && r.body.error) || `watchers list failed (${r.status})`);
  const data = r.body;
  const list = data.watchers || [];
  const stats = data.stats || {};

  v.innerHTML = '';
  v.appendChild(h(`<header class="screen-head">
    <div>
      <p class="screen-over">Watchers</p>
      <h1 class="screen-title">Custom watchers</h1>
      <p class="screen-sub">declarative definitions in <span class="mono">${esc(data.dir)}</span> — the timer runs whichever are due</p>
    </div>
    <div class="screen-actions">
      <button class="btn btn-secondary btn-sm" id="cw-refresh" type="button">Refresh</button>
    </div>
  </header>`));

  // --- stat row
  const le = stats.last_error || {};
  v.appendChild(h(`<div class="stat-grid">
    ${statCard('ink', 'Defined', stats.defined !== undefined ? stats.defined : 0, 'definitions in watchers.d')}
    ${statCard('ok', 'Enabled', stats.enabled !== undefined ? stats.enabled : 0, 'the timer will fire these')}
    ${statCard('accent', 'Live now', stats.live !== undefined ? stats.live : 0, 'custom sessions running')}
    ${statCard(le.error ? 'danger' : 'ink', 'Last error', le.error ? esc(le.name) : '—',
      le.error ? `${esc(le.error)} · ${esc(le.ago || '')}` : 'nothing recorded yet')}
  </div>`));

  // --- the definitions
  const stateOf = (w) => {
    if (!w.enabled) return ['neutral', 'DISABLED'];
    if (w.invalid || w.error) return ['danger', w.invalid ? 'INVALID' : 'ERROR'];
    if (w.live > 0) return ['accent', 'RUNNING'];
    return ['ok', 'IDLE'];
  };
  const dotOf = (w) => {
    const [tone] = stateOf(w);
    return tone === 'accent' ? 'running' : tone === 'danger' ? 'danger' : tone === 'neutral' ? 'neutral' : 'ok';
  };
  const metaOf = (w) => {
    const bits = [];
    if (w.invalid) bits.push(`<span class="err-text">${esc(w.invalid)}</span>`);
    else if (w.error) bits.push(`<span class="err-text">${esc(w.error)}</span>`);
    if (w.last_run_ago) bits.push(w.last_run ? `last ${esc(w.last_run_ago)}` : 'never run');
    if (w.next) bits.push(`next ${esc(w.next)}`);
    if (w.session) bits.push(`session ${esc(w.session)}`);
    return bits.join(' · ');
  };
  const rows = list.map((w) => {
    const [tone, label] = stateOf(w);
    return `<div class="cw-row">
      <span class="cw-dot cw-dot-${dotOf(w)}"></span>
      <div class="cw-id">
        <div class="cw-name">${esc(w.name)}</div>
        <div class="cw-sched">${esc(w.schedule)}${w.model ? ` · ${esc(w.model)}` : ''}</div>
        ${metaOf(w) ? `<div class="cw-meta">${metaOf(w)}</div>` : ''}
      </div>
      <div class="cw-state">
        ${badge(tone === 'accent' ? 'info' : tone, label)}
        <div class="cw-actions">
          <button class="btn btn-secondary btn-sm" data-cw-run="${esc(w.name)}" type="button">Run</button>
          <button class="btn btn-secondary btn-sm" data-cw-edit="${esc(w.name)}" type="button">Edit</button>
          <button class="btn btn-danger btn-sm" data-cw-del="${esc(w.name)}" type="button">Remove</button>
        </div>
      </div>
    </div>`;
  }).join('');
  const listCard = card('Your watchers', 'run now, edit in place, or remove — the state file survives a removal for audit',
    list.length ? rows : '<p class="empty">No definitions yet — add the first one below, or run <span class="mono">agenty watchers add</span> in a terminal.</p>',
    { actions: '<span class="badge badge-neutral">timer · every minute</span>', tight: true });
  v.appendChild(listCard);

  // --- add a watcher (the fields mirror `agenty watchers add`)
  const addCard = card('Add a watcher', 'saved as a definition + prompt file pair, validated before anything is written',
    `<div class="cw-form-grid">
       ${fieldInput('cw-name', 'name', '', 'slug — a–z, 0–9, dash; reserved names refused')}
       ${fieldInput('cw-schedule', 'schedule', '', '30m · 6h · daily 04:00 · weekly Mon 08:00')}
       ${fieldInput('cw-dir', 'directory', '', 'absolute path — must exist')}
       ${fieldInput('cw-model', 'model', '', 'engine model for the session — empty = wrapper default')}
     </div>
     <label class="field" for="cw-prompt">
       <span class="field-label">prompt</span>
       <textarea class="textarea" id="cw-prompt" spellcheck="false"></textarea>
       <span class="field-hint">saved as watchers.d/&lt;name&gt;.prompt.md — the full session prompt</span>
     </label>
     <div class="cw-foot">
       <button class="btn btn-primary" id="cw-add" type="button">Add watcher</button>
       <span class="cw-clinote">or: agenty watchers add &lt;name&gt; --dir … --schedule … --prompt-file …</span>
     </div>`);
  v.appendChild(addCard);

  // --- wiring
  $('#cw-refresh').addEventListener('click', () => go('custom-watchers'));

  v.querySelectorAll('[data-cw-run]').forEach((btn) => btn.addEventListener('click', async () => {
    btn.disabled = true;
    const rr = await api(`/api/watchers/${encodeURIComponent(btn.dataset.cwRun)}/run`,
      { method: 'POST', body: { dry_run: false } });
    if (rr.ok && rr.body.action === 'spawn') { go('custom-watchers'); return; }
    btn.disabled = false;
    // only an actual spawn is good news: skip and spawn-failed both mean
    // the run did not happen, and the row says why in the validator's words
    statusLine(listCard, (rr.body && (rr.body.message || rr.body.error)) || `run failed (${rr.status})`,
      false);
  }));

  v.querySelectorAll('[data-cw-del]').forEach((btn) => btn.addEventListener('click', async () => {
    const name = btn.dataset.cwDel;
    if (!window.confirm(`Remove ${name}? The conf and prompt are deleted; the state file stays for audit.`)) return;
    btn.disabled = true;
    const rr = await api(`/api/watchers/${encodeURIComponent(name)}`, { method: 'DELETE' });
    if (!rr.ok) { btn.disabled = false; statusLine(listCard, (rr.body && rr.body.error) || `remove failed (${rr.status})`, false); return; }
    go('custom-watchers');
  }));

  // Edit: fetch the definition (with its prompt text) and swap in a form
  v.querySelectorAll('[data-cw-edit]').forEach((btn) => btn.addEventListener('click', async () => {
    const name = btn.dataset.cwEdit;
    const row = btn.closest('.cw-row');
    if (row.querySelector('.cw-form')) { row.querySelector('.cw-form').remove(); btn.textContent = 'Edit'; return; }
    btn.disabled = true;
    const rr = await api(`/api/watchers/${encodeURIComponent(name)}`);
    btn.disabled = false;
    if (!rr.ok) { statusLine(listCard, (rr.body && rr.body.error) || `read failed (${rr.status})`, false); return; }
    const w = rr.body.watcher || {};
    const pr = rr.body.prompt || {};
    const form = h(`<div class="cw-form">
      <div class="cw-form-grid">
        ${fieldInput(`cwe-sched-${name}`, 'schedule', w.schedule || '', '30m · 6h · daily 04:00 · weekly Mon 08:00')}
        ${fieldInput(`cwe-dir-${name}`, 'directory', w.dir || '', 'absolute path — must exist')}
        ${fieldInput(`cwe-model-${name}`, 'model', w.model || '', 'empty = wrapper default')}
        ${fieldInput(`cwe-timeout-${name}`, 'timeout (min)', w.timeout_min || 0, '0 = uncapped', 'number')}
        ${fieldInput(`cwe-maxlive-${name}`, 'max live', w.max_live !== undefined ? w.max_live : 1, 'concurrent sessions', 'number')}
        ${fieldInput(`cwe-retry-${name}`, 'retry (min)', w.retry_min !== undefined ? w.retry_min : 30, 'pace between skipped attempts', 'number')}
      </div>
      <label class="toggle" for="cwe-en-${name}">
        <input type="checkbox" id="cwe-en-${name}"${w.enabled ? ' checked' : ''}>
        <span class="toggle-track"><span class="toggle-thumb"></span></span>
        <span class="toggle-text"><span class="toggle-label">enabled</span>
        <span class="toggle-desc">a disabled definition is listed but never fired</span></span>
      </label>
      <label class="field" for="cwe-prompt-${name}">
        <span class="field-label">prompt${pr.exists ? '' : ' (file missing)'}</span>
        <textarea class="textarea" id="cwe-prompt-${name}" spellcheck="false">${esc(pr.content || '')}</textarea>
      </label>
      <div class="cw-foot">
        <button class="btn btn-primary btn-sm" data-cw-save="${esc(name)}" type="button">Save</button>
        <button class="btn btn-ghost btn-sm" data-cw-cancel type="button">Cancel</button>
      </div>
    </div>`);
    row.appendChild(form);
    btn.textContent = 'Close';
    form.querySelector('[data-cw-cancel]').addEventListener('click', () => { form.remove(); btn.textContent = 'Edit'; });
    form.querySelector('[data-cw-save]').addEventListener('click', async (ev) => {
      const saveBtn = ev.currentTarget;
      saveBtn.disabled = true;
      const body = {
        schedule: form.querySelector(`#cwe-sched-${CSS.escape(name)}`).value.trim(),
        dir: form.querySelector(`#cwe-dir-${CSS.escape(name)}`).value.trim(),
        model: form.querySelector(`#cwe-model-${CSS.escape(name)}`).value.trim(),
        enabled: form.querySelector(`#cwe-en-${CSS.escape(name)}`).checked,
        timeout_min: parseInt(form.querySelector(`#cwe-timeout-${CSS.escape(name)}`).value, 10) || 0,
        max_live: parseInt(form.querySelector(`#cwe-maxlive-${CSS.escape(name)}`).value, 10) || 1,
        retry_min: parseInt(form.querySelector(`#cwe-retry-${CSS.escape(name)}`).value, 10) || 0,
        prompt: form.querySelector(`#cwe-prompt-${CSS.escape(name)}`).value,
      };
      const pr2 = await api(`/api/watchers/${encodeURIComponent(name)}`, { method: 'PUT', body });
      if (!pr2.ok) { saveBtn.disabled = false; statusLine(listCard, (pr2.body && pr2.body.error) || `save failed (${pr2.status})`, false); return; }
      go('custom-watchers');
    });
  }));

  $('#cw-add').addEventListener('click', async () => {
    const btn = $('#cw-add');
    const name = $('#cw-name').value.trim();
    if (!name) { statusLine(addCard, 'a name is required', false); return; }
    btn.disabled = true;
    const body = {
      name,
      schedule: $('#cw-schedule').value.trim(),
      dir: $('#cw-dir').value.trim(),
      prompt: $('#cw-prompt').value,
    };
    const model = $('#cw-model').value.trim();
    if (model) body.model = model;
    const rr = await api('/api/watchers', { method: 'POST', body });
    if (!rr.ok) { btn.disabled = false; statusLine(addCard, (rr.body && rr.body.error) || `add failed (${rr.status})`, false); return; }
    go('custom-watchers');
  });
}

// LOCA-69 — the Agents screen (doop frame 16): the catalog with live
// availability, the current pin and the resolved agent. Every control
// round-trips: Select POSTs the id and the screen re-renders from the
// server's answer — the same write path the CLI uses (`agenty agents
// select <id>`), pin-only, so the candidates order keeps its meaning.
async function renderAgents(v) {
  const t = await api('/api/agents');
  if (!t.ok) throw new Error((t.body && t.body.error) || 'agents failed');
  const b = t.body;
  v.innerHTML = '';
  v.appendChild(screenHeader('Agents',
    'Which CLI the framework drives. Availability is checked live against PATH; pinning writes agents.json and takes effect at the next spawn.'));

  let topNote = '';
  if (b.reason && !b.resolved) topNote = `<p class="err-text">${esc(b.reason)}</p>`;
  else if (!b.configured) topNote = `<p class="note">No agents.json at <code>${esc(b.conf_path)}</code> yet — pinning an agent seeds it (candidates = the whole catalog).</p>`;
  else if (b.resolved) {
    const skip = (b.skipped || []).length ? ` · skipped unknown candidate ids: ${esc(b.skipped.join(', '))}` : '';
    topNote = `<p class="note">Resolved: <strong>${esc(b.resolved)}</strong>${b.reason ? ` — ${esc(b.reason)}` : ''}${skip}.</p>`;
  }

  const rowHtml = (a) => {
    const state = a.available ? badge('ok', 'ok') : badge('danger', 'missing');
    const marks = [a.selected ? badge('neutral', 'selected') : '',
      a.id === b.resolved ? badge('info', 'resolved') : ''].filter(Boolean).join(' ');
    const btn = a.selected
      ? '<button class="btn btn-ghost btn-sm" type="button" disabled>pinned</button>'
      : a.available
        ? `<button class="btn btn-primary btn-sm" data-agent-select="${esc(a.id)}" type="button">Select</button>`
        : '<button class="btn btn-ghost btn-sm" type="button" disabled>unavailable</button>';
    return `<div class="agent-entry">
      <div class="agent-row">
        <span class="agent-id">${esc(a.id)}</span>
        <span class="agent-name">${esc(a.name)}</span>
        <span class="agent-bin">${esc(a.binary)}</span>
        <span class="agent-src">${esc(a.source)}</span>
        <span>${state} ${marks}</span>
        <span class="agent-act">${btn}</span>
      </div>
      ${a.available ? '' : `<div class="agent-why">${esc(a.why)}</div>`}
    </div>`;
  };

  const catalogCard = card('Agent catalog', '~/.config/agenty/agents.json — the pick is pinned; the registry decides availability',
    (topNote + (b.agents || []).map(rowHtml).join('')) || '<p class="empty-note">The registry is empty — no adapters found.</p>',
    { actions: badge('neutral', `${(b.agents || []).length} agents`),
      foot: 'Same write path as the CLI: <code>agenty agents select &lt;id&gt;</code> — only <code>selected</code> changes, the candidates order is preserved.' });
  v.appendChild(catalogCard);

  catalogCard.querySelectorAll('[data-agent-select]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      btn.disabled = true;
      const rr = await api('/api/agents/select', { method: 'POST', body: { id: btn.dataset.agentSelect } });
      if (!rr.ok) { btn.disabled = false; statusLine(catalogCard, (rr.body && rr.body.error) || `select failed (${rr.status})`, false); return; }
      go('agents');
    });
  });

  v.appendChild(card('How resolution works', '',
    `<p><strong>1.</strong> The pinned <code>selected</code> agent wins when its binary is on PATH.<br>
     <strong>2.</strong> Otherwise the first available candidate in the order wins.<br>
     <strong>3.</strong> Nothing available is a refusal that names every candidate — sessions never guess.</p>`,
    { cls: 'info-card' }));
}

// ---------------------------------------------------------------- endpoints
// LOCA-76: the endpoints face (doop frame 20) — the registry catalog with
// live reachability, the pin through the CLI's own write path, and the add
// form. The screen renders from the server's document only: every reach
// state shown here is the resolver's own fact, never a client-side guess.
async function renderEndpoints(v) {
  const t = await api('/api/endpoints');
  if (!t.ok) throw new Error((t.body && t.body.error) || 'endpoints failed');
  const b = t.body;
  // LOCA-111 (design frame 34): the instance source leads the screen — the
  // same question the wizard asks, switched over the API's one write path.
  const harness = b.instance === 'harness';
  v.innerHTML = '';
  v.appendChild(screenHeader('Endpoints',
    'Where the sessions\' model comes from, and which endpoint it is when the source is a registered one. The catalog is every endpoint you have registered; priority order decides the fallback and "selected" pins one. Keys are named as environment variables, never stored.'));

  const banner = card('Instance source',
    'The same question the wizard asks at install — which of the two equivalent settings is on.',
    instanceSwitchHtml(b.instance || 'endpoint') +
    `<p class="note">${harness
      ? "active: <strong>agent subscription</strong> — the agent's own login serves the sessions"
      : 'active: <strong>configured endpoint</strong> — a configured endpoint serves the sessions'}</p>`,
    { foot: 'Switching writes the one mode key in <code>endpoints.json</code> through the same path the wizard and the CLI use — the catalog, its pin and the candidate order are never touched by the switch.' });
  v.appendChild(banner);
  wireInstanceSwitch(banner, (rr) =>
    statusLine(banner, (rr.body && rr.body.error) || `switch failed (${rr.status})`, false));

  const rows = b.endpoints || [];
  const reachCount = rows.filter((r) => r.reach === 'ok').length;
  const activeNote = !b.resolved ? 'nothing resolves — sessions refuse'
    : !b.selected ? 'no pin — first reachable candidate'
      : b.resolved === b.selected ? 'the pinned selection'
        : 'pinned is unusable — fallback won';
  // Under harness the probe stats would be probe facts; the honest trio
  // (frame 34) names the source, the waiting registry and the absent probe.
  v.appendChild(h(`<div class="stat-grid">
    ${harness
      ? statCard('ok', 'Active source', 'subscription', "the agent's own login, model and quota serve the sessions") +
        statCard('ink', 'Registry', `${rows.length} · idle`, 'registered endpoints wait — pin and candidate order untouched') +
        statCard('ink', 'Engine probe', 'none', 'no local engine to probe — nothing faked, nothing gated')
      : statCard(b.resolved ? 'ok' : 'danger', 'Active endpoint', b.resolved || '—', activeNote) +
        statCard(reachCount ? 'ok' : 'danger', 'Reachable', `${reachCount} / ${rows.length}`, 'probed live just now') +
        statCard('ink', 'Flavors', String((b.flavors || []).length), (b.flavors || []).join(' · '))}
  </div>`));

  let topNote = '';
  if (harness) {
    // The harness reason is a chosen state, not a refusal — the catalog card
    // carries the idle note below instead of an error line here.
    topNote = '';
  } else if (b.reason && !b.resolved) topNote = `<p class="err-text">${esc(b.reason)}</p>`;
  else if (!b.configured) topNote = `<p class="note">No endpoints.json at <code>${esc(b.conf_path)}</code> yet — the wizard and <code>agenty endpoints add</code> seed it; an add here is validated live before it saves.</p>`;
  else if (b.resolved) {
    const skip = (b.skipped || []).length ? ` · skipped unknown candidate ids: ${esc(b.skipped.join(', '))}` : '';
    topNote = `<p class="note">Resolved: <strong>${esc(b.resolved)}</strong>${b.reason ? ` — ${esc(b.reason)}` : ''}${skip}.</p>`;
  }

  const chips = (b.candidates || []).map((id) =>
    `<span class="ep-chip${id === b.selected ? ' ep-chip-on' : ''}">${esc(id)}</span>`).join('');

  const rowHtml = (r) => {
    // Under harness no reach badge: the rows are catalog facts, and a probe
    // fact on a waiting registry would be a fabricated one (PLAN §5).
    let reach = '';
    if (!harness) {
      if (r.reach === 'ok') reach = badge('ok', 'ok');
      else if (r.reach === 'unreachable' || r.reach === 'missing') reach = badge('danger', r.reach);
      else reach = badge('neutral', 'unprobed');
    }
    const marks = [r.selected ? badge('neutral', 'selected') : '',
      (!harness && r.id === b.resolved) ? badge('info', 'resolved') : ''].filter(Boolean).join(' ');
    // every row keeps its Select button: the server validates the pin live,
    // and a row that is missing-key or unreachable now may be fine in a
    // minute — a dead button would hide that.
    const btn = r.selected
      ? '<button class="btn btn-ghost btn-sm" type="button" disabled>pinned</button>'
      : `<button class="btn btn-primary btn-sm" data-ep-select="${esc(r.id)}" type="button">Select</button>`;
    const facts = [];
    if (r.api_key_env) facts.push(`key from ${r.api_key_env}`); else facts.push('no key needed');
    if (r.model) facts.push(`model ${r.model}`);
    return `<div class="ep-entry">
      <div class="ep-row">
        <span class="ep-id">${esc(r.id)}</span>
        <span class="ep-name">${esc(r.name)}</span>
        <span class="ep-flavor">${esc(r.flavor)}</span>
        <span class="ep-meta">${esc(r.base_url)}</span>
        <span>${reach} ${marks}</span>
        <span class="ep-act">${btn}</span>
      </div>
      <div class="ep-note">${esc(facts.join(' · '))}</div>
    </div>`;
  };

  // Under harness the catalog waits: dimmed, badged idle, and the note that
  // says it resumes on switch-back (frame 34). Selecting stays allowed — the
  // pin waits for its turn, exactly as the CLI's contract says.
  const catalogDesc = harness
    ? `<code>${esc(b.conf_path)}</code> — idle while the subscription instance is on; the rows wait untouched`
    : `<code>${esc(b.conf_path)}</code> — the pick is pinned; the resolver walks the candidates`;
  const catalogBody = (chips ? `<div class="ep-chips">${chips}</div>` : '') + topNote +
    `<div${harness ? ' class="ep-idle"' : ''}>${rows.map(rowHtml).join('') || '<p class="empty-note">No endpoints registered — add one below.</p>'}</div>` +
    (harness
      ? '<p class="note">The rows stay exactly as you left them and light up again the moment the source switches back to a configured endpoint. Selecting an endpoint here is allowed even in subscription mode — the pin waits for its turn.</p>'
      : '');
  const catalogCard = card('Endpoint catalog', catalogDesc, catalogBody,
    { actions: harness ? badge('info', 'idle — subscription instance on') : badge('neutral', `${rows.length} endpoints`),
      foot: 'Same write path as the CLI: <code>agenty endpoints select &lt;id&gt;</code> — only <code>selected</code> changes, the candidates order is preserved.' });
  v.appendChild(catalogCard);

  catalogCard.querySelectorAll('[data-ep-select]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      btn.disabled = true;
      const rr = await api('/api/endpoints/select', { method: 'POST', body: { id: btn.dataset.epSelect } });
      if (!rr.ok) { btn.disabled = false; statusLine(catalogCard, (rr.body && rr.body.error) || `select failed (${rr.status})`, false); return; }
      go('endpoints');
    });
  });

  // --- the add form: shape-gated server-side, probed live, never a key value
  const addCard = card('Add an endpoint',
    'validated live before it saves — an unreachable add is refused, and the file never carries a key value',
    `<div class="grid-2">
       ${fieldInput('ep-add-id', 'id', '', 'lowercase, no spaces — the registry\'s handle', 'text')}
       ${fieldInput('ep-add-name', 'display name', '', 'blank = the id', 'text')}
     </div>
     ${fieldInput('ep-add-url', 'base URL', '', 'absolute http(s) URL — the endpoint the sessions talk to', 'text')}
     <label class="field" for="ep-add-flavor">
       <span class="field-label">flavor</span>
       <select class="input" id="ep-add-flavor">
         ${(b.flavors || []).map((fl) =>
           `<option value="${esc(fl)}"${fl === 'vllm' ? ' selected' : ''}>${esc(fl)}</option>`).join('')}
       </select>
       <span class="field-hint">the probe profile — vllm and openai probe /v1/models; anthropic dials the host only</span>
     </label>
     <div class="grid-2">
       ${fieldInput('ep-add-keyenv', 'key env var', '', 'the env var holding the key — blank = none; never a credential value', 'text')}
       ${fieldInput('ep-add-model', 'model pin', '', 'blank = the engine default', 'text')}
     </div>`,
    { actions: '<button class="btn btn-primary btn-sm" id="ep-add-btn" type="button">Add endpoint</button>',
      foot: 'Same write path as the CLI: <code>agenty endpoints add</code> — merges the entry and never selects it.' });
  v.appendChild(addCard);

  const addBtn = addCard.querySelector('#ep-add-btn');
  addBtn.addEventListener('click', async () => {
    const val = (id) => { const el = document.getElementById(id); return el ? el.value.trim() : ''; };
    const body = {
      id: val('ep-add-id'), name: val('ep-add-name'), flavor: val('ep-add-flavor'),
      base_url: val('ep-add-url'), key_env: val('ep-add-keyenv'), model: val('ep-add-model'),
    };
    if (!body.id || !body.base_url) { statusLine(addCard, 'id and base URL are required', false); return; }
    addBtn.disabled = true;
    const rr = await api('/api/endpoints/add', { method: 'POST', body });
    if (!rr.ok) { addBtn.disabled = false; statusLine(addCard, (rr.body && rr.body.error) || `add failed (${rr.status})`, false); return; }
    go('endpoints');
  });

  // --- the explainer pair (design: grid-2 of info cards). Under harness the
  // fallback chain is not what runs, so the honest pair (frame 34) takes its
  // place: what the subscription mode changes, and what stays the same.
  const grid = h('<div class="grid-2"></div>');
  if (harness) {
    grid.appendChild(card('What subscription mode changes', 'the honest list — nothing else is claimed',
      '<ul class="honest-list">' +
      '<li>no endpoint URL, key or model pin is injected into the agent at spawn</li>' +
      '<li>no engine probe, no capacity gate — there is no local engine to measure</li>' +
      "<li>model choice, quota and login stay the agent's own; the framework never reads them</li>" +
      '<li>the watcher keeps observing sessions exactly as before — it simply has no engine to watch</li>' +
      '</ul>', { cls: 'info-card' }));
    grid.appendChild(card('What stays the same', 'the equivalence, in one place',
      '<ul class="honest-list">' +
      "<li>one write path, three faces: this screen, the wizard's engine step, <code>agenty endpoints instance</code></li>" +
      '<li>the registry file keeps its shape — one new mode key, everything else untouched</li>' +
      '<li>the <code>AGENTY_VLLM_URL</code> override still wins over both settings, as always</li>' +
      '<li>sessions, steering and observation are identical under either source</li>' +
      '</ul>', { cls: 'info-card' }));
  } else {
    grid.appendChild(card('How fallback works', '',
      '<p><strong>1.</strong> The pinned <code>selected</code> endpoint wins when it is usable.<br>' +
      '<strong>2.</strong> Otherwise the first reachable candidate in the order wins.<br>' +
      '<strong>3.</strong> Nothing reachable is a refusal that names every candidate — sessions never guess.</p>',
      { cls: 'info-card' }));
    grid.appendChild(card('Keys stay in the environment', '',
      '<p>An endpoint never carries a credential: the file names the <em>env var</em> that holds the key, and the resolver reads it from the environment at resolve time. A row whose key env var is unset shows <strong>missing</strong> — that is the fact, not a failure to probe.</p>',
      { cls: 'info-card' }));
  }
  v.appendChild(grid);
  v.appendChild(h(`<p class="note">The mode lives in <code>endpoints.json</code> next to the catalog — one engine-config file, one resolve call, every surface. <code>agenty endpoints instance endpoint</code> does exactly what this screen's switch does.</p>`));
}

// ------------------------------------------------ operational screens (LOCA-90)
// Dashboard / Sessions / Activity (doop frames 24/25/26) — the operational
// face: read-only monitoring from the ui's monitoring API, steering through
// the same write routes whose markers the CLI writes. Nothing is cached
// client-side beyond the selected project in the URL; every value on screen
// is what the server answered this render.
async function mustUi(path) {
  const r = await api(path);
  if (!r.ok || !r.body.ok) throw new Error((r.body && r.body.error) || `request failed (${r.status})`);
  return r.body;
}

// stateBadgeFor reads the paused flag the sessions payload carries: a paused
// folder shows PAUSED whatever its state is — the daemon holds it off.
const stateBadgeFor = (p) => stateBadge(p.paused ? 'PAUSED' : p.state);

const handoffCell = (p) => {
  const hd = p.handoff || {};
  if (!hd.present) return '—';
  return `${esc(hd.hash)} age=${esc(hd.age_min)}m stable=${hd.stable ? 1 : 0}`;
};

// hlAction highlights the decision verbs inside a trace message (the design
// colours rotate/spawn amber); the input is already escaped.
const hlAction = (s) => s.replace(/\b(rotate|spawn|paus\w+|resume|stop)\b/g, '<span class="hl">$1</span>');

// kvMax formats the engine's kv_cache_max_concurrency the way the daemon's
// own log annotation does (decide.go): the metric arrives as a float, the
// slot count an operator reads is the truncated whole.
const kvMax = (v) => {
  const s = v == null ? '' : String(v);
  const i = s.indexOf('.');
  return i >= 0 ? (s.slice(0, i) || '0') : s;
};

// ---------------------------------------------------------------- dashboard
async function renderDashboard(v) {
  const d = await mustUi('/api/ui/sessions');
  const q = await api('/api/ui/queue');
  const lg = await api('/api/ui/log?lines=8');
  const bs = await api('/api/bootstrap/status'); // LOCA-280: the baseline card's source
  const ps = d.projects || [];
  const eng = d.engine || {};
  const wtc = d.watcher || {};
  const live = ps.filter((p) => p.state === 'RUNNING' && !p.paused);
  const qOk = q.ok && !q.body.degraded;
  const b = document.body.dataset;
  // Every screen replaces the loading placeholder with its content in one
  // pass — the fetches above finish first, then the view is cleared and
  // filled (the same shape renderOverview and friends use).
  v.innerHTML = '';
  v.appendChild(screenHeader('Dashboard',
    `${esc(b.hostname || location.hostname)} · watcher ${esc(wtc.mode || '?')} · poll ${esc(wtc.poll)}s · cap ${esc(eng.cap)} · endpoint ${esc(eng.endpoint || '—')}`,
    '<button class="btn btn-ghost btn-sm" id="dash-refresh" type="button">Refresh</button>'));
  v.appendChild(h(`<div class="stat-grid">
    ${statCard(eng.up ? 'ok' : 'danger', 'Engine',
      eng.up ? `up · ${eng.busy == null ? '—' : eng.busy}/${kvMax(eng.kv_max)}` : 'down',
      eng.up ? `${eng.endpoint} · busy ${eng.busy == null ? '—' : eng.busy} of ${kvMax(eng.kv_max)} slots`
              : `${eng.endpoint || 'endpoint'} unreachable`)}
    ${statCard('ink', 'Sessions', `${live.length} / ${eng.cap}`,
      live.length ? live.map((p) => p.base).join(', ') + ' live' : 'no live sessions')}
    ${statCard('accent', 'Watcher', wtc.mode || '?',
      `poll ${wtc.poll}s · idle ${eng.idle_run}/${eng.idle_samples} · top-idle ${eng.top_idle_samples}`)}
    ${statCard(qOk && q.body.total > 0 ? 'accent' : 'ink', 'Board queue',
      qOk ? `${q.body.total} open` : '—',
      qOk ? `${(q.body.sprint || {}).name || 'sprint'} · pulled newest-first, backlog never`
          : 'board degraded — see Activity')}
  </div>`));
  const rows = ps.map((p) => `<tr>
      <td class="num">${esc(p.base)}</td>
      <td class="num">${esc(p.prio)}</td>
      <td>${stateBadgeFor(p)}</td>
      <td class="num">${esc(p.session || '—')}</td>
      <td class="num">${handoffCell(p)}</td>
      <td>${esc(p.next || '—')}</td>
      <td><a href="/ui/sessions?base=${encodeURIComponent(p.base)}">Open</a></td>
    </tr>`).join('');
  v.appendChild(card('Projects',
    "One row per watched folder — the daemon's own decision, read-only, refreshed every pass.",
    `<div class="table-wrap"><table class="table">
      <thead><tr><th>Project</th><th>Prio</th><th>State</th><th>Session</th><th>Handoff</th><th>Next action</th><th></th></tr></thead>
      <tbody>${rows || '<tr><td colspan="7" class="empty">No registered projects.</td></tr>'}</tbody>
    </table></div>`,
    { actions: badge('neutral', `${ps.length} watched`) }));
  // LOCA-280 (doop frame 64): the baseline card — the dashboard's one new
  // face for the autosetup story. Read-only over the bootstrap state store
  // via the panel endpoint; an unreadable store degrades to one honest line
  // and leaves the rest of the dashboard intact.
  const bsOk = bs.ok && bs.body && bs.body.ok;
  if (!bsOk) {
    v.appendChild(card('Project baselines',
      'one row per watched project — verdict, open gaps and the filed setup tasks',
      `<p class="err-text">bootstrap state unreadable — ${esc((bs.body && bs.body.error) || `endpoint failed (${bs.status})`)}</p>`));
  } else {
    const bsRows = bs.body.rows || [];
    const bsSum = bs.body.summary || {};
    const bsVerdictBadge = (verdict) => {
      if (verdict === 'baseline-met') return badge('ok', 'baseline met');
      if (verdict === 'gaps') return badge('info', 'setup open');
      if (verdict === 'gate-less') return badge('info', 'gate-less');
      return badge('neutral', 'unknown');
    };
    const lastPass = bsRows.reduce((m, r) => ((r.analyzed_at || '') > m ? r.analyzed_at : m), '');
    v.appendChild(h(`<p class="audit-meta">last bootstrap pass <b>${esc(fmtStamp(lastPass))}</b> · state <b>${esc(bs.body.state_dir || '—')}</b></p>`));
    v.appendChild(h(`<div class="stat-grid">
      ${statCard('ink', 'PROJECTS', bsSum.projects || 0, 'watched by the framework')}
      ${statCard('ok', 'BASELINE MET', bsSum.baseline_met || 0, 'gate, coverage, lint, e2e wired')}
      ${statCard('accent', 'SETUP OPEN', bsSum.setup_open || 0, 'prerequisites still being filed')}
      ${statCard('danger', 'NEEDS A DECISION', bsSum.needs_decision || 0, 'no gate the project can run')}
    </div>`));
    const bsRowHtml = bsRows.map((r) => {
      const full = String(r.project || '');
      const name = full.split('/').filter(Boolean).pop() || full || '—';
      const stats = [`${r.gaps || 0} gap${r.gaps === 1 ? '' : 's'}`];
      if (r.filed) stats.push(`${r.filed} setup task${r.filed === 1 ? '' : 's'} filed`);
      return `<div class="bs-row">${bsVerdictBadge(r.verdict)}
        <div class="bs-t"><b>${esc(name)}</b><span>${esc((r.stack || 'unknown stack') + (full ? ' · ' + full : ''))}</span></div>
        <span class="bs-r">${esc(stats.join(' · '))}</span>
      </div>`;
    }).join('');
    v.appendChild(card('Project baselines',
      'one row per watched project — verdict, open gaps and the filed setup tasks',
      bsRowHtml || '<p class="empty">No bootstrap state yet — run `agenty bootstrap &lt;dir&gt;` for one project, or `agenty bootstrap scan` for every mapped project.</p>',
      { actions: badge('neutral', `${bsSum.projects || 0} recorded`) }));
  }
  const lines = (lg.ok && lg.body.lines) || [];
  const stateDir = ps.length && ps[0].state_file && ps[0].state_file.path
    ? String(ps[0].state_file.path).split('/').slice(0, -2).join('/') : '—';
  const kv = (label, value) =>
    `<div class="setting-row"><div><div class="setting-label">${esc(label)}</div></div>
     <div class="setting-control"><div class="mb-value kv-right">${esc(value)}</div></div></div>`;
  v.appendChild(h(`<div class="card-grid">
    ${card('Watcher log', `${esc(lg.ok ? lg.body.path : 'watch.log')} — last 8 lines, as the daemon writes them.`,
      lines.length ? `<pre class="logtail">${esc(lines.join('\n'))}</pre>`
                   : '<p class="empty">No log lines yet — the watcher has not written to watch.log.</p>',
      { actions: '<a class="btn btn-ghost btn-sm" href="/ui/activity">Open Activity</a>' }).outerHTML}
    ${card('Machine', 'This box, as the watcher sees it.',
      kv('Hostname', b.hostname || location.hostname) +
      kv('Framework', `${b.fwversion} · ${b.buildrev}`) +
      kv('Config dir', b.confdir) +
      kv('State dir', stateDir), {}).outerHTML}
  </div>`));
  $('#dash-refresh').addEventListener('click', () => go('dashboard'));
}

// ----------------------------------------------------------------- sessions
async function renderSessions(v) {
  const d = await mustUi('/api/ui/sessions');
  const ps = d.projects || [];
  const eng = d.engine || {};
  const wtc = d.watcher || {};
  const want = new URLSearchParams(location.search).get('base');
  const sel = ps.find((p) => p.base === want) || ps[0] || null;
  const live = ps.filter((p) => p.state === 'RUNNING' && !p.paused);
  v.innerHTML = ''; // replace the loading placeholder (see renderDashboard)
  v.appendChild(screenHeader('Sessions',
    `${live.length} live of cap ${eng.cap} · steering writes the same markers the CLI writes — every action lands in watch.log`,
    '<button class="btn btn-primary btn-sm" id="spawn-now" type="button">Spawn a session now</button>'));
  const layout = h('<div class="sess-layout"><div class="sess-list"></div><div class="sess-detail"></div></div>');
  const list = $('.sess-list', layout);
  if (!ps.length) list.appendChild(h('<p class="empty">No registered projects.</p>'));
  for (const p of ps) {
    const sub = p.session
      ? `${p.session}${p.attached ? ' · attached' : ''}`
      : `${p.paused ? 'paused' : 'no session'}${p.handoff && p.handoff.present ? ` · handoff age ${p.handoff.age_min}m` : ''}`;
    const item = h(`<button class="sess-item" type="button" data-base="${esc(p.base)}" aria-current="${p === sel}">
        <span class="si-head"><span class="si-name">${esc(p.base)}</span>${stateBadgeFor(p)}</span>
        <span class="si-sub">${esc(sub)}</span>
      </button>`);
    item.addEventListener('click', () => { location.href = '/ui/sessions?base=' + encodeURIComponent(p.base); });
    list.appendChild(item);
  }
  const detail = $('.sess-detail', layout);
  v.appendChild(layout);
  if (!sel) return;
  // The started stamp is an RFC3339 instant; an operator reads a clock time,
  // not the wire format (a broken stamp still shows itself verbatim).
  let started = 'never started';
  if (sel.started && sel.started.at) {
    const dt = new Date(sel.started.at);
    started = isNaN(dt.getTime()) ? `started ${sel.started.at}` : `started ${dt.toLocaleString()}`;
  }
  const meta = [
    started,
    `${wtc.mode || '—'} mode`,
    `adapter ${(d.adapter || {}).display_name || '—'}`,
    `engine ${eng.endpoint || '—'}`,
  ].join(' · ');
  const head = h(`<div class="detail-head">
    <div>
      <div class="detail-title">${esc(sel.base)} · ${esc(sel.session || '—')}</div>
      <p class="screen-sub">${esc(meta)}</p>
    </div>
    <div class="steer-row">
      <button class="btn btn-secondary btn-sm" data-steer="${sel.paused ? 'resume' : 'pause'}" type="button">${sel.paused ? 'Resume this project' : 'Pause this project'}</button>
      <button class="btn btn-primary btn-sm" data-steer="rotate" type="button">Force rotate</button>
      <button class="btn btn-danger btn-sm" data-steer="stop" type="button">Stop session</button>
    </div>
  </div>`);
  detail.appendChild(head);
  const note = h('<p class="save-note" hidden></p>');
  detail.appendChild(note);
  // Steering: every action posts to the steer route and then reloads the
  // screen so the markers, counters and trace are the server's fresh answer.
  // A refusal (409 gated spawn, 404 unregistered) shows the daemon's own
  // wording — the message an operator needs is the refusal's.
  const steer = async (action) => {
    note.hidden = true;
    const r = await api('/api/ui/steer/' + encodeURIComponent(sel.base), { method: 'POST', body: { action } });
    if (r.ok && r.body.ok) {
      location.href = '/ui/sessions?base=' + encodeURIComponent(sel.base);
      return;
    }
    note.hidden = false;
    note.className = 'save-note err-text';
    note.textContent = (r.body && r.body.error) || `steer failed (${r.status})`;
  };
  head.querySelectorAll('[data-steer]').forEach((btn) => {
    btn.addEventListener('click', () => steer(btn.dataset.steer));
  });
  $('#spawn-now').addEventListener('click', () => steer('spawn'));
  const pn = await api('/api/ui/pane/' + encodeURIComponent(sel.base));
  const paneOn = pn.ok && pn.body.exists;
  // LOCA-132 (doop frames 43-46): the detail's conversation face is three
  // views — the transcript stream (default), the raw pane tail (one toggle
  // away) and the capability-gap fallback (frame 46: banner + pane tail,
  // the toggle unavailable). The transcript card carries the stream and
  // the composer; the pane card carries the tail and hosts the composer in
  // the gap view. Markers and trace follow below, unchanged.
  txReset(sel, (d.adapter || {}).display_name);
  const gapCard = txGapCard();
  const txCardEl = txTranscriptCard();
  const paneCardEl = txPaneCard(pn, paneOn, sel);
  detail.appendChild(gapCard);
  detail.appendChild(txCardEl);
  detail.appendChild(paneCardEl);
  txWire(paneCardEl);
  txStart();
  const mb = (label, value) => `<div><div class="mb-label">${esc(label)}</div><div class="mb-value">${value}</div></div>`;
  const hd = sel.handoff || {};
  const dn = sel.done || {};
  detail.appendChild(card('Markers', 'The files the daemon reads to decide — exactly as the CLI writes them.',
    `<div class="marker-grid">
      ${mb('Handoff marker', hd.present
        ? `${esc(hd.file || 'HANDOFF.md')} · ${esc(hd.hash)} · ${hd.fresh ? 'fresh' : 'not fresh'} + ${hd.stable ? 'stable' : 'not stable'} · age ${esc(hd.age_min)}m`
        : 'absent')}
      ${mb('Done marker', dn.present ? `${esc(dn.file || '.agenty-done')} · ${esc(dn.hash)} · age ${esc(dn.age_min)}m` : 'absent')}
      ${mb('Pause marker', sel.paused ? `.agenty-watch-pause · ${esc(sel.paused_since || '')}` : 'absent')}
      ${mb('Watcher state', `${esc((sel.state_file || {}).path || '—')} · ${(sel.state_file || {}).exists ? 'exists' : 'missing'}`)}
    </div>`, { tight: true }));
  const tr = await mustUi('/api/ui/trace/' + encodeURIComponent(sel.base));
  const entries = tr.entries || [];
  detail.appendChild(card('Decision trace', 'What the watcher decided for this project, and why — newest first.',
    entries.length
      ? entries.map((e) => `<div class="trace-row"><span class="tr-time">${esc(e.time)}</span><span class="tr-msg">${hlAction(esc(e.msg))}</span></div>`).join('')
      : '<p class="empty">No decisions logged for this project yet.</p>'));
  detail.appendChild(h('<p class="field-hint">Steering is deliberate: pause holds a folder until you resume it; force rotate stops the session gracefully (C-c, grace period, then kill) and restarts it on the continue prompt; stop skips the restart.</p>'));
}

// ---------------------------------------------------------------------------
// session transcript (LOCA-132, doop frames 43-46)
// ---------------------------------------------------------------------------
// The Sessions detail's conversation face: the reader's event stream
// (LOCA-130/131) rendered as a chat — operator turns as accent cards,
// assistant text as the stream, tool uses as chips that flip to done when
// their result lands, framework decisions and system notices as slim
// banners — polled on the app's ~2 s rhythm with the cursor echoed back and
// events deduped by stable id (a server restart re-serves the same ids; the
// seen set keeps them out of the stream). Follow/auto-scroll yields the
// moment the operator scrolls up; jump-to-latest resumes. The raw pane tail
// stays one toggle away, and a capability gap (frame 46) is a first-class
// view: banner + pane tail + working composer, the toggle unavailable. The
// composer posts to the message route (LOCA-131) and shows the inbox's
// queued/delivered stamps — the watcher-tick drain (LOCA-133) writes them:
// a queued message is injected at the session's next idle boundary (wrapped
// in the marker protocol the prompts teach the session about) and the stamp
// flips on the queue's next poll. Mid-turn the amber "queued" state is the
// honest mid-turn experience: the message waits for the turn boundary.
const TRANSCRIPT_POLL_MS = 2000;
// The watcher's decision vocabulary for the stream's slim framework banners
// (spawn[…], reclaimed …, recovery …): the trace card below lists every
// decision; the stream shows the decisions an operator watches a run for.
const TX_FRAME_VERB = /^(spawn|rotate|handoff|blocked|pause|resume|stop|reclaim|stall|recover)/i;
const TX_BANNER_CAP = 12; // framework banners on the first fill, newest kept

let txTimer = 0;          // the poll interval (0 = not started)
let txSeen = new Set();    // event ids already in the stream (dedup across polls)
let txSeenFrame = new Set(); // time|msg banners already in the stream
let txChips = new Map();  // toolUseId -> true while its chip counts as running
let txRunning = 0;        // chips still running — the "working" hint's truth
let txFollow = true;      // auto-scroll follows until the operator scrolls up
let txRaw = false;        // the raw-terminal toggle's state
let txGap = '';            // the reader's capability gap, '' = none
let txGapShown = null;    // the gap the view was last built for
let txAlive = false;
let txBase = '';
let txCursor = '';
let txFirst = true;       // first tick: merge both feeds chronologically
let txQueuedN = 0;        // messages in state queued (the hint's count)
let txAgent = 'AGENT';
// element refs (set by the builders, read by the tick)
let txEl = null, txJump = null, txLive = null, txRawBtn = null, txRawBack = null;
let txPane = null, txPaneEmpty = null, txPaneBody = null;
let txComposer = null, txInputEl = null, txSendBtn = null, txQueue = null, txHint = null, txErr = null;
let txGapText = null, txGapCardEl = null, txCardEl = null, txPaneCardEl = null;

const txPad = (n) => String(n).padStart(2, '0');

// txClock renders a wire stamp as the clock an operator reads (HH:MM:SS);
// a stamp that will not parse shows itself verbatim rather than "Invalid".
function txClock(ts) {
  if (!ts) return '';
  const d = new Date(ts);
  if (isNaN(d.getTime())) return String(ts);
  return `${txPad(d.getHours())}:${txPad(d.getMinutes())}:${txPad(d.getSeconds())}`;
}

// txSortKey is the wall-clock both feeds sort by: the trace stamp is
// already local "YYYY-MM-DD HH:MM:SS"; an event's RFC3339 instant becomes
// the same shape in the browser's zone (the watcher and the panel share it).
function txSortKey(ts) {
  if (!ts) return '9999-99-99 99:99:99';
  if (/^\d{4}-\d{2}-\d{2} /.test(ts)) return ts;
  const d = new Date(ts);
  if (isNaN(d.getTime())) return '9999-99-99 99:99:99';
  return `${d.getFullYear()}-${txPad(d.getMonth() + 1)}-${txPad(d.getDate())} ` +
    `${txPad(d.getHours())}:${txPad(d.getMinutes())}:${txPad(d.getSeconds())}`;
}

// txBannerHtml is the slim row framework decisions and system notices share:
// the text between hairlines, the stamp on the left, the source on the right
// (frame 43's "session spawned — continue prompt · watcher").
function txBannerHtml(ts, msg, source) {
  const stamp = /^\d{4}-\d{2}-\d{2} /.test(ts || '') ? String(ts).slice(11) : txClock(ts);
  return `<div class="tx-row tx-banner"><span class="tx-banner-text">${hlAction(esc(msg))}</span>` +
    `<span class="tx-banner-time">${esc(stamp)}</span><span class="tx-banner-src">${esc(source)}</span></div>`;
}

// txRowFor is the event model's dispatch — one face per kind. Tool results
// are not rows: they flip the chip their toolUseId names (a chip's status
// is fixed at emit time; the result is what tells the operator it landed).
function txRowFor(ev) {
  const key = txSortKey(ev.ts);
  if (ev.kind === 'operator') {
    return { kind: 'row', key, html:
      `<div class="tx-row tx-op${ev.sidechain ? ' tx-side' : ''}">
        <div class="tx-head"><span class="tx-label tx-label-op">operator${ev.sidechain ? ' · sidechain' : ''}</span><span class="tx-time">${esc(txClock(ev.ts))}</span></div>
        <div class="tx-text">${esc(ev.text)}</div>
      </div>` };
  }
  if (ev.kind === 'assistant') {
    return { kind: 'row', key, html:
      `<div class="tx-row tx-assist">
        <div class="tx-head"><span class="tx-label">${esc(txAgent)}${ev.sidechain ? ' · sidechain' : ''}</span><span class="tx-time">${esc(txClock(ev.ts))}</span></div>
        <div class="tx-text tx-prose">${esc(ev.text)}</div>
      </div>` };
  }
  if (ev.kind === 'tool_use') {
    const st = ev.status || 'running';
    const tool = ev.toolUseId || ev.id;
    // A chip counts as running only while it is one: a result landing in the
    // same window emits it done, and the result's flip must not retire a
    // count that was never started (the hint's "working" truth).
    if (st !== 'done' && st !== 'failed') { txRunning += 1; txChips.set(tool, true); }
    return { kind: 'row', key, html:
      `<div class="tx-row tx-chip-row"><span class="tx-chip" data-tx-tool="${esc(ev.toolUseId || ev.id)}">
        <span class="tx-dot ${st === 'done' ? 'tx-dot-ok' : st === 'failed' ? 'tx-dot-bad' : 'tx-dot-run'}"></span>
        <span class="tx-chip-name">${esc(ev.tool || 'tool')}</span>
        <span class="tx-chip-sum">${esc(ev.text || '')}</span>
        <span class="tx-chip-state">${esc(st === 'running' ? 'running…' : st)}</span>
      </span></div>` };
  }
  if (ev.kind === 'tool_result') {
    return { kind: 'flip', key, tool: ev.toolUseId, status: ev.status };
  }
  if (ev.kind === 'system') {
    return { kind: 'row', key, html: txBannerHtml(ev.ts, ev.text, 'system') };
  }
  // An unknown kind is a notice like any other — never a dropped event.
  return { kind: 'row', key, html: txBannerHtml(ev.ts, ev.text || ev.kind, 'event') };
}

// txFlipTool lands a tool result: the chip it names stops running. Only a chip
// that counted as running retires a count — one emitted already done (its
// result landed in the same window) flips its face but keeps no balance. A
// result whose chip is gone (a resync edge) flips nothing and says nothing.
function txFlipTool(toolUseId, status) {
  if (!toolUseId || !txEl) return;
  const chip = txEl.querySelector(`[data-tx-tool="${typeof CSS !== 'undefined' && CSS.escape ? CSS.escape(toolUseId) : toolUseId}"]`);
  if (!chip) return;
  if (txChips.get(toolUseId)) {
    txChips.delete(toolUseId);
    txRunning = Math.max(0, txRunning - 1);
  }
  const failed = status === 'failed';
  const dot = chip.querySelector('.tx-dot');
  if (dot) dot.className = 'tx-dot ' + (failed ? 'tx-dot-bad' : 'tx-dot-ok');
  const st = chip.querySelector('.tx-chip-state');
  if (st) st.textContent = failed ? 'failed' : 'done';
}

// txReset clears the screen-local transcript state for a fresh render —
// the stream, its seen sets and the cursor are per screen visit, never
// carried across projects (the cursor is the server's, the stream is ours).
function txReset(sel, agentDisplay) {
  if (txTimer) { clearInterval(txTimer); txTimer = 0; }
  txSeen = new Set(); txSeenFrame = new Set(); txChips = new Map();
  txRunning = 0; txFollow = true; txRaw = false;
  txGap = ''; txGapShown = null; txAlive = false;
  txBase = sel.base; txCursor = ''; txFirst = true; txQueuedN = 0;
  txAgent = `AGENT · ${String(agentDisplay || 'agent').toUpperCase()}`;
}

// txGapCard is frame 46's honest note: what the gap means and that the
// pane tail carries the view. Its wording is built once, when the first
// poll names the gap (txGapText below).
function txGapCard() {
  txGapCardEl = h(`<section class="card tx-gap-card" hidden>
    <div class="card-body"><div class="tx-gap">
      <span class="badge badge-info">capability gap</span>
      <p class="tx-gap-text" id="tx-gap-text"></p>
    </div></div>
    <div class="card-foot"><span class="mono dim">messages deliver the same way with or without a structured transcript</span></div>
  </section>`);
  txGapText = $('#tx-gap-text', txGapCardEl);
  return txGapCardEl;
}

// txTranscriptCard is the default view (frame 43): the stream, the jump
// affordance, the live badge and the raw-terminal toggle in the head.
function txTranscriptCard() {
  txCardEl = card('Session transcript',
    'The agent’s own conversation log, rendered live — turns, tool calls and framework events. The raw pane tail stays one toggle away.',
    `<div class="tx-wrap">
       <div class="tx-stream" id="tx-stream"></div>
       <button class="btn btn-ghost btn-sm tx-jump" id="tx-jump" type="button" hidden>jump to latest ↓</button>
     </div>`,
    { tight: true,
      actions: '<span class="badge badge-ok" id="tx-live">live</span>' +
               '<button class="btn btn-ghost btn-sm" id="tx-raw" type="button">Raw terminal</button>' });
  txEl = $('#tx-stream', txCardEl);
  txJump = $('#tx-jump', txCardEl);
  txLive = $('#tx-live', txCardEl);
  txRawBtn = $('#tx-raw', txCardEl);
  return txCardEl;
}

// txPaneCard is the pane tail's home — the raw view and the gap view's
// carrier (frame 46). The composer is moved into its body when either view
// is up, so the operator can always talk to the session.
function txPaneCard(pn, paneOn, sel) {
  txPaneCardEl = card('Session terminal',
    'Live tail of the tmux pane (capture-pane) — read-only, as the session writes it.',
    `<pre class="logtail pane-tail" id="tx-pane"${paneOn ? '' : ' hidden'}>${esc((pn.body || {}).lines ? (pn.body.lines || []).join('\n') : '')}</pre>
     <p class="empty" id="tx-pane-empty"${paneOn ? ' hidden' : ''}>No live session — the pane tail appears while the session runs.</p>`,
    { actions: badge(sel.attached ? 'ok' : 'neutral', `attached: ${sel.attached ? 'yes' : 'none'}`) +
               '<button class="btn btn-ghost btn-sm" id="tx-raw-back" type="button" hidden>Transcript</button>' });
  txPane = $('#tx-pane', txPaneCardEl);
  txPaneEmpty = $('#tx-pane-empty', txPaneCardEl);
  txPaneBody = $('.card-body', txPaneCardEl);
  return txPaneCardEl;
}

// txComposerHtml is the composer (frames 43/44): the box, the Send, the
// inbox's stamps and the one line that says where the words land.
function txComposerHtml() {
  return `<div class="tx-composer" id="tx-composer">
    <div class="tx-comp-box">
      <textarea class="tx-input" id="tx-input" rows="1" spellcheck="false"
                placeholder="Message the agent — it lands when the current turn ends"></textarea>
      <button class="btn btn-primary btn-sm" id="tx-send" type="button">Send</button>
    </div>
    <div class="tx-queue" id="tx-queue" hidden></div>
    <div class="tx-err err-text" id="tx-err" hidden></div>
    <div class="tx-hint"><span class="tx-dot tx-dot-run"></span><span id="tx-hint-text"></span></div>
  </div>`;
}

// txWire binds the view's controls: the toggle, the scroll-yield, the jump
// and the composer's send (POST to the message route — LOCA-131's face).
function txWire(paneCardEl) {
  // The toggle lives in the transcript card's head, its way back in the pane
  // card's — the raw view hides the transcript card, so without the second
  // face the operator would be stuck reading the tail.
  const toggleRaw = () => { txRaw = !txRaw; txApplyView(); };
  txRawBtn.addEventListener('click', toggleRaw);
  txRawBack = $('#tx-raw-back', paneCardEl);
  if (txRawBack) txRawBack.addEventListener('click', toggleRaw);
  txEl.addEventListener('scroll', () => {
    // The yield: following ends the moment the operator scrolls up, and
    // resumes when they come back to the bottom — no flag to race.
    const atBottom = txEl.scrollTop + txEl.clientHeight >= txEl.scrollHeight - 30;
    if (atBottom !== txFollow) { txFollow = atBottom; txUpdateFace(); }
  });
  txJump.addEventListener('click', () => {
    txFollow = true;
    txEl.scrollTop = txEl.scrollHeight;
    txUpdateFace();
  });
  txComposer = h(txComposerHtml());
  txInputEl = $('#tx-input', txComposer);
  txSendBtn = $('#tx-send', txComposer);
  txQueue = $('#tx-queue', txComposer);
  txErr = $('#tx-err', txComposer);
  txHint = $('#tx-hint-text', txComposer);
  txSendBtn.addEventListener('click', async () => {
    const text = (txInputEl.value || '').trim();
    if (!text) return;
    txSendBtn.disabled = true;
    txErr.hidden = true;
    const r = await api('/api/ui/message/' + encodeURIComponent(txBase), { method: 'POST', body: { text } });
    txSendBtn.disabled = false;
    if (r.ok && r.body && r.body.ok) {
      txInputEl.value = '';
      await txTick(); // the inbox's fresh answer, same tick's discipline
      return;
    }
    txErr.hidden = false;
    txErr.textContent = (r.body && r.body.error) || `the message could not be queued (${r.status})`;
  });
  txWire.paneCard = paneCardEl;
}

// txApplyView shows exactly one conversation view and moves the composer
// into it: transcript (default), raw pane tail (the toggle), or the gap
// fallback (frame 46 — the toggle unavailable, banner above the tail).
function txApplyView() {
  const gap = txGap !== '';
  txGapCardEl.hidden = !gap;
  txCardEl.hidden = gap || txRaw;
  txPaneCardEl.hidden = !gap && !txRaw;
  txRawBtn.hidden = gap;
  if (txRawBack) txRawBack.hidden = !txRaw || gap;
  const host = gap || txRaw ? txPaneBody : $('.card-body', txCardEl);
  if (txComposer && txComposer.parentElement !== host) host.appendChild(txComposer);
  txUpdateFace();
}

// txUpdateFace keeps the live badge, the jump affordance and the hint's one
// line truthful on every tick: the badge names follow state, the jump shows
// while following has yielded, the hint names queued messages and whether
// the agent is working (a chip still running is the truth of "working").
function txUpdateFace() {
  if (txLive) {
    if (!txAlive) { txLive.className = 'badge badge-neutral'; txLive.textContent = 'not live'; }
    else if (txFollow) { txLive.className = 'badge badge-ok'; txLive.textContent = 'live · following'; }
    else { txLive.className = 'badge badge-ok'; txLive.textContent = 'live'; }
  }
  if (txJump) txJump.hidden = txFollow;
  if (txHint) {
    const parts = [];
    if (txQueuedN) parts.push(`${txQueuedN} queued`);
    parts.push(txRunning
      ? 'the agent is working · your message queues for the turn boundary'
      : 'your message lands at the next idle boundary');
    parts.push('delivered messages are stamped and audited');
    txHint.textContent = parts.join(' · ');
  }
  if (txGapShown !== txGap) {
    txGapShown = txGap;
    if (txGapText && txGap) {
      txGapText.textContent = txGap === 'no-conv-files'
        ? 'The conversation-log directory is declared but holds no files yet — the pane tail carries the view until the first turn lands.'
        : 'The agent declares no conversation-log directory — its history lives somewhere the reader cannot parse, a shipped fact, not a gap to fake. The reader reports the absence once per session and the pane tail below carries the view, exactly as today’s screen does.';
    }
    txApplyView();
  }
}

// txRenderQueue shows the inbox's stamps under the composer (frame 44):
// the last few messages with their state and stamp, queued in amber and
// delivered in sage — the drain's stamps, read straight off the GET.
function txRenderQueue(msgs) {
  txQueuedN = msgs.filter((m) => m.state === 'queued').length;
  const last = msgs.slice(-3);
  txQueue.innerHTML = last.map((m) => {
    const stamp = txClock(m.delivered || m.created);
    const dot = m.state === 'delivered' ? 'tx-dot-ok' : 'tx-dot-run';
    return `<span class="tx-q-row"><span class="tx-dot ${dot}"></span>${esc(m.state)} ${esc(stamp)}${m.text ? `<span class="tx-q-sum">${esc(m.text)}</span>` : ''}</span>`;
  }).join('');
  txQueue.hidden = !last.length;
  txUpdateFace();
}

// txRefreshPane keeps the raw view's tail live while that view is up —
// the same capture-pane the screen fetched once at render.
async function txRefreshPane() {
  const pn = await api('/api/ui/pane/' + encodeURIComponent(txBase));
  const on = pn.ok && pn.body && pn.body.exists;
  txPane.hidden = !on;
  txPaneEmpty.hidden = !!on;
  if (on) txPane.textContent = (pn.body.lines || []).join('\n');
}

// txTick is one poll: the transcript batch (cursor echoed back), the
// framework decisions and the inbox, merged chronologically for this tick
// and appended — the ~2 s rhythm the plan names, deduped by event id.
// A page reload lands with the server's cursor already at EOF: the reader
// serves only what is new (`since` is advisory — LOCA-131), so a reloaded tab
// would watch an empty stream while the conversation lives on. The tab keeps
// its last-seen events in sessionStorage and replays them on first fill, so a
// reload shows the conversation again and the live poll only adds what
// arrived since. Capped, and a blocked or full store costs the replay, never
// the poll.
const TX_CACHE_CAP = 500;
function txCacheKey(base) { return 'agenty.tx.' + base; }
function txCacheLoad(base) {
  try {
    const raw = sessionStorage.getItem(txCacheKey(base));
    const arr = raw ? JSON.parse(raw) : [];
    return Array.isArray(arr) ? arr : [];
  } catch (e) { return []; }
}
function txCacheSave(base, evs) {
  if (!evs || !evs.length) return;
  try {
    const cur = txCacheLoad(base);
    const seen = new Set(cur.map((e) => e && e.id));
    for (const ev of evs) if (ev && ev.id && !seen.has(ev.id)) cur.push(ev);
    sessionStorage.setItem(txCacheKey(base), JSON.stringify(cur.slice(-TX_CACHE_CAP)));
  } catch (e) { /* a full or blocked store costs the replay, never the poll */ }
}

async function txTick() {
  const rows = [];
  // First fill on a fresh screen: the cached events of this tab are the only
  // honest history left when the server's cursor is already past EOF.
  if (txFirst) {
    for (const ev of txCacheLoad(txBase)) {
      if (!ev || !ev.id || txSeen.has(ev.id)) continue;
      txSeen.add(ev.id);
      rows.push(txRowFor(ev));
    }
  }
  try {
    const t = await api('/api/ui/transcript/' + encodeURIComponent(txBase) +
      (txCursor !== '' ? '?since=' + encodeURIComponent(txCursor) : ''));
    if (t.ok && t.body && t.body.ok) {
      txAlive = !!t.body.alive;
      txGap = t.body.gap || '';
      if (t.body.cursor !== undefined && t.body.cursor !== null) txCursor = t.body.cursor;
      for (const ev of t.body.events || []) {
        if (txSeen.has(ev.id)) continue;
        txSeen.add(ev.id);
        rows.push(txRowFor(ev));
      }
      txCacheSave(txBase, t.body.events || []);
    }
    const tr = await api('/api/ui/trace/' + encodeURIComponent(txBase) + '?lines=60');
    if (tr.ok && tr.body && tr.body.entries) {
      const frames = (tr.body.entries || []).slice().reverse().filter((e) => TX_FRAME_VERB.test(e.msg));
      for (const e of (txFirst ? frames.slice(-TX_BANNER_CAP) : frames)) {
        const key = e.time + '|' + e.msg;
        if (txSeenFrame.has(key)) continue;
        txSeenFrame.add(key);
        rows.push({ kind: 'row', key: txSortKey(e.time), html: txBannerHtml(e.time, e.msg, 'watcher') });
      }
    }
    const mg = await api('/api/ui/message/' + encodeURIComponent(txBase));
    if (mg.ok && mg.body) txRenderQueue(mg.body.messages || []);
    if (txRaw || txGap !== '') await txRefreshPane();
  } catch (e) {
    // A failed poll retries on the next tick; the screen stays up.
  }
  rows.sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
  for (const r of rows) {
    if (r.kind === 'flip') { txFlipTool(r.tool, r.status); continue; }
    txEl.insertAdjacentHTML('beforeend', r.html);
  }
  txFirst = false;
  if (txFollow) txEl.scrollTop = txEl.scrollHeight;
  txUpdateFace();
}

// txStart wires the screen: first fill now, then the ~2 s tick until the
// screen is left (renderSessions clears the timer on every re-render).
function txStart() {
  txApplyView();
  txTick();
  txTimer = setInterval(txTick, TRANSCRIPT_POLL_MS);
}

// ----------------------------------------------------------------- activity
let activityFollow = false;

function queueCard(q) {
  if (!q.ok || q.body.degraded) {
    return card('Board queue', 'Read-only view of the sprint the daemon pulls from — the same lanes the CLI reads.',
      `<p class="empty">The board card is degraded: ${esc(q.ok ? q.body.reason : 'request failed')}. The screen keeps working — a board outage degrades the card, never the screen.</p>`);
  }
  const b = q.body;
  let rows = '';
  let shown = 0;
  for (const lane of b.lanes || []) {
    for (const t of lane.tasks || []) {
      shown += 1;
      rows += `<div class="queue-row"><span class="qr-num">${t.number ? 'LOCA-' + esc(t.number) : esc(t.id)}</span>` +
        `<span class="qr-title">${esc(t.title || t.name)}</span>` +
        `${badge(/in progress/i.test(lane.name) ? 'info' : 'neutral', lane.name)}</div>`;
    }
  }
  const hidden = (b.total || 0) - shown;
  return card('Board queue', 'Read-only view of the sprint the daemon pulls from — the same lanes the CLI reads.',
    rows || '<p class="empty">The queue is empty — no workable tasks in the newest sprint with work.</p>',
    { actions: badge('info', (b.sprint || {}).name || 'sprint'),
      foot: `${hidden > 0 ? `…${hidden} more in this sprint · ` : ''}pulled newest-first, backlog never` });
}

async function renderActivity(v) {
  if (window.__actTimer) { clearInterval(window.__actTimer); window.__actTimer = null; }
  const d = await mustUi('/api/ui/sessions').catch(() => null);
  const q = await api('/api/ui/queue');
  const ps = (d && d.projects) || [];
  const eng = (d && d.engine) || {};
  const live = ps.filter((p) => p.state === 'RUNNING' && !p.paused);
  v.innerHTML = ''; // replace the loading placeholder (see renderDashboard)
  v.appendChild(screenHeader('Activity',
    'the log the daemon writes, the decisions it made, and the board it reads — newest first',
    `<button class="btn btn-ghost btn-sm" id="act-follow" type="button">follow: ${activityFollow ? 'on' : 'off'}</button>
     <button class="btn btn-ghost btn-sm" id="act-refresh" type="button">Refresh</button>`));
  const lg = await api('/api/ui/log?lines=40&follow=' + (activityFollow ? 1 : 0));
  const lines = ((lg.ok && lg.body.lines) || []).slice().reverse(); // newest first
  v.appendChild(card('Watcher log', `${esc(lg.ok ? lg.body.path : 'watch.log')} — the last 40 lines, exactly as the daemon writes them.`,
    lines.length ? `<pre class="logtail" id="act-log">${esc(lines.join('\n'))}</pre>`
                 : '<p class="empty">No log lines yet — the watcher has not written to watch.log.</p>',
    { actions: '<button class="btn btn-ghost btn-sm" id="act-tail" type="button">Follow tail</button>' }));
  const qOk = q.ok && !q.body.degraded;
  const kv = (label, value) =>
    `<div><div class="cc-label">${esc(label)}</div><div class="cc-value">${esc(value)}</div></div>`;
  v.appendChild(h(`<div class="card-grid">
    ${card('Right now', 'The sessions and queue payloads, as they answer this render.',
      `<div class="counter-grid">
        ${kv('Projects', ps.length)}
        ${kv('Live sessions', `${live.length} of ${eng.cap}`)}
        ${kv('Board open', qOk ? q.body.total : '—')}
        ${kv('Sprint', qOk && q.body.sprint ? q.body.sprint.name : '—')}
      </div>`, {}).outerHTML}
    ${queueCard(q).outerHTML}
  </div>`));
  const refreshLog = async () => {
    const r = await api('/api/ui/log?lines=40&follow=' + (activityFollow ? 1 : 0));
    const pre = $('#act-log', v);
    if (r.ok && pre) pre.textContent = ((r.body.lines || []).slice().reverse()).join('\n');
  };
  $('#act-follow').addEventListener('click', () => { activityFollow = !activityFollow; go('activity'); });
  $('#act-tail').addEventListener('click', () => { activityFollow = !activityFollow; go('activity'); });
  $('#act-refresh').addEventListener('click', () => go('activity'));
  if (activityFollow) {
    window.__actTimer = setInterval(() => {
      if (document.body.dataset.screen !== 'activity') {
        clearInterval(window.__actTimer); window.__actTimer = null; return;
      }
      refreshLog();
    }, 5000);
  }
}

// ------------------------------------------------ watcher & daemon screen (LOCA-94)
// Frame 27 on canvas MgQy45lKWS: the rotation daemon's facts, the per-folder
// pause markers and the cadence knobs. The header steers the daemon itself
// (pass/restart through /api/ui/daemon, audited to watch.log), the pause rows
// steer through the Sessions screen's own route, and the knobs save through
// the panel's line-preserving watch.conf writer — every fact on screen is
// what the server answered this render.
async function renderDaemon(v) {
  const [d, wk] = await Promise.all([mustUi('/api/ui/sessions'), api('/api/config/watch')]);
  if (!wk.ok) throw new Error((wk.body && wk.body.error) || 'watch knobs failed');
  const ps = d.projects || [];
  const eng = d.engine || {};
  const wtc = d.watcher || {};
  const keys = wk.body.keys || {};
  const kv = (k, dflt) => (keys[k] && keys[k].value !== undefined ? keys[k].value : dflt);

  v.innerHTML = '';
  v.appendChild(screenHeader('Watcher',
    'the rotation daemon — its cadence, its valves, and the pause marker per folder',
    '<button class="btn btn-secondary btn-sm" id="dm-pass" type="button">Run one pass now</button>' +
    '<button class="btn btn-secondary btn-sm" id="dm-restart" type="button">Restart daemon</button>'));
  const note = h('<p class="save-note" hidden></p>');
  v.appendChild(note);

  // --- Daemon: the facts the sessions payload already carries. Uptime
  // counts from the daemon's own last "watcher started" log line — the
  // current generation's start — not from any invented clock; without one
  // the row is "—". The badge states what the config says: live or dry-run.
  let uptime = '—';
  if (wtc.daemon_started_at) {
    const t = new Date(wtc.daemon_started_at);
    if (!isNaN(t.getTime())) uptime = fmtUptime(Math.floor((Date.now() - t.getTime()) / 1000));
  }
  const maxSess = String(kv('WATCH_MAX_SESSIONS', 'auto'));
  const capNote = /^[1-9]\d*$/.test(maxSess)
    ? `operator ceiling ${maxSess}`
    : (eng.kv_max ? `auto — engine kv max ${kvMax(eng.kv_max)}` : 'auto — engine metrics unavailable');
  const mb = (label, value) => `<div><div class="mb-label">${esc(label)}</div><div class="mb-value">${value}</div></div>`;
  v.appendChild(card('Daemon', 'systemd --user agenty-watch — the process this screen steers.',
    `<div class="marker-grid">
      ${mb('Uptime', esc(uptime))}
      ${mb('Poll interval', esc(`${wtc.poll}s`))}
      ${mb('New-session mode', esc(wtc.mode || '—'))}
      ${mb('Live cap', esc(`${eng.cap} sessions · ${capNote}`))}
      ${mb('Engine', esc(`${eng.endpoint || '—'} · ${eng.up ? 'up' : 'down'}`))}
      ${mb('Lock', esc(wtc.lock || '—'))}
      ${mb('Idle samples', esc(`${eng.idle_run} / ${eng.idle_samples}`))}
      ${mb('Top idle', esc(eng.top_idle_samples))}
    </div>`,
    { tight: true, actions: wtc.live ? badge('ok', 'live') : badge('info', 'dry-run') }));

  // --- Pause markers: the per-folder valve. Resume steers through the same
  // audited route the Sessions screen uses; the marker is the CLI's.
  const pauseRows = ps.length
    ? ps.map((p) => {
        let pdesc = 'not paused';
        if (p.paused) {
          const t = new Date(p.paused_since);
          pdesc = isNaN(t.getTime()) ? 'paused' : `paused since ${t.toLocaleString()}`;
        }
        return settingRow(p.base, esc(pdesc),
          p.paused ? `<button class="btn btn-ghost btn-sm" data-resume="${esc(p.base)}" type="button">Resume</button>` : '');
      }).join('')
    : '<p class="empty">Nothing discovered — the watcher manages only folders in WATCH_SCAN_DIRS.</p>';
  v.appendChild(card('Pause markers', 'A paused folder is left alone until you resume it — the same .agenty-watch-pause the CLI touches.', pauseRows, { tight: true }));

  // --- Cadence: the WATCH_* knobs, saved through the panel's line-preserving
  // watch.conf writer (the CLI and the panel use the same writer).
  const tog = (id, on) => `<label class="toggle" for="${id}"><input type="checkbox" id="${id}"${on ? ' checked' : ''}><span class="toggle-track"><span class="toggle-thumb"></span></span></label>`;
  const cadCard = card('Cadence', 'The WATCH_* knobs, written to watch.conf with the same line-preserving writer the CLI and the panel use.',
    settingRow('Poll interval', 'Seconds between daemon passes.', fieldInput('dm-poll', 'WATCH_POLL', kv('WATCH_POLL', '20'), '', 'number')) +
    settingRow('Rotate cooldown', 'Minimum seconds between two rotations of one project.', fieldInput('dm-rot', 'WATCH_ROTATE_COOLDOWN', kv('WATCH_ROTATE_COOLDOWN', '60'), '', 'number')) +
    settingRow('Spawn cooldown', 'Minimum seconds between two spawns of one project.', fieldInput('dm-spawn', 'WATCH_SPAWN_COOLDOWN', kv('WATCH_SPAWN_COOLDOWN', '300'), '', 'number')) +
    settingRow('Stuck reclaim', 'Minutes a RUNNING session may sit at the input box before reclaim.', fieldInput('dm-stuck', 'WATCH_STUCK_MIN', kv('WATCH_STUCK_MIN', '10'), '', 'number')) +
    settingRow('Stall reclaim', 'Minutes with no markers and no activity before reclaim.', fieldInput('dm-stall', 'WATCH_STALL_MIN', kv('WATCH_STALL_MIN', '120'), '', 'number')) +
    settingRow('Max live sessions', 'Box-wide cap on simultaneous agent sessions.', fieldInput('dm-cap', 'WATCH_MAX_SESSIONS', kv('WATCH_MAX_SESSIONS', 'auto'), '"auto" or an integer', 'text')) +
    settingRow('Preempt lower-priority sessions', 'When the box is full, free a slot for the top-priority project.', tog('dm-preempt', kv('WATCH_PREEMPT', '1') === '1')) +
    settingRow('Rotate attached sessions', 'Off by default: a session a human is at the wheel of is never touched.', tog('dm-attached', kv('WATCH_ALLOW_ATTACHED_ROTATION', '0') === '1')),
    { actions: '<button class="btn btn-primary btn-sm" id="dm-save" type="button">Save changes</button>' });
  v.appendChild(cadCard);

  // --- wiring: the daemon's own route, then the pause valve, then the writer.
  const daemonAct = async (action) => {
    note.hidden = true;
    const r = await api('/api/ui/daemon', { method: 'POST', body: { action } });
    if (r.ok && r.body.ok) { go('daemon'); return; }
    note.hidden = false;
    note.className = 'save-note err-text';
    note.textContent = (r.body && r.body.error) || `daemon action failed (${r.status})`;
  };
  $('#dm-pass').addEventListener('click', () => daemonAct('pass'));
  $('#dm-restart').addEventListener('click', () => daemonAct('restart'));

  v.querySelectorAll('[data-resume]').forEach((btn) => btn.addEventListener('click', async () => {
    btn.disabled = true;
    const r = await api('/api/ui/steer/' + encodeURIComponent(btn.dataset.resume), { method: 'POST', body: { action: 'resume' } });
    if (r.ok && r.body.ok) { go('daemon'); return; }
    btn.disabled = false;
    note.hidden = false;
    note.className = 'save-note err-text';
    note.textContent = (r.body && r.body.error) || `resume failed (${r.status})`;
  }));

  $('#dm-save').addEventListener('click', async () => {
    const btn = $('#dm-save');
    btn.disabled = true;
    const r = await api('/api/config/watch', {
      method: 'PUT',
      body: {
        WATCH_POLL: $('#dm-poll').value.trim(),
        WATCH_ROTATE_COOLDOWN: $('#dm-rot').value.trim(),
        WATCH_SPAWN_COOLDOWN: $('#dm-spawn').value.trim(),
        WATCH_STUCK_MIN: $('#dm-stuck').value.trim(),
        WATCH_STALL_MIN: $('#dm-stall').value.trim(),
        WATCH_MAX_SESSIONS: $('#dm-cap').value.trim(),
        WATCH_PREEMPT: $('#dm-preempt').checked ? '1' : '0',
        WATCH_ALLOW_ATTACHED_ROTATION: $('#dm-attached').checked ? '1' : '0',
      },
    });
    btn.disabled = false;
    statusLine(cadCard, r.ok
      ? (r.body.changed && r.body.changed.length ? `saved: ${r.body.changed.join(', ')}` : 'no changes — the file is untouched')
      : (r.body.error || `save failed (${r.status})`), r.ok);
  });
}

// ------------------------------------------------ LOCA-91 settings hub (frame 28)
// The panel folded into the whole experience: one sign-in reaches the ten
// panel screens (deep links below) and the access & security card, whose
// save writes ui.conf through the ui server's line-preserving writer. The
// panel face keeps its own nav and screens; this renderer only ever mounts
// on the ui face.
const SETTINGS_SCREENS = [
  ['general', 'General', 'framework + panel knobs'],
  ['watcher', 'Watcher', 'cadence + valves'],
  ['custom-watchers', 'Custom watchers', 'watchers.d definitions'],
  ['mcp', 'MCP Servers', 'the allowlist + board creds'],
  ['tools', 'Tools', 'categories + catalog'],
  ['agents', 'Agents', 'registry + selection'],
  ['endpoints', 'Endpoints', 'engine registry + fallback'],
  ['notifications', 'Notifications', 'browser + email channels, the filter'],
  ['setup', 'Setup wizard', 'the eight-step answer flow'],
  ['overview', 'Overview', "panel's own status card"],
];

const hhmm = (iso) => {
  const d = new Date(iso);
  return isNaN(d.getTime()) ? '' : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
};

async function renderSettings(v) {
  v.innerHTML = '';
  v.appendChild(screenHeader('Settings',
    'the settings panel folded into the whole experience. agenty panel still serves the same screens on localhost — this screen is the same API, one sign-in away.'));
  const [acc, sess, epRes, st] = await Promise.all(
    [api('/api/ui/access'), api('/api/ui/auth-sessions'), api('/api/endpoints'), mustStatus()]);
  const r = acc.body.resolved || {};
  const host = document.body.dataset.hostname || '';

  // LOCA-111 (design frame 35): the engine card — the model source the
  // sessions run on. The Instance-source row is the same switch the Endpoints
  // screen and the wizard carry; the Endpoint row reads idle and the State
  // row says there is no local engine to probe under harness (no probe fact,
  // model list or capacity number anywhere on this card).
  const harness = epRes.ok && epRes.body && epRes.body.instance === 'harness';
  const engineCard = card('Engine', 'the model source the sessions run on, and what they talk to when it is an endpoint',
    settingRow('Instance source', 'one question, two equivalent settings — a registered endpoint (local instance) or the agent\'s own subscription (cloud instance)',
      instanceSwitchHtml(epRes.ok ? epRes.body.instance : 'endpoint')) +
    settingRow('Endpoint', 'the resolved registry endpoint — the AGENTY_VLLM_URL override wins when set',
      harness
        ? idleEndpointRow(epRes.body && epRes.body.selected)
        : `<span class="mono dim">${esc((epRes.body && epRes.body.resolved) || '—')}</span>`) +
    settingRow('State', 'liveness of the engine — honest about what there is to probe',
      harness
        ? badge('info', CLOUD_STATE_LINE)
        : (st.engine.up ? badge('ok', 'reachable') : badge('danger', 'down'))),
    { foot: 'The same switch lives in the wizard\'s engine step and in <code>agenty endpoints instance</code> — one write path, every face. Switching never touches the catalog, its pin or the candidate order.' });
  v.appendChild(engineCard);
  wireInstanceSwitch(engineCard, (rr) =>
    statusLine(engineCard, (rr.body && rr.body.error) || `switch failed (${rr.status})`, false));
  if (harness) {
    const grid = h('<div class="grid-2"></div>');
    grid.appendChild(card('Under the subscription instance', 'the honest list — nothing else is claimed',
      '<ul class="honest-list">' +
      '<li>no endpoint URL, key or model pin reaches the agent at spawn</li>' +
      '<li>no engine probe and no capacity gate — there is no local engine to measure</li>' +
      '<li>login, quota and model choice stay the agent\'s own; the framework never reads them</li>' +
      '</ul>', { cls: 'info-card' }));
    grid.appendChild(card('Observation is unchanged', "the watcher's honesty rule, applied",
      '<ul class="honest-list">' +
      '<li>sessions, steering and activity look exactly the same under either source</li>' +
      '<li>the status screen names the instance instead of an endpoint — never a faked health</li>' +
      '<li>the registry and its escape hatch keep working: the override still wins over both</li>' +
      '</ul>', { cls: 'info-card' }));
    v.appendChild(grid);
  }

  v.appendChild(card('Access & security', 'How this UI is reachable, and who may sign in to it.',
    settingRow('Bind & port', 'Where the UI listens. ui.conf: UI_BIND / UI_PORT.',
      `<input class="input" id="acc-bindport" value="${esc((r.UI_BIND || '') + ':' + (r.UI_PORT || ''))}" spellcheck="false" autocapitalize="off">`)
    + settingRow('TLS certificate', 'Required for a non-loopback bind unless the insecure opt-in is set.',
      `<input class="input" id="acc-cert" value="${esc(r.UI_TLS_CERT || '')}" spellcheck="false">`)
    + settingRow('TLS key', 'The private key matching the certificate above.',
      `<input class="input" id="acc-key" value="${esc(r.UI_TLS_KEY || '')}" spellcheck="false">`)
    + `<div class="setting-row">
         <div><div class="setting-label">Allow insecure bind</div>
           <div class="setting-desc">Starts the UI on a non-loopback bind without TLS. Logs a loud warning; keep it behind a firewall.</div></div>
         <div class="setting-control"><label class="toggle" for="acc-insecure">
           <input type="checkbox" id="acc-insecure"${(r.UI_ALLOW_INSECURE || '') === '1' ? ' checked' : ''}>
           <span class="toggle-track"><span class="toggle-thumb"></span></span>
         </label></div>
       </div>`
    + settingRow('Session lifetime', 'Minutes a sign-in stays valid; a restart signs everyone out.',
      `<input class="input" id="acc-minutes" value="${esc(r.UI_SESSION_MINUTES || '')}" inputmode="numeric">`)
    + `<div class="setting-row">
         <div><div class="setting-label">Sign-in method</div>
           <div class="setting-desc">The machine account and its password, checked against this machine at sign-in. Never stored.</div></div>
         <div class="setting-control"><span class="badge badge-ok">machine account</span></div>
       </div>`,
    { actions: '<button class="btn btn-primary btn-sm" id="acc-save" type="button">Save access settings</button>',
      foot: '<span class="settings-note" id="acc-note">changes apply on the next agenty ui start — the bind guard runs at startup.</span>' }));

  $('#acc-save').addEventListener('click', async () => {
    const note = $('#acc-note');
    const bp = ($('#acc-bindport').value || '').trim();
    const i = bp.lastIndexOf(':');
    if (i <= 0) { note.textContent = 'bind & port want the form host:port'; return; }
    const res = await api('/api/ui/access', {
      method: 'PUT',
      body: {
        UI_BIND: bp.slice(0, i),
        UI_PORT: bp.slice(i + 1),
        UI_TLS_CERT: ($('#acc-cert').value || '').trim(),
        UI_TLS_KEY: ($('#acc-key').value || '').trim(),
        UI_ALLOW_INSECURE: $('#acc-insecure').checked ? '1' : '',
        UI_SESSION_MINUTES: ($('#acc-minutes').value || '').trim(),
      },
    });
    if (!res.ok) { note.textContent = 'save failed: ' + (res.body.error || res.status); return; }
    note.textContent = (res.body.changed && res.body.changed.length)
      ? `saved ${res.body.changed.join(', ')} — applies on the next agenty ui start`
      : 'no changes';
    go('settings'); // re-render from the server's resolved values
  });

  const rows = sess.body.sessions || [];
  const sessRows = rows.map((srow) => `
    <div class="setting-row">
      <div><div class="setting-label">${esc(srow.user || '')} @ ${esc(host)}</div>
        <div class="setting-desc">signed in ${esc(hhmm(srow.issued_at))} · expires ${esc(hhmm(srow.expires_at))}</div></div>
      <div class="setting-control">${srow.this_session ? badge('ok', 'this session') : ''}</div>
    </div>`).join('');
  v.appendChild(card('Signed-in sessions', 'In-memory tokens only — nothing survives a restart.',
    sessRows || '<p class="settings-note">no live sessions</p>',
    { actions: '<button class="btn btn-danger btn-sm" id="sess-out" type="button">Sign out</button>' }));
  $('#sess-out').addEventListener('click', async () => {
    try { await api('/api/logout', { method: 'POST' }); } catch (e) {}
    try { sessionStorage.removeItem('agenty.pending'); } catch (e) {}
    location.href = '/';
  });

  const links = SETTINGS_SCREENS.map(([key, label, desc]) =>
    `<a href="/ui/${key}"><span>${esc(label)}</span><span class="sg-desc">${esc(desc)}</span></a>`).join('');
  v.appendChild(card('Settings screens', 'The panel screens, available here under one sign-in.',
    `<div class="settings-grid">${links}</div>`,
    { foot: '<span class="settings-note">Deep links keep working: an unauthenticated visit to /ui/&lt;screen&gt; stashes the target and returns there after sign-in.</span>' }));
}

// ------------------------------------------------ LOCA-125 notifications (frame 40)
// The browser and email channels plus the filter list they share. Reads and
// writes notify.conf through /api/config/notify — the panel's line-preserving
// writer, secrets masked on every read, the ******** sentinel keeping a
// stored password. The test buttons degrade honestly until their channel
// lands; the opt-in press asks the browser for Notification permission once,
// and only on the press — never on page load.
const NOTIFY_KIND_SEV = {
  'task.blocked': 'critical', 'task.done': 'info', 'queue.exhausted': 'warn',
  'session.stalled': 'warn', 'session.reclaimed': 'info',
  'engine.down': 'critical', 'engine.up': 'info',
  'watcher.error': 'warn', 'deploy.failed': 'critical',
};
const NOTIFY_SEV_RANK = { info: 0, warn: 1, critical: 2 };
const NOTIFY_ROWS = [
  { kinds: ['task.blocked'], title: 'A task parks in Blocked',
    desc: 'it is waiting on you — the question is in the task comment' },
  { kinds: ['queue.exhausted'], title: 'The queue runs out',
    desc: 'the done marker is written, the board is empty' },
  { kinds: ['session.stalled', 'session.reclaimed'], title: 'A session stalls or is reclaimed',
    desc: 'zombie, stuck or stalled — the watcher took action' },
  { kinds: ['engine.down', 'engine.up'], title: 'The engine goes down or comes back',
    desc: 'the model endpoint the sessions run on' },
  { kinds: ['watcher.error', 'deploy.failed'], title: 'A watcher or deploy step fails',
    desc: 'health check red, gate suite failed' },
  { kinds: ['task.done'], title: 'A task reaches Done',
    desc: 'off by default — the board already shows it' },
];
// a row's badge is the most serious severity among its kinds; the Done row is
// the exception while it sits unchecked — its interesting fact at rest is that
// it is off (the design says so), and its severity once opted in.
const notifyRowBadge = (row, on) => {
  if (row.kinds[0] === 'task.done' && !on) return badge('neutral', 'off');
  let best = 'info';
  for (const k of row.kinds) {
    if (NOTIFY_SEV_RANK[NOTIFY_KIND_SEV[k]] > NOTIFY_SEV_RANK[best]) best = NOTIFY_KIND_SEV[k];
  }
  return badge(best, best);
};

async function renderNotifications(v) {
  const [res, brRes] = await Promise.all([api('/api/config/notify'), api('/api/notify/browser')]);
  if (!res.ok) throw new Error((res.body && res.body.error) || 'notify config failed');
  const keys = res.body.keys || {};
  const val = (k, dflt) => (keys[k] && keys[k].value !== undefined ? keys[k].value : dflt);
  const filter = String(val('NOTIFY_FILTER_KINDS', '')).split(',').map((s) => s.trim()).filter(Boolean);

  v.innerHTML = '';
  v.appendChild(screenHeader('Notifications',
    'Two ways to hear what the agents found while you were away: a notification in this browser, or mail to an address you name. Both channels read the same event stream, so one filter list covers both — and neither changes what the watcher decides.',
    '<button class="btn btn-primary btn-sm" id="n-save" type="button">Save changes</button>'));
  const note = h('<p class="save-note" id="n-note"></p>');
  v.appendChild(note);

  // --- browser card (frame 41): the card restates the four permission
  //     states — not asked yet, allowed, blocked, unsupported — and follows
  //     the browser, never the other way round. Unsupported is never a silent
  //     no-op: the button is disabled and the reason named (no Notification
  //     API, or a cleartext origin the browser refuses service workers on).
  const br = (brRes && brRes.ok && brRes.body) || {};
  const apiSupported = typeof Notification !== 'undefined';
  const originSupported = br.supported !== false;
  const supported = apiSupported && originSupported;
  const unsupportedWhy = !apiSupported
    ? 'this browser has no Notification API'
    : !originSupported
      ? (br.reason || 'this origin is not a secure context — the UI must be served over https or loopback')
      : '';
  const perm = apiSupported ? Notification.permission : 'unsupported';
  const permBadgeHtml = (p) =>
    p === 'granted' ? badge('ok', 'allowed') :
    p === 'denied' ? badge('danger', 'blocked') :
    p === 'unsupported' ? badge('neutral', 'unsupported') :
    badge('info', 'not asked yet');
  const permHint = (p) =>
    p === 'granted' ? 'events matching the filter list arrive as notifications while this tab is open' :
    p === 'denied' ? 'the browser refused — re-allow from the site settings (padlock → Permissions); mail keeps working meanwhile' :
    p === 'unsupported' ? (unsupportedWhy || 'this browser or origin cannot notify') :
    'nothing is delivered until you allow';
  const browserCard = card('Browser', 'notifications in this browser, while a UI tab is open',
    settingRow('Permission', 'what this browser allows for this origin',
               `<span id="n-perm">${permBadgeHtml(perm)}</span> ` +
               `<span class="dim" id="n-perm-hint">${esc(permHint(perm))}</span>`) +
    settingRow('Opt in', 'asks the browser once — nothing is delivered until you allow',
      supported
        ? '<button class="btn btn-primary btn-sm" id="n-optin" type="button">Enable notifications</button>'
        : '<button class="btn btn-primary btn-sm" id="n-optin" type="button" disabled>Enable notifications</button>' +
          `<div class="field-hint">${esc(unsupportedWhy)}</div>`) +
    settingRow('Test', 'fires one sample event through this channel',
      '<button class="btn btn-ghost btn-sm" id="n-test-browser" type="button">Send test notification</button>'),
    { foot: 'Delivery needs an open tab. The UI notifies the page you are already in — it does not run a push relay, so a closed tab means the event waits in the stream. Mail is the channel that reaches you away from the keyboard.' });
  v.appendChild(browserCard);

  // --- email card + the shared filter list, side by side
  const sec = String(val('NOTIFY_SMTP_SECURITY', 'starttls'));
  const segOpt = (value, label) =>
    `<label><input type="radio" name="n-sec" value="${value}"${sec === value ? ' checked' : ''}><span>${label}</span></label>`;
  const emailCard = card('Email', 'SMTP mail to the addresses you name',
    toggleRow('n-email-on', 'Send email', 'off until you turn it on and name a recipient',
              val('NOTIFY_EMAIL_ENABLED', '0') === '1') +
    settingRow('SMTP host', 'the server that accepts the mail',
      `<input class="input" id="n-host" value="${esc(val('NOTIFY_SMTP_HOST', ''))}" spellcheck="false" autocomplete="off">`) +
    settingRow('Port', '587 for STARTTLS, 465 for implicit TLS',
      `<input class="input" id="n-port" type="number" value="${esc(val('NOTIFY_SMTP_PORT', '587'))}" spellcheck="false">`) +
    settingRow('Security', 'never a silent downgrade to cleartext',
      `<div class="seg" role="radiogroup" aria-label="security">${segOpt('starttls', 'STARTTLS')}${segOpt('tls', 'Implicit TLS')}${segOpt('none', 'None')}</div>`) +
    settingRow('From', 'the address the mail is sent as',
      `<input class="input" id="n-from" value="${esc(val('NOTIFY_SMTP_FROM', ''))}" spellcheck="false">`) +
    settingRow('Recipients', 'one or more; each gets the same filtered events',
      '<div class="chip-row" id="n-chips"></div>' +
      '<div class="chip-add"><input class="input" id="n-to-new" placeholder="add an address" spellcheck="false">' +
      '<button class="btn btn-ghost btn-sm" id="n-to-add" type="button">Add</button></div>') +
    settingRow('Password', 'written mode 0600, never echoed back, never logged',
      '<input class="input" id="n-pass" type="password" autocomplete="new-password">' +
      '<span class="field-hint">leave blank to keep the stored one</span>') +
    settingRow('Test', 'sends one sample mail to the recipients above',
      '<button class="btn btn-ghost btn-sm" id="n-test-mail" type="button">Send test mail</button>'),
    { foot: 'Credentials live in <span class="mono dim">~/.config/agenty/notify.conf</span> (mode 0600) and never enter the repo — the tracked template carries &lt;REPLACE_ME:…&gt; placeholders.' });

  const filterRows = NOTIFY_ROWS.map((row, i) => {
    const on = row.kinds.some((k) => filter.includes(k));
    return `<label class="filter-row">
      <input type="checkbox" data-row="${i}"${on ? ' checked' : ''}>
      <span class="fr-main"><span class="fr-title">${esc(row.title)}</span>
        <span class="fr-desc">${esc(row.desc)}</span></span>
      <span class="fr-badge">${notifyRowBadge(row, on)}</span>
    </label>`;
  }).join('');
  const filterCard = card('What to notify about', 'one filter list, applied to both channels',
    filterRows,
    { foot: 'Every event is appended to <span class="mono dim">~/.local/state/agenty/events.log</span> — one JSON line, the shape the CLI tails and the Activity screen reads.' });

  const grid = h('<div class="grid-notify"></div>');
  grid.appendChild(emailCard);
  grid.appendChild(filterCard);
  v.appendChild(grid);

  // --- recipients: chips from the stored comma list, Add appends, × removes.
  //     The template's <REPLACE_ME:…> placeholder is not an address — and its
  //     own commas are part of the placeholder, so the WHOLE value reads as
  //     "none yet" rather than splitting into chips nobody can type.
  const rawTo = String(val('NOTIFY_SMTP_TO', '')).trim();
  const toList = /^<REPLACE_ME/i.test(rawTo)
    ? []
    : rawTo.split(',').map((s) => s.trim()).filter(Boolean);
  const chipsEl = $('#n-chips');
  function renderChips() {
    chipsEl.innerHTML = '';
    if (!toList.length) { chipsEl.appendChild(h('<span class="dim">none yet</span>')); return; }
    toList.forEach((addr) => {
      const chip = h(`<span class="chip">${esc(addr)}<button class="chip-x" type="button" aria-label="remove ${esc(addr)}">×</button></span>`);
      chip.querySelector('.chip-x').addEventListener('click', () => {
        toList.splice(toList.indexOf(addr), 1);
        renderChips();
      });
      chipsEl.appendChild(chip);
    });
  }
  renderChips();
  const addRecip = () => {
    const inp = $('#n-to-new');
    const addr = inp.value.trim();
    if (!addr) return;
    if (!toList.some((a) => a.toLowerCase() === addr.toLowerCase())) toList.push(addr);
    inp.value = '';
    renderChips();
  };
  $('#n-to-add').addEventListener('click', addRecip);
  $('#n-to-new').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); addRecip(); }
  });

  // --- the test buttons. The browser one FIRES (frame 41: granted arms the
  //     channel — the test button fires and the stream starts delivering);
  //     the mail one FIRES too since LOCA-127: it POSTs /api/notify/test,
  //     and the server's answer — sent count, or the 400/502 reason — is
  //     the note. A failure is always a plain statement, never a silent no-op.
  const noteIn = (cardEl, msg) => {
    let el = cardEl.querySelector('.save-note');
    if (!el) { el = h('<p class="save-note"></p>'); $('.card-body', cardEl).appendChild(el); }
    el.className = 'save-note warn-text';
    el.textContent = msg;
    return el;
  };
  $('#n-test-browser').addEventListener('click', async () => {
    if (!supported) { noteIn(browserCard, `${unsupportedWhy} — the test cannot fire here.`); return; }
    if (Notification.permission !== 'granted') {
      noteIn(browserCard, 'not armed yet — press "Enable notifications" first; that press is the only place the browser is asked.');
      return;
    }
    const w = await notifyWorker();
    if (!w) { noteIn(browserCard, 'the service worker is not active — reload the UI once and try again.'); return; }
    w.postMessage({
      type: 'agenty-notify',
      title: 'agenty · Test',
      body: 'this is a test notification from the agenty web UI — the browser channel works. A real event names its project and task and says where to look.',
      tag: 'agenty-test',
      url: '/ui/notifications',
    });
    note.className = 'save-note ok-text';
    note.textContent = 'test notification fired — look for it in your system’s notification corner.';
  });
  $('#n-test-mail').addEventListener('click', async () => {
    const btn = $('#n-test-mail');
    btn.disabled = true;
    noteIn(emailCard, 'sending test mail…');
    try {
      const r = await api('/api/notify/test', { method: 'POST', body: {} });
      if (r.ok && r.body && r.body.ok) {
        const el = noteIn(emailCard, '');
        el.className = 'save-note ok-text';
        el.textContent = `test mail sent to ${r.body.sent} recipient(s) — check the inbox; the send is audited to watch.log.`;
      } else {
        noteIn(emailCard, (r.body && r.body.error) || `test mail failed (${r.status})`);
      }
    } catch (e) {
      noteIn(emailCard, `test mail failed — ${e.message || 'the request never completed'}`);
    } finally {
      btn.disabled = false;
    }
  });

  // --- the opt-in press (frame 41): the ONLY place permission is ever asked
  //     for. Query first — navigator.permissions.query reports the state with
  //     no dialog; the browser's own dialog is raised only from 'prompt', and
  //     a refusal stays until the user changes it (explain, don't nag).
  //     Granted arms the channel: the framework knob turns on, the worker is
  //     registered and the stream starts delivering from now on.
  const optin = $('#n-optin');
  if (optin) optin.addEventListener('click', async () => {
    let p = 'prompt';
    try {
      const q = await navigator.permissions.query({ name: 'notifications' });
      p = q.state;
    } catch (e) { /* no Permissions API: fall through to the ask */ }
    if (p === 'prompt') {
      try { p = await Notification.requestPermission(); } catch (e) { p = 'denied'; }
    }
    const el = $('#n-perm');
    if (el) el.innerHTML = permBadgeHtml(p);
    const hintEl = $('#n-perm-hint');
    if (hintEl) hintEl.textContent = permHint(p);
    if (p === 'granted') {
      await api('/api/config/notify', { method: 'PUT', body: { NOTIFY_BROWSER_ENABLED: '1' } });
      await notifyWorker();
      notifyBrowserTick();
      note.className = 'save-note ok-text';
      note.textContent = 'armed — the browser channel delivers the filtered events while a tab is open.';
    } else if (p === 'denied') {
      noteIn(browserCard, 'blocked — the browser refused. Re-allow from the site settings (padlock → Permissions → Notifications); email keeps working meanwhile.');
    }
  });

  // --- one save for the whole screen: every editable knob, the filter list,
  //     and the password only when one was actually typed (blank means "keep
  //     the stored one", so the key is omitted rather than sent empty).
  $('#n-save').addEventListener('click', async () => {
    const btn = $('#n-save');
    btn.disabled = true;
    /** @type {Record<string, string>} */
    const body = {
      NOTIFY_EMAIL_ENABLED: $('#n-email-on').checked ? '1' : '0',
      NOTIFY_SMTP_HOST: $('#n-host').value.trim(),
      NOTIFY_SMTP_PORT: $('#n-port').value.trim(),
      NOTIFY_SMTP_SECURITY: (document.querySelector('input[name="n-sec"]:checked') || { value: 'starttls' }).value,
      NOTIFY_SMTP_FROM: $('#n-from').value.trim(),
      NOTIFY_SMTP_TO: toList.join(','),
      NOTIFY_FILTER_KINDS: NOTIFY_ROWS
        .filter((_row, i) => $(`.filter-row input[data-row="${i}"]`).checked)
        .flatMap((row) => row.kinds)
        .join(','),
    };
    const pw = $('#n-pass').value;
    if (pw) body.NOTIFY_SMTP_PASSWORD = pw;
    const r = await api('/api/config/notify', { method: 'PUT', body });
    btn.disabled = false;
    $('#n-pass').value = '';
    if (!r.ok) {
      note.className = 'save-note err-text';
      note.textContent = (r.body && r.body.error) || `save failed (${r.status})`;
      return;
    }
    note.className = 'save-note ok-text';
    note.textContent = r.body.changed && r.body.changed.length
      ? `saved: ${r.body.changed.join(', ')}`
      : 'no changes — the file is untouched';
  });
}

// ------------------------------------------------ LOCA-126 browser channel (frames 41/42)
// In-tab delivery: while a tab is open, a loop polls the event stream and
// shows the filtered events as notifications through the service worker.
// This is NOT Web Push — there is no relay; a closed tab means the event
// waits in events.log (the Notifications screen says so in as many words).
// The loop NEVER asks for permission: the ask lives on the settings screen's
// press alone, and a tab that was never armed simply does not deliver.
const NOTIFY_LABEL = {
  'task.blocked': 'Blocked', 'task.done': 'Task done', 'queue.exhausted': 'Queue exhausted',
  'session.stalled': 'Session stalled', 'session.reclaimed': 'Session reclaimed',
  'engine.down': 'Engine down', 'engine.up': 'Engine up',
  'watcher.error': 'Watcher error', 'deploy.failed': 'Deploy failed',
};
// frame 42's "where it sends you", one line per kind — the notification names
// the project and the task and says where to look.
const NOTIFY_LOOK = {
  'task.blocked': 'The question is in the task comment.',
  'queue.exhausted': 'Nothing to pick up until new work lands.',
  'session.stalled': 'The session pane shows the last markers.',
  'session.reclaimed': 'The Sessions screen shows what the watcher did.',
  'engine.down': "The Dashboard's engine card and the endpoint's probe.",
  'engine.up': "The Dashboard's engine card.",
  'watcher.error': 'The health checks in the watch log.',
  'deploy.failed': 'The health checks in the watch log, in order.',
  'task.done': 'The board shows the task.',
};
// frame 42: clicking a notification opens the screen it came from.
const NOTIFY_SCREEN = {
  'task.blocked': '/ui/activity', 'task.done': '/ui/activity',
  'queue.exhausted': '/ui/daemon',
  'session.stalled': '/ui/sessions', 'session.reclaimed': '/ui/sessions',
  'engine.down': '/ui/dashboard', 'engine.up': '/ui/dashboard',
  'watcher.error': '/ui/watcher', 'deploy.failed': '/ui/dashboard',
};
const NOTIFY_TICK_MS = 15000;
const NOTIFY_SEEN_CAP = 60;
let notifyReg = null;      // the service-worker registration
let notifyReady = null;    // navigator.serviceWorker.ready, awaited once
let notifyTimer = 0;       // the poll interval (0 = not started)
let notifyLastSeen = '';   // RFC3339 ts floor — delivery starts from here
let notifySeen = new Set(); // ts|kind|task|title keys already processed

function notifyLoadSeen() {
  try {
    notifyLastSeen = localStorage.getItem('agenty.notify.lastSeen') || '';
    const raw = localStorage.getItem('agenty.notify.seen');
    const arr = raw ? JSON.parse(raw) : [];
    notifySeen = new Set(Array.isArray(arr) ? arr : []);
  } catch (e) {
    notifyLastSeen = '';
    notifySeen = new Set();
  }
}

function notifyPersistSeen() {
  try {
    localStorage.setItem('agenty.notify.lastSeen', notifyLastSeen);
    const keys = [...notifySeen];
    localStorage.setItem('agenty.notify.seen', JSON.stringify(keys.slice(-NOTIFY_SEEN_CAP)));
  } catch (e) { /* private mode: dedup degrades to this tab only */ }
}

// The active worker, or null when there is none (unsupported browser, a
// cleartext origin refusing the registration, still installing): delivery
// then stays honestly off — the permission face on the settings screen
// names why.
async function notifyWorker() {
  if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) return null;
  try {
    if (!notifyReg) notifyReg = await navigator.serviceWorker.register('/sw.js');
    if (!notifyReady) notifyReady = navigator.serviceWorker.ready;
    const reg = await notifyReady;
    return (reg && reg.active) || null;
  } catch (e) {
    return null;
  }
}

// One frame-42 notification for one event: title "agenty · <kind label>",
// body naming project and task and where to look, click opening the screen
// it came from.
async function notifyShowEvent(ev) {
  const w = await notifyWorker();
  if (!w) return;
  const label = NOTIFY_LABEL[ev.kind] || ev.kind;
  const who = [ev.project, ev.task].filter(Boolean).join(' — ');
  const lead = who ? `${who} — ` : '';
  const what = ev.detail ? `${ev.title}: ${ev.detail}` : ev.title;
  w.postMessage({
    type: 'agenty-notify',
    title: `agenty · ${label}`,
    body: `${lead}${what} ${NOTIFY_LOOK[ev.kind] || ''}`.trim(),
    tag: `${ev.kind}|${ev.task}|${ev.ts}`,
    url: NOTIFY_SCREEN[ev.kind] || '/ui/activity',
  });
}

// One poll: the channel state (supported? enabled? which kinds?), then the
// stream tail, then show what is new AND in the filter.
async function notifyBrowserTick() {
  if (typeof Notification === 'undefined' || Notification.permission !== 'granted') return;
  const st = await api('/api/notify/browser');
  if (!st.ok || !st.body || !st.body.supported || st.body.enabled !== '1') return;
  const kinds = st.body.kinds || [];
  const res = await api('/api/notify/events?lines=25');
  if (!res.ok || !res.body) return;
  const events = res.body.events || [];
  if (!events.length) return;
  notifyLoadSeen(); // fresh every tick: another tab may have moved the floor
  if (!notifyLastSeen) {
    // Baseline: delivery starts from now — the stream's history is not news.
    notifyLastSeen = events[events.length - 1].ts || '';
    for (const ev of events) notifySeen.add(`${ev.ts}|${ev.kind}|${ev.task}|${ev.title}`);
    notifyPersistSeen();
    return;
  }
  const floor = Date.parse(notifyLastSeen) || 0;
  for (const ev of events) {
    const key = `${ev.ts}|${ev.kind}|${ev.task}|${ev.title}`;
    if (notifySeen.has(key)) continue;
    notifySeen.add(key);
    if (notifySeen.size > NOTIFY_SEEN_CAP * 4) {
      // bounded memory: drop the oldest keys — the floor covers them
      const drop = [...notifySeen].slice(0, notifySeen.size - NOTIFY_SEEN_CAP * 2);
      drop.forEach((k) => notifySeen.delete(k));
    }
    if ((Date.parse(ev.ts) || 0) < floor) continue; // delivered in an earlier life
    if (!kinds.includes(ev.kind)) continue;         // the filter governs what is shown
    await notifyShowEvent(ev);
  }
  const last = events[events.length - 1].ts || '';
  const lastMs = Date.parse(last) || 0;
  if (lastMs > floor) notifyLastSeen = last;
  notifyPersistSeen();
}

// Start the loop for this tab (boot calls it once signed in): register the
// worker, poll, and catch up whenever the tab becomes visible again.
function notifyStartDelivery() {
  notifyLoadSeen();
  notifyWorker();
  if (notifyTimer) return;
  notifyTimer = setInterval(notifyBrowserTick, NOTIFY_TICK_MS);
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) notifyBrowserTick();
  });
}

// --------------------------------------------------------------- renderers
// --------------------------------------------------------------- workflows
// LOCA-154 (doop frames 47/48): the catalog screens — Workflows and Skills.
// Both render from the server's document only: the list is the engine's own
// resolution (source, extends chain, effective skill list), and the compose
// preview is the engine's own Compose() bytes cut into labelled sections —
// the screen never re-joins or re-orders them. The selection lives in a
// module variable so a re-render after a write lands on the same entry.
let catalogSel = { workflow: '', skill: '' };

// catBadge is the source badge with the frames' dot, in the pill's own
// colour (the badge() helper has no dot; the catalog screens' do).
const catBadge = (tone, text) => `<span class="badge badge-${tone} badge-dot">${esc(text)}</span>`;

// LOCA-158 (doop frame 51): the Workflows screen IS the prompt face — the
// lead says so, and the protection model (shipped rows never delete; an
// override resets to factory) is stated where the operator reads it.
const CAT_LEAD_WF = 'the prompt face — every fresh session’s prompt is composed from a '
  + 'workflow and the skills attached to it, and this screen shows the exact bytes a spawn '
  + 'receives, part by part. Shipped seeds are protected: they can never be deleted or '
  + 'edited in place, and an entry you overrode can be reset to factory whenever you want '
  + 'the shipped version back.';
const CAT_LEAD_SK = 'behavior units — one self-contained rule set per markdown file. A skill '
  + 'attaches to workflows and renders on top of their base body; a skill may extend another '
  + 'skill instead of duplicating it.';

// catProblemsCard surfaces the engine's own consistency report (parse
// errors, missing references, cycles) above the list — a catalog that
// validates is a catalog the screens can trust.
function catProblemsCard(b) {
  const problems = b.problems || [];
  if (!problems.length) return null;
  return card('Catalog problems', 'the engine’s own validate report — fix these before trusting a compose',
    problems.map((p) => `<p class="warn-text">${esc(p)}</p>`).join(''), { cls: 'info-card' });
}

// LOCA-217 (doop frame 56): the Worker types card — the registry's panel
// face over the same lookup `agenty workers list` reads: every worker type
// with the workflows its spawn modes compose, the source badge, and the
// honesty rule (a link to a workflow that is not in the catalog is marked
// missing on its chip and named in a problem line — never papered over).
// Read-only by the same reasoning as the CLI face: worker types ship with
// their spawn surface, so there is nothing to curate here, and the card's
// foot says so where the operator reads it.
function workerTypesCard(wb) {
  const list = wb.workers || [];
  const rows = list.map((w) => {
    const srcBadge = w.source === 'user'
      ? catBadge('info', 'yours')
      : catBadge('ok', 'shipped · read-only');
    const links = (w.links || []).map((l) => `<span class="wlink${l.missing ? ' missing' : ''}">`
      + `<span class="wmode">${esc(l.mode)}</span> → ${esc(l.workflow)}`
      + (l.missing ? ' (missing)' : '') + '</span>').join('');
    return `<div class="wf-row wt-row" data-wt="${esc(w.name)}">
      <span class="wf-name">${esc(w.name)}</span>
      ${srcBadge}
      <span class="wf-desc">${esc(w.display_name || '—')}</span>
      <span class="wf-chips">${links || '<span class="faint">no workflow links</span>'}</span>
    </div>`;
  }).join('');
  const problems = (wb.problems || []).map((p) => `<p class="warn-text">${esc(p)}</p>`).join('');
  const body = list.length
    ? rows + problems
    : '<p class="empty">No worker types in the catalog.</p>' + problems;
  return card('Worker types',
    'the kinds of worker session the framework spawns — each entry links the workflow its spawn modes compose. The rotation watcher resolves through task-rotation: pull spawns compose worker, resume spawns compose worker-resume.',
    body,
    { actions: badge('neutral', `${list.length} ${list.length === 1 ? 'type' : 'types'}`),
      foot: 'Read-only from the panel — worker types ship with their spawn surface; user entries live in <code>~/.config/agenty/workers/</code> (or <code>$AGENTY_WORKERS_DIR</code>) and override shipped seeds by identity. The same registry and the same honesty rule as <code>agenty workers list</code>.' });
}

// catNewForm is the shared create form (name + description + body) the
// "New workflow"/"New skill" action toggles.
function catNewForm(prefix, kind) {
  return `<div class="cat-form" id="${prefix}-new-form" hidden>
    ${fieldInput(prefix + '-new-name', 'name', '', 'the file stem — lowercase, no path separators')}
    ${fieldInput(prefix + '-new-desc', 'description', '', 'one line — shown in the list')}
    <label class="field" for="${prefix}-new-body">
      <span class="field-label">body</span>
      <textarea class="textarea" id="${prefix}-new-body" spellcheck="false"
                placeholder="plain text — this is what the agent receives"></textarea>
    </label>
    <div class="chip-add">
      <button class="btn btn-primary btn-sm" id="${prefix}-new-create" type="button">Create ${kind}</button>
      <button class="btn btn-ghost btn-sm" id="${prefix}-new-cancel" type="button">Cancel</button>
    </div>
  </div>`;
}

// formStatus writes one error/success note under a form area. statusLine
// needs a whole card (it looks for .card-body inside it); the create forms
// sit in a bare host div, so they get their own note they can replace.
function formStatus(host, msg, good) {
  host.querySelectorAll('.save-note').forEach((n) => n.remove());
  const note = h(`<p class="save-note ${good ? 'ok-text' : 'err-text'}"></p>`);
  note.textContent = msg;
  host.appendChild(note);
}

// wireCatNewForm toggles + submits the create form through the one write
// path (PUT — an unknown name creates the user entry).
function wireCatNewForm(v, prefix, screen) {
  const btn = $(`#${prefix}-new-toggle`, v);
  const form = $(`#${prefix}-new-form`, v);
  const host = $(`#${prefix}-new-host`, v);
  btn.addEventListener('click', () => { form.hidden = !form.hidden; });
  $(`#${prefix}-new-cancel`, v).addEventListener('click', () => { form.hidden = true; });
  $(`#${prefix}-new-create`, v).addEventListener('click', async () => {
    const name = $(`#${prefix}-new-name`, v).value.trim();
    if (!name) { formStatus(host, 'a name is required', false); return; }
    const body = {
      description: $(`#${prefix}-new-desc`, v).value.trim(),
      body: $(`#${prefix}-new-body`, v).value,
    };
    const r = await api('/api/' + screen + '/' + encodeURIComponent(name), { method: 'PUT', body });
    if (!r.ok) { formStatus(host, (r.body && r.body.error) || `create failed (${r.status})`, false); return; }
    catalogSel[screen === 'workflows' ? 'workflow' : 'skill'] = name;
    go(screen);
  });
}

async function renderWorkflows(v) {
  const [t, sk, wt] = await Promise.all([
    api('/api/workflows'), api('/api/skills'), api('/api/workers')]);
  if (!t.ok) throw new Error((t.body && t.body.error) || 'workflows failed');
  if (!wt.ok) throw new Error((wt.body && wt.body.error) || 'workers failed');
  const b = t.body;
  const list = b.workflows || [];
  const skillNames = sk.ok ? (sk.body.skills || []).map((s) => s.name) : [];
  v.innerHTML = '';
  v.appendChild(screenHeader('Workflows', CAT_LEAD_WF));
  const prob = catProblemsCard(b);
  if (prob) v.appendChild(prob);
  v.appendChild(workerTypesCard(wt.body));

  // The selection defaults to the first entry; a stale one (deleted entry)
  // falls back the same way.
  if (!list.some((w) => w.name === catalogSel.workflow)) {
    catalogSel.workflow = list.length ? list[0].name : '';
  }

  // Frame 47's row, LOCA-158 form (frame 51): name + source badge + extends
  // chain + description on one line, the attached-skill chips right-aligned,
  // and the row's own action last. The badge states the protection model —
  // shipped rows are "shipped · protected", an override "overlay of <name>"
  // with Reset to factory, your own entry "yours" with Delete. Every chip
  // stays visible — the frames' "+N" overflow would hide the detach control.
  const rowHtml = (w) => {
    const srcBadge = w.source === 'user'
      ? catBadge('info', w.overlay ? 'overlay of ' + w.name : 'yours')
      : catBadge('ok', 'shipped · protected');
    const act = w.source === 'user'
      ? `<span class="wact">${w.overlay
          ? `<button class="btn btn-ghost btn-sm" data-reset="${esc(w.name)}" type="button">Reset to factory</button>`
          : `<button class="btn btn-danger btn-sm" data-del="${esc(w.name)}" type="button">Delete</button>`}</span>`
      : '';
    const chain = w.extends ? `<span class="faint mono">extends ${esc(w.extends_chain)}</span>` : '';
    const chips = (w.skills || []).length
      ? (w.skills || []).map((s) => `<span class="chip"><span class="wf-chip-dot"></span>${esc(s)}`
          + `<button class="chip-x" type="button" data-detach="${esc(w.name)}|${esc(s)}" `
          + `title="detach ${esc(s)} from ${esc(w.name)}">×</button></span>`).join('')
      : '<span class="faint">no skills attached</span>';
    return `<div class="wf-row" data-wf="${esc(w.name)}" data-selected="${w.name === catalogSel.workflow}">
      <span class="wf-name">${esc(w.name)}</span>
      ${srcBadge} ${chain}
      <span class="wf-desc">${esc(w.description || '—')}</span>
      <span class="wf-chips">${chips}</span>
      ${act}
    </div>`;
  };

  const listCard = card('Workflow types',
    'The kinds the framework runs today, plus your own. Shipped rows are protected — no in-place edit, no delete; a row you overrode offers Reset to factory, a row of your own offers Delete.',
    (list.map(rowHtml).join('') || '<p class="empty">No workflows in the catalog.</p>')
      + `<div id="wf-new-host"></div>`,
    { actions: `<button class="btn btn-ghost btn-sm" id="wf-new-toggle" type="button">New workflow</button>`,
      foot: 'Shipped seeds are read-only — editing one writes your overlay in '
          + '<code>~/.config/agenty/workflows/</code>, and the seed stays untouched.' });
  v.appendChild(listCard);
  const newHost = $('#wf-new-host', listCard);
  newHost.innerHTML = catNewForm('wf', 'workflow');
  wireCatNewForm(v, 'wf', 'workflows');

  // The compose preview: one container, filled by the selection.
  const previewHost = h('<div id="wf-preview"></div>');
  v.appendChild(previewHost);

  const selectWorkflow = async (wf) => {
    catalogSel.workflow = wf.name;
    v.querySelectorAll('.wf-row').forEach((r) => {
      r.dataset.selected = r.dataset.wf === wf.name ? 'true' : 'false';
    });
    previewHost.innerHTML = '<div class="loading">composing…</div>';
    const t2 = await api('/api/workflows/' + encodeURIComponent(wf.name) + '/compose');
    if (!t2.ok) {
      previewHost.innerHTML = `<p class="err-text">${esc((t2.body && t2.body.error) || 'compose failed')}</p>`;
      return;
    }
    const c = t2.body;
    const secs = c.sections || [];
    // Frame 51: the compose preview shows the STRONG separation — every
    // piece gets its own boxed header (type, entry name, size) over the mono
    // body; the base body sits behind an amber rule, skills behind a plain
    // one. Only the first SHOWN sections draw; the rest collapse into the
    // foot note beside the deterministic-bytes line.
    const SHOWN = 3;
    const fmtN = (n) => n.toLocaleString('en-US');
    const secHtml = secs.slice(0, SHOWN).map((s) => {
      const nm = s.kind === 'base' ? `${s.name}.md` : s.name;
      return `<div class="csec ${esc(s.kind)}">
        <div class="csec-h"><span class="csec-t">${esc(s.kind)}</span><span class="csec-n">${esc(nm)} · ${fmtN([...(s.body || '')].length)} chars</span></div>
        <div class="csec-b">${esc(s.body)}</div>
      </div>`;
    }).join('');
    const rest = secs.slice(SHOWN);
    const moreNote = rest.length
      ? `… ${rest.length} more ${rest.every((s) => s.kind === 'skill') ? 'skill ' : ''}section${rest.length === 1 ? '' : 's'} · `
      : '';
    const attached = new Set(wf.skills || []);
    const options = skillNames.filter((s) => !attached.has(s));
    const attachHtml = options.length
      ? `<div class="chip-add wf-attach">
           <select class="input" id="wf-attach-sel">
             ${options.map((s) => `<option value="${esc(s)}">${esc(s)}</option>`).join('')}
           </select>
           <button class="btn btn-ghost btn-sm" id="wf-attach-btn" type="button">Attach</button>
         </div>`
      : '<p class="faint wf-attach">every skill in the catalog is attached</p>';
    const pcard = card(`Compose preview — ${wf.name}`,
      'The exact bytes a spawn receives, cut into its parts — base body first, then each attached skill in order. The CLI prints the same cut: agenty workflows compose --sections.',
      secHtml + attachHtml,
      { foot: `<div class="cfoot"><span class="faint">${moreNote}${fmtN(c.chars || 0)} chars · deterministic — the same catalog always composes the same bytes</span>
               <button class="btn btn-ghost btn-sm" id="wf-copy" type="button">Copy composed prompt</button></div>` });
    previewHost.innerHTML = '';
    previewHost.appendChild(pcard);
    const attachBtn = $('#wf-attach-btn', pcard);
    if (attachBtn) {
      attachBtn.addEventListener('click', async () => {
        const skill = $('#wf-attach-sel', pcard).value;
        attachBtn.disabled = true;
        const r = await api(`/api/workflows/${encodeURIComponent(wf.name)}/attach`,
          { method: 'POST', body: { skill } });
        if (!r.ok) { attachBtn.disabled = false; statusLine(pcard, (r.body && r.body.error) || `attach failed (${r.status})`, false); return; }
        go('workflows');
      });
    }
    $('#wf-copy', pcard).addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(c.text || '');
        statusLine(pcard, 'composed prompt copied', true);
      } catch (e) {
        statusLine(pcard, 'clipboard unavailable — select the sections above and copy', false);
      }
    });
  };

  listCard.addEventListener('click', async (ev) => {
    // LOCA-158: the row's own action. An overlay's "Reset to factory" is the
    // same DELETE that removes the user entry — the shipped seed underneath
    // becomes visible again; a user entry's "Delete" removes it outright.
    // The engine refuses shipped-only names, so the protection has teeth
    // server-side too.
    const actBtn = ev.target.closest('[data-reset], [data-del]');
    if (actBtn) {
      ev.stopPropagation();
      const isReset = actBtn.hasAttribute('data-reset');
      const name = (isReset ? actBtn.dataset.reset : actBtn.dataset.del);
      const ask = isReset
        ? `Reset ${name} to factory? Your overlay is deleted and the shipped seed takes its place.`
        : `Delete ${name}? This cannot be undone.`;
      if (!confirm(ask)) return;
      actBtn.disabled = true;
      const r = await api('/api/workflows/' + encodeURIComponent(name), { method: 'DELETE' });
      if (!r.ok) {
        actBtn.disabled = false;
        statusLine(listCard, (r.body && r.body.error) || `action failed (${r.status})`, false);
        return;
      }
      if (catalogSel.workflow === name) catalogSel.workflow = '';
      go('workflows');
      return;
    }
    const detachBtn = ev.target.closest('[data-detach]');
    if (detachBtn) {
      ev.stopPropagation();
      const [wfName, skill] = detachBtn.dataset.detach.split('|');
      detachBtn.disabled = true;
      const r = await api(`/api/workflows/${encodeURIComponent(wfName)}/detach`,
        { method: 'POST', body: { skill } });
      if (!r.ok) { detachBtn.disabled = false; statusLine(listCard, (r.body && r.body.error) || `detach failed (${r.status})`, false); return; }
      go('workflows');
      return;
    }
    const row = ev.target.closest('.wf-row');
    if (row && row.dataset.wf !== catalogSel.workflow) {
      const wf = list.find((w) => w.name === row.dataset.wf);
      if (wf) await selectWorkflow(wf);
    }
  });

  const sel = list.find((w) => w.name === catalogSel.workflow);
  if (sel) await selectWorkflow(sel);
}

// ------------------------------------------------------------------- skills
async function renderSkills(v) {
  const t = await api('/api/skills');
  if (!t.ok) throw new Error((t.body && t.body.error) || 'skills failed');
  const b = t.body;
  const list = b.skills || [];
  v.innerHTML = '';
  v.appendChild(screenHeader('Skills', CAT_LEAD_SK));
  const prob = catProblemsCard(b);
  if (prob) v.appendChild(prob);

  if (!list.some((s) => s.name === catalogSel.skill)) {
    catalogSel.skill = list.length ? list[0].name : '';
  }

  // Frame 48's row stacks: name + source badge, then the description, then
  // the used-by line — the catalog list reads top to bottom, not sideways.
  // LOCA-158: the badge states the protection model (frame 51's wording).
  const rowHtml = (s) => {
    const srcBadge = s.source === 'user'
      ? catBadge('info', s.overlay ? 'overlay of ' + s.name : 'yours')
      : catBadge('ok', 'shipped · protected');
    const used = (s.used_by || []).length
      ? `used by ${s.used_by.map(esc).join(' · ')}` : 'used by —';
    return `<div class="wf-row sk-row" data-skill="${esc(s.name)}" data-selected="${s.name === catalogSel.skill}">
      <div class="sk-head">
        <span class="wf-name">${esc(s.name)}</span>
        ${srcBadge}
      </div>
      <div class="sk-desc">${esc(s.description || '—')}</div>
      <div class="wf-used">${used}</div>
    </div>`;
  };

  const cols = h('<div class="cat-cols"></div>');
  const listCol = h('<div></div>');
  const detailCol = h('<div id="skill-detail-host"></div>');
  cols.appendChild(listCol);
  cols.appendChild(detailCol);
  v.appendChild(cols);

  const listCard = card('Skill catalog',
    'Shipped seeds are read-only; your entries override by name, or extend.',
    (list.map(rowHtml).join('') || '<p class="empty">No skills in the catalog.</p>')
      + '<div id="sk-new-host"></div>',
    { actions: `<button class="btn btn-ghost btn-sm" id="sk-new-toggle" type="button">New skill</button>`,
      tight: true });
  listCol.appendChild(listCard);
  $('#sk-new-host', listCard).innerHTML = catNewForm('sk', 'skill');
  wireCatNewForm(v, 'sk', 'skills');

  const detailHost = $('#skill-detail-host', v);

  const selectSkill = async (name, edit) => {
    catalogSel.skill = name;
    v.querySelectorAll('.wf-row[data-skill]').forEach((r) => {
      r.dataset.selected = r.dataset.skill === name ? 'true' : 'false';
    });
    detailHost.innerHTML = '<div class="loading">loading…</div>';
    const t2 = await api('/api/skills/' + encodeURIComponent(name));
    if (!t2.ok) {
      detailHost.innerHTML = `<p class="err-text">${esc((t2.body && t2.body.error) || 'load failed')}</p>`;
      return;
    }
    const e = t2.body.entry;
    const used = e.used_by || [];
    const srcLine = e.source === 'shipped' ? 'shipped seed'
      : e.overlay ? 'your overlay on the shipped seed' : 'your entry';
    const usedLine = used.length
      ? `attached to ${used.length} workflow${used.length === 1 ? '' : 's'}`
      : 'not attached to any workflow';
    if (edit) {
      const ecard = card(`Skill detail — ${e.name}`, '',
        `<label class="field" for="skill-edit-desc">
           <span class="field-label">description</span>
           <input class="input" id="skill-edit-desc" type="text" value="${esc(e.description || '')}" spellcheck="false">
         </label>
         <label class="field" for="skill-edit-body">
           <span class="field-label">body</span>
           <textarea class="textarea" id="skill-edit-body" spellcheck="false">${esc(e.body || '')}</textarea>
         </label>
         <div class="chip-add">
           <button class="btn btn-primary btn-sm" id="skill-edit-save" type="button">Save</button>
           <button class="btn btn-ghost btn-sm" id="skill-edit-cancel" type="button">Cancel</button>
         </div>
         ${e.source === 'shipped'
           ? '<p class="note">Saving a shipped skill writes your overlay — the seed stays untouched.</p>'
           : ''}`,
        { actions: '<span class="faint">editing</span>' });
      detailHost.innerHTML = '';
      detailHost.appendChild(ecard);
      $('#skill-edit-cancel', ecard).addEventListener('click', () => selectSkill(name, false));
      $('#skill-edit-save', ecard).addEventListener('click', async () => {
        const saveBtn = $('#skill-edit-save', ecard);
        saveBtn.disabled = true;
        const r = await api('/api/skills/' + encodeURIComponent(name), {
          method: 'PUT',
          body: {
            description: $('#skill-edit-desc', ecard).value,
            body: $('#skill-edit-body', ecard).value,
          },
        });
        if (!r.ok) { saveBtn.disabled = false; statusLine(ecard, (r.body && r.body.error) || `save failed (${r.status})`, false); return; }
        go('skills');
      });
      return;
    }
    // Frame 48: the provenance line sits in the card head under the title;
    // the body preview carries the amber rule behind it.
    const dcard = card(`Skill detail — ${e.name}`, `${esc(srcLine)} · ${esc(usedLine)}`,
      `<pre class="comp-body skill-body">${esc(e.body || '(no body)')}</pre>
       <div class="skill-meta">
         <div><span class="faint">extends:</span> <span class="mono">${e.extends ? esc(e.extends_chain) : '— (base skill)'}</span></div>
         <div><span class="faint">used by:</span> <span class="mono">${used.length ? used.map(esc).join(', ') : '—'}</span></div>
         <div><span class="faint">file:</span> <span class="mono">${esc(e.path)}</span></div>
       </div>
       ${e.overlay_note ? `<p class="note skill-note">${esc(e.overlay_note)}</p>` : ''}`,
      { actions: '<button class="btn btn-ghost btn-sm" id="skill-edit-btn" type="button">Edit</button>'
          + (e.source === 'user'
              ? (e.overlay
                  ? '<button class="btn btn-ghost btn-sm" id="skill-reset-btn" type="button">Reset to factory</button>'
                  : '<button class="btn btn-danger btn-sm" id="skill-del-btn" type="button">Delete</button>')
              : '') });
    detailHost.innerHTML = '';
    detailHost.appendChild(dcard);
    $('#skill-edit-btn', dcard).addEventListener('click', () => selectSkill(name, true));
    // LOCA-158: an overlay's "Reset to factory" and a user entry's "Delete"
    // are the same DELETE — the engine refuses shipped-only names, and an
    // overlay delete is the reset (the seed becomes visible again).
    const skActBtn = $('#skill-reset-btn', dcard) || $('#skill-del-btn', dcard);
    if (skActBtn) {
      const isReset = skActBtn.id === 'skill-reset-btn';
      skActBtn.addEventListener('click', async () => {
        const ask = isReset
          ? `Reset ${name} to factory? Your overlay is deleted and the shipped seed takes its place.`
          : `Delete ${name}? This cannot be undone.`;
        if (!confirm(ask)) return;
        skActBtn.disabled = true;
        const r = await api('/api/skills/' + encodeURIComponent(name), { method: 'DELETE' });
        if (!r.ok) {
          skActBtn.disabled = false;
          statusLine(dcard, (r.body && r.body.error) || `action failed (${r.status})`, false);
          return;
        }
        if (catalogSel.skill === name) catalogSel.skill = '';
        go('skills');
      });
    }
  };

  listCard.addEventListener('click', (ev) => {
    const row = ev.target.closest('.wf-row[data-skill]');
    if (row && row.dataset.skill !== catalogSel.skill) selectSkill(row.dataset.skill, false);
  });

  if (catalogSel.skill) await selectSkill(catalogSel.skill, false);
}

// --------------------------------------------------------------- builder
// LOCA-182 (doop frame drLBP4nMzr): the Builder section — the flows list
// over both scopes and the flow editor embedded as a screen from the same
// assets `agenty builder` serves. The list rides the panel's flows API (the
// standalone face's routes behind this sign-in); the editor is an iframe
// over the embedded builder document — same-origin, so its fetches carry
// the session cookie and both faces render the same editor unchanged.
let builderSel = { flow: '', scope: '' }; // the open flow (empty = the list)
let builderFilter = 'all';                // all | project | global

const BUILDER_LEAD = 'flow graphs for multi-step work — build them visually, '
  + 'compile them to the workflow format the watcher already runs. Conditions '
  + 'and loops judge free text and emit one deterministic verdict line.';
const BUILDER_FOOT = 'Flows save as JSON — under <code>~/.config/agenty/projects/</code> '
  + '(one directory per project, keyed by its path) or <code>~/.config/agenty/flows/</code> '
  + 'machine-wide. Export ships the flow document as one file.';

// builderMeta is the row's summary line: the block total with the condition
// and loop counts the design shows (a flow with neither reads "N blocks").
function builderMeta(f) {
  const k = f.kinds || {};
  const bits = [f.blocks + (f.blocks === 1 ? ' block' : ' blocks')];
  if (k.condition) bits.push(k.condition + (k.condition === 1 ? ' condition' : ' conditions'));
  if (k.loop) bits.push(k.loop + (k.loop === 1 ? ' loop' : ' loops'));
  return bits.join(' · ');
}

// builderRow is the design's FlowRow: name + meta left, origin chip and the
// row's actions right. A broken entry keeps its row — the meta line carries
// the parse error, and only Delete stays (open/export need a parsed graph).
function builderRow(f) {
  const meta = f.error
    ? `<span class="frow-meta err-text">does not parse — ${esc(f.error)}</span>`
    : `<span class="frow-meta">${esc(builderMeta(f))}</span>`;
  const acts = f.error
    ? `<button class="btn btn-danger btn-sm" data-bdel="${esc(f.name)}" data-bscope="${esc(f.scope)}" type="button">Delete</button>`
    : `<button class="btn btn-ghost btn-sm" data-bopen="${esc(f.name)}" data-bscope="${esc(f.scope)}" type="button">Open</button>`
      + `<button class="btn btn-ghost btn-sm" data-bexport="${esc(f.name)}" data-bscope="${esc(f.scope)}" type="button">Export</button>`
      + `<button class="btn btn-danger btn-sm" data-bdel="${esc(f.name)}" data-bscope="${esc(f.scope)}" type="button">Delete</button>`;
  return `<div class="frow">
    <div class="frow-info"><span class="frow-name">${esc(f.name)}</span>${meta}</div>
    <span class="frow-scope">${esc(f.scope)}</span>
    <div class="frow-actions">${acts}</div>
  </div>`;
}

// builderEditorView embeds the editor: the standalone builder document in
// an iframe, opened on the selected flow through the query string the
// document's own boot reads. The back button returns to the list.
function builderEditorView(v) {
  const scope = builderSel.scope || 'project';
  const src = '/builder/?flow=' + encodeURIComponent(builderSel.flow)
    + '&scope=' + encodeURIComponent(scope);
  v.innerHTML = '';
  v.appendChild(screenHeader('Builder — ' + builderSel.flow,
    'the editor — the same screen <code>agenty builder</code> serves, embedded '
    + 'from the same assets. Save lands in the ' + esc(scope) + ' scope.',
    '<button class="btn btn-ghost btn-sm" id="b-back" type="button">← Back to the list</button>'));
  v.appendChild(h(`<div class="b-editor">`
    + `<iframe class="b-frame" src="${src}" title="Flow editor — ${esc(builderSel.flow)}"></iframe>`
    + `</div>`));
  $('#b-back', v).addEventListener('click', () => {
    builderSel = { flow: '', scope: '' };
    go('builder');
  });
}

async function renderBuilder(v) {
  if (builderSel.flow) { builderEditorView(v); return; }
  const t = await api('/api/flows');
  if (!t.ok) throw new Error((t.body && t.body.error) || 'flows failed');
  const all = t.body.flows || [];
  const flows = all.filter((f) => builderFilter === 'all' || f.scope === builderFilter);
  v.innerHTML = '';
  v.appendChild(screenHeader('Builder', BUILDER_LEAD));

  // The filter bar (the design's segmented control) and the New flow action.
  v.appendChild(h(`<div class="b-bar">
    <span class="filt" role="group" aria-label="Flow scope filter">
      ${['all', 'project', 'global'].map((f) =>
        `<button type="button" data-bfilt="${f}" class="${builderFilter === f ? 'on' : ''}">`
        + `${f === 'all' ? 'All' : f.charAt(0).toUpperCase() + f.slice(1)}</button>`).join('')}
    </span>
    <span style="flex:1"></span>
    <button class="btn btn-primary btn-sm" id="b-new-toggle" type="button">New flow</button>
  </div>`));

  // The create form the toggle reveals — the shared form idiom (name +
  // scope), submitted through the one write path (POST /api/flows).
  const host = h('<div id="b-new-host"></div>');
  v.appendChild(host);
  host.innerHTML = `<div class="cat-form" id="b-new-form" hidden>
    ${fieldInput('b-new-name', 'name', '', 'the file stem — lowercase, no path separators')}
    <label class="field" for="b-new-scope">
      <span class="field-label">scope</span>
      <select class="input" id="b-new-scope">
        <option value="project">project — ~/.config/agenty/projects/ (this repo)</option>
        <option value="global">global — ~/.config/agenty/flows/ machine-wide</option>
      </select>
    </label>
    <div class="chip-add">
      <button class="btn btn-primary btn-sm" id="b-new-create" type="button">Create flow</button>
      <button class="btn btn-ghost btn-sm" id="b-new-cancel" type="button">Cancel</button>
    </div>
  </div>`;

  const rows = flows.map(builderRow).join('');
  const listCard = card('Flows',
    'Every flow in both scopes — open one to edit it on the canvas, export it '
    + 'as JSON, or delete it. A flow that does not parse stays listed with its error.',
    rows || '<p class="empty">No flows in this scope yet — create one with New flow.</p>',
    { foot: BUILDER_FOOT });
  v.appendChild(listCard);

  // The filter re-renders the list from the server's answer.
  v.querySelectorAll('[data-bfilt]').forEach((btn) => {
    btn.addEventListener('click', () => { builderFilter = btn.dataset.bfilt; go('builder'); });
  });

  // New flow: create is an edit, not a filing — the editor opens on the new
  // skeleton the moment it lands.
  const form = $('#b-new-form', host);
  $('#b-new-toggle', v).addEventListener('click', () => { form.hidden = !form.hidden; });
  $('#b-new-cancel', v).addEventListener('click', () => { form.hidden = true; });
  $('#b-new-create', v).addEventListener('click', async () => {
    const name = $('#b-new-name', v).value.trim();
    if (!name) { formStatus(host, 'a name is required', false); return; }
    const scope = $('#b-new-scope', v).value;
    const r = await api('/api/flows', { method: 'POST', body: { name, scope } });
    if (!r.ok) { formStatus(host, (r.body && r.body.error) || `create failed (${r.status})`, false); return; }
    builderSel = { flow: name, scope };
    go('builder');
  });

  // The row actions ride the card (rebuilt with every render — no listener
  // pile-up on the persistent #view): open, export, delete.
  listCard.addEventListener('click', async (ev) => {
    const openBtn = ev.target.closest('[data-bopen]');
    if (openBtn) {
      builderSel = { flow: openBtn.dataset.bopen, scope: openBtn.dataset.bscope };
      go('builder');
      return;
    }
    const expBtn = ev.target.closest('[data-bexport]');
    if (expBtn) {
      expBtn.disabled = true;
      // LOCA-186: the bundle face — ?bundle=1 answers the agenty.export/v1
      // bundle of the saved flow, the one portable file shape `agenty flows
      // import` accepts. The envelope is the server's (export_cli.go), so
      // the button never re-defines the bundle shape client-side.
      const r = await api('/api/flows/' + encodeURIComponent(expBtn.dataset.bexport)
        + '?scope=' + encodeURIComponent(expBtn.dataset.bscope) + '&bundle=1');
      expBtn.disabled = false;
      if (!r.ok) { statusLine(listCard, (r.body && r.body.error) || `export failed (${r.status})`, false); return; }
      const blob = new Blob([JSON.stringify(r.body, null, 2)], { type: 'application/json' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = expBtn.dataset.bexport + '.json';
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 4000);
      statusLine(listCard, `exported ${expBtn.dataset.bexport}.json — an agenty.export/v1 bundle (agenty flows import accepts it)`, true);
      return;
    }
    const delBtn = ev.target.closest('[data-bdel]');
    if (delBtn) {
      const name = delBtn.dataset.bdel;
      if (!confirm(`Delete ${name}? This cannot be undone.`)) return;
      delBtn.disabled = true;
      const r = await api('/api/flows/' + encodeURIComponent(name)
        + '?scope=' + encodeURIComponent(delBtn.dataset.bscope), { method: 'DELETE' });
      if (!r.ok) { delBtn.disabled = false; statusLine(listCard, (r.body && r.body.error) || `delete failed (${r.status})`, false); return; }
      if (builderSel.flow === name) builderSel = { flow: '', scope: '' };
      go('builder');
    }
  });
}

// -------------------------------------------------------------------- audit
// LOCA-251 (doop frames 57–59 on canvas MgQy45lKWS): the findings screen,
// the finding's detail & apply, and the schedule card — three views over one
// store. The sidebar badge reads the same unseen count the CLI's hint line
// reads, and the list marks everything seen exactly the way `agenty audit`
// does when it lists.
const AUDIT_TONE = { error: 'danger', warning: 'info', info: 'neutral' };

const fmtDur = (ms) => {
  if (!ms || ms <= 0) return '—';
  const s = Math.round(ms / 1000);
  if (s >= 60) return `${Math.floor(s / 60)}m ${s % 60}s`;
  return `${s}s`;
};

const fmtClock = (iso) => {
  if (!iso) return '—';
  const t = new Date(iso);
  return isNaN(t.getTime()) ? '—' : t.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
};

const fmtStamp = (iso) => {
  if (!iso) return '—';
  const t = new Date(iso);
  return isNaN(t.getTime()) ? '—' : t.toLocaleString();
};

async function auditFindings(mark, full) {
  const q = [];
  if (mark) q.push('mark=seen');
  if (full) q.push('full=1');
  const r = await api('/api/audit/findings' + (q.length ? '?' + q.join('&') : ''));
  if (!r.ok) throw new Error((r.body && r.body.error) || `findings failed (${r.status})`);
  return r.body;
}

// auditBadge fills the sidebar pill from the unseen count. Silent on failure:
// a screen that cannot read the store must not break the nav.
async function auditBadge() {
  const el = document.querySelector('[data-audit-badge]');
  if (!el) return;
  try {
    const d = await auditFindings(false, false);
    if (d.unseen > 0) { el.textContent = `${d.unseen} new`; el.hidden = false; }
    else el.hidden = true;
  } catch (e) { el.hidden = true; }
}

// auditScan runs one pass and reports it on the card that asked: the POST
// starts the subprocess (the same path the timer takes), the GET is polled
// until it finishes, then the screen re-renders from the store.
async function auditScan(cardEl, btn) {
  if (btn) btn.disabled = true;
  const r = await api('/api/audit/scan', { method: 'POST' });
  if (!r.ok && r.status !== 202) {
    statusLine(cardEl, (r.body && r.body.error) || `scan refused (${r.status})`, false);
    if (btn) btn.disabled = false;
    return;
  }
  statusLine(cardEl, 'scan running — the pass is agent-heavy and takes minutes…', true);
  for (let i = 0; i < 600; i++) { // ~20 min ceiling; the pass lock refuses a second pass anyway
    await new Promise((res) => setTimeout(res, 2000));
    const s = await api('/api/audit/scan');
    if (!s.ok) break;
    if (!s.body.running) {
      const why = s.body.reason ? ` — ${s.body.reason}` : '';
      statusLine(cardEl, `scan finished (exit ${s.body.exit_code})${why}`, s.body.exit_code === 0);
      break;
    }
  }
  auditBadge();
  go('audit');
}

// diffHtml colours a stored patch the way frame 58 shows it: added lines
// green, removed red, the diff's own header dim.
function diffHtml(text) {
  return (text || '').split('\n').map((line) => {
    let cls = '';
    if (line.startsWith('+')) cls = 'd-add';
    else if (line.startsWith('-')) cls = 'd-del';
    else if (line.startsWith('@@') || line.startsWith('---') || line.startsWith('+++')) cls = 'd-hdr';
    return cls ? `<span class="${cls}">${esc(line)}</span>` : esc(line);
  }).join('\n');
}

// auditMode is the in-screen view state: the list, one finding's detail, or
// the schedule. Deep links arrive as ?id= / ?view=schedule on the route.
let auditMode = { view: 'list', id: '' };

async function renderAudit(v) {
  // LOCA-253: the three audit faces only ever append to #view, so the shell's
  // "loading…" placeholder (appended by go()) used to survive on every audit
  // face, and opening a finding stacked the detail under the still-rendered
  // list. Clear #view once here, for the dispatch — the way every other
  // screen's renderer replaces the placeholder (renderSessions and friends).
  v.innerHTML = '';
  const q = new URLSearchParams(location.search);
  if (q.get('id')) auditMode = { view: 'detail', id: q.get('id') };
  else if (q.get('view') === 'schedule') auditMode = { view: 'schedule', id: '' };
  if (auditMode.view === 'detail') return renderAuditDetail(v);
  if (auditMode.view === 'schedule') return renderAuditSchedule(v);
  return renderAuditList(v);
}

function auditBack(v) {
  const back = h('<button class="crumb" type="button">‹ Audit</button>');
  back.addEventListener('click', () => { auditMode = { view: 'list', id: '' }; renderAudit(v); });
  v.appendChild(back);
}

function auditMetaLine(d) {
  const ls = d.last_scan || {};
  const parts = [`scan <b>${esc(fmtStamp(ls.started_at))}</b>`];
  if (ls.model) parts.push(`model <b>${esc(ls.model)}</b>`);
  if (ls.duration_ms) parts.push(`duration <b>${esc(fmtDur(ls.duration_ms))}</b>`);
  if (d.cadence && d.cadence.value) {
    parts.push(`cadence <b>${esc(d.cadence.value)}</b> (${esc(d.cadence.source)})`);
  }
  parts.push(`store <b>${esc(d.store)}/</b>`);
  return h(`<p class="audit-meta">${parts.join(' · ')}</p>`);
}

async function renderAuditList(v) {
  // the list marks everything seen, exactly the way `agenty audit` does —
  // the badge then clears on its next read.
  const d = await auditFindings(true, false);
  auditBadge();
  const head = screenHeader('Audit',
    'Once a day the framework audits its own setup — prompts, watchers, flows, endpoints, config — and records what it finds. Every fixable finding carries a stored git patch; the button applies exactly that patch, deterministically. No model runs at apply time.',
    (d.last_scan ? badge('ok', 'last scan ' + fmtClock(d.last_scan.started_at)) : badge('neutral', 'no scan yet')) +
    '<button class="btn btn-secondary btn-sm" id="au-scan" type="button">Scan now</button>');
  v.appendChild(head);
  v.appendChild(auditMetaLine(d));
  const c = d.counts || {};
  const grid = h('<div class="stat-grid"></div>');
  grid.appendChild(h(statCard('accent', 'NEW', c.new || 0, 'unseen since the last visit')));
  grid.appendChild(h(statCard('danger', 'ERROR', c.error || 0, 'broken — fix before it bites')));
  grid.appendChild(h(statCard('ink', 'WARNING', c.warning || 0, 'non-optimal — worth a look')));
  grid.appendChild(h(statCard('ok', 'INFO', c.info || 0, 'noticed, nothing to do')));
  v.appendChild(grid);

  const rows = (d.findings || []).map((f) => {
    const tone = AUDIT_TONE[f.severity] || 'neutral';
    const done = f.status === 'applied' || f.status === 'dismissed';
    const hasPatch = !!(f.action && f.action.patch);
    // LOCA-280 (doop frame 63): the area rides a chip beside the severity
    // badge; a bootstrap finding's meta names the filed setup task instead of
    // the patch story — its fix vehicle is a board task, not a stored patch.
    const isBoot = f.area === 'bootstrap';
    const meta = `found ${esc(fmtClock(f.ts))} · ${esc(f.status)}` +
      (isBoot
        ? (f.task ? ` · setup task ${esc(f.task)} filed` : ' · no setup task filed yet')
        : (hasPatch ? ' · patch stored' : ' · needs a human'));
    const acts = [];
    if (isBoot && f.task && !done) {
      acts.push(`<button class="btn btn-secondary btn-sm" data-au-task="${esc(f.id)}" type="button">View task</button>`);
    }
    if (hasPatch && !done) {
      acts.push(`<button class="btn btn-secondary btn-sm" data-au-apply="${esc(f.id)}" type="button">Apply fix</button>`);
    }
    if (!done) {
      acts.push(`<button class="btn btn-ghost btn-sm" data-au-dismiss="${esc(f.id)}" type="button">Dismiss</button>`);
    } else {
      acts.push(badge(done ? 'ok' : 'neutral', f.status));
    }
    return `<div class="find-row${done ? ' done' : ''}" data-au-open="${esc(f.id)}">
      <span class="badge badge-${tone} badge-dot">${esc(f.severity)}</span>
      <span class="area-chip${isBoot ? ' boot' : ''}">${esc(f.area)}</span>
      <div class="find-info"><span class="find-title">${esc(f.title)}</span>
        <span class="find-meta">${meta}</span></div>
      <div class="find-actions">${acts.join('')}</div>
    </div>`;
  }).join('');
  const cardEl = card('Findings', 'newest scan first — one row per finding; the detail and the stored patch open on the row',
    rows || '<p class="empty">No findings yet — run a scan to populate the store.</p>', { tight: true });
  v.appendChild(cardEl);

  v.querySelectorAll('[data-au-open]').forEach((row) => {
    row.addEventListener('click', (ev) => {
      if (ev.target.closest('button')) return; // the row's own actions win
      auditMode = { view: 'detail', id: row.dataset.auOpen };
      renderAudit(v);
    });
  });
  v.querySelectorAll('[data-au-apply]').forEach((btn) => btn.addEventListener('click', async () => {
    btn.disabled = true;
    const r = await api('/api/audit/apply', { method: 'POST', body: { id: btn.dataset.auApply } });
    if (r.ok) { auditBadge(); go('audit'); return; }
    // a stale patch changes nothing and says why: the row keeps its action
    // and the card carries the git output (frame 58's stale end state).
    statusLine(cardEl, (r.body && r.body.error) || `apply failed (${r.status})`, false);
    btn.disabled = false;
  }));
  v.querySelectorAll('[data-au-dismiss]').forEach((btn) => btn.addEventListener('click', async () => {
    btn.disabled = true;
    const r = await api('/api/audit/dismiss', { method: 'POST', body: { id: btn.dataset.auDismiss } });
    if (r.ok) { auditBadge(); go('audit'); return; }
    statusLine(cardEl, (r.body && r.body.error) || `dismiss failed (${r.status})`, false);
    btn.disabled = false;
  }));
  // LOCA-280: a bootstrap row's "View task" opens the finding's detail — the
  // filed setup task lives there (the task id is the link; no board proxy).
  v.querySelectorAll('[data-au-task]').forEach((btn) => btn.addEventListener('click', () => {
    auditMode = { view: 'detail', id: btn.dataset.auTask };
    renderAudit(v);
  }));
  $('#au-scan').addEventListener('click', () => auditScan(cardEl, $('#au-scan')));
}

async function renderAuditDetail(v) {
  auditBack(v);
  const d = await auditFindings(false, true);
  const f = (d.findings || []).find((x) => x.id === auditMode.id);
  if (!f) {
    v.appendChild(h(`<section class="card"><div class="card-body">
      <p class="err-text">No finding with that id — it may have rotated out of the store.</p>
    </div></section>`));
    return;
  }
  v.appendChild(screenHeader(f.title,
    `${esc(f.severity)} · ${esc(f.area)} · scan ${esc(f.scan_id)} · found ${esc(fmtStamp(f.ts))}`,
    badge(AUDIT_TONE[f.severity] || 'neutral', f.status)));
  const grid = h('<div class="card-grid"></div>');

  const left = card('What the scan found', 'what the scan saw, and the fix in words',
    `<p>${esc(f.detail)}</p>` +
    (f.action && f.action.text ? `<p class="audit-meta">fix: <b>${esc(f.action.text)}</b></p>` : ''));
  grid.appendChild(left);

  // LOCA-280: a bootstrap finding's fix vehicle is a filed board task, not a
  // stored patch — the detail says so and offers the dismissal instead of an
  // apply (frame 63's bootstrap row: View task / Dismiss, no Apply fix).
  if (f.area === 'bootstrap') {
    const bootRight = h('<div></div>');
    const taskBody = f.task
      ? `<p class="mono">${esc(f.task)}</p>` +
        '<p class="faint" style="margin-top:var(--space-2)">The setup task on the maintenance board is the fix vehicle: land it, and the next bootstrap pass records this finding applied. Dismissing means this project deliberately skips the prerequisite — the dismissal stands until the gap closes and re-emerges.</p>' +
        (f.status === 'applied' || f.status === 'dismissed' ? '' :
          '<div class="card-actions" style="margin-top:var(--space-3)">' +
          '<button class="btn btn-ghost btn-sm" id="au-dismiss" type="button">Dismiss</button></div>')
      : '<p class="empty">No setup task filed yet — `agenty bootstrap scan` files one for every open gap.</p>';
    bootRight.appendChild(card('The filed setup task', 'the board task this finding is tracked by', taskBody));
    grid.appendChild(bootRight);
    v.appendChild(grid);
    const bootDis = $('#au-dismiss');
    if (bootDis) bootDis.addEventListener('click', async () => {
      bootDis.disabled = true;
      const r = await api('/api/audit/dismiss', { method: 'POST', body: { id: f.id } });
      if (r.ok) { auditBadge(); go('audit'); return; }
      statusLine(grid, (r.body && r.body.error) || `dismiss failed (${r.status})`, false);
      bootDis.disabled = false;
    });
    return;
  }

  const right = h('<div></div>');
  const patchCard = card('Stored patch', 'a git-format diff, stored beside the finding; the button applies exactly this',
    f.action && f.action.patch
      ? `<pre class="code-block">${diffHtml(f.patch_text)}</pre>` +
        '<div class="card-actions" style="margin-top:var(--space-3)">' +
        `<button class="btn btn-primary btn-sm" id="au-apply" type="button">Apply fix</button>` +
        '<button class="btn btn-ghost btn-sm" id="au-dismiss" type="button">Dismiss</button></div>' +
        '<p class="faint" style="margin-top:var(--space-2)">Apply runs <span class="mono">git apply --check</span> first, then <span class="mono">git apply</span> in the framework repository; the finding is recorded applied and its row dims. The patch never runs a model.</p>'
      : '<p class="empty">This finding carries no patch — it needs a human.</p>');
  right.appendChild(patchCard);
  right.appendChild(card('End states', 'the two outcomes the click can produce',
    `<div class="endstate"><span class="badge badge-ok badge-dot">applied</span>
       <div class="end-body"><span class="end-title">Patch applied cleanly</span>
         <span class="end-note">the finding is recorded applied, its row dims and the badge drops</span></div></div>
     <div class="endstate"><span class="badge badge-danger badge-dot">stale</span>
       <div class="end-body"><span class="end-title">Patch no longer applies</span>
         <span class="end-note">--check failed at click time — the finding stays open, the action is offered again after the next scan</span></div></div>`));
  grid.appendChild(right);
  v.appendChild(grid);

  const applyBtn = $('#au-apply');
  if (applyBtn) applyBtn.addEventListener('click', async () => {
    applyBtn.disabled = true;
    const r = await api('/api/audit/apply', { method: 'POST', body: { id: f.id } });
    if (r.ok) { auditBadge(); go('audit'); return; }
    statusLine(patchCard, (r.body && r.body.error) || `apply failed (${r.status})`, false);
    applyBtn.disabled = false;
  });
  const disBtn = $('#au-dismiss');
  if (disBtn) disBtn.addEventListener('click', async () => {
    disBtn.disabled = true;
    const r = await api('/api/audit/dismiss', { method: 'POST', body: { id: f.id } });
    if (r.ok) { auditBadge(); go('audit'); return; }
    statusLine(patchCard, (r.body && r.body.error) || `dismiss failed (${r.status})`, false);
    disBtn.disabled = false;
  });
}

async function renderAuditSchedule(v) {
  auditBack(v);
  v.appendChild(screenHeader('Schedule & terminal',
    'The scan is a timer on this box, not a service elsewhere: daily by default, delayed while product work runs, and the same store feeds the CLI and the web UI. The terminal is the whole feature — the screen is a convenience over it.', ''));
  const grid = h('<div class="card-grid"></div>');

  const conf = await api('/api/config/audit');
  if (!conf.ok) throw new Error((conf.body && conf.body.error) || `config failed (${conf.status})`);
  const keys = conf.body.keys || {};
  const k = (name) => (keys[name] && keys[name].value) || '';
  const schedCard = card('Schedule', 'seeded once at install, edited in place, never overwritten',
    settingRow('Cadence', 'when the timer fires — a systemd OnCalendar expression; the default is 04:00 local',
      fieldInput('au-cadence', 'on calendar', k('AUDIT_ON_CALENDAR'), '', 'text')) +
    settingRow('Delay when busy', 'the idle gate reads the watcher\'s load samples; a scan never starts while product work runs',
      fieldInput('au-idle', 'idle samples', k('AUDIT_IDLE_SAMPLES'), '', 'text')) +
    settingRow('Retry interval', 'minutes between retries while the box stays busy',
      fieldInput('au-retry', 'retry minutes', k('AUDIT_RETRY_MIN'), '', 'text')) +
    settingRow('Retry window', 'bounded retry window while the box stays busy; 0 skips the scan',
      fieldInput('au-window', 'retry window (minutes)', k('AUDIT_RETRY_WINDOW_MIN'), '', 'text')) +
    settingRow('Run', 'one pass now — the same path the timer takes',
      '<button class="btn btn-secondary btn-sm" id="au-scan" type="button">Scan now</button>'),
    { foot: `<span class="faint">Settings live in <span class="mono">~/.config/agenty/audit.conf</span> — the same line-preserving writer as every other conf.</span>` });
  const saveBtn = h('<button class="btn btn-primary btn-sm" id="au-save" type="button">Save</button>');
  schedCard.querySelector('.card-actions').appendChild(saveBtn);
  grid.appendChild(schedCard);

  grid.appendChild(card('In the terminal', 'what the user types; the screen shows the same store',
    `<pre class="code-block"><span class="d-prompt">$ agenty audit</span>
error  watcher  stale maint target — gone dir   new
warning prompts  worker prompt 214 lines        new
warning flows    nightly-triage names removed tool  new
info    config   notify.conf has no recipients  seen
<span class="d-prompt">$ agenty audit apply 9f2c1e7b</span>
<span class="d-ok">applied 9f2c1e7b — git apply clean, finding recorded</span>

<span class="d-prompt">$ agenty watch --status</span>
… the decision table, as always …
3 new audit findings — agenty audit</pre>
    <p class="faint" style="margin-top:var(--space-2)"><span class="mono">--json</span> on any of them for scripting. The dim line under other commands is the only nudge the CLI ever gives.</p>`));
  v.appendChild(grid);

  $('#au-save').addEventListener('click', async () => {
    const btn = $('#au-save');
    btn.disabled = true;
    const body = {
      AUDIT_ON_CALENDAR: $('#au-cadence').value,
      AUDIT_IDLE_SAMPLES: $('#au-idle').value,
      AUDIT_RETRY_MIN: $('#au-retry').value,
      AUDIT_RETRY_WINDOW_MIN: $('#au-window').value,
    };
    const r = await api('/api/config/audit', { method: 'PUT', body });
    btn.disabled = false;
    if (!r.ok) { statusLine(schedCard, (r.body && r.body.error) || `save failed (${r.status})`, false); return; }
    const n = (r.body.changed || []).length;
    statusLine(schedCard, n ? `saved — ${n} knob${n === 1 ? '' : 's'} changed` +
      (r.body.backup ? ' (backup kept)' : '') : 'saved — nothing changed', true);
  });
  $('#au-scan').addEventListener('click', () => auditScan(schedCard, $('#au-scan')));
}


const renderers = {
  dashboard: renderDashboard,
  sessions: renderSessions,
  activity: renderActivity,
  daemon: renderDaemon,
  settings: renderSettings,
  overview: renderOverview,
  general: renderGeneral,
  setup: renderSetup,
  watcher: renderWatcher,
  'custom-watchers': renderCustomWatchers,
  mcp: renderMcp,
  tools: renderTools,
  agents: renderAgents,
  endpoints: renderEndpoints,
  notifications: renderNotifications,
  workflows: renderWorkflows,
  skills: renderSkills,
  builder: renderBuilder,
  audit: renderAudit,
};

// ------------------------------------------------------------------- boot
async function boot() {
  const screen = document.body.dataset.screen || '';
  let sess = null;
  try {
    const r = await fetch('/api/session', { credentials: 'same-origin' });
    if (r.ok) sess = await r.json();
  } catch (e) { /* offline to ourselves: fall through to login */ }
  if (!sess || !sess.ok) {
    if (screen) {
      // Keep the query string too: /ui/sessions?base=X is a deep link whose
      // target the re-login must return to, not just the screen name.
      try { sessionStorage.setItem('agenty.pending', location.pathname + location.search); } catch (e) {}
    }
    showLogin('');
    return;
  }
  showApp();
  // LOCA-137: the served document never carries the machine username (it
  // must not leak to an unauthenticated visitor); the signed-in sidebar
  // takes it from this probe. The line keeps its `<user> @ <host>` shape
  // (LOCA-45) — the host comes from the body's data attribute.
  const uname = sess.user || '';
  $('#sb-ava').textContent = uname ? uname.charAt(0).toUpperCase() : '';
  $('#sb-uname').textContent = uname + ' @ ' + (document.body.dataset.hostname || '');
  auditBadge(); // LOCA-251: the sidebar pill from the unseen count
  notifyStartDelivery(); // LOCA-126: in-tab delivery while this tab is open
  await go(renderers[screen] ? screen : 'overview');
}

// login + sign-out wiring (the shell is static; these listeners are global)
$('#login-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const errEl = $('#login-err');
  errEl.textContent = '';
  const btn = $('#login-btn');
  btn.disabled = true;
  try {
    const res = await api('/api/login', {
      method: 'POST',
      body: { username: $('#login-user').value, password: $('#login-pass').value },
    });
    if (res.ok && res.body.ok) {
      let pending = '/ui/overview';
      try {
        pending = sessionStorage.getItem('agenty.pending') || pending;
        sessionStorage.removeItem('agenty.pending');
      } catch (e) {}
      location.href = pending;
      return;
    }
    errEl.textContent = (res.body && res.body.error) || `sign-in failed (${res.status})`;
  } catch (e) {
    errEl.textContent = 'sign-in failed — ' + (e && e.message ? e.message : e);
  } finally {
    btn.disabled = false;
  }
});

$('#signout').addEventListener('click', async () => {
  try { await api('/api/logout', { method: 'POST' }); } catch (e) {}
  try { sessionStorage.removeItem('agenty.pending'); } catch (e) {}
  location.href = '/';
});

// LOCA-122: the phone shell's drawer. The topbar menu button slides the
// sidebar in; the scrim, a nav tap or Escape closes it again — a nav link is
// a full page load, so the drawer must not survive it into the next screen.
const navToggle = $('#nav-toggle');
function setNav(open) {
  document.body.classList.toggle('nav-open', open);
  navToggle.setAttribute('aria-expanded', open ? 'true' : 'false');
}
navToggle.addEventListener('click', () => {
  setNav(!document.body.classList.contains('nav-open'));
});
$('#nav-backdrop').addEventListener('click', () => setNav(false));
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') setNav(false); });
document.querySelectorAll('.nav-item').forEach((a) => {
  a.addEventListener('click', () => setNav(false));
});

boot();
})();