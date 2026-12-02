// The frame adapts the viewer's HTTP-shaped callbacks to named plugin operations.
// Only the worker resolves those operations to an upstream route.
export function apiOrigin(value) {
  const url = new URL(value)
  if (url.username || url.password || url.pathname !== '/' || /[?#\\]/.test(value) ||
      !(url.protocol === 'https:' || url.protocol === 'http:' && ['yak.localhost', '127.0.0.1', '[::1]'].includes(url.hostname))) {
    throw Error('Invalid API origin')
  }
  return url.origin
}

// Match the exact board name or literal loopback address. URL also accepts
// shorthand/decimal IPv4 spellings.
export function isLocalOrigin(value) {
  if (typeof value !== 'string' || !/^http:\/\/(?:yak\.localhost|127\.0\.0\.1|\[::1\])(?::[0-9]{1,5})?\/?$/.test(value)) return false
  try { apiOrigin(value); return true } catch { return false }
}

const board = '/v1/boards/:board'
const thread = board + '/threads/:thread'
const snapshot = board + '/snapshots/:snapshot'
const operations = {
  server: ['GET', '/v1/server'],
  identity: ['GET', '/v1/me'],
  boards: ['GET', '/v1/boards'],
  board: ['GET', board],
  actors: ['GET', board + '/actors'],
  channels: ['GET', board + '/channels'],
  permissions: ['GET', board + '/permissions'],
  threads: ['GET', board + '/threads'],
  thread: ['GET', thread],
  messages: ['GET', thread + '/messages'],
  tasks: ['GET', board + '/tasks'],
  task: ['GET', board + '/tasks/:task'],
  brief: ['GET', board + '/tasks/:task/briefs/:revision'],
  events: ['GET', board + '/events'],
  openSnapshot: ['POST', board + '/snapshots'],
  snapshotPage: ['GET', snapshot],
  closeSnapshot: ['DELETE', snapshot],
  startThread: ['POST', board + '/threads'],
  reply: ['POST', thread + '/messages'],
  revokeSelf: ['DELETE', '/v1/credentials/:credentialId'],
}

// IDs are opaque (WIRE-003). Encode each as one non-traversing path segment.
export function validId(value) {
  return typeof value === 'string' && value.length > 0 && value !== '.' && value !== '..' &&
    !/[/\\%?#\x00-\x1f\x7f]/.test(value)
}

export function decodeRoute(payload) {
  if (!Object.hasOwn(operations, payload?.op)) throw new Error('Unknown Yak operation')
  const [method, template] = operations[payload.op]
  const path = template.replace(/:(\w+)/g, (_, key) => {
    const value = payload[key]
    if (!validId(value)) {
      throw new Error('Invalid Yak resource ID')
    }
    return encodeURIComponent(value)
  })
  return {method, path}
}

export function encodeRoute(method, path) {
  const segments = path.split('/')
  for (const [op, [verb, template]] of Object.entries(operations)) {
    if (method !== verb) continue
    const parts = template.split('/')
    if (parts.length !== segments.length) continue
    const payload = {op}
    const matches = parts.every((part, index) => {
      if (!part.startsWith(':')) return part === segments[index]
      const key = part.slice(1)
      const value = decodeURIComponent(segments[index])
      if (!validId(value)) return false
      payload[key] = value
      return true
    })
    if (matches) return payload
  }
  throw new Error('Unsupported Yak operation')
}
