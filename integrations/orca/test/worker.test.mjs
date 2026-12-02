import assert from 'node:assert/strict'
import { execFile, execFileSync } from 'node:child_process'
import { once } from 'node:events'
import { mkdir, mkdtemp, readFile, rename, rm, symlink, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { after, test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { promisify } from 'node:util'

let artifact = process.env.ORCA_PLUGIN_DIR
if (!artifact) {
  const temp = await mkdtemp(join(tmpdir(), 'yak-worker-test-'))
  after(() => rm(temp, { recursive: true, force: true }))
  artifact = join(temp, 'plugin')
  execFileSync(process.execPath, [fileURLToPath(new URL('../stage.mjs', import.meta.url)), artifact])
}
const { default: activate } = await import(pathToFileURL(join(artifact, 'worker.mjs')))

async function worker(t, respond, options) {
  const requests = []
  const server = createServer(async (req, res) => {
    requests.push(req)
    const body = []
    for await (const chunk of req) body.push(chunk)
    await respond(req, res, Buffer.concat(body).toString())
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => { server.closeAllConnections(); return new Promise(resolve => server.close(resolve)) })
  const endpoint = 'http://127.0.0.1:' + server.address().port
  const settings = { get: async () => endpoint }
  let receive
  activate({settings, panels: { handle(name, fn) { assert.equal(name, 'yak.request'); receive = fn } }}, options)
  return {
    endpoint, requests, settings,
    request: (payload, signal) => receive({ endpoint, credential: 'test-credential', ...payload }, {signal}),
  }
}

// Give each test its own installed CLI. The fixture checks the full invocation
// before emitting a credential, and never reads a real Yak profile.
async function localYak(t, respond, script) {
  const home = await mkdtemp(join(tmpdir(), 'yak-sidebar-home-'))
  t.after(() => rm(home, {recursive:true, force:true}))
  const bin = join(home, '.local', 'bin')
  await mkdir(bin, {recursive:true})
  const executable = join(bin, 'yak')
  await writeFile(executable, '#!' + process.execPath + '\n' + `
    const fs = require('node:fs')
    const dir = ${JSON.stringify(home)}
    const [cmd, flag, url, endpoint] = process.argv.slice(2)
    if (cmd !== 'up' || flag !== '--sidebar-session' || url !== '--url' || !endpoint || process.argv.length !== 6) process.exit(3)
    if (Object.keys(process.env).some(k => /^(YAK_|ABBY_)(AGENT|PROFILE|URL|TOKEN|TOKEN_FILE|BOARD)$/.test(k))) process.exit(4)
    const record = dir + '/calls'
    fs.appendFileSync(record, endpoint + '\\n')
    const calls = fs.readFileSync(record, 'utf8').trim().split('\\n').length
    const session = {endpoint, board_id:'board one', token:'fixture-token-' + calls, expires_at:new Date(Date.now() + 900000).toISOString()}
    ${script ?? 'console.log(JSON.stringify(session))'}
  `, {mode:0o700})
  const w = await worker(t, respond, {home, systemInstalls: []})
  return {
    ...w, home,
    calls: async () => (await readFile(join(home, 'calls'), 'utf8').catch(() => '')).trim().split('\n').filter(Boolean),
    local: payload => w.request({credential:undefined, auth:'local', ...payload}),
    start: () => w.request({credential:undefined, op:'localSession'}),
  }
}

const board = 'board one'
const post = { op: 'startThread', board, body: {channel: 'dev/general', title: 'Decision', text: 'Discuss here.'}, headers: {'Idempotency-Key': 'retry-same'} }

test('only the configured origin and declared operations can receive a credential', async t => {
  const {request, requests} = await worker(t, (req, res) => res.end('{}'))
  assert.equal((await request({op: 'identity', endpoint: 'https://other.example'})).status, 409)
  assert.equal((await request({op: 'settings'})).status, 400)
  assert.equal((await request({...post, headers: {Authorization: 'invalid'}})).status, 400)
  assert.equal((await request({...post, body: {...post.body, labels: {gate: 'approved'}}})).status, 400)
  assert.equal((await request({...post, headers: {}})).status, 400)
  assert.equal((await request({op: 'threads', board, params: {filter: 'x'}})).status, 400)
  assert.equal((await request({op: 'events', board, params: {cursor: ['not a cursor']}})).status, 400)
  assert.equal(requests.length, 0)
  assert.equal((await request({op: 'server'})).status, 200)
  assert.equal(requests[0].headers.authorization, undefined)
})

test('post and self-revoke recheck the current identity and preserve stable intent keys', async t => {
  let kind = 'agent'
  const credential = {
    id: 'seeded credential', actor_id: 'person', board_ids: [board], scopes: ['read','post'],
    expires_at: new Date(Date.now() + 3600000).toISOString(), may_delegate: false, may_manage_credentials: false,
  }
  let writes = 0
  const {request} = await worker(t, (req, res, body) => {
    if (req.url === '/v1/server') return res.end(JSON.stringify({capabilities: ['yak.credentials.restrictions']}))
    assert.equal(req.headers.authorization, 'Bearer test-credential')
    if (req.url === '/v1/me') return res.end(JSON.stringify({actor: {kind, id: 'person'}, credential}))
    writes++
    if (req.method === 'DELETE') {
      assert.equal(req.url, '/v1/credentials/seeded%20credential')
      res.writeHead(204)
      return res.end()
    }
    assert.equal(req.url, '/v1/boards/board%20one/threads')
    assert.deepEqual(JSON.parse(body), post.body)
    assert.equal(req.headers['idempotency-key'], 'retry-same')
    res.setHeader('Idempotent-Replayed', 'true')
    res.end('{"revision":9007199254740993}')
  })
  assert.equal((await request(post)).status, 403)
  kind = 'human'
  assert.equal((await request({...post, board: 'other'})).status, 403)
  assert.equal((await request({op: 'revokeSelf', credentialId: 'other'})).status, 403)
  assert.equal(writes, 0)
  const result = await request(post)
  assert.equal(result.data.revision, '9007199254740993')
  assert.equal(result.replayed, true)
  assert.ok(Number.isFinite(Date.parse(result.date)))
  assert.equal((await request({op: 'revokeSelf', credentialId: credential.id})).status, 204)
  assert.equal(writes, 2)
})

test('an oversized list page is retried at the same cursor with a smaller limit', async t => {
  const limits = []
  const { request } = await worker(t, (req, res) => {
    const url = new URL(req.url, 'http://localhost')
    assert.equal(url.searchParams.get('page_token'), 'same-position')
    const limit = Number(url.searchParams.get('limit'))
    limits.push(limit)
    res.end(JSON.stringify({items: limit > 1 ? ['x'.repeat(1024 * 1024)] : [1], next_page_token: 'following'}))
  })
  const result = await request({op: 'snapshotPage', board, snapshot: 'snp_example', params: {limit:2, page_token:'same-position'}})
  assert.deepEqual(limits, [2,1])
  assert.deepEqual(result.data, {items:[1], next_page_token:'following'})
})

test('redirects stop at the configured server and host cancellation ends in-flight reads', async t => {
  const {request, requests} = await worker(t, (req, res) => {
    if (req.url === '/v1/me') { res.writeHead(302, {location:'/unexpected'}); res.end() }
    else if (!req.url.includes('/events?')) res.end('{}')
  })
  assert.equal((await request({op:'identity'})).status, 503)
  const abort = new AbortController()
  const pending = request({op:'events', board, params:{cursor:'next',wait_ms:25000}}, abort.signal)
  const deadline = Date.now() + 2000
  while (requests.length < 2 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(requests.length, 2, 'long poll reached the server')
  abort.abort()
  assert.equal((await pending).status, 503)
  assert.match(requests[1].url, /wait_ms=10000/)
  assert.equal(requests.length,2)
})

test('a cold worker coalesces concurrent local reads, bootstrap and snapshot requests', async t => {
  const w = await localYak(t, (req, res) => {
    assert.equal(req.headers.authorization, 'Bearer fixture-token-1')
    res.end('{}')
  })
  const [read, started, opened, closed] = await Promise.all([
    w.local({op:'events',board}), w.start(), w.local({op:'openSnapshot',board,body:{}}),
    w.local({op:'closeSnapshot',board,snapshot:'s'}),
  ])
  for (const r of [read,started,opened,closed]) assert.equal(r.status, 200)
  assert.deepEqual(started.data, {board_id:board})
  assert.equal(JSON.stringify(started).includes('fixture-token'), false)
  assert.deepEqual(await w.calls(), [w.endpoint])
  assert.equal(w.requests.length, 3)
  for (const op of [post, {op:'reply',board,thread:'t'}, {op:'revokeSelf',credentialId:'other'}]) {
    assert.equal((await w.local(op)).status, 403)
  }
  assert.equal((await w.local({op:'tasks',board:'wrong'})).status, 401)
  assert.equal(w.requests.length, 3)
})

test('local authentication accepts only the board hostname or a literal HTTP loopback origin', async t => {
  const w = await localYak(t, (req, res) => res.end('{}'))
  for (const endpoint of ['https://yak.example', 'https://127.0.0.1', 'http://localhost',
    'http://yak.localhost.example', 'http://other.localhost', 'http://127.1', 'http://2130706433', 'http://user@127.0.0.1', 'http://127.0.0.1/path']) {
    w.settings.get = async () => endpoint
    for (const input of [{op:'localSession'}, {op:'identity', auth:'local'}]) {
      assert.ok((await w.request({...input, endpoint, credential:undefined})).status >= 400, endpoint)
    }
  }
  assert.deepEqual(await w.calls(), [])
  w.settings.get = async () => 'http://[::1]:8090/'
  assert.equal((await w.request({op:'localSession', endpoint:'http://[::1]:8090/', credential:undefined})).status, 200)
  assert.deepEqual(await w.calls(), ['http://[::1]:8090'])
  const named = w.endpoint.replace('127.0.0.1', 'yak.localhost')
  w.settings.get = async () => named
  assert.equal((await w.local({op:'identity', endpoint:named, board})).status, 200)
  assert.equal(w.requests.at(-1).headers.host, new URL(named).host)
})

test('an unavailable older CLI never falls back to launching a board or exposes its output', async t => {
  const w = await localYak(t, (req, res) => res.end('{}'), `
    console.error('unknown flag: --sidebar-session; private diagnostic details')
    process.exit(1)
  `)
  const result = await w.start()
  assert.equal(result.status, 503)
  assert.equal(result.data.code, 'local_session_unavailable')
  assert.doesNotMatch(JSON.stringify(result), /private diagnostic details/)
  assert.deepEqual(await w.calls(), [w.endpoint])
  assert.equal(w.requests.length, 0)
})

test('helper output must bind a usable credential to the exact loopback origin', async t => {
  for (const patch of ["session.endpoint += '/other'", "session.token = 'bad\\ntoken'",
    "session.expires_at = '2001-01-01T00:00:00Z'", "session.board_id = '../other'"]) {
    const w = await localYak(t, (req, res) => res.end('{}'), patch + '; console.log(JSON.stringify(session))')
    const result = await w.local({op:'identity'})
    assert.equal(result.data.code, 'local_session_unavailable', patch)
    assert.equal(w.requests.length, 0)
  }
})

test('concurrent 401s renew once and repeat reads only within their original board', async t => {
  const attempts = []
  const w = await localYak(t, (req, res) => {
    attempts.push(req.headers.authorization)
    res.writeHead(req.headers.authorization === 'Bearer fixture-token-1' ? 401 : 200)
    res.end('{}')
  })
  const results = await Promise.all([w.local({op:'actors',board}), w.local({op:'events',board})])
  assert.deepEqual(results.map(r => r.status), [200,200])
  assert.deepEqual(attempts.sort(), ['Bearer fixture-token-1','Bearer fixture-token-1','Bearer fixture-token-2','Bearer fixture-token-2'])
  assert.deepEqual(await w.calls(), [w.endpoint, w.endpoint])

  const rebound = await localYak(t, (req, res) => { res.writeHead(401); res.end('{}') }, `
    if (calls > 1) session.board_id = 'different board'
    console.log(JSON.stringify(session))
  `)
  assert.equal((await rebound.local({op:'identity'})).data.code, 'local_session_changed')
  assert.equal(rebound.requests.length, 1)
})

test('a second 401 ends the local session and queued reads cannot keep minting new tokens', async t => {
  const w = await localYak(t, (req, res) => { res.writeHead(401); res.end('{}') })
  for (let n = 0; n < 3; n++) {
    assert.equal((await w.local({op:'tasks',board})).data.code, 'local_session_changed')
  }
  assert.deepEqual(await w.calls(), [w.endpoint, w.endpoint])
  assert.equal(w.requests.length, 2)
})

test('expired local sessions refresh before the next read', async t => {
  const w = await localYak(t, (req, res) => res.end('{}'), `
    if (calls === 1) session.expires_at = new Date(Date.now() + 60000).toISOString()
    console.log(JSON.stringify(session))
  `)
  assert.equal((await w.start()).status, 200)
  const later = Date.now() + 61000
  t.mock.method(Date, 'now', () => later)
  await Promise.all([w.local({op:'identity',board}), w.local({op:'actors',board})])
  assert.deepEqual(await w.calls(), [w.endpoint, w.endpoint])
  assert.deepEqual(w.requests.map(r => r.headers.authorization), ['Bearer fixture-token-2', 'Bearer fixture-token-2'])
})

test('a setting change during helper execution cancels dispatch', async t => {
  const w = await localYak(t, (req, res) => res.end('{}'), 'setTimeout(() => console.log(JSON.stringify(session)), 100)')
  const pending = w.local({op:'actors', board})
  while ((await w.calls()).length === 0) {
    // A pre-helper validation error should fail the test instead of hanging.
    const ended = await Promise.race([pending, new Promise(resolve => setTimeout(resolve, 10))])
    assert.equal(ended, undefined)
  }
  w.settings.get = async () => 'https://other.example'
  assert.equal((await pending).data.code, 'endpoint_changed')
  assert.equal(w.requests.length, 0)
})

test('local requests bypass process HTTP proxies and never send a bearer to a redirect target', async t => {
  const proxy = await worker(t, (req, res) => { res.writeHead(502); res.end('{}') })
  const w = await localYak(t, (req, res) => {
    if (req.url === '/v1/me') return res.end('{}')
    res.writeHead(307, {Location:proxy.endpoint})
    res.end()
  })
  const script = `
    import activate from ${JSON.stringify(pathToFileURL(join(artifact, 'worker.mjs')).href)}
    const endpoint = ${JSON.stringify(w.endpoint)}
    let receive
    activate({settings:{get:async () => endpoint},panels:{handle:(_, fn) => receive = fn}}, {home:${JSON.stringify(w.home)},systemInstalls:[]})
    for (const op of ['identity', 'tasks']) console.log((await receive({endpoint,op,board:'board one',auth:'local'})).status)
  `
  const env = {...process.env, NODE_USE_ENV_PROXY:'1', HTTP_PROXY:proxy.endpoint, http_proxy:proxy.endpoint, NO_PROXY:'', no_proxy:'',
    YAK_AGENT:'irrelevant',YAK_PROFILE:'other',YAK_TOKEN:'ambient-fixture-token'}
  const {stdout} = await promisify(execFile)(process.execPath, ['--input-type=module', '-e', script], {env,timeout:5000,killSignal:'SIGKILL'})
  assert.equal(proxy.requests.length, 0)
  assert.deepEqual(stdout.trim().split('\n'), ['200','503'])
  assert.equal(w.requests.length, 2)
})

test('an install link into a workspace is never executed', async t => {
  const w = await localYak(t, (req, res) => res.end('{}'))
  const cli = join(w.home, '.local', 'bin', 'yak')
  const elsewhere = join(w.home, 'workspace-yak')
  await rename(cli, elsewhere)
  await symlink(elsewhere, cli)
  assert.equal((await w.start()).data.code, 'local_session_unavailable')
  assert.deepEqual(await w.calls(), [])
})

test('a backend diagnostic echoing the local bearer cannot send it to the panel', async t => {
  const w = await localYak(t, (req, res) => { res.writeHead(500); res.end(JSON.stringify({detail:req.headers.authorization})) })
  const result = await w.local({op:'identity'})
  assert.ok(result.status >= 400)
  assert.doesNotMatch(JSON.stringify(result), /fixture-token/)
})

test('discard stale successes when a second read has already detected a changed board', async t => {
  let acknowledge, release
  const started = new Promise(resolve => { acknowledge = resolve })
  const held = new Promise(resolve => { release = resolve })
  const w = await localYak(t, async (req, res) => {
    if (req.url.endsWith('/events')) { acknowledge(); await held }
    else res.writeHead(401)
    res.end('{}')
  }, `if (calls > 1) session.board_id = 'changed'; console.log(JSON.stringify(session))`)
  const slow = w.local({op:'events',board})
  await started
  try { assert.equal((await w.local({op:'tasks',board})).data.code, 'local_session_changed') }
  finally { release() }
  assert.equal((await slow).data.code, 'local_session_changed')
})
