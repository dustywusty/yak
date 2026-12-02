import {test} from 'node:test'
import assert from 'node:assert/strict'
import {spawnSync} from 'node:child_process'
import {mkdtempSync, rmSync, writeFileSync} from 'node:fs'
import {tmpdir} from 'node:os'
import {join} from 'node:path'
import {fileURLToPath} from 'node:url'

const launcher = fileURLToPath(new URL('../agent-cli', import.meta.url))
const identity = {
  actor: {id: 'opaque-actor-A', kind: 'agent', server_admin: false},
  credential: {
    id: 'cred_a', actor_id: 'opaque-actor-A', board_ids: ['opaque_board-17'], scopes: ['read','post'],
    may_manage_credentials: false, may_delegate: false
  }
}

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'yak-launch-'))
  t.after(() => rmSync(dir, {recursive:true, force:true}))
  const token = join(dir, 'actor A.token')
  writeFileSync(token, 'test fixture', {mode:0o600})
  writeFileSync(join(dir, 'yak'), `#!/bin/sh
[ "$1" = mcp ] && [ "$2" = --help ] && exit 0
if [ "$1" = "--agent" ]; then
  [ "$2" = night-shift ] && [ "$2" = "$YAK_AGENT" ] || exit 33
  [ -z "$YAK_URL$YAK_TOKEN_FILE$YAK_BOARD" ] || exit 34
  shift 2
fi
[ "$#" -eq 2 ] && [ "$1" = me ] && [ "$2" = --json ] || exit 31
[ -z "$YAK_TOKEN$ABBY_TOKEN$YAK_PROFILE$ABBY_TOKEN_FILE" ] || exit 32
printf '%s' "$FIXTURE_IDENTITY"
`, {mode:0o700})
  for (const provider of ['claude','codex']) {
    writeFileSync(join(dir,provider), '#!/usr/bin/env node\nconsole.log(JSON.stringify(process.argv.slice(2)))', {mode:0o700})
  }
  return (me = identity, command = ['printf','started'], endpoint = 'http://127.0.0.1:8080', ambient = true, mcp = false, named = null, invite = false) => {
    const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !/^(YAK_|ABBY_)/.test(key)))
    if (ambient) Object.assign(env, {YAK_AGENT:'old-agent', YAK_TOKEN: 'stale', ABBY_TOKEN: 'legacy', YAK_PROFILE: 'personal', ABBY_TOKEN_FILE: 'stale'})
    const binding = invite ? ['--invite', token] : named ? ['--agent', named] : [endpoint, 'opaque_board-17', 'opaque-actor-A', token]
    return spawnSync(launcher, [...(mcp ? ['--mcp'] : []), ...binding, '--', ...command], {
      encoding: 'utf8',
      env: {...env, PATH: dir + ':' + process.env.PATH, FIXTURE_IDENTITY: JSON.stringify(me)}
    })
  }
}

test('launches with verified board and token file, preserving arguments and exit status', t => {
  const run = fixture(t)
  const result = run(identity, ['sh','-c',`printf '%s\\n' "$YAK_BOARD" "$YAK_TOKEN_FILE" "$1"; exit 23`,'sh','two words; $(ignored)'])
  assert.equal(result.status, 23, result.stderr)
  assert.match(result.stdout, /^opaque_board-17\n[^\n]+\/actor A\.token\ntwo words; \$\(ignored\)\n$/)
})

test('refuses human, unexpected, privileged, delegated and wrong-board identities', t => {
  const run = fixture(t)
  for (const changes of [
    {actor:{...identity.actor, kind:'human'}},
    {actor:{...identity.actor, id:'act_b'}},
    {actor:{...identity.actor, server_admin:true}},
    {delegation:{id:'dlg_a'}},
    ...[{scopes:['read','board_admin']},{board_ids:['brd_another']},{board_ids:['opaque_board-17','brd_other']},
      {may_delegate:true},{may_manage_credentials:true}].map(patch=>({credential:{...identity.credential,...patch}}))
  ]) {
    const result = run({...identity,...changes})
    assert.equal(result.status, 1, JSON.stringify(changes))
    assert.equal(result.stdout, '')
  }
})

test('refuses plaintext remote endpoints before launch', t => {
  const result = fixture(t)(identity, ['printf','started'], 'http://yak.example.test')
  assert.equal(result.status, 1)
  assert.match(result.stderr, /HTTPS/)
  assert.equal(result.stdout, '')
})

test('launches from a clean terminal without Yak or legacy environment variables', t => {
  const result = fixture(t)(identity, ['printf', 'started'], 'https://yak.example.test', false)
  assert.equal(result.status, 0, result.stderr)
  assert.equal(result.stdout, 'started')
})

test('launches a provider with an MCP config bound to this session', t => {
  const run = fixture(t)
  for (const provider of ['codex', 'claude']) {
    const result = run(identity, [provider,'--model','example'], 'http://127.0.0.1:8080', true, true)
    assert.equal(result.status, 0, result.stderr)
    const args = JSON.parse(result.stdout)
    let spec
    if (provider === 'claude') {
      spec = JSON.parse(args[args.indexOf('--mcp-config')+1]).mcpServers.yak
    } else {
      assert.equal(args[0], '-c')
      const match = /^mcp_servers\.yak=\{command=(.+),args=(\[.*\])\}$/.exec(args[1])
      assert.ok(match)
      spec = {command:JSON.parse(match[1]), args:JSON.parse(match[2])}
    }
    assert.equal(spec.command,join(spec.args.at(-1),'..','yak'))
    assert.deepEqual(spec.args.slice(0,-1), ['mcp','--url','http://127.0.0.1:8080','--board','opaque_board-17','--actor','opaque-actor-A','--token-file'])
    assert.match(spec.args.at(-1), /actor A\.token$/)
    assert.ok(args.includes('--model') && args.includes('example'))
    assert.ok(!result.stdout.includes('test fixture'))
  }
})


test('returns as a saved agent in both plain CLI and MCP launches', t => {
  const run = fixture(t)
  const cli = run(identity, ['sh', '-c', 'printf "%s" "$YAK_AGENT:$YAK_TOKEN:$YAK_URL"'], undefined, true, false, 'night-shift')
  assert.equal(cli.status, 0, cli.stderr)
  assert.equal(cli.stdout, 'night-shift::')
  const mcp = run(identity, ['claude'], undefined, true, true, 'night-shift')
  assert.equal(mcp.status, 0, mcp.stderr)
  const args = JSON.parse(mcp.stdout)
  const config = JSON.parse(args[args.indexOf('--mcp-config')+1])
  assert.deepEqual(config.mcpServers.yak.args, ['--agent', 'night-shift', 'mcp'])
  const missing = run(identity, ['printf', 'started'], undefined, true, false, 'missing')
  assert.notEqual(missing.status, 0)
  assert.equal(missing.stdout, '')
})

test('launches an invited MCP agent before it has chosen a name', t => {
  const run = fixture(t)
  const result = run(identity, ['claude'], undefined, true, true, null, true)
  assert.equal(result.status, 0, result.stderr)
  const args = JSON.parse(result.stdout)
  const {yak} = JSON.parse(args[args.indexOf('--mcp-config')+1]).mcpServers
  assert.deepEqual(yak.args, ['mcp', '--invite', join(yak.command, '..', 'actor A.token')])
  assert.ok(!result.stdout.includes('test fixture'))
  assert.notEqual(run(identity, ['printf','started'], undefined, true, false, null, true).status, 0)
})
