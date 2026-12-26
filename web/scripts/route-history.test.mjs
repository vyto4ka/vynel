import assert from 'node:assert/strict'
import test from 'node:test'
import { routeHistoryIndex } from '../src/routeHistory.ts'

test('hash routes retain traversal indices without rewriting history URLs', (t) => {
  const entries = [{ url: '#/nodes/1', state: null }, { url: '#/nodes/2', state: null }]
  let at = 0
  const oldHistory = globalThis.history
  const oldWindow = globalThis.window
  globalThis.history = {
    get state() { return entries[at].state },
    replaceState(state, _ignored, url) {
      assert.equal(url, undefined)
      entries[at].state = state
    },
  }
  globalThis.window = {}
  t.after(() => { globalThis.history = oldHistory; globalThis.window = oldWindow })
  const alpha = routeHistoryIndex(0)
  at = 1
  const beta = routeHistoryIndex(alpha + 1)
  at = 0
  assert.equal(beta - routeHistoryIndex(beta + 1), 1)
  at = 1
  assert.equal(alpha - routeHistoryIndex(alpha + 1), -1)
  assert.deepEqual(entries.map(({ url }) => url), ['#/nodes/1', '#/nodes/2'])
})
