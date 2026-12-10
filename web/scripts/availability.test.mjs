import assert from 'node:assert/strict'
import test from 'node:test'
import { fmtUptime, uptimeColor } from '../src/availability.ts'

const node = (uptimePct, totalDowntimeSec = 0, ongoing = false) => ({ uptimePct, totalDowntimeSec, ongoing })

test('an outage rounded to 100% is shown as <100%, a zero-second one is not', () => {
  assert.equal(fmtUptime(node(100)), '100%')
  assert.equal(fmtUptime(node(100, 20)), '<100%')
  assert.equal(fmtUptime(node(100, 0, true)), '<100%')
  assert.equal(fmtUptime(node(99.999, 0)), '100%')
  assert.equal(fmtUptime(node(99.5, 3000)), '99.50%')
  assert.equal(fmtUptime({ uptimePct: 100, watchedDowntimeSec: 5, watchedOngoingOutages: 0 }), '<100%')
})

test('the uptime colour only gets worse as uptime drops', () => {
  const order = { green: 0, amber: 1, pink: 2 }
  let prev = 0
  for (let u = 100; u >= 90; u = Math.round((u - 0.01) * 100) / 100) {
    const rank = order[uptimeColor(u)]
    assert.ok(rank >= prev, `colour got better at ${u}%`)
    prev = rank
  }
  assert.equal(uptimeColor(99.5), 'green')
  assert.equal(uptimeColor(98), 'amber')
  assert.equal(uptimeColor(97.99), 'pink')
})
