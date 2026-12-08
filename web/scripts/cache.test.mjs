import assert from 'node:assert/strict'
import test from 'node:test'
import { fetchCached, getCacheEntry, setCacheEntry, subscribeCache } from '../src/cache.ts'

test('a late poll cannot replace the saved settings or notify their subscribers', async () => {
  const updates = []
  const unsubscribe = subscribeCache('bot', () => updates.push(getCacheEntry('bot').data))
  const poll = Promise.withResolvers()
  const read = fetchCached('bot', () => poll.promise)

  setCacheEntry('bot', { alerts: true })
  poll.resolve({ alerts: false })
  await read
  unsubscribe()

  assert.deepEqual(updates, [{ alerts: true }])
  assert.deepEqual(getCacheEntry('bot').data, { alerts: true })
})
