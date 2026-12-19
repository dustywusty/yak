// Yak viewer: a client of the Yak HTTP API, read-only by default, built only from
// spec/openapi.yaml, spec/schemas, spec/protocol.md and spec/p2-tasks.md.
// The read transport stays read-only; opt-in operator writes use a separate
// guarded transport under spec/operator-mode.md §4.
// All user content is inserted as text nodes, never as HTML.
//
// Views: #/ and #/b/<board>?ch=&t=&m=&v= (term.js, the default chat view,
// with Activity = feed.js), #/boards, and the skins #/board (also #/wall),
// #/forum (skins.js). Board data is kept live by the store in skin-kit.js.

import { parseWireJSON, stringifyWireJSON } from './wire-json.js';

import { installAppearance } from './viewer-appearance.js';
import { createFeed, listBoards } from './feed.js';
import { createLiveChanges } from './live-changes.js';
import { knowledgeRoute } from './knowledge-route.js';
import { createSkins } from './skins.js';
import { createTerm } from './term.js';
import { createChatComposer } from './chat-composer.js';
import { OperatorSession, allowedRequest, credentialRefusal } from './operator.js';
import { createOperatorUI } from './operator-ui.js';
import { h } from './skin-kit.js';

const TOKEN_KEY = 'yak-viewer-token';
const UNAUTHORIZED = 'The server rejected the token (401). Paste a valid token.';
const $ = (id) => document.getElementById(id);
const S = { token: null, me: null, abort: new AbortController(), operatorEnabled: false, local: false, serverDate: NaN, serverMono: 0 };
let session, operatorUI, chatComposer, logoutOutcome;

// ---------- HTTP ----------

class ApiError extends Error {
  constructor(status, problem) {
    super(problem.detail || problem.code || `HTTP ${status}`);
    this.status = status;
    this.problem = problem;
  }
}

async function api(method, path, params = {}, signal = S.abort.signal) {
  // Read-only guard: only GET, plus snapshot sessions (which are reads).
  if (method !== 'GET' && !(method === 'POST' && /^\/v1\/boards\/[^/]+\/snapshots$/.test(path)) && !(method === 'DELETE' && /^\/v1\/boards\/[^/]+\/snapshots\/[^/]+$/.test(path))) {
    throw new Error(`viewer is read-only: refusing ${method} ${path}`);
  }
  if (session?.active && !allowedRequest(method, path, session.me.credential.id)) throw new Error('Operator read route refused.');
  const url = new URL(path, location.origin);
  for (const [k, v] of Object.entries(params)) {
    if (v == null || v === '') continue;
    for (const x of [].concat(v)) url.searchParams.append(k, x);
  }
  const authSession = S.abort;
  let res;
  const started = performance.now();
  try {
    res = await fetch(url, {
      method,
      headers: { Authorization: `Bearer ${S.token}`, Accept: 'application/json' },
      signal,
      cache: 'no-store',
      credentials: 'omit',
    });
  } catch (e) {
    if (e.name === 'AbortError') throw e;
    throw new ApiError(0, { code: 'network', detail: 'network error' });
  }
  if (signal.aborted || authSession !== S.abort) throw new DOMException('Request canceled', 'AbortError');
  if (path === '/v1/server') { S.serverDate = Date.parse(res.headers.get('Date')); S.serverMono = started; }
  if (res.status === 204) return null;
  const body = await res.text().then(parseWireJSON).catch((e) => { if (res.ok) throw e; return {}; });
  // Cancellation can outlive fetch while the response body is being read.
  // An old 401 must not forget the token for a replacement view.
  if (signal.aborted || authSession !== S.abort) throw new DOMException('Request canceled', 'AbortError');
  if (!res.ok) {
    const err = new ApiError(res.status, body);
    // Connect handles its own rejection and associates it with the submitted field.
    if (res.status === 401 && S.me) needToken(UNAUTHORIZED);
    throw err;
  }
  return body;
}

// ---------- token ----------

function loadToken() {
  try { S.token = sessionStorage.getItem(TOKEN_KEY); } catch { S.token = null; }
}

function needToken(message, kind = 'error') {
  if (session?.ending) return;
  if (session?.active) { session.end({ unauthorized: true }); return; }
  operatorUI?.clear();
  chatComposer?.clear();
  document.body.removeAttribute('data-operator');
  closeDirectory();
  feed.stop();
  skins.endSession();
  term.endSession();
  S.abort.abort();
  S.abort = new AbortController();
  S.token = null; S.me = null; S.server = null;
  $('board-list').replaceChildren();
  try { sessionStorage.removeItem(TOKEN_KEY); } catch { /* storage blocked */ }
  showLogin(message, kind);
}

function setLoginFeedback(message, kind) {
  const token = $('token');
  if (kind === 'invalid') {
    token.setAttribute('aria-invalid', 'true');
    token.setAttribute('aria-describedby', 'login-error');
  } else {
    token.removeAttribute('aria-invalid');
    token.removeAttribute('aria-describedby');
  }
  for (const id of ['login-error', 'login-status']) {
    const visible = message && id === (kind === 'status' ? 'login-status' : 'login-error');
    $(id).hidden = !visible;
    $(id).textContent = visible ? message : '';
  }
}

function showLogin(message, kind) {
  show('login');
  renderTop();
  setStatus(null);
  $('banner').hidden = true;
  setLoginFeedback(S.local && message === UNAUTHORIZED ? 'Your local session has ended.' : message, kind);
  if (!S.local) $('token').focus();
}

// ---------- routing ----------

function parseRoute() {
  const [path, query = ''] = location.hash.slice(1).split('?');
  const q = new URLSearchParams(query);
  if (path === '/boards') return { view: 'boards' };
  if (path === '/dispatch') {
    history.replaceState(null, '', q.get('b') ? `#/b/${encodeURIComponent(q.get('b'))}` : '#/');
    return parseRoute();
  }
  if (path === '/irc') {
    history.replaceState(null, '', '#/forum' + (query ? '?' + query : ''));
    return parseRoute();
  }
  if (path === '/knowledge') return { view: 'skin', skin: 'knowledge', ...knowledgeRoute(q) };
  const skin = /^\/(board|wall|forum|map)$/.exec(path);
  if (skin) return { view: 'skin', skin: skin[1] === 'wall' ? 'board' : skin[1], board: q.get('b') || '', ch: q.get('ch') || '', agent: q.get('agent') || '', label: q.get('label') || '', t: q.get('t') || '', m: q.get('m') || '', task: q.get('task') || '', q: q.get('q') || '', state: q.get('state') || '' };
  const m = /^\/b\/([^/]+)$/.exec(path);
  if (!m) return { view: 'term', board: '', v: 'activity', key: 'activity' };
  // sub= and label= keep the meaning they had in the first board view:
  // sub=0 is the exact channel (default: the channel and its subchannels),
  // label= is a root-label filter (`key` or `key:value`, space-separated).
  const r = { view: 'term', board: decodeURIComponent(m[1]), ch: q.get('ch') || '', t: q.get('t') || '', m: q.get('m') || '',
    v: q.get('v') || '', sub: q.get('sub') !== '0', label: q.get('label') || '', q: q.get('q') || '' };
  // Search text (q) is left out of the key: typing it keeps the open view.
  r.key = [r.board, r.ch, r.t, r.v, r.sub, r.label].join('|');
  return r;
}

function href(r) {
  const q = new URLSearchParams();
  for (const k of ['ch', 't', 'm', 'v', 'label', 'q']) if (r[k]) q.set(k, r[k]);
  if (r.sub === false) q.set('sub', '0');
  const qs = q.toString();
  return `#/b/${encodeURIComponent(r.board)}${qs ? `?${qs}` : ''}`;
}

let directory;
function closeDirectory() {
  directory?.changes.dispose();
  directory = null;
}

function drawDirectory(boards) {
  if (!directory) return;
  // A periodic relist usually returns the same boards. Leave those links in
  // place so a keyboard user can continue through the directory.
  const before = directory.boards;
  directory.boards = new Map(boards.map(b => [b.id, b]));
  if (before && boards.length === before.size && [...before.values()].every((b, i) =>
    b.id === boards[i].id && b.name === boards[i].name && b.created_at === boards[i].created_at &&
    b.caller_is_board_admin === boards[i].caller_is_board_admin)) return;
  const list = $('board-list');
  const focused = list.contains(document.activeElement) && document.activeElement.closest('[data-live-board]')?.dataset.liveBoard;
  const rows = boards.map(b => h('li', { class: 'board-row', 'data-live-board': b.id },
    h('a', { href: href({ board: b.id }) },
      h('strong', {}, b.name),
      b.caller_is_board_admin && h('div', { class: 'muted' }, 'board admin'),
      h('div', { class: 'muted small' }, `created ${new Date(b.created_at).toLocaleString()}`))));
  list.replaceChildren(...(rows.length ? rows : [h('li', { class: 'muted' }, 'No visible boards.')]));
  if (focused) (list.querySelector(`[data-live-board="${CSS.escape(focused)}"] a`) || list.querySelector('a'))?.focus({ preventScroll: true });
}

function feedContext(rec) {
  return { S: { board: rec.board }, actor: id => rec.actors.get(id), refreshActors: rec.refreshActors, thread: id => ({ title: rec.titles.get(id) }) };
}

let navigation;
async function onRoute() {
  navigation?.abort();
  closeDirectory();
  navigation = new AbortController();
  const signal = AbortSignal.any([navigation.signal, S.abort.signal]);
  if (!S.token) {
    if (document.body.dataset.view !== 'login') showLogin();
    return;
  }
  try {
    if (!S.me) { S.me = await api('GET', '/v1/me', {}, signal); renderTop(); }
    feed.start();
    const r = parseRoute();
    if (r.view !== 'skin') skins.unmount();
    if (r.view !== 'term') term.unmount();
    feed.setVisible(r.view === 'term' && r.v === 'activity');
    show(r.view);
    if (r.view === 'term') return await term.mount(r, signal);
    if (r.view === 'skin') {
      // Knowledge links can address posts or tasks absent from a partial snapshot.
      if (r.skin === 'forum' && r.board && !r.t && (r.m || r.task)) {
        skins.unmount();
        const display = $('skin');
        display.replaceChildren(h('p', { class: 'pad', role: 'status' }, 'Opening reference…'));
        const collection = r.m ? 'messages' : 'tasks';
        try {
          const ref = await api('GET', '/v1/boards/' + encodeURIComponent(r.board) + '/' + collection + '/' + encodeURIComponent(r.m || r.task), {}, signal);
          if (signal.aborted) return;
          if (!ref.thread_id || ref.deleted) throw new Error('Unavailable');
          const params = new URLSearchParams({ b: r.board, t: ref.thread_id });
          if (r.m) params.set('m', r.m);
          else params.set('section', 'task');
          location.replace('#/forum?' + params);
        } catch (e) {
          if (!signal.aborted && e.status !== 401) display.replaceChildren(h('p', { class: 'pad', role: 'status' }, 'Reference unavailable. ',
            h('a', { href: '#/knowledge?b=' + encodeURIComponent(r.board) }, 'Return to Knowledge')));
        }
        return;
      }
      return await skins.mount(r);
    }
    const list = $('board-list');
    list.replaceChildren();
    setStatus(null);
    directory = { boards: null, changes: createLiveChanges($('boards'), $('board-change')) };
    try {
      await feed.refreshBoards();
    } catch (e) {
      if (!signal.aborted && e.status !== 401) {
        list.replaceChildren(h('li', { class: 'muted' }, 'Could not load boards. ',
          h('button', { type: 'button', onclick: onRoute }, 'Retry')));
      }
      return;
    }
  } catch (e) {
    if (e.name === 'AbortError' || e.status === 401) return;
    banner(e.status === 404 ? 'Board not found or not visible.' : `Error: ${e.message}`);
    if (e.status === 404) location.hash = '#/boards';
  }
}

// ---------- chrome ----------

function show(id) {
  if (bannerView && bannerView !== id) $('banner').hidden = true;
  for (const s of ['login', 'boards', 'skin', 'term']) $(s).hidden = s !== id;
  document.body.dataset.view = id;
  const chat = id === 'term';
  $('chat-footer').hidden = !chat;
  const slot = $(chat ? 'chat-appearance' : 'header-appearance');
  if (slot !== $('appearance').parentNode) slot.append($('appearance'));
  $('nav').hidden = id === 'login';
  $('knowledge-nav').hidden = !hasKnowledge();
  for (const a of $('nav').children) {
    const selected = a.dataset.view === id;
    a.classList.toggle('sel', selected);
    if (selected) a.setAttribute('aria-current', 'page');
    else a.removeAttribute('aria-current');
  }
}

function renderTop() {
  $('me').replaceChildren(S.me && S.token
    ? h('span', { title: `scopes: ${S.me.credential.scopes.join(', ')}` }, `@${S.me.actor.handle}`) : '');
  $('forget').hidden = !S.token;
  $('forget').textContent = session?.active ? 'Logout (revokes token everywhere)' : 'Forget token';
}

function setStatus(state) {
  if (!S.me || document.body.dataset.view === 'login') state = null;
  const el = $('status');
  el.hidden = !state;
  el.dataset.state = state || '';
  el.textContent = state || '';
}

let bannerTimer, bannerView;
function banner(text, view) {
  bannerView = view;
  $('banner').textContent = text;
  $('banner').hidden = false;
  clearTimeout(bannerTimer);
  bannerTimer = setTimeout(() => { $('banner').hidden = true; }, 8000);
}

const time = (ts) => h('time', { datetime: ts, title: `${ts} (UTC)` }, new Date(ts).toLocaleString());

// ---------- wiring ----------

$('login-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const v = $('token').value.trim();
  $('token').value = '';
  setLoginFeedback();
  if (!v || session?.ending) return;
  $('connect').disabled = true;
  try { await connect(v, $('operator-login').checked && S.operatorEnabled); }
  catch (e) { needToken(e.status === 401 ? UNAUTHORIZED : e.message, e.status === 401 ? 'invalid' : 'error'); }
  finally { $('connect').disabled = false; }
});

async function connect(token, operator, localSession) {
  S.token = token;
  S.me = null;
  const [me, server] = await Promise.all([api('GET', '/v1/me'), api('GET', '/v1/server')]);
  S.server = server;
  if (operator) {
    const why = credentialRefusal(me, server, S.serverDate);
    if (why) return needToken(why, 'invalid');
    if (localSession) {
      const actual = new Set(me.credential.board_ids);
      if (me.credential.board_ids.length !== localSession.boards.length || !localSession.boards.every(id => actual.has(id))) {
        return needToken('The local browser credential has a different set of boards than the session.');
      }
    }
    try { sessionStorage.removeItem(TOKEN_KEY); } catch { /* unavailable */ }
    S.me = me; session.start(me, server, S.serverDate, S.serverMono);
    document.body.dataset.operator = 'true';
    if (!server.capabilities?.includes('yak.credentials.restrictions')) banner("Warning: a stolen token could issue and revoke your credentials. This server has no credential restrictions.");
  } else {
    if (!me.credential.scopes.every((s) => s === 'read')) return needToken('A write credential requires operator mode. Use a read-only credential here.', 'invalid');
    S.me = me;
    try { sessionStorage.setItem(TOKEN_KEY, token); } catch { /* memory only */ }
  }
  if (localSession && (!location.hash || location.hash === '#/')) {
    const localBoard = localSession.home;
    // The local workspace seeds #general. Keep aggregate Chat available for
    // older or permission-limited boards where that room is unavailable.
    let ch = '';
    try {
      const page = await api('GET', `/v1/boards/${encodeURIComponent(localBoard)}/channels`);
      if (page.channels.some(c => c.path === 'general' && c.caller_capabilities?.includes('read'))) ch = 'general';
    } catch (e) { if (e.status === 401 || e.name === 'AbortError') throw e; }
    history.replaceState(null, '', href({ board: localBoard, ch }));
  }
  renderTop();
  await onRoute();
}

async function forget() {
  if (session?.ending) return;
  if (session?.active) {
    let cookieFailed = false;
    if (S.local) {
      try {
        const result = await fetch('/local/session', { method: 'DELETE', credentials: 'same-origin', cache: 'no-store', signal: AbortSignal.timeout(3000) });
        if (!result.ok) throw new Error();
      } catch {
        cookieFailed = true;
      }
    }
    logoutOutcome = { revoked: false, releaseFailed: false, cookieFailed };
    session.end();
    return;
  }
  needToken('Token forgotten from this tab.', 'status');
  history.replaceState(null, '', location.pathname);
}
$('forget').addEventListener('click', forget);

const feed = createFeed({ api, h, time, href, onTask: () => {}, onUnauthorized: () => needToken(UNAUTHORIZED), onError: banner,
  onBoards: drawDirectory,
  onBoardEvent: (ev, rec) => {
    if (directory?.boards?.has(rec.board.id)) directory.changes.record(ev, feedContext(rec));
  },
  onActivityEvent: (ev, rec) => term.activityEvent(ev, feedContext(rec)),
  onReset: id => {
    if (directory?.boards?.has(id)) directory.changes.clear();
    term.clearActivity();
  },
});
function writableChannel(channels, path, task = false) {
  if (!session?.active) return null;
  const scopes = task ? ['read', 'post', 'task_manage'] : ['read', 'post'];
  if (!scopes.every(s => session.me.credential.scopes.includes(s)) ||
      (task && !session.server.capabilities?.includes('yak.tasks'))) return null;
  return channels.find(c => (!path || path === c.path) && scopes.every(s => c.caller_capabilities?.includes(s)));
}
const hasKnowledge = () => !!S.server?.capabilities?.includes('yak.knowledge');
const hasLinks = () => !!S.server?.capabilities?.includes('yak.links');
const changeReply = (board, link, body, key) => write('POST', `/v1/boards/${encodeURIComponent(board)}/links/${encodeURIComponent(link)}/reply`, body, { 'Idempotency-Key': key });
const skins = createSkins({ api, setStatus, hasKnowledge, hasLinks, changeReply, writableChannel,
 onUnauthorized: () => needToken(UNAUTHORIZED) });
const term = createTerm({
  api, readBoards: signal => listBoards(api, signal), href, setStatus, hasKnowledge, hasLinks, changeReply, writableChannel,
  composeChat: destination => chatComposer.render(destination), onUnauthorized: () => needToken(UNAUTHORIZED), onForget: forget, liveEl: $('live'),
  onBoardUnavailable: (boardId) => {
    const r = parseRoute();
    if (r.view !== 'term' || (r.board && r.board !== boardId)) return;
    setStatus(null);
    banner('Board not found or not visible.', 'boards');
    location.replace('#/boards');
  },
});

window.addEventListener('hashchange', () => {
  if (location.hash.startsWith('#local=')) {
    if (S.local) {
      // A fresh launch can include boards added since this tab signed in.
      location.reload();
      return;
    }
    takeLocalLaunch();
  }
  onRoute();
});
window.addEventListener('pageshow', e => {
  if (e.persisted && S.local) location.reload();
});
// Raw operator transport is separate from the viewer's read transport.
// It always passes through the same exact allowlist and owns no stored token.
async function write(method, path, body, headers = {}, options = {}) {
  if (!S.operatorEnabled || !session.active || !allowedRequest(method, path, session.me.credential.id)) throw new Error('Operator route refused.');
  if (method === 'PATCH' && /\/tasks\/[^/]+$/.test(path) && (!body || Object.keys(body).length !== 1 || typeof body.direct_action_required !== 'boolean')) throw new Error('Operator task patches may only change direct_action_required.');
  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 10000);
  try {
    const requestMono = performance.now();
    const res = await fetch(path, { method, headers: { ...headers, Authorization: `Bearer ${S.token}`, Accept: 'application/json', ...(body != null ? { 'Content-Type': 'application/json' } : {}) }, body: body == null ? undefined : stringifyWireJSON(body, path.endsWith('/reply') ? 'revision' : 'expect_brief_revision'), credentials: 'omit', cache: 'no-store', signal: controller.signal, ...options });
    if (!res.ok) {
      // A known HTTP rejection stays known even if its problem body is lost.
      const problem = await res.text().then(parseWireJSON).catch(() => null);
      throw new ApiError(res.status, problem && typeof problem === 'object' ? problem : { code: 'http_error', detail: `HTTP ${res.status}` });
    }
    // Successful JSON bodies are part of the write result. Losing one leaves
    // the outcome uncertain, so perform() must retain this intent's receipt.
    const result = res.status === 204 ? null : await res.text().then(parseWireJSON);
    if (path.endsWith('/renew') && result && typeof result === 'object') {
      Object.defineProperty(result, '__responseTiming', { value: { serverDate: Date.parse(res.headers?.get('Date')), requestMono } });
    }
    return result;
  } catch (e) {
    if (e instanceof ApiError) throw e;
    throw new ApiError(0, { code: 'network', detail: 'Request outcome unknown. Retry this same intent.' });
  } finally { clearTimeout(timeout); }
}
// Only a completed self-revoke confirms global logout. Release and revoke
// have independent outcomes, including when the server rejects the credential.
async function sendOperatorRequest(method, path, ...args) {
  const outcome = session.ending && logoutOutcome;
  const revoke = outcome && method === 'DELETE' && path === `/v1/credentials/${session.me.credential.id}`;
  try {
    const result = await write(method, path, ...args);
    if (revoke) outcome.revoked = true;
    return result;
  } catch (error) {
    if (outcome && path.endsWith('/release')) outcome.releaseFailed = true;
    throw error;
  }
}

session = new OperatorSession({ send: sendOperatorRequest, changed: () => {
  operatorUI?.update();
  chatComposer?.update();
  const el = $('operator-session'); el.hidden = !session.active;
  if (session.active) {
    const c = session.me.credential;
    if (S.local) {
      $('local-identity').textContent = `Local board · @${session.me.actor.handle}`;
      const warning = [session.notice, session.idleLeft() <= 60000 ? 'Signing out in less than a minute due to inactivity.' :
        session.lifeLeft() <= 300000 ? 'Your session expires in less than five minutes.' : ''].filter(Boolean).join(' ');
      const notice = $('local-notice');
      if (notice.textContent !== warning) notice.textContent = warning;
      notice.hidden = !warning;
    }
    $('operator-identity').textContent = `@${session.me.actor.handle} (${session.me.actor.kind}) · boards ${c.board_ids.join(', ')} · scopes ${c.scopes.join(', ')} · expires in ${Math.max(0, Math.ceil(session.lifeLeft() / 60000))} min · idle ${Math.max(0, Math.ceil(session.idleLeft() / 1000))} s${session.idleLeft() <= 60000 ? ' · idle logout in less than 60 seconds' : ''}${session.notice ? ` · ${session.notice}` : ''}`;
  } else if (S.me && document.body.dataset.operator) {
    if (logoutOutcome) {
      const { revoked, releaseFailed, cookieFailed } = logoutOutcome;
      logoutOutcome = null;
      let message = revoked ? (S.local ? 'Signed out of this board.' : 'Logged out. Token revoked everywhere.') :
        'Logged out of this tab. Token revocation is unconfirmed.';
      if (releaseFailed) message += ' Claim release failed. Its lease will lapse.';
      if (cookieFailed) message += ' The browser session cookie could not be closed. Clear site data to finish signing out.';
      needToken(message, revoked && !releaseFailed && !cookieFailed ? 'status' : 'error');
    } else {
      const expired = session.lifeLeft() <= 0 || session.idleLeft() <= 0;
      needToken(expired ? ['Operator session timed out.', session.notice].filter(Boolean).join(' ') : UNAUTHORIZED);
    }
  }
} });
operatorUI = createOperatorUI({ session, read: api, route: parseRoute });
chatComposer = createChatComposer(session, operatorUI);
$('operator-tools').addEventListener('click', () => operatorUI.open());
$('operator-logout').addEventListener('click', forget);
for (const event of ['keydown', 'pointerdown', 'touchstart']) document.addEventListener(event, () => session.input(), { passive: true, capture: true });
// end's keepalive path dispatches synchronously before clearing the token.
window.addEventListener('pagehide', () => {
  if (!session.active || session.ending) return;
  logoutOutcome = { revoked: false, releaseFailed: false };
  session.end({ keepalive: true });
});
window.addEventListener('yak-operator-open', (e) => operatorUI.open(e.detail || parseRoute()));
function takeLocalLaunch() {
  if (!location.hash.startsWith('#local=')) return null;
  const key = new URLSearchParams(location.hash.slice(1)).get('local');
  history.replaceState(null, '', location.pathname + location.search);
  return { key };
}

async function exchangeLocal(launch) {
  try {
    const response = await fetch('/local/session', { method: 'POST', credentials: 'same-origin', cache: 'no-store',
      headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(launch || {}) });
    if (response.status === 401) throw new Error('This browser needs a fresh launch link.');
    if (!response.ok) throw new Error('Yak could not start the browser session. Check the terminal and try again.');
    const { token, board_id: home, board_ids: boards = [home] } = await response.json();
    if (typeof token !== 'string' || !token || !Array.isArray(boards) || !boards.includes(home) ||
        !boards.every(id => typeof id === 'string' && id.trim()) || new Set(boards).size !== boards.length) {
      throw new Error('Yak returned an invalid local browser session.');
    }
    await connect(token, true, { home, boards });
  } catch (e) { needToken(e.message); }
}

async function boot() {
  // Strip the launch key before the first network request.
  const launch = takeLocalLaunch();
  installAppearance($('color-theme'));
  try {
    const config = await (await fetch('/viewer-config', { cache: 'no-store' })).json();
    S.operatorEnabled = config.operator === true;
    S.local = config.local === true && S.operatorEnabled;
  } catch { /* default read-only */ }
  $('operator-option').hidden = !S.operatorEnabled;
  if (S.local) {
    document.body.dataset.local = 'true';
    $('operator-tools').textContent = 'Board actions';
    $('operator-logout').textContent = 'Sign out';
    const identity = $('operator-identity');
    const details = h('details', { id: 'local-access' }, h('summary', {}, 'Session details'), identity);
    $('operator-session').prepend(h('strong', { id: 'local-identity' }), details, h('span', { id: 'local-notice', role: 'status', hidden: true }));
    $('login-title').textContent = 'Open your local board';
    $('login-help').textContent = 'Run yak up in your terminal and open the fresh link it prints.';
    $('login-form').hidden = true;
    return exchangeLocal(launch);
  }
  loadToken();
  // Only credentials validated as read-only may be restored from older viewers.
  if (S.token) {
    try {
      const [me, server] = await Promise.all([api('GET', '/v1/me'), api('GET', '/v1/server')]);
      if (!me.credential.scopes.every(s => s === 'read')) return needToken('Stored token was not read-only. Paste a short-lived operator token to enter operator mode.');
      S.me = me; S.server = server; renderTop();
    }
    catch { return needToken(UNAUTHORIZED); }
  }
  onRoute();
}
boot();
