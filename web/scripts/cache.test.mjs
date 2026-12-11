import assert from 'node:assert/strict'
import test from 'node:test'
import { fetchCached, getCacheEntry, invalidateCache, isCacheFresh, setCacheEntry, subscribeCache } from '../src/cache.ts'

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

test('invalidateCache drops in-flight fetches and marks existing entries stale', async () => {
  const preMutation = Promise.withResolvers()
  const pendingRead = fetchCached('xray/templates', () => preMutation.promise)

  invalidateCache(['xray/templates'])
  preMutation.resolve([{ id: 'stale' }])
  await pendingRead

  assert.equal(getCacheEntry('xray/templates'), undefined)
  assert.equal(isCacheFresh('xray/templates', 15000), false)

  setCacheEntry('xray/templates', [{ id: 'before-mutation' }])
  const poll = Promise.withResolvers()
  const pendingPoll = fetchCached('xray/templates', () => poll.promise)

  invalidateCache(['xray/templates'])
  poll.resolve([{ id: 'stale-poll' }])
  await pendingPoll

  assert.deepEqual(getCacheEntry('xray/templates').data, [{ id: 'before-mutation' }])
  assert.equal(isCacheFresh('xray/templates', 15000), false)
})
