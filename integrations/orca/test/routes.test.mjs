import assert from 'node:assert/strict'
import test from 'node:test'
import {decodeRoute, encodeRoute} from '../routes.mjs'

test('viewer routes round trip without parsing opaque resource IDs', () => {
  for (const [method,path] of [
    ['GET','/v1/boards/Team%20One/actors'],
    ['POST','/v1/boards/board/threads/thread/messages'],
    ['GET','/v1/boards/board/tasks/a%20task/briefs/2'],
    ['DELETE','/v1/credentials/my-credential'],
    ['DELETE','/v1/boards/board/snapshots/snapshot'],
  ]) {
    assert.deepEqual(decodeRoute(encodeRoute(method, path)), {method, path})
  }
})

test('the operation determines the only possible upstream route', () => {
  assert.throws(() => encodeRoute('DELETE', '/v1/boards/example'))
  assert.throws(() => encodeRoute('POST', '/v1/boards/board/tasks/task/briefs'))
  assert.throws(() => encodeRoute('POST', '/v1/boards/board/tasks/task/claim'))
  assert.throws(() => encodeRoute('GET', '/v1/boards/%2e%2e'))
  assert.throws(() => decodeRoute({op:'thread',board:'abc/xyz',thread:'x'}))
  assert.throws(() => decodeRoute({op:'constructor'}))
  assert.deepEqual(decodeRoute({op:'identity',method:'DELETE',path:'/ignored'}), {method:'GET',path:'/v1/me'})
})
