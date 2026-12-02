// Run the staged frame in Chromium with a controllable Orca host. Holding
// replies at the IPC boundary makes the workspace races deterministic.
import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { once } from 'node:events'
import { existsSync } from 'node:fs'
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { extname, join } from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

function host() {
  const workspace = { workspaceId: 'workspace-a', displayName: 'Worktree A' }
  const state = window.fixture = { posts: [], commits: 0, failOnce: true, workspace, endpoint: 'https://team.example' }
  const board = { id: 'brd_one', name: 'Team' }
  const actor = { id: 'act_one', kind: 'human', handle: 'sam' }
  const thread = { id: 'thr_one', board_id: board.id, channel_path: 'general', title: 'Launch notes', message_count: 1,
    created_by_actor_id: actor.id, updated_at: '2026-11-30T15:00:00Z', revision: '1' }
  const task = state.task = {id: 'task_one', board_id: board.id, channel_path: 'general', title: 'Check release notes',
    state: 'ready', assignee_actor_id: actor.id, revision: '1', brief_revision: '1', root_redacted: false}
  const otherTask = {...task, id: 'task_two', channel_path: 'docs', title: 'Review guide', state: 'blocked', assignee_actor_id: null}
  state.events = []
  state.ops = []
  state.packets = []
  const me = { actor, credential: { id: 'cred_one', scopes: ['read','post'], board_ids: [board.id],
    expires_at: new Date(Date.now()+3600000).toISOString(), may_manage_credentials: false, may_delegate: false } }
  const preferenceListeners = [], receipts = new Map()
  window.orca = {
    on(name, fn) {
      state.move = id => { workspace.workspaceId = id; fn({ context: { ...workspace } }) }
      queueMicrotask(() => fn({ context: { ...workspace } }))
    },
    settings: { get: async () => state.endpoint, onDidChange(fn) { state.changed = fn } },
    storage: {
      get: async key => JSON.parse(sessionStorage.getItem('pref-' + key)),
      set: async (key, value) => { sessionStorage.setItem('pref-' + key, JSON.stringify(value)); preferenceListeners.forEach(fn => fn({key})) },
      onDidChange: fn => preferenceListeners.push(fn),
    },
    host: { call: async (name, params) => {
      if (name === 'settings.set') { state.endpoint = params.value; state.changed(); return {ok:true} }
      if (name === 'shell.openExternal') { state.opened = params.url; return {opened:true} }
      return { ...workspace }
    } },
    plugin: { async request(name, req, options) {
      if (name !== 'yak.request') throw Error('Invalid method')
      state.ops.push(req.op)
      state.packets.push(req)
      let status = 200, data = {}
      switch (req.op) {
        case 'server':
          if (!req.credential && state.holdProbe) await new Promise(resolve => { state.releaseProbe = resolve })
          if (state.offline) { status = 503; break }
          data = {protocol: {name: state.wrongServer ? 'other' : 'yak', versions:['1']}, capabilities: ['yak.credentials.restrictions','yak.tasks','yak.tasks.briefs'], limits: {}}
          break
        case 'localSession':
          if (state.holdLocal) await new Promise(resolve => { state.releaseLocal = resolve })
          if (!state.localSupport) { status = 503; data = {code:'local_session_unavailable'}; break }
          data = {board_id: board.id}; break
        case 'identity':
          if (state.invalidToken) { status = 401; break }
          data = state.reader || req.auth === 'local' ? {...me, credential: {...me.credential, scopes: ['read']}} : me; break
        case 'boards':
          if (state.hold) {
            state.directorySignal = options?.signal
            await new Promise(resolve => { state.release = resolve })
          }
          data = { boards: state.secondBoard ? [board,{id:'brd_two',name:'Second team'}] : [board] }; break
        case 'board': data = board; break
        case 'actors': data = { actors: [actor] }; break
        case 'channels': data = { channels: state.denied ? [] : [{ path: 'general', caller_capabilities: state.readOnly ? ['read'] : ['read','post'] },
          {path: 'docs', caller_capabilities: ['read']}, {path: 'empty', caller_capabilities: ['read']}] }; break
        case 'openSnapshot': data = { id: 'snap' }; break
        case 'snapshotPage': data = { items: state.denied || req.board === 'brd_two' ? [] : [{ type: 'thread', id: thread.id, data: thread },
          ...[task, otherTask].map(data => ({type: 'task', id: data.id, data: {...data}})),
          ...(state.extraThreads || []).map(data => ({type: 'thread', id: data.id, data}))], continuation_cursor: 'cursor' }; break
        case 'closeSnapshot': break
        case 'events':
          await new Promise(r => setTimeout(r, 50))
          if (req.auth === 'local' && state.localExpired) { status = 503; data = {code:'local_session_unavailable'}; break }
          if (state.resync) { state.resync = false; status = 409; data = { code: 'resync_required' }; break }
          data = { events: state.events.splice(0), next_cursor: 'cursor' }; break
        case 'brief':
          if (state.holdBrief) await new Promise(resolve => { state.releaseBrief = resolve })
          if (state.refuseBrief) { status = 403; break }
          data = {task_id: req.task, revision: req.revision, text: 'Instructions for ' + req.task + ' v' + req.revision, redacted: false}
          break
        case 'startThread': data = {thread:{...thread,id:'thr_new',title:req.body.title}}; break
        case 'messages': data = { messages: [] }; break
        case 'permissions': data = { capabilities: ['read','post'] }; break
        case 'reply':
          if (state.expireOnWrite) { status = 401; data = {code:'unauthenticated'}; break }
          state.posts.push(req)
          const key = req.headers['Idempotency-Key']
          if (!receipts.has(key)) { receipts.set(key, req.body); state.commits++ }
          if (state.failOnce) { state.failOnce = false; throw Error('response lost') }
          break
        case 'revokeSelf': state.revoked = req.credentialId; status = 204; break
        default: throw Error('Unhandled ' + req.op)
      }
      return { status, data, date: new Date().toUTCString(), replayed: false }
    } },
  }
}
async function check() {
  const $ = id => document.getElementById(id)
  async function until(fn, label) {
    for (let i=0; i<160; i++) { if(fn()) return; await new Promise(r => setTimeout(r,25)) }
    throw Error('Timed out: ' + label + ' (' + $('status').textContent + ')')
  }
  function connect() {
    $('credential').value = 'test-credential'
    $('sign-in').click()
  }
  function empty() {
    return !$('login').hidden && $('board-view').hidden && !$('credential').value && !$('threads').children.length &&
      !$('messages').children.length && !$('activity').textContent && !$('body').value && !$('board').options.length
  }
  await until(() => !$('sign-in').disabled, 'host ready')
  fixture.hold = true
  connect()
  await until(() => fixture.release, 'pending directory')
  fixture.move('workspace-b')
  fixture.move('workspace-a')
  if (!fixture.directorySignal?.aborted) throw Error('Workspace switch left the directory request active')
  fixture.hold = false
  fixture.release()
  await new Promise(r => setTimeout(r,75))
  if (!empty()) throw Error('Restored a stale directory after A → B → A')
  connect()
  await until(() => $('threads').querySelector('button'), 'synced thread')
  $('threads').querySelector('button').click()
  $('reply').click()
  $('body').value = '界'.repeat(24000)
  $('send').click()
  await until(() => $('status').textContent.includes('too large'), 'oversize intent rejected locally')
  if ($('body').readOnly || $('cancel').disabled || fixture.posts.length) throw Error('Oversized post was dispatched or locked')
  $('body').value = 'A stable reply.'
  $('send').click()
  await until(() => $('send').textContent === 'Retry same post', 'retry offered')
  $('send').click()
  await until(() => $('composer').hidden, 'reply completed')
  if (fixture.posts.length !== 2 || fixture.commits !== 1 ||
      JSON.stringify(fixture.posts[0]) !== JSON.stringify(fixture.posts[1])) throw Error('Changed the pending intent')
  $('reply').click()
  $('body').value = 'Unconfirmed reply'
  fixture.failOnce = true
  $('send').click()
  await until(() => $('send').textContent === 'Retry same post', 'second loss')
  const before = fixture.posts.length
  fixture.readOnly = fixture.resync = true
  await until(() => $('composer').hidden && !$('detail').hidden && $('status').textContent.includes('history'), 'released unconfirmed intent')
  if (fixture.posts.length !== before || $('board').disabled || !$('reply').hidden || !$('actor').textContent.includes('Read only')) throw Error('Lost posting grant left an active intent')
  fixture.readOnly = false
  fixture.resync = true
  await until(() => !$('reply').hidden, 'posting restored')
  $('back').click()
  $('new-thread').click()
  $('title').value = 'New decision'
  $('body').value = 'Discuss here.'
  $('send').click()
  await until(() => !$('detail').hidden && $('subject').textContent === 'New decision', 'created thread opened')
  $('reply').click()
  $('body').value = 'A private draft'
  fixture.endpoint = 'https://other.example'
  fixture.changed()
  await until(empty, 'endpoint cleared')
  connect()
  await until(() => $('threads').querySelector('button'), 'explicit reconnect')
  $('new-thread').click()
  $('title').value = 'Draft on a revoked channel'
  $('body').value = 'Private text'
  fixture.denied = fixture.resync = true
  await until(() => !$('threads').children.length && !$('body').value && $('empty').textContent.includes('No readable'), 'permission loss')
  if (!$('new-thread').hidden || !$('composer').hidden) throw Error('Posting controls survived permission loss')
  fixture.denied = false
  fixture.resync = true
  await until(() => $('threads').querySelector('button'), 'access restored')
  $('threads').querySelector('button').click()
  $('reply').click()
  $('body').value = 'Expired session'
  fixture.expireOnWrite = true
  $('send').click()
  await until(empty, '401 clears active session')
  fixture.expireOnWrite = false
  connect()
  await until(() => $('threads').querySelector('button'), 'sign in before logout')
  $('disconnect').click()
  await until(() => empty() && fixture.revoked === 'cred_one', 'logout')
}

async function checkTasks() {
  const $ = id => document.getElementById(id)
  const list = $('tasks')
  const row = () => list.querySelector('button')
  async function until(condition, label) {
    for (let i = 0; i < 160; i++) {
      if (condition()) return
      await new Promise(r => setTimeout(r, 25))
    }
    throw Error('Timed out: ' + label)
  }
  function channel(value) {
    $('channel').value = value
    $('channel').dispatchEvent(new Event('change'))
  }
  function update(fields) {
    Object.assign(fixture.task, fields)
    fixture.events.push({id: 'event-' + fields.revision, type: 'task.updated', payload: {task: {...fixture.task}}})
  }
  fixture.reader = true
  fixture.secondBoard = true
  await until(() => !$('sign-in').disabled, 'host ready')
  $('credential').value = 'reader'
  $('sign-in').click()
  await until(() => $('threads').children.length, 'snapshot')
  $('show-tasks').click()
  if (list.hidden || list.children.length !== 1 || !row().textContent.includes('Ready · @sam') || !$('new-thread').hidden) throw Error('Wrong tasks or actions')
  fixture.holdBrief = true
  row().click()
  await until(() => fixture.releaseBrief, 'pending brief')
  fixture.holdBrief = false
  update({revision:'2', brief_revision:'2', state:'claimed'})
  await until(() => list.textContent.includes('Claimed') && list.textContent.includes('task_one v2'), 'live state and brief')
  fixture.releaseBrief()
  await new Promise(r => setTimeout(r, 75))
  if (list.textContent.includes('v1')) throw Error('Older brief overwrote revision 2')
  update({revision:'3', root_redacted:true})
  await until(() => list.textContent.includes('Brief removed.'), 'redaction')
  if (list.textContent.includes('Instructions')) throw Error('Redacted text visible')
  channel('empty')
  if (list.children.length || !$('empty').textContent.includes('No tasks')) throw Error('Missing empty channel state')
  channel('docs')
  if (list.children.length !== 1 || !row().textContent.includes('Blocked · Unassigned')) throw Error('Wrong channel')
  row().click()
  await until(() => list.textContent.includes('task_two v1'), 'second channel brief')
  fixture.resync = fixture.denied = true
  await until(() => !list.textContent && $('empty').textContent === 'No readable channels.', 'grant loss clears tasks')
  if ($('activity').textContent || document.querySelector('[data-yak-recent]')) throw Error('Activity survived grant loss')
  fixture.resync = true
  fixture.denied = false
  await until(() => row(), 'access restored')
  $('board').value = 'brd_two'
  $('board').dispatchEvent(new Event('change'))
  await until(() => $('empty').textContent.includes('No tasks'), 'empty second board')
  if (list.textContent || list.hidden) throw Error('Tasks from first board visible on second board')
  $('board').value = 'brd_one'
  $('board').dispatchEvent(new Event('change'))
  await until(() => row(), 'restore first board')
  channel('docs')
  fixture.refuseBrief = true
  row().click()
  await until(() => $('status').textContent.includes('no longer available') && $('channel').options.length > 0, 'denied brief reloads the board')
  if (list.textContent.includes('Instructions') || list.hidden) throw Error('Denied brief survived the refresh')
  fixture.refuseBrief = false
  channel('docs')
  fixture.holdBrief = true
  fixture.releaseBrief = null
  row().click()
  await until(() => fixture.releaseBrief, 'held brief before workspace switch')
  fixture.move('workspace-b')
  fixture.move('workspace-a')
  fixture.releaseBrief()
  await new Promise(r => setTimeout(r,75))
  if ($('login').hidden || list.textContent) throw Error('Task data survived workspace switch')
  if (fixture.ops.some(op => !['server','identity','boards','board','actors','channels','openSnapshot','snapshotPage','closeSnapshot','events','brief'].includes(op))) throw Error('Unexpected request from task view')
}

async function checkActivity() {
  const $ = id => document.getElementById(id)
  async function until(condition, label) {
    for (let i = 0; i < 160; i++) {
      if (condition()) return
      await new Promise(resolve => setTimeout(resolve, 25))
    }
    throw Error(label)
  }
  function reply(seq) {
    const message = {id: 'msg_' + seq, thread_id: 'thr_one', board_id: 'brd_one', channel_path: 'general',
      seq, is_root: false, author_actor_id: 'act_one', created_at: '2026-11-30T16:00:00Z', text: 'Reply ' + seq, revision: '1'}
    fixture.events.push({id: 'reply-' + seq, type: 'message.created', thread_id: 'thr_one', actor_id: 'act_one',
      resource: {type: 'message', id: message.id}, payload: {message, thread_title: 'Launch notes'}})
  }
  const recent = selector => document.querySelector(selector + '[data-yak-recent]')
  const activity = () => $('activity')?.textContent || ''
  fixture.secondBoard = true
  await until(() => !$('sign-in').disabled, 'Server unavailable')
  $('credential').value = 'writer'
  $('sign-in').click()
  await until(() => $('threads').querySelector('button'), 'No snapshot')
  if (activity() || recent('li')) throw Error('Snapshot was announced as live activity')
  reply(2)
  await until(() => recent('#threads li') && /@sam.*replied.*Launch notes/.test(activity()), 'Live reply did not mark its thread')
  if (!$('activity').checkVisibility() || $('activity').getAttribute('aria-live') !== 'polite') throw Error('Live feedback hidden or inaccessible')
  $('threads').querySelector('button').click()
  await until(() => recent('#messages li')?.textContent.includes('Reply 2'), 'New message missing from opened thread')
  $('reply').click()
  const body = $('body')
  body.value = 'An unsent draft\n'.repeat(80)
  body.setSelectionRange(7, 15)
  body.scrollTop = 60
  const scroll = body.scrollTop
  reply(3)
  await until(() => !fixture.events.length && recent('#compose-heading'), 'Open reply did not reflect the active thread')
  // Cancel must expose the new message already received while writing.
  if (document.activeElement !== body || body.value !== 'An unsent draft\n'.repeat(80) ||
      body.selectionStart !== 7 || body.selectionEnd !== 15 || body.scrollTop !== scroll) throw Error('Live feedback disturbed the draft')
  $('cancel').click()
  await until(() => recent('[data-live-message="msg_3"]'), 'Reply received while writing is missing')
  $('reply').click()
  body.value = 'Posting'
  fixture.failOnce = false
  $('send').click()
  await until(() => $('status').textContent === 'Reply posted.', 'Missing delivery confirmation')
  reply(4)
  await until(() => recent('[data-live-message="msg_4"]'), 'Missing next message')
  if ($('status').textContent !== 'Reply posted.') throw Error('Activity erased the delivery confirmation')
  $('back').click()
  $('new-thread').click()
  $('title').value = 'Draft title'
  reply(5)
  await until(() => !fixture.events.length && recent('#compose-heading'), 'New-thread composer missed channel activity')
  if (document.activeElement !== $('title') || $('title').value !== 'Draft title') throw Error('Activity disturbed the new thread')
  $('cancel').click()
  $('show-tasks').click()
  $('tasks').querySelector('button').click()
  await until(() => $('tasks').textContent.includes('Instructions'), 'Brief did not open')
  const task = {...fixture.task, state: 'claimed', revision: '2'}
  fixture.events.push({id: 'claim-2', type: 'task.claimed', actor_id: 'act_one',
    resource: {type: 'task', id: task.id}, payload: {task}})
  await until(() => recent('#tasks li') && /claimed/i.test(activity()), 'Claim did not mark its task')
  if (!$('tasks').textContent.includes('Instructions')) throw Error('Activity closed the brief')
  $('board').value = 'brd_two'
  $('board').dispatchEvent(new Event('change'))
  await until(() => $('empty').textContent.includes('No tasks'), 'Board failed to switch')
  if (activity() || recent('li')) throw Error('Live activity crossed board boundaries')
}

const chrome = process.env.CHROME || [
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome','/usr/bin/google-chrome','/usr/bin/chromium',
].find(existsSync)
async function waitForPanel(condition, message) {
  for (let i = 0; i < 160; i++) {
    if (condition()) return
    await new Promise(resolve => setTimeout(resolve, 25))
  }
  throw Error(message)
}
async function runPanel(t, scenario, prepare) {
  assert.ok(chrome, 'Set CHROME to a Chromium executable')
  const dir = await mkdtemp(join(tmpdir(),'yak-sidebar-ui-'))
  t.after(() => rm(dir, {recursive:true, force:true, maxRetries:3, retryDelay:100}))
  const source = fileURLToPath(new URL('../',import.meta.url))
  const stage = join(source, 'stage.mjs')
  const plugin = existsSync(stage) ? join(dir, 'plugin') : source
  if (plugin !== source) execFileSync(process.execPath, [stage, plugin])
  const result = Promise.withResolvers()
  const server = createServer(async (req,res) => {
    if (req.url === '/result' && req.method === 'POST') {
      let message = ''; for await (const chunk of req) message += chunk
      res.writeHead(204).end()
      result.resolve(message); return
    }
    if (!/^\/(?:panel\/(?:index\.html|board\.css|board\.js)|routes\.mjs|shared\/[\w-]+\.(?:js|css))$/.test(req.url)) {
      res.writeHead(404).end(); return
    }
    let body = await readFile(join(plugin,req.url),'utf8')
    if(req.url.endsWith('index.html')) {
      const prelude = [host, prepare].filter(Boolean).map(fn => '<script>(' + fn.toString() + ')()</script>').join('')
      body = body.replace('<script type="module"', () => prelude + '<script type="module"')
      body += '<script type="module">' + waitForPanel.toString() + '\ntry { await (' + scenario.toString() + ')(); await fetch("/result",{method:"POST",body:"ok"}) } catch(e) { await fetch("/result",{method:"POST",body:e.message}) }</script>'
    }
    const mime = {'.html':'text/html','.css':'text/css','.js':'text/javascript','.mjs':'text/javascript'}
    res.writeHead(200,{'content-type':mime[extname(req.url)]}).end(body)
  })
  server.listen(0,'127.0.0.1'); await once(server,'listening')
  let browser
  t.after(async () => {
    if (browser && browser.exitCode == null && browser.signalCode == null) { const stopped = once(browser,'exit'); browser.kill(); await stopped }
    server.closeAllConnections(); await new Promise(resolve=>server.close(resolve))
  })
  browser = spawn(chrome,['--headless=new','--disable-gpu','--no-first-run','--no-sandbox','--no-default-browser-check',
    '--user-data-dir='+join(dir,'profile'),'http://127.0.0.1:'+server.address().port+'/panel/index.html'],{stdio:'ignore'})
  browser.once('error',error=>result.reject(error))
  assert.equal(await result.promise,'ok')
}

async function checkSetup() {
  const $ = id => document.getElementById(id)
  async function until(condition, label) {
    for (let i = 0; i < 160; i++) {
      if (condition()) return
      await new Promise(r => setTimeout(r, 25))
    }
    throw Error(label)
  }
  function edit(url) {
    $('server-address').value = url
    $('server-address').dispatchEvent(new Event('input'))
    $('check-server').click()
  }
  await until(() => !$('sign-in').disabled, 'Server check did not complete')
  $('credential').value = 'http://127.0.0.1:8080/#local=sensitive-test-link'
  $('sign-in').click()
  await until(() => /browser/i.test($('status').textContent), 'Missing browser-link guidance')
  if ($('credential').value || document.body.innerText.includes('sensitive-test-link') ||
      fixture.ops.some(op => op !== 'server')) throw Error('Browser link reached a request or remained visible')
  fixture.offline = true
  $('credential').value = 'unused-token'
  edit('https://down.example')
  await until(() => $('server-status').textContent.includes('reach'), 'Missing offline recovery')
  if (!$('connect').hidden || $('credential').value || fixture.ops.some(op => op !== 'server')) throw Error('Offline setup retained or requested credentials')
  $('server-guide').click()
  if (!fixture.opened?.endsWith('/docs/operations.md')) throw Error('Setup guide did not open')
  edit('http://remote.example')
  if (fixture.endpoint !== 'https://down.example' || !$('connect').hidden) throw Error('Invalid origin saved')
  fixture.offline = false
  fixture.wrongServer = true
  edit('https://other.example')
  await until(() => $('server-status').textContent.includes('Yak v1'), 'Wrong service accepted')
  fixture.wrongServer = false
  fixture.holdProbe = true
  $('check-server').click()
  await until(() => fixture.releaseProbe, 'Expected a delayed check')
  $('server-address').value = 'https://team.example'
  $('server-address').dispatchEvent(new Event('input'))
  fixture.releaseProbe()
  await new Promise(r => setTimeout(r, 30))
  if (!$('connect').hidden) throw Error('An outdated server check exposed the token form')
  fixture.holdProbe = false
  $('check-server').click()
  await until(() => !$('connect').hidden, 'Could not recover with a new server')
  fixture.invalidToken = true
  $('credential').value = 'expired'
  $('sign-in').click()
  await until(() => $('credential').getAttribute('aria-invalid') === 'true', 'Missing token recovery')
  if ($('credential').value || document.activeElement !== $('credential')) throw Error('Token recovery focus or clearing failed')
  fixture.invalidToken = false
  $('credential').value = 'valid'
  $('sign-in').click()
  await until(() => !$('board-view').hidden, 'Could not sign in after a rejected token')
}

test('server setup handles offline, wrong service, address changes and expired tokens', {timeout:30000}, t => runPanel(t, checkSetup))
test('workspace and endpoint changes clear state, and ambiguous writes retry their original intent', {timeout:30000}, t => runPanel(t, check))
test('read-only tasks follow the channel, brief revision, access and workspace', {timeout:30000}, t => runPanel(t, checkTasks))
test('live updates identify the task, thread and message while preserving an open reply and its confirmation', {timeout:30000}, t => runPanel(t, checkActivity))

function prepareSearch() {
  fixture.extraThreads = [{ id: 'thr_docs', board_id: 'brd_one', channel_path: 'docs', title: 'Install guide', message_count: 1,
    created_by_actor_id: 'act_one', updated_at: '2026-11-30T14:00:00Z', revision: '1', labels: {area: 'setup'} }]
}

async function checkSearch() {
  const $ = id => document.getElementById(id)
  const search = $('search')
  const rows = list => [...$(list).querySelectorAll('li > button')].map(b => b.textContent)
  function type(value) {
    search.value = value
    search.dispatchEvent(new Event('input'))
  }
  function choose(id, value) {
    $(id).value = value
    $(id).dispatchEvent(new Event('change'))
  }
  await waitForPanel(() => !$('sign-in').disabled, 'host ready')
  $('credential').value = 'writer'
  $('sign-in').click()
  await waitForPanel(() => $('threads').querySelector('button'), 'snapshot')
  if (sessionStorage.getItem('phase') === 'saved') {
    $('show-tasks').click()
    if (search.value !== 'review' || $('state-filter').value !== 'blocked' || rows('tasks').length !== 1 ||
        $('match-count').textContent !== '1 of 2 tasks') throw Error('Reload lost the saved search and filters')
    return
  }
  // Threads: an empty box keeps the channel; text searches every readable channel.
  if (rows('threads').length !== 1 || $('match-count').textContent !== '1 thread' || !$('clear-search').hidden) throw Error('Wrong unfiltered threads')
  document.body.dispatchEvent(new KeyboardEvent('keydown', {key: '/', bubbles: true}))
  if (document.activeElement !== search) throw Error('Slash did not focus search')
  type('GUIDE')
  if (rows('threads').length !== 1 || !rows('threads')[0].includes('#docs') || $('match-count').textContent !== '1 of 2 threads') throw Error('Thread search did not cross channels')
  type('area:setup sam')
  if (rows('threads').join() !== rows('threads').filter(r => r.includes('Install guide')).join() || rows('threads').length !== 1) throw Error('Labels and handles not searched')
  type('nothing-here')
  if (rows('threads').length || $('empty').textContent !== 'No threads match.' || $('clear-search').hidden) throw Error('Missing no-match state')
  search.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))
  if (search.value || rows('threads').length !== 1) throw Error('Escape did not clear')
  // Tasks keep their own search and filters.
  $('show-tasks').click()
  if (search.placeholder !== 'Search tasks' || search.value || rows('tasks').length !== 1 || $('task-filters').hidden) throw Error('Task finder not shown')
  type('review')
  if (rows('tasks').length !== 1 || !rows('tasks')[0].includes('#docs · Blocked')) throw Error('Task search did not cross channels')
  type('')
  choose('state-filter', 'blocked')
  if (rows('tasks').length || $('empty').textContent !== 'No tasks match.') throw Error('State filter not applied in channel')
  choose('state-filter', '')
  choose('assignee-filter', 'me')
  if (rows('tasks').length !== 1 || $('match-count').textContent !== '1 of 1 tasks') throw Error('Assignee filter wrong')
  choose('assignee-filter', 'none')
  if (rows('tasks').length) throw Error('Unassigned filter wrong')
  $('clear-search').click()
  if (rows('tasks').length !== 1 || $('assignee-filter').value || document.activeElement !== search) throw Error('Clear failed')
  // A live update keeps the filter, focus and caret.
  search.focus()
  type('release')
  search.setSelectionRange(2, 4)
  Object.assign(fixture.task, {revision: '2', title: 'Check release notes again'})
  fixture.events.push({id: 'event-search', type: 'task.updated', payload: {task: {...fixture.task}}})
  await waitForPanel(() => rows('tasks')[0]?.includes('again'), 'live update')
  if (document.activeElement !== search || search.value !== 'release' || search.selectionStart !== 2 || search.selectionEnd !== 4 ||
      rows('tasks').length !== 1) throw Error('Live update disturbed the search')
  type('review')
  choose('state-filter', 'blocked')
  await new Promise(resolve => setTimeout(resolve, 50))
  sessionStorage.setItem('phase', 'saved')
  location.reload()
  await new Promise(() => {})
}

test('search and filters cross channels, survive live updates and reload', {timeout:30000},
  t => runPanel(t, checkSearch, prepareSearch))

function prepareLocal() {
  fixture.endpoint = 'http://127.0.0.1:8080'
  fixture.localSupport = true
}

async function checkLocal() {
  const $ = id => document.getElementById(id)
  const phase = sessionStorage.getItem('phase')
  if (phase === 'disconnected') {
    await waitForPanel(() => $('open-local')?.checkVisibility(), 'Disconnect did not survive remount')
    if (fixture.ops.includes('localSession')) throw Error('Reopened a disconnected local board')
    $('open-local').click()
  }
  await waitForPanel(() => $('channel').options.length > 0, 'Local board did not open automatically')
  if (!$('new-thread').hidden || !$('actor').textContent.includes('Read only') || $('disconnect').textContent !== 'Disconnect') {
    throw Error('Managed local session entered operator mode')
  }
  if (fixture.packets.some(p => 'credential' in p || !['localSession','server'].includes(p.op) && (p.auth !== 'local' || p.board !== 'brd_one'))) {
    throw Error('Managed read carried a credential or lost the local board binding')
  }
  if (phase === 'disconnected') {
    fixture.localExpired = true
    await waitForPanel(() => $('open-local').checkVisibility(), 'Terminal local refresh failure did not offer recovery')
    const count = fixture.ops.length
    await new Promise(resolve => setTimeout(resolve, 150))
    if (fixture.ops.length !== count || !/yak up/i.test($('server-status').textContent)) throw Error('Local recovery loop or missing instructions')
    return
  }
  if (phase === 'connected') {
    if ($('channel').value !== 'docs') throw Error('Remount forgot the saved channel')
    $('disconnect').click()
    await waitForPanel(() => $('open-local')?.checkVisibility(), 'Disconnect did not offer local re-entry')
    sessionStorage.setItem('phase', 'disconnected')
  } else {
    // Let an operator timer fire after sixteen simulated minutes with no input.
    const now = Date.now
    Date.now = () => now() + 16 * 60000
    await new Promise(resolve => setTimeout(resolve, 1150))
    Date.now = now
    if ($('board-view').hidden || fixture.ops.includes('revokeSelf')) throw Error('Managed read session expired while idle')
    $('channel').value = 'docs'
    $('channel').dispatchEvent(new Event('change'))
    fixture.move('workspace-b')
    await waitForPanel(() => $('channel').value === 'general', 'New workspace inherited another channel')
    fixture.move('workspace-a')
    await waitForPanel(() => $('channel').value === 'docs', 'Returning workspace lost the channel')
    sessionStorage.setItem('phase', 'connected')
  }
  location.reload()
  await new Promise(() => {})
}

function prepareDelayedLocal() {
  fixture.endpoint = 'http://127.0.0.1:8080'
  fixture.localSupport = fixture.holdLocal = fixture.holdProbe = true
}

async function checkDelayedLocal() {
  const $ = id => document.getElementById(id)
  function checkOpening() {
    if ($('login').checkVisibility() || $('board-view').checkVisibility() ||
        document.body.innerText.includes(fixture.workspace.displayName)) {
      throw Error('Automatic local startup exposed setup, board content, or the Orca workspace name')
    }
    if (!$('opening')?.checkVisibility()) throw Error('Missing board loading status')
  }
  await waitForPanel(() => fixture.releaseProbe, 'No local discovery to delay')
  checkOpening()
  fixture.holdProbe = false
  fixture.releaseProbe()
  await waitForPanel(() => fixture.releaseLocal, 'No local sign-in to delay')
  checkOpening()
  const releaseFirst = fixture.releaseLocal
  fixture.move('workspace-b')
  await waitForPanel(() => fixture.releaseLocal !== releaseFirst, 'New workspace did not try its own local session')
  releaseFirst()
  await new Promise(resolve => setTimeout(resolve, 50))
  if (fixture.ops.includes('identity') || !$('board-view').hidden) throw Error('Stale workspace opened a board')
  fixture.endpoint = 'https://hosted.example'
  fixture.changed()
  await waitForPanel(() => $('sign-in').checkVisibility() && !$('sign-in').disabled, 'Configured hosted server failed to show token form')
  fixture.releaseLocal()
  await new Promise(resolve => setTimeout(resolve, 50))
  if (fixture.packets.some(p => p.op === 'identity' || p.op === 'localSession' && p.endpoint.startsWith('https:')) ||
      !$('board-view').hidden) throw Error('Stale local session survived the remote switch')
  fixture.endpoint = 'http://127.0.0.1:9090'
  fixture.holdLocal = fixture.localSupport = false
  fixture.changed()
  await waitForPanel(() => $('open-local')?.checkVisibility() && /yak up/.test($('server-status').textContent), 'Missing local CLI recovery')
  if (!$('local-guide').checkVisibility() || $('sign-in').disabled) throw Error('Missing CLI install or manual fallback')
  const before = fixture.ops.length
  for (const pasted of ['#local=sample', 'b'.repeat(52)]) {
    $('credential').value = pasted
    $('credential').dispatchEvent(new Event('input'))
    if ($('credential').value || !/browser/i.test($('status').textContent) || fixture.ops.length !== before) {
      throw Error('Manual token field accepted a local browser sign-in key')
    }
  }
  $('credential').value = 'writer'
  $('sign-in').click()
  await waitForPanel(() => !$('new-thread').hidden, 'Could not post through explicit token fallback')
}

test('local read access opens automatically, survives idle and remount, and respects disconnect', {timeout:30000},
  t => runPanel(t, checkLocal, prepareLocal))
test('local sign-in discards stale workspace and endpoint results and supports manual fallback', {timeout:30000},
  t => runPanel(t, checkDelayedLocal, prepareDelayedLocal))

// The frame uses Orca's asynchronous private store, even when web storage
// is inaccessible. Drive the OS media query without changing the host OS.
function prepareAppearance() {
  Object.defineProperty(window, 'localStorage', {get() { throw new DOMException('Opaque origin', 'SecurityError') }})
  const media = new EventTarget()
  media.matches = false
  const original = matchMedia.bind(window)
  window.matchMedia = query => query === '(prefers-color-scheme: dark)' ? media : original(query)
  fixture.setDark = dark => { media.matches = dark; media.dispatchEvent(new Event('change')) }
  orca.storage.set('yak-color-theme', 'violet-black')
}

async function checkAppearance() {
  const picker = document.getElementById('appearance')
  const root = document.documentElement
  const storedKey = 'yak-color-theme'
  const wait = () => new Promise(resolve => setTimeout(resolve, 0))
  for (let i = 0; i < 100 && picker.value !== 'violet-black'; i++) await wait()
  if (root.dataset.palette !== 'violet-black') throw Error('Did not restore plugin preference before login')
  const mark = document.querySelector('h1.yak-wordmark')
  if (mark?.textContent !== 'Yak.' || !getComputedStyle(mark).fontFamily.includes('Georgia') ||
      getComputedStyle(mark.firstElementChild).color === getComputedStyle(mark).color) throw Error('Packaged wordmark lost its serif or colored period')
  await orca.storage.set(storedKey, 'invalid')
  await wait()
  if (picker.value !== 'system' || root.dataset.palette !== 'github-light') throw Error('Invalid saved choice did not recover')

  function choose(id) {
    picker.value = id
    picker.dispatchEvent(new Event('change'))
  }
  const colors = new Set()
  for (const id of ['yak-light','yak-dark','github-light','latte','nord','mocha','violet-black']) {
    choose(id)
    if (root.dataset.palette !== id) throw Error('Inactive palette ' + id)
    await wait()
    if (await orca.storage.get(storedKey) !== id) throw Error('Orca did not save ' + id)
    const bg = getComputedStyle(root).backgroundColor
    const button = getComputedStyle(document.getElementById('sign-in')).backgroundColor
    if (bg === 'rgba(0, 0, 0, 0)' || button === bg) throw Error('Missing packaged palette CSS')
    colors.add(bg + button)
  }
  if (colors.size !== 7) throw Error('Sidebar palettes do not recolor surfaces and buttons')
  choose('system')
  if (root.dataset.palette !== 'github-light') throw Error('System light palette')
  fixture.setDark(true)
  if (root.dataset.palette !== 'nord') throw Error('System change did not update the panel')
  choose('latte')
  fixture.setDark(false)
  if (root.dataset.palette !== 'latte') throw Error('OS change overrode explicit preference')

  await wait()
  orca.storage.set = async () => { throw Error('unavailable') }
  choose('yak-dark')
  await wait()
  if (root.dataset.palette !== 'yak-dark' || picker.value !== 'yak-dark') throw Error('Unavailable store blocked picker')
  if (fixture.ops.some(op => op !== 'server')) throw Error('Changing appearance requested board access')
}

test('the staged panel restores Orca preferences and repaints every palette', {timeout:30000},
  t => runPanel(t, checkAppearance, prepareAppearance))
