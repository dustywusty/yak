import { themeOptions, watchTheme } from '../shared/appearance.js'
import { createLiveChanges } from '../shared/live-changes.js'
import { OperatorSession, credentialRefusal } from '../shared/operator.js'
import { clock, createStore } from '../shared/skin-kit.js'
import { apiOrigin, encodeRoute, isLocalOrigin } from '../routes.mjs'

const $ = id => document.getElementById(id)
const canceled = () => new DOMException('Session changed', 'AbortError')
const say = text => { $('status').textContent = text }
let workspace
let endpoint = null
let probe = null
let reachable = false
let account = null
let view = null
let savingPreferences = Promise.resolve()
let savingDisconnect = Promise.resolve(true)
const localHelp = 'Couldn’t open your local board. Run yak up with the current Yak CLI, then select Open local board.'

// An Orca frame uses the plugin's private store, shared by its workspaces.
// Apply changes immediately, including when the host store is unavailable.
function initAppearance() {
  const picker = $('appearance')
  const key = 'yak-color-theme'
  picker.replaceChildren(...themeOptions.map(([id, label]) => new Option(label, id)))
  const theme = watchTheme({onChange: choice => { picker.value = choice }})

  let revision = 0
  let saving = Promise.resolve()
  async function restore() {
    const read = ++revision
    try {
      await saving
      const saved = await orca.storage.get(key)
      if (read !== revision) return
      theme.set(saved)
    } catch { /* Keep this frame's selected palette. */ }
  }
  picker.addEventListener('change', () => {
    revision++
    const choice = picker.value
    theme.set(choice)
    saving = saving.then(() => orca.storage.set(key, choice)).catch(() => {})
  })
  orca.storage?.onDidChange?.(change => { if (change.key === key) void restore() })
  void restore()
}
initAppearance()

function clearBoardContent(v) {
  v?.reader?.abort()
  clearTasks(v)
  $('channel').replaceChildren()
  $('threads').replaceChildren()
  $('messages').replaceChildren()
  $('subject').textContent = ''
  delete $('subject').dataset.liveThread
  delete $('compose-heading').dataset.liveThread
  delete $('compose-heading').dataset.liveChannel
  $('empty').textContent = ''
  $('composer').hidden = true
  $('detail').hidden = true
  $('new-thread').hidden = true
  $('reply').hidden = true
}

function forgetBoard() {
  view?.store?.stop()
  view?.changes.dispose()
  clearBoardContent(view)
  showListMode(false)
  view = null
  $('sync').textContent = ''
  $('composer').reset()
  $('body').readOnly = $('title').readOnly = false
  $('list').hidden = false
  $('board').disabled = $('channel').disabled = false
}

// On navigation, discard the local session. Sign-out and page close separately
// revoke a validated human credential against its original endpoint.
function forget(message = '') {
  const previous = account
  account = null
  previous?.controller.abort()
  forgetBoard()
  if (previous?.operator?.active && !previous.operator.ending) void previous.operator.end({ unauthorized: true })
  if (previous?.credential) previous.credential = ''
  $('actor').textContent = ''
  $('session-note').hidden = true
  $('session-note').textContent = ''
  $('board').replaceChildren()
  $('board-view').hidden = true
  showOpening(false)
  $('connect').reset()
  $('server-address').disabled = false
  $('credential').removeAttribute('aria-invalid')
  $('sign-in').disabled = !reachable
  say(message)
}

function showOpening(opening) {
  $('opening').hidden = !opening
  $('login').hidden = opening || !$('board-view').hidden
  if (opening) reachable = false
}

function loginState(ready, message, action = '') {
  showOpening(false)
  reachable = ready
  $('server-status').textContent = message
  $('check-server').hidden = !action
  $('check-server').textContent = action
  $('connect').hidden = !ready
  $('sign-in').disabled = !ready || !!account
  $('open-local').hidden = !ready || !isLocalOrigin(endpoint)
  $('local-guide').hidden = !isLocalOrigin(endpoint)
}

async function checkServer(openLocal = false) {
  probe?.abort()
  const current = probe = new AbortController()
  if (workspace === null) return loginState(false, 'Select an Orca workspace to connect.')
  if (workspace === undefined || endpoint === null) return showOpening(true)
  let origin
  try { origin = apiOrigin(endpoint) } catch {
    $('server-address').value = ''
    return loginState(false, 'Enter the address of your Yak server.', 'Use this server')
  }
  $('server-address').value = origin
  if (isLocalOrigin(endpoint)) showOpening(true)
  else loginState(false, 'Checking the server…')
  const a = {workspace, endpoint}
  let discovery
  try {
    discovery = unpack(await orca.plugin.request('yak.request', {op: 'server', endpoint}, {signal: current.signal, timeoutMs: 10000}))
    if (current.signal.aborted) return
    const {protocol} = discovery.data || {}
    if (protocol?.name !== 'yak' || !protocol.versions?.includes('1')) {
      return loginState(false, 'This address did not return a Yak v1 server. Check the address.', 'Check again')
    }
  } catch {
    if (!current.signal.aborted) loginState(false, isLocalOrigin(endpoint)
      ? 'Couldn’t reach your local board. Run yak up in a terminal, then check again.'
      : 'Couldn’t reach Yak. Check that the server is running or enter another address.', 'Check again')
    return
  }
  if (!isLocalOrigin(a.endpoint)) return loginState(true, '')
  try {
    a.prefKey = await preferenceKey(a)
    await savingDisconnect
    const disconnected = await orca.storage.get(a.prefKey + '-disconnected').catch(() => true)
    current.signal.throwIfAborted()
    if (disconnected && !openLocal) return loginState(true, 'Select Open local board to connect.')
    if (disconnected) setDisconnected(a, false)
    const valid = () => !current.signal.aborted
    await verifyContext(valid)
    const session = await orca.plugin.request('yak.request', {op: 'localSession', endpoint: a.endpoint}, {signal: current.signal, timeoutMs: 30000})
    await verifyContext(valid)
    a.localBoard = unpack(session).data?.board_id
    if (typeof a.localBoard !== 'string' || !a.localBoard) throw Error('Missing local board')
    await connectAccount(a, discovery)
  } catch {
    if (!current.signal.aborted) loginState(true, localHelp)
  }
}

$('open-local').onclick = () => { if (!account) void checkServer(true) }
$('server-address').oninput = () => {
  probe?.abort()
  $('connect').reset()
  say('')
  loginState(false, 'Use your local Yak address or a team HTTPS address.', 'Use this server')
}
$('server-form').onsubmit = async event => {
  event.preventDefault()
  if (account) return
  let next
  try {
    const value = $('server-address').value.trim()
    next = apiOrigin(value)
    if (next.startsWith('http:') && !isLocalOrigin(value)) throw Error('Invalid local address')
  } catch {
    loginState(false, 'Enter the local board or team HTTPS address without a path.', 'Use this server')
    $('server-address').focus()
    return
  }
  if (next === endpoint) return checkServer()
  const current = probe = new AbortController()
  loginState(false, 'Saving the server address…')
  try {
    await orca.host.call('settings.set', { key: 'apiUrl', value: next })
    if (!current.signal.aborted) await readSetting()
  } catch {
    if (!current.signal.aborted) loginState(false, 'Couldn’t save the address. Try again or set Yak server URL in Orca’s plugin settings.', 'Try again')
  }
}
for (const id of ['local-guide','server-guide']) {
  $(id).onclick = async event => {
    event.preventDefault()
    try { await orca.host.call('shell.openExternal', {url: $(id).href}) }
    catch { say('You can find setup instructions in the Yak README.') }
  }
}
function setWorkspace(context) {
  const next = context?.workspaceId || null
  if (workspace !== next) {
    workspace = next
    forget()
    void checkServer()
  }
}
function setEndpoint(value) {
  const next = typeof value === 'string' ? value : ''
  if (next !== endpoint) {
    endpoint = next
    forget()
    void checkServer()
  }
}
let receivedWorkspace = false
orca.on('workspace.changed', ({ context }) => { receivedWorkspace = true; setWorkspace(context) })
void orca.host.call('workspace.readContext', {}).then(context => {
  if (!receivedWorkspace) setWorkspace(context)
}).catch(() => { if (!receivedWorkspace) setWorkspace(null) })
let settingRead = 0
async function readSetting() {
  const sequence = ++settingRead
  try {
    const value = await orca.settings.get('apiUrl')
    if (sequence === settingRead) setEndpoint(value)
  } catch { if (sequence === settingRead) setEndpoint('') }
}
orca.settings.onDidChange(readSetting)
void readSetting()

// Compare the current host context as well as object identity. A round trip to
// another workspace and back invalidates the original account permanently.
async function verifyContext(valid) {
  if (!valid()) throw canceled()
  const current = await Promise.all([orca.host.call('workspace.readContext', {}), orca.settings.get('apiUrl')])
  if (!valid()) throw canceled()
  setWorkspace(current[0])
  setEndpoint(current[1])
  if (!valid()) throw canceled()
}
async function checkAccount(a) {
  try { await verifyContext(() => account === a) }
  catch {
    if (account === a) forget('Orca could not verify the workspace. Reconnect to continue.')
    throw canceled()
  }
}

function packet(a, method, path, params = {}, body, headers = {}) {
  const query = Object.fromEntries(Object.entries(params).filter(([,v]) => v != null && v !== ''))
  const input = {
    ...(a.localBoard ? {auth: 'local', board: a.localBoard} : {credential: a.credential}),
    ...encodeRoute(method, path), endpoint: a.endpoint,
    params: query, headers, ...(body == null ? {} : { body }),
  }
  if (new TextEncoder().encode(JSON.stringify(input)).byteLength > 64 * 1024) {
    throw Object.assign(new Error('This request is too large for the sidebar. Shorten the message and try again.'), { status: 413 })
  }
  return input
}
function unpack(result) {
  if (result.status < 200 || result.status >= 300) {
    const problem = result.data || {}
    throw Object.assign(new Error(problem.detail || problem.code || 'Yak returned HTTP ' + result.status), {
      status: result.status, problem,
    })
  }
  return result
}
async function request(a, method, path, { params, body, headers, signal } = {}) {
  await checkAccount(a)
  signal = signal ? AbortSignal.any([signal, a.controller.signal]) : a.controller.signal
  signal.throwIfAborted()
  const input = packet(a, method, path, params, body, headers)
  const result = await orca.plugin.request('yak.request', input, { timeoutMs: 30000, signal })
  signal.throwIfAborted()
  await checkAccount(a)
  if (a.localBoard && (result.status === 401 || ['local_session_unavailable','local_session_changed'].includes(result.data?.code))) {
    forget()
    loginState(true, localHelp)
    throw canceled()
  }
  if (result.status === 401 && a.me) {
    forget('Your credential expired or was revoked.')
    throw canceled()
  }
  return unpack(result)
}

function startOperator(a, me, server, date, started) {
  const op = new OperatorSession({
    send: async (method, path, body, headers) => {
      if (method === 'DELETE' && path === '/v1/credentials/' + me.credential.id) {
        // Dispatch synchronously on pagehide while the frame can still reach the worker.
        const pending = orca.plugin.request('yak.request', packet(a, method, path, {}, body, headers))
        if (account === a) forget('Ending session…')
        try {
          const result = unpack(await pending)
          if (!account && workspace === a.workspace && endpoint === a.endpoint) say('Signed out.')
          return result.data
        } catch (error) {
          if (!account && workspace === a.workspace && endpoint === a.endpoint) say('Disconnected. Revocation could not be confirmed.')
          throw error
        }
      }
      const target = view, form = target?.form
      const result = await request(a, method, path, { body, headers })
      if (form?.kind === 'new' && view === target && target.form === form) {
        const created = result.data?.thread
        if (!created?.id || created.board_id !== target.board || created.channel_path !== form.channel) {
          throw new Error('Thread receipt unavailable.')
        }
        form.created = created
      }
      return result.data
    },
    changed() {
      if (account !== a) return
      if (!op.active) { forget(op.notice || 'Session ended. Connect with a fresh token.'); return }
      const message = op.idleLeft() < 60000 ? 'Your session will end after 15 minutes of inactivity.' : a.operatorWarning || ''
      $('session-note').textContent = message
      $('session-note').hidden = !message
    },
  })
  a.operator = op
  op.start(me, server, date, started)
}
function preferenceKey(a) {
  // Orca storage keys are bounded. Keep the full endpoint/workspace pair in
  // the hash input so identically named repos can select different boards.
  return crypto.subtle.digest('SHA-256', new TextEncoder().encode(JSON.stringify([a.endpoint, a.workspace])))
    .then(bytes => 'board-' + Array.from(new Uint8Array(bytes), n => n.toString(16).padStart(2, '0')).join(''))
}
function setDisconnected(a, value) {
  // A last channel write from another frame must never change explicit sign-out.
  savingDisconnect = orca.storage.set(a.prefKey + '-disconnected', value).then(() => true, () => false)
  return savingDisconnect
}

function rejectBrowserLink(value) {
  if (!/^https?:\/\//i.test(value) && !value.includes('#local=') &&
      !(isLocalOrigin(endpoint) && /^[a-z2-7]{52}$/.test(value))) return false
  $('credential').value = ''
  $('credential').setAttribute('aria-invalid', 'true')
  say(isLocalOrigin(endpoint)
    ? 'That value belongs to the browser link from yak up. Choose Open local board here, or enter a sidebar token to post.'
    : 'Open the sign-in link in your browser. Enter the sidebar token issued for this server here.')
  $('credential').focus()
  return true
}
$('credential').oninput = () => {
  $('credential').removeAttribute('aria-invalid')
  say('')
  rejectBrowserLink($('credential').value.trim())
}
$('connect').onsubmit = event => {
  event.preventDefault()
  if (account || !workspace || !reachable) return
  const credential = $('credential').value.trim()
  if (!credential || rejectBrowserLink(credential)) return
  void connectAccount({workspace, endpoint, credential})
}
async function connectAccount(a, localDiscovery) {
  a.controller = new AbortController()
  account = a
  $('connect').reset()
  $('credential').removeAttribute('aria-invalid')
  $('server-address').disabled = true
  $('sign-in').disabled = true
  if (!a.localBoard) say('Connecting…')
  try {
    const started = performance.now()
    const [identity, discovery] = await Promise.all([
      request(a, 'GET', '/v1/me'), localDiscovery || request(a, 'GET', '/v1/server'),
    ])
    await checkAccount(a)
    const me = a.me = identity.data
    const server = discovery.data
    $('show-tasks').hidden = !server.capabilities?.includes('yak.tasks')
    a.canReadBriefs = server.capabilities?.includes('yak.tasks.briefs')
    const date = Date.parse(discovery.date)
    if (!a.localBoard) {
      const refusal = credentialRefusal(me, server, date)
      if (!refusal) {
        if (!server.capabilities?.includes('yak.credentials.restrictions')) {
          a.operatorWarning = 'This server does not support credential management restrictions.'
        }
        startOperator(a, me, server, date, started)
      } else if (!(me.credential?.scopes?.length === 1 && me.credential.scopes[0] === 'read')) {
        throw new Error(refusal)
      }
    }
    clock.limits.max_wait_ms = Math.min(server.limits?.max_wait_ms ?? 10000, 10000)
    clock.limits.max_page_size = Math.min(server.limits?.max_page_size ?? 16, 16)
    const boards = []
    let token
    do {
      const { data } = await request(a, 'GET', '/v1/boards', { params: { page_token: token, limit: 16 } })
      boards.push(...data.boards.filter(b => !a.localBoard || b.id === a.localBoard))
      token = data.next_page_token
    } while (token)
    if (a.localBoard && !boards.length) throw Error('Local board unavailable')
    a.prefKey ??= await preferenceKey(a)
    await savingPreferences
    const saved = await orca.storage.get(a.prefKey).catch(() => null)
    await checkAccount(a)
    if (a.localBoard) loginState(true, '')
    $('actor').textContent = '@' + me.actor.handle + (a.operator && me.credential.scopes.includes('post') ? '' : ' · Read only')
    $('disconnect').textContent = a.operator ? 'Revoke & sign out' : 'Disconnect'
    $('disconnect').title = a.operator ? 'Revoke this access token everywhere it is used' : 'Disconnect this workspace from the board'
    $('board').replaceChildren(...boards.map(b => new Option(b.name, b.id)))
    $('login').hidden = true
    $('board-view').hidden = false
    say('')
    if (!boards.length) {
      $('list').hidden = true
      $('board').disabled = $('channel').disabled = true
      say('No boards are visible to this token. Ask your board administrator for read access.')
      return
    }
    a.filters = saved?.filters && typeof saved.filters === 'object' ? saved.filters : {}
    const lastBoard = saved?.board || saved
    if (boards.some(b => b.id === lastBoard)) {
      $('board').value = lastBoard
      a.lastChannel = saved?.channel
    }
    selectBoard()
  } catch (error) {
    if (account !== a) return
    if (a.localBoard) {
      forget()
      loginState(true, localHelp)
    } else if (error.status === 401) {
      forget('Yak rejected this token. Paste a fresh token for this server.')
      $('credential').setAttribute('aria-invalid', 'true')
      $('credential').focus()
    } else {
      forget(error.message)
      if (error.problem?.code === 'transport_unavailable') {
        say('')
        void checkServer()
      }
    }
  }
}

$('disconnect').onclick = async () => {
  const a = account
  if (!a) return
  let saved
  if (isLocalOrigin(a.endpoint)) {
    saved = setDisconnected(a, true)
    loginState(true, 'Local board disconnected.')
  }
  if (a.operator?.active) {
    if (a.operator.ending) return
    say('Signing out…')
    await a.operator.end()
  } else forget()
  if (saved && !await saved && !account && workspace === a.workspace && endpoint === a.endpoint) {
    say('Disconnected for now. Orca could not save this preference for the next time you open the sidebar.')
  }
}
window.addEventListener('pagehide', () => {
  probe?.abort()
  const op = account?.operator
  if (op?.active) void op.end({ keepalive: true })
  forget()
})
for (const type of ['pointerdown', 'keydown', 'input']) {
  document.addEventListener(type, event => { if (event.isTrusted) account?.operator?.input() })
}

function remember(v) {
  const key = v.a.prefKey, value = {board: v.board, channel: v.channel, filters: v.a.filters}
  savingPreferences = savingPreferences.then(() => orca.storage.set(key, value)).catch(() => {})
}
function selectBoard() {
  const a = account, board = $('board').value
  if (!a || !board || view?.pending) return
  const mode = view?.mode || 'threads'
  forgetBoard()
  showListMode(mode === 'tasks')
  say('')
  const v = view = { a, board, base: '/v1/boards/' + encodeURIComponent(board), ready: false, channel: a.lastChannel || '', thread: '', form: null, pending: null, reader: null, listScroll: 0, mode, brief: null }
  v.filters = boardFilters(a, board)
  v.changes = createLiveChanges($('board-view'), $('activity'))
  v.store = createStore({
    boardId: board, syncServerClock: async () => {},
    api: async (method, path, params = {}, signal) => {
      if (view !== v) throw canceled()
      const { data } = await request(a, method, path, { params, signal })
      if (view !== v) throw canceled()
      return data
    },
    onChange: () => { if (view === v && v.ready) render(v) },
    onEvent: event => { if (view === v && v.ready) v.changes.record(event, v.store) },
    onStatus: status => {
      if (view !== v) return
      const wasReady = v.ready
      if (status === 'live') v.ready = true
      if (status === 'resyncing' || status === 'unavailable') {
        v.ready = false
        v.changes.clear()
        clearBoardContent(v)
      }
      $('sync').textContent = ({
        live: '', resyncing: 'Syncing board…', unavailable: 'Checking board access…', reconnecting: 'Reconnecting…',
      })[status] || ''
      if (!wasReady && v.ready) render(v)
    },
    onBoardUnavailable: () => { if (view === v) forget('This board is no longer available. Reconnect to select a board.') },
    onUnauthorized: () => { if (view === v) forget('Your credential expired or was revoked.') },
  })
  a.lastChannel = null
  remember(v)
}
$('board').onchange = selectBoard

function canPost(v) {
  const op = v.a.operator
  if (!v.ready || !op?.active || op.ending || op.lifeLeft() <= 0 || op.idleLeft() <= 0) return false
  const c = op.me.credential, channel = v.store.S.channels.find(c => c.path === v.channel)
  return c.board_ids.includes(v.board) && ['read','post'].every(cap => c.scopes.includes(cap) && channel?.caller_capabilities.includes(cap))
}
function closeForm(v) {
  if (v.pending) {
    v.a.operator.pending.delete(v.pending)
    if (!v.pending.done) say('Delivery is unconfirmed. Check the thread history before posting again.')
  }
  v.form = v.pending = null
  $('composer').reset()
  $('composer').hidden = true
  delete $('compose-heading').dataset.liveThread
  delete $('compose-heading').dataset.liveChannel
  $('body').readOnly = $('title').readOnly = false
}
function leaveThread(v) {
  v.reader?.abort()
  v.thread = ''
  closeForm(v)
  $('subject').textContent = ''
  delete $('subject').dataset.liveThread
  $('messages').replaceChildren()
}
$('channel').onchange = () => {
  if (!view || view.pending) return
  leaveThread(view)
  clearTasks(view)
  view.channel = $('channel').value
  remember(view)
  say('')
  render(view)
}
function reconcile(list, rows, key, make, paint) {
  const existing = new Map(Array.from(list.children, el => [el.dataset.key, el]))
  for (const [i, row] of rows.entries()) {
    const id = key(row)
    const el = existing.get(id) || make()
    existing.delete(id)
    el.dataset.key = id
    paint(el, row)
    if (list.children[i] !== el) list.insertBefore(el, list.children[i] || null)
  }
  for (const el of existing.values()) el.remove()
}
function text(el, value) {
  if (el.textContent !== value) el.textContent = value
}

function closeBrief(v) {
  v.brief?.controller.abort()
  v.brief = null
}
function clearTasks(v) {
  if (v) closeBrief(v)
  $('tasks').replaceChildren()
}
function showListMode(tasks) {
  $('show-tasks').setAttribute('aria-pressed', String(tasks))
  $('show-threads').setAttribute('aria-pressed', String(!tasks))
  $('tasks').hidden = !tasks
  $('threads').hidden = tasks
}
for (const mode of ['threads', 'tasks']) {
  $('show-' + mode).onclick = () => {
    const v = view
    if (!v?.ready || v.mode === mode || v.thread || v.form) return
    clearTasks(v)
    v.mode = mode
    say('')
    render(v)
  }
}

function openBrief(v, task) {
  closeBrief(v)
  const {id, brief_revision: revision, root_redacted: redacted} = task
  const brief = v.brief = {id, revision, redacted, controller: new AbortController(), text: 'Loading brief…'}
  if (redacted) { brief.text = 'Brief removed.'; return }
  if (!v.a.canReadBriefs) { brief.text = 'This server does not provide task briefs.'; return }
  const path = v.base + '/tasks/' + encodeURIComponent(id) + '/briefs/' + encodeURIComponent(revision)
  request(v.a, 'GET', path, {signal: brief.controller.signal}).then(({data}) => {
    if (view !== v || v.brief !== brief) return
    if (data.task_id !== id || String(data.revision) !== String(revision)) throw Error('Unexpected brief')
    brief.text = data.redacted ? 'Brief removed.' : data.text
    render(v)
  }).catch(error => {
    if (view !== v || v.brief !== brief) return
    if ([403, 404].includes(error.status)) {
      selectBoard()
      say('This brief is no longer available. Refreshing the board…')
      return
    }
    brief.text = 'Could not load the brief. Close and reopen this task to try again.'
    render(v)
  })
}

// ---- search and filters ----
// Matching follows the server q rule: every lowercase word must occur in
// at least one field. Words may match different fields.
const TASK_STATES = ['waiting', 'ready', 'claimed', 'blocked', 'completed', 'failed', 'canceled']
const MAX_QUERY = 1024
function searchWords(query) {
  return query.toLowerCase().split(/\s+/).filter(Boolean)
}
function matches(words, fields) {
  if (!words.length) return true
  const text = fields.filter(f => f != null && f !== '').join('\n').toLowerCase()
  return words.every(word => text.includes(word))
}
function actorFields(store, ...ids) {
  return ids.filter(Boolean).flatMap(id => { const a = store.actor(id); return [id, a?.handle, a?.display_name] })
}
function labelFields(labels) {
  return Object.entries(labels || {}).map(([k, value]) => k + ':' + value)
}
function taskFields(store, t) {
  return [t.title, t.id, t.thread_id, t.channel_path, t.state,
    ...actorFields(store, t.owner_actor_id, t.assignee_actor_id, t.current_claim?.actor_id, t.created_by_actor_id),
    ...labelFields(store.labels(t))]
}
function threadFields(store, t) {
  return [t.title, t.id, t.channel_path, t.task_id, ...actorFields(store, t.created_by_actor_id), ...labelFields(t.labels)]
}
function boardFilters(a, board) {
  const saved = a.filters[board] || {}
  const clean = value => typeof value === 'string' ? value.slice(0, MAX_QUERY) : ''
  return a.filters[board] = {
    threads: {q: clean(saved.threads?.q)},
    tasks: {q: clean(saved.tasks?.q), state: clean(saved.tasks?.state), assignee: clean(saved.tasks?.assignee)},
  }
}
function filterActive(f) {
  return !!(f.q.trim() || f.state || f.assignee)
}
function setFilter(v, change) {
  Object.assign(v.filters[v.mode], change)
  remember(v)
  render(v)
}
function clearFilters(v) {
  const f = v.filters[v.mode]
  for (const key of Object.keys(f)) f[key] = ''
  remember(v)
  render(v)
}
// Rebuild options only when the set changes, so an open select stays open.
function setOptions(select, options, value) {
  const key = JSON.stringify(options)
  if (select.dataset.options !== key) {
    select.replaceChildren(...options.map(([id, label]) => new Option(label, id)))
    select.dataset.options = key
  }
  if (!options.some(([id]) => id === value)) select.append(new Option(value, value))
  select.value = value
}
function renderFinder(v, label, all, shown, active) {
  const f = v.filters[v.mode], search = $('search'), placeholder = 'Search ' + label
  if (search.placeholder !== placeholder) { search.placeholder = placeholder; search.setAttribute('aria-label', placeholder) }
  if (document.activeElement !== search && search.value !== f.q) search.value = f.q
  $('clear-search').hidden = !active
  text($('match-count'), active ? shown + ' of ' + all + ' ' + label : all + ' ' + (all === 1 ? label.replace(/s$/, '') : label))
}
$('search').oninput = () => {
  const v = view
  if (!v?.ready) return
  setFilter(v, {q: $('search').value.slice(0, MAX_QUERY)})
}
$('search').onkeydown = event => {
  if (event.key !== 'Escape' || !view?.ready) return
  if ($('search').value) event.preventDefault()
  $('search').value = ''
  setFilter(view, {q: ''})
}
$('state-filter').onchange = () => { if (view?.ready) setFilter(view, {state: $('state-filter').value}) }
$('assignee-filter').onchange = () => { if (view?.ready) setFilter(view, {assignee: $('assignee-filter').value}) }
$('clear-search').onclick = () => {
  if (!view?.ready) return
  clearFilters(view)
  $('search').focus()
}
document.addEventListener('keydown', event => {
  if (event.key !== '/' || event.ctrlKey || event.metaKey || event.altKey) return
  const target = event.target
  if (target.closest?.('input,textarea,select,[contenteditable]') || !$('list').checkVisibility()) return
  event.preventDefault()
  $('search').focus()
})

function renderTasks(v, channels) {
  const f = v.filters.tasks, words = searchWords(f.q), broad = words.length > 0
  const readable = new Set(channels.map(c => c.path))
  const all = v.store.tasks().filter(t => t.board_id === v.board && (broad ? readable.has(t.channel_path) : t.channel_path === v.channel))
  const me = v.a.me.actor.id
  const assignees = [...new Set(all.map(t => t.assignee_actor_id).filter(id => id && id !== me))]
    .map(id => [id, '@' + v.store.handle(id)]).sort((a, b) => a[1].localeCompare(b[1]))
  setOptions($('state-filter'), [['', 'Any state'], ...TASK_STATES.map(s => [s, s.charAt(0).toUpperCase() + s.slice(1)])], f.state)
  setOptions($('assignee-filter'), [['', 'Anyone'], ['me', 'Me'], ['none', 'Unassigned'], ...assignees], f.assignee)
  const assignee = f.assignee === 'me' ? me : f.assignee
  const tasks = all.filter(t => (!f.state || t.state === f.state) &&
    (!assignee || (assignee === 'none' ? !t.assignee_actor_id : t.assignee_actor_id === assignee)) &&
    matches(words, taskFields(v.store, t)))
  const active = filterActive(f)
  renderFinder(v, 'tasks', all.length, tasks.length, active)
  const selected = tasks.find(t => t.id === v.brief?.id)
  if (!selected) closeBrief(v)
  else if (selected.brief_revision !== v.brief.revision || selected.root_redacted !== v.brief.redacted) openBrief(v, selected)
  $('empty').textContent = !v.channel ? 'No readable channels.' : tasks.length ? '' : active && (all.length || broad) ? 'No tasks match.' : 'No tasks in this channel yet.'
  reconcile($('tasks'), tasks, t => t.id, () => {
    const li = document.createElement('li'), button = document.createElement('button')
    button.append(document.createElement('strong'), document.createElement('small'))
    button.onclick = () => {
      const task = v.store.S.tasks.get(li.dataset.key)
      if (!v.ready || !task || view !== v) return
      if (task.id === v.brief?.id) closeBrief(v)
      else openBrief(v, task)
      render(v)
    }
    const detail = document.createElement('div')
    detail.append(document.createElement('p'), document.createElement('small'))
    li.append(button, detail)
    return li
  }, (li, task) => {
    li.dataset.liveTask = task.id
    if (task.thread_id) li.dataset.liveThread = task.thread_id
    const button = li.firstChild, detail = li.lastChild, expanded = task.id === v.brief?.id
    const state = task.state.charAt(0).toUpperCase() + task.state.slice(1)
    text(button.firstChild, task.title)
    const where = broad ? '#' + task.channel_path + ' · ' : ''
    text(button.lastChild, where + state + ' · ' + (task.assignee_actor_id ? '@' + v.store.handle(task.assignee_actor_id) : 'Unassigned'))
    button.setAttribute('aria-expanded', String(expanded))
    detail.hidden = !expanded
    text(detail.firstChild, expanded ? v.brief.text : '')
    text(detail.lastChild, expanded ? task.id : '')
  })
}
const stamp = value => value ? new Date(value).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' }) : ''
function render(v) {
  if (view !== v || !v.ready) return
  const store = v.store, channels = store.S.channels.filter(c => c.caller_capabilities?.includes('read'))
  if (!channels.some(c => c.path === v.channel)) {
    if (v.channel) v.changes.clear()
    leaveThread(v)
    v.channel = channels[0]?.path || ''
  }
  reconcile($('channel'), channels, c => c.path, () => new Option(), (option, c) => {
    option.value = c.path
    text(option, '#' + c.path)
  })
  $('channel').value = v.channel
  if (v.thread && !store.thread(v.thread)) leaveThread(v)
  if (v.form && !canPost(v)) closeForm(v)
  const writable = canPost(v)
  text($('actor'), '@' + v.a.me.actor.handle + (writable ? '' : ' · Read only'))
  const form = !!v.form, thread = v.thread && store.thread(v.thread)
  $('list').hidden = !!thread || form
  $('detail').hidden = !thread || form
  $('composer').hidden = !form
  $('board').disabled = $('channel').disabled = !!v.pending || form
  $('new-thread').hidden = $('reply').hidden = !writable
  const tasks = v.mode === 'tasks'
  showListMode(tasks)
  $('task-filters').hidden = !tasks
  if (tasks) {
    $('new-thread').hidden = $('reply').hidden = true
    renderTasks(v, channels)
    return
  }
  const f = v.filters.threads, words = searchWords(f.q), broad = words.length > 0
  const readable = new Set(channels.map(c => c.path))
  const all = [...store.S.threads.values()].filter(t => broad ? readable.has(t.channel_path) : t.channel_path === v.channel)
  const rows = all.filter(t => matches(words, threadFields(store, t)))
    .sort((a,b) => b.updated_at.localeCompare(a.updated_at) || a.id.localeCompare(b.id))
  renderFinder(v, 'threads', all.length, rows.length, broad)
  $('empty').textContent = !channels.length ? 'No readable channels.' : rows.length ? '' : broad ? 'No threads match.' : 'No threads in this channel yet.'
  if (form) {
    if (v.form.kind === 'reply') $('compose-heading').dataset.liveThread = v.thread
    else $('compose-heading').dataset.liveChannel = v.channel
    return
  }
  if (!thread) {
    reconcile($('threads'), rows, t => t.id, () => {
      const li = document.createElement('li'), button = document.createElement('button')
      button.append(document.createElement('strong'), document.createElement('small'))
      button.onclick = () => openThread(v, button.dataset.thread)
      li.append(button)
      return li
    }, (li, t) => {
      li.dataset.liveThread = t.id
      if (t.task_id) li.dataset.liveTask = t.task_id
      const button = li.firstChild
      button.dataset.thread = t.id
      text(button.firstChild, t.title)
      const last = store.latest(t.id), actor = store.handle(last?.author_actor_id || t.created_by_actor_id)
      const count = Math.max(0, t.message_count - 1)
      text(button.lastChild, (broad ? '#' + t.channel_path + ' · ' : '') + '@' + actor + ' · ' + count + (count === 1 ? ' reply' : ' replies') + ' · ' + stamp(t.updated_at))
    })
    return
  }
  text($('subject'), thread.title)
  $('subject').dataset.liveThread = thread.id
  const messages = store.messages(thread.id)
  reconcile($('messages'), messages, m => m.id, () => {
    const li = document.createElement('li'), meta = document.createElement('div')
    meta.className = 'meta'
    meta.append(document.createElement('strong'), document.createElement('time'))
    li.append(meta, document.createElement('p'))
    return li
  }, (li, m) => {
    li.dataset.liveMessage = m.id
    const actor = store.actor(m.author_actor_id)
    text(li.firstChild.firstChild, '@' + store.handle(m.author_actor_id) + (actor?.kind ? ' · ' + actor.kind : ''))
    const time = li.firstChild.lastChild
    time.dateTime = m.created_at
    text(time, stamp(m.created_at))
    text(li.lastChild, m.deleted ? 'Message removed.' : m.text || '')
  })
}
async function openThread(v, id) {
  if (view !== v || !v.ready || v.form || !v.store.thread(id)) return
  v.listScroll = window.scrollY
  v.reader?.abort()
  const reader = v.reader = new AbortController()
  v.thread = id
  $('messages').replaceChildren()
  say('')
  render(v)
  $('subject').focus()
  try {
    await v.store.loadMessages(id, reader.signal)
    if (view === v && v.reader === reader) render(v)
  } catch (error) {
    if (view !== v || v.reader !== reader || error.name === 'AbortError') return
    if ([403,404].includes(error.status)) {
      v.changes.clear()
      v.store.S.threads.delete(id)
      v.store.S.msgs.delete(id)
      leaveThread(v)
      render(v)
    }
    say(error.message)
  }
}
$('back').onclick = () => {
  const v = view
  if (!v || v.form) return
  const id = v.thread
  leaveThread(v)
  render(v)
  $('threads').querySelector('[data-thread="' + CSS.escape(id) + '"]')?.focus({ preventScroll: true })
  window.scrollTo(0, v.listScroll)
}

function compose(kind) {
  const v = view
  if (!v || v.form || !canPost(v)) return
  v.form = { kind, channel: v.channel, thread: v.thread }
  say('')
  $('compose-heading').textContent = kind === 'new' ? 'New thread' : 'Reply'
  $('title-label').hidden = kind === 'reply'
  $('title').required = kind === 'new'
  $('send').textContent = kind === 'new' ? 'Start thread' : 'Send reply'
  $('send').disabled = $('cancel').disabled = false
  render(v)
  const firstField = kind === 'new' ? $('title') : $('body')
  firstField.focus()
}
$('new-thread').onclick = () => compose('new')
$('reply').onclick = () => compose('reply')
$('cancel').onclick = () => {
  if (!view || view.pending || view.form?.busy) return
  closeForm(view)
  say('')
  render(view)
}

$('composer').onsubmit = async event => {
  event.preventDefault()
  const v = view, form = v?.form
  if (!form || form.busy || !canPost(v)) return
  if (!$('body').value.trim() || (form.kind === 'new' && !$('title').value.trim())) return
  const op = v.a.operator
  const retrying = !!v.pending
  const isCurrent = () => view === v && v.form === form && v.channel === form.channel && v.thread === form.thread
  form.busy = true
  $('send').disabled = $('cancel').disabled = true
  $('body').readOnly = $('title').readOnly = true
  say('Sending…')
  try {
    // Recheck effective channel access before submitting the immutable intent.
    const rights = await request(v.a, 'GET', v.base + '/permissions', { params: { channel: form.channel } })
    if (!isCurrent()) return
    if (!canPost(v) || !['read','post'].every(cap => rights.data.capabilities.includes(cap))) {
      throw Object.assign(new Error('Posting access changed. Refreshing board…'), { status: 403 })
    }
    if (!v.pending) {
      const body = { text: $('body').value }
      let path = v.base + '/threads'
      if (form.kind === 'new') Object.assign(body, { title: $('title').value, channel: form.channel })
      else path += '/' + encodeURIComponent(form.thread) + '/messages'
      v.pending = op.intent({ steps: [{ method: 'POST', path, body }] })
    }
    await op.perform(v.pending)
    if (!isCurrent() || !v.pending?.done) return
    closeForm(v)
    if (form.created) {
      // Events may already have delivered a newer revision of this thread.
      if (!v.store.thread(form.created.id)) v.store.S.threads.set(form.created.id, form.created)
      await openThread(v, form.created.id)
    } else {
      render(v)
      say('Reply posted.')
    }
  } catch (error) {
    if (!isCurrent()) return
    // An HTTP timeout can follow a committed write. Keep its original receipt.
    const knownRefusal = error.status >= 400 && error.status < 500 && error.status !== 408
    if (knownRefusal && v.pending) {
      op.pending.delete(v.pending)
      v.pending = null
    }
    if (error.status === 401) return forget('Your credential expired or was revoked.')
    if ([403,404].includes(error.status)) {
      selectBoard()
      return say(retrying
        ? 'Access changed. Delivery is unconfirmed. Check the thread history before posting again.'
        : 'Access changed. Reloading the board.')
    }
    const retry = !!v.pending
    say(retry ? 'Delivery is unconfirmed. Retry to check this same post.' : error.message)
    $('send').textContent = retry ? 'Retry same post' : 'Send'
    $('cancel').disabled = retry
    $('body').readOnly = $('title').readOnly = retry
  } finally {
    if (isCurrent()) {
      form.busy = false
      $('send').disabled = false
      $('cancel').disabled = !!v.pending
    }
  }
}
