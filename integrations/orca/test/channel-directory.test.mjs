import assert from 'node:assert/strict'
import test from 'node:test'
import {createStore} from '../../../examples/viewer/static/skin-kit.js'

test('the board store reads every channel page at startup and after a channel is created', async () => {
  let added = false
  let publishEvent
  let observe
  const update = () => new Promise(resolve => { observe = resolve })
  const nextPoll = new Promise(resolve => { publishEvent = resolve })
  const base = '/v1/boards/board'
  async function api(method, path, params, signal) {
    if (path === base) return {id:'board'}
    if (path === '/v1/me') return {actor:{id:'person'}}
    if (path === base + '/actors') return {actors:[]}
    if (path === base + '/channels') {
      return params.page_token
        ? {channels: added ? [{path:'two'}, {path:'three'}] : [{path:'two'}]}
        : {channels:[{path:'one'}], next_page_token:'second'}
    }
    if (path === base + '/snapshots') return {id:'snapshot'}
    if (path === base + '/snapshots/snapshot') return method === 'GET' ? {items:[], continuation_cursor:'first'} : {}
    assert.equal(path, base + '/events')
    if (params.cursor === 'first') return nextPoll
    return new Promise((_, reject) => signal.addEventListener('abort', () => reject(signal.reason), {once:true}))
  }
  const ready = update()
  const store = createStore({api, boardId:'board', syncServerClock:async () => {}, onChange:() => observe()})
  try {
    await ready
    assert.deepEqual(store.S.channels.map(c => c.path), ['one','two'])
    const refreshed = new Promise(resolve => {
      observe = () => { if (store.S.channels.length === 3) resolve() }
    })
    added = true
    publishEvent({events:[{id:'new-channel', type:'channel.created'}], next_cursor:'next'})
    await refreshed
    assert.deepEqual(store.S.channels.map(c => c.path), ['one','two','three'])
  } finally { store.stop() }
})
