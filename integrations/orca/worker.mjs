// The destination comes only from Orca settings. Local credentials stay in this worker.
import { Agent, request as httpRequest } from 'node:http'
import { apiOrigin, decodeRoute, isLocalOrigin } from './routes.mjs'
import { LocalSession } from './local-session.mjs'
import { credentialRefusal } from './shared/operator.js'
import { parseWireJSON } from './shared/wire-json.js'

const bridgeBudget = 1000 * 1024
const loopbackAgent = new Agent({keepAlive:true})
const pageKeys = ['limit', 'page_token']
const channelPath = /^[a-z0-9_-]+(?:\/[a-z0-9_-]+)*$/
const localReads = new Set(['server', 'identity', 'boards', 'board', 'actors', 'channels', 'permissions',
  'threads', 'thread', 'messages', 'tasks', 'task', 'brief', 'events', 'openSnapshot', 'snapshotPage', 'closeSnapshot'])

function problem(status, code, detail) {
  return { status, data: { code, detail }, date: null, replayed: false }
}

const endpointChanged = () => problem(409, 'endpoint_changed', 'The Yak server setting changed. Reconnect to continue.')
const localChanged = () => problem(401, 'local_session_changed', 'Local board access changed. Reconnect to continue.')
const localUnavailable = () => problem(503, 'local_session_unavailable', 'Couldn’t open a local session. Check that the installed Yak CLI is up to date and yak up is running at this address.')

function keysWithin(object, allowed) {
  return object != null && typeof object === 'object' && !Array.isArray(object) &&
    Object.keys(object).every(key => allowed.includes(key))
}

const queries = {
  boards: pageKeys, actors: pageKeys, channels: pageKeys, messages: pageKeys,
  tasks: pageKeys, snapshotPage: pageKeys, threads: [...pageKeys, 'channel'],
  permissions: ['channel'], events: ['cursor', 'from', 'limit', 'wait_ms'],
}

function queryParams(op, params) {
  const keys = queries[op] ?? []
  if (!keysWithin(params, keys)) throw Error('Invalid parameters')

  const query = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value == null || value === '') continue
    if (key === 'limit' || key === 'wait_ms') {
      if (!Number.isSafeInteger(value) || value < (key === 'limit' ? 1 : 0)) throw Error('Invalid number')
      query.set(key, String(Math.min(value, key === 'wait_ms' ? 10000 : 200)))
    } else {
      if (typeof value !== 'string' || value.length > 8192) throw Error('Invalid parameter')
      if (key === 'from' && value !== 'latest') throw Error('Invalid event position')
      if (key === 'channel' && (value.length > 255 || !channelPath.test(value))) throw Error('Invalid channel')
      query.set(key, value)
    }
  }
  return query
}

function validPost(op, body) {
  const thread = op === 'startThread'
  const keys = thread ? ['channel', 'title', 'text', 'mentions'] : ['text', 'mentions']
  if (!keysWithin(body, keys) || typeof body.text !== 'string' || !body.text.trim()) return false
  if (thread && (typeof body.title !== 'string' || !body.title.trim() ||
      typeof body.channel !== 'string' || body.channel.length > 255 || !channelPath.test(body.channel))) return false
  return body.mentions === undefined ||
    Array.isArray(body.mentions) && body.mentions.every(id => typeof id === 'string' && id.length > 0)
}

function validHeaders(headers, posting, revoking) {
  const allowed = posting ? ['Idempotency-Key', 'Yak-Run-Id'] : revoking ? ['Yak-Run-Id'] : []
  if (!keysWithin(headers, allowed) || posting && !Object.hasOwn(headers, 'Idempotency-Key')) return false
  return Object.entries(headers).every(([key, value]) => typeof value === 'string' &&
    /^[!-~]+$/.test(value) && value.length <= (key === 'Idempotency-Key' ? 255 : 128))
}

class PageTooLarge extends Error {}

async function readResponse(response, privateToken) {
  const result = {
    status: response.status,
    date: response.headers.get('date'),
    replayed: response.headers.get('idempotent-replayed') === 'true',
    data: null,
  }
  if (!response.body) return result
  const chunks = []
  let size = 0
  for await (const chunk of response.body) {
    size += chunk.length
    if (size > bridgeBudget) throw new PageTooLarge()
    chunks.push(chunk)
  }
  if (size) {
    try {
      result.data = parseWireJSON(Buffer.concat(chunks, size).toString('utf8'))
    } catch (error) {
      if (response.ok) throw error
      result.data = {code: 'upstream_error', detail: 'The Yak server refused this request.'}
    }
  }
  const encoded = JSON.stringify(result)
  if (Buffer.byteLength(encoded) > bridgeBudget) throw new PageTooLarge()
  if (privateToken && encoded.includes(JSON.stringify(privateToken).slice(1, -1))) {
    return problem(502, 'upstream_error', 'The local Yak server returned an invalid response.')
  }
  return result
}

// Node's global fetch can use a proxy configured by the process. Local tokens
// must travel on a direct loopback connection, including when HTTP_PROXY is set.
function fetchLoopback(url, {method, headers, body, signal}) {
  if (url.hostname === 'yak.localhost') {
    headers = {...headers, Host: url.host}
    url = new URL(url)
    url.hostname = '127.0.0.1'
  }
  return new Promise((resolve, reject) => {
    const request = httpRequest(url, {agent:loopbackAgent, method, headers, signal}, res => {
      const status = res.statusCode
      if ([301,302,303,307,308].includes(status)) {
        res.destroy()
        return reject(Error('Local redirect refused'))
      }
      resolve({status, ok:status >= 200 && status < 300, headers:new Headers(res.headers), body:res})
    })
    request.on('error', reject)
    request.end(body)
  })
}

async function dispatch(origin, path, method, query, credential, headers, body, signal, direct = false) {
  const url = new URL(path, origin)
  const requestHeaders = { Accept: 'application/json', ...headers }
  if (credential) requestHeaders.Authorization = 'Bearer ' + credential
  if (body != null) requestHeaders['Content-Type'] = 'application/json'
  for (;;) {
    url.search = query.toString()
    const loopback = direct || (url.protocol === 'http:' && url.hostname === 'yak.localhost')
    const response = await (loopback ? fetchLoopback : fetch)(url, {
      method, headers: requestHeaders, redirect: 'error', signal,
      body: body == null ? undefined : JSON.stringify(body),
    })
    try {
      return await readResponse(response, direct && credential)
    } catch (error) {
      if (!(error instanceof PageTooLarge)) throw error
      const limit = Number(query.get('limit'))
      if (!response.ok) return problem(response.status, 'upstream_error', 'The Yak server refused this request.')
      if (method === 'GET' && limit > 1) {
        query.set('limit', String(Math.max(1, Math.floor(limit / 2))))
        if (query.has('wait_ms')) query.set('wait_ms', '0')
        continue
      }
      return problem(method === 'POST' ? 503 : 413, 'bridge_limit', 'Yak response exceeds the sidebar size limit.')
    }
  }
}

async function localRequest(settings, local, request, send, signal) {
  const bootstrap = request.op === 'localSession'
  let board = request.board ?? (bootstrap ? null : local.board)
  const stillConfigured = async () => await settings.get('apiUrl') === local.configured && !local.controller.signal.aborted
  let rejected
  for (;;) {
    let session
    try { session = await local.get({bootstrap, rejected}) } catch {
      if (!await stillConfigured()) return endpointChanged()
      return local.ended ? localChanged() : localUnavailable()
    }
    if (!await stillConfigured()) return endpointChanged()
    signal.throwIfAborted()
    if (board != null && session.board !== board) return localChanged()
    board = session.board
    if (bootstrap) return {status:200, date:null, replayed:false, data:{board_id:board}}
    const result = await send(session.token)
    if (!await stillConfigured()) return endpointChanged()
    if (local.ended || local.board !== board) return localChanged()
    if (result.status !== 401 || request.op === 'server') return result
    if (rejected) {
      local.end(session)
      return localChanged()
    }
    rejected = session
  }
}

async function handle(settings, selectLocal, request, hostSignal) {
  const configured = await settings.get('apiUrl')
  if (configured !== request?.endpoint) {
    return endpointChanged()
  }
  let origin, route, query
  try {
    origin = apiOrigin(configured)
  } catch {
    return problem(400, 'invalid_endpoint', 'Use your local Yak address or a team HTTPS address.')
  }
  const bootstrap = request.op === 'localSession'
  const useLocal = bootstrap || request.auth === 'local'
  const local = selectLocal(configured, origin, useLocal && isLocalOrigin(configured))
  if (useLocal && !local) return localUnavailable()
  if ((request.auth != null && request.auth !== 'local') || (useLocal && request.credential != null)) {
    return problem(400, 'invalid_request', 'Use one sidebar authentication method.')
  }
  if (useLocal && !bootstrap && !localReads.has(request.op)) {
    return problem(403, 'local_read_only', 'The local sidebar session has read-only access.')
  }
  try {
    if (!bootstrap) route = decodeRoute(request)
    query = queryParams(request.op, request.params ?? {})
  } catch {
    return problem(400, 'invalid_request', 'Unsupported sidebar operation or parameters.')
  }
  const { method, path } = route ?? {}
  const { credential, headers = {}, body } = request
  if (!useLocal && !(path === '/v1/server' && !credential) &&
      (typeof credential !== 'string' || !/^[!-~]+$/.test(credential) || credential.length > 8192)) {
    return problem(401, 'missing_credential', 'Enter a Yak access token.')
  }
  const posting = request.op === 'reply' || request.op === 'startThread'
  const revoking = request.op === 'revokeSelf'
  if (!validHeaders(headers, posting, revoking) || (posting ? !validPost(request.op, body) :
      body != null && !(request.op === 'openSnapshot' && keysWithin(body, [])))) {
    return problem(400, 'invalid_request', 'Unsupported sidebar request body or headers.')
  }
  const signals = [AbortSignal.timeout(24000)]
  if (hostSignal) signals.push(hostSignal)
  if (useLocal) signals.push(local.controller.signal)
  const signal = AbortSignal.any(signals)
  try {
    signal.throwIfAborted()
    if (useLocal) {
      const send = token => dispatch(origin, path, method, query, path === '/v1/server' ? null : token, headers, body, signal, true)
      return await localRequest(settings, local, request, send, signal)
    }
    if (posting || revoking) {
      const get = (path, token) => dispatch(origin, path, 'GET', new URLSearchParams(), token, {}, null, signal)
      const [me, server] = await Promise.all([get('/v1/me', credential), get('/v1/server')])
      if (me.status !== 200) return me
      if (server.status !== 200) return server
      const refusal = credentialRefusal(me.data, server.data, Date.parse(me.date))
      if (refusal) return problem(403, 'operator_refused', refusal)
      const c = me.data.credential
      if (posting && (!c.scopes.includes('post') || !c.board_ids.includes(request.board))) {
        return problem(403, 'operator_refused', 'This credential cannot post to the selected board.')
      }
      if (revoking && request.credentialId !== c.id) {
        return problem(403, 'operator_refused', 'Only the signed-in credential can be revoked.')
      }
      if (await settings.get('apiUrl') !== configured) {
        return endpointChanged()
      }
    }
    return await dispatch(origin, path, method, query, path === '/v1/server' ? null : credential, headers, body, signal)
  } catch {
    if (useLocal && local.controller.signal.aborted) return endpointChanged()
    return problem(503, 'transport_unavailable', 'Could not complete the Yak request. Retry with the same intent.')
  }
}

export default function activate(orca, options = {}) {
  let local
  function reset() {
    local?.controller.abort()
    local = null
  }
  orca.settings.onDidChange?.(reset)
  function selectLocal(configured, origin, requested) {
    if (local && local.configured !== configured) reset()
    if (requested) return local ??= new LocalSession(configured, origin, options)
  }
  orca.panels.handle('yak.request', (request, { signal } = {}) => handle(orca.settings, selectLocal, request, signal))
}
