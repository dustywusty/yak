import { execFile } from 'node:child_process'
import { realpath } from 'node:fs/promises'
import { homedir } from 'node:os'
import { isAbsolute, join } from 'node:path'
import { promisify } from 'node:util'
import { isLocalOrigin, validId } from './routes.mjs'

const run = promisify(execFile)
const systemPrefixes = ['/opt/homebrew', '/usr/local', '/usr']

async function installedYak(home, systemInstalls) {
  for (const prefix of [join(home, '.local'), ...systemInstalls]) {
    const binary = join(prefix, 'bin', 'yak')
    let resolved
    try { resolved = await realpath(binary) } catch (error) {
      if (error.code === 'ENOENT') continue
      throw error
    }
    // Homebrew links bin/yak into its versioned Cellar. In particular, never
    // follow an install link into a workspace or search the process PATH.
    if (resolved === binary || systemInstalls.includes(prefix) && resolved.startsWith(join(prefix, 'Cellar', 'yak') + '/')) {
      return resolved
    }
    throw Error('Untrusted Yak install location')
  }
  throw Error('Yak CLI unavailable')
}

async function readSession(origin, signal, {home = homedir(), systemInstalls = systemPrefixes}) {
  if (!isLocalOrigin(origin)) throw Error('Invalid local origin')
  home = await realpath(home)
  const binary = await installedYak(home, systemInstalls)
  const env = {HOME:home, PATH:'/usr/bin:/bin'}
  for (const key of ['YAK_DATA_DIR', 'XDG_DATA_HOME', 'APPDATA']) {
    const path = process.env[key]
    if (path && isAbsolute(path)) env[key] = path
  }
  const {stdout} = await run(binary, ['up', '--sidebar-session', '--url', origin], {
    cwd: home, env, signal, timeout: 5000, killSignal: 'SIGKILL', maxBuffer: 16 * 1024, encoding: 'utf8',
  })
  const result = JSON.parse(stdout)
  if (result?.endpoint !== origin || !validId(result.board_id) ||
      typeof result.token !== 'string' || !/^[!-~]{1,8192}$/.test(result.token) ||
      typeof result.expires_at !== 'string' || !(Date.parse(result.expires_at) > Date.now()) ||
      Object.keys(result).length !== 4) throw Error('Invalid local session')
  return {board:result.board_id, token:result.token, expires:Date.parse(result.expires_at)}
}

// One instance per configured endpoint in this worker. All local panels share
// acquisition and refresh. Only an explicit bootstrap reopens a failed session.
export class LocalSession {
  board = null
  current = null
  pending = null
  failed = false
  ended = false
  controller = new AbortController()

  constructor(configured, origin, options) {
    this.configured = configured
    this.origin = origin
    this.options = options
  }

  async get({bootstrap = false, rejected} = {}) {
    if (bootstrap) this.failed = this.ended = false
    if (this.failed || this.ended) throw Error('Local session unavailable')
    if (rejected && this.current === rejected) this.current = null
    if (this.current?.expires > Date.now() + 15000) return this.current
    if (!this.pending) {
      this.pending = readSession(this.origin, this.controller.signal, this.options)
        .then(session => {
          this.board = session.board
          this.current = session
          return session
        })
        .catch(() => {
          this.failed = true
          // execFile errors may contain credential-bearing stdout/stderr.
          throw Error('Local session unavailable')
        })
        .finally(() => { this.pending = null })
    }
    return this.pending
  }

  end(rejected) {
    if (this.current === rejected) {
      this.current = null
      this.ended = true
    }
  }
}
