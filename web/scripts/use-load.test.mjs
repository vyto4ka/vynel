import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as jsxRuntime from 'react/jsx-runtime'
import ts from 'typescript'
import * as cache from '../src/cache.ts'

function loadUi(react, env) {
  const source = readFileSync(new URL('../src/ui.tsx', import.meta.url), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { jsx: ts.JsxEmit.ReactJSX, module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  })
  const modules = {
    react,
    'react-dom': { createPortal: (node) => node },
    'react/jsx-runtime': jsxRuntime,
    './api': {},
    './charts': { fmtBytes: String, TimeChart: () => null },
    './cache': cache,
    './format': { bytes: String },
    './jsonlink': { Link: 'a', useLinkHandlers: () => ({}) },
    './i18n': { fmtDate: String, locale: () => 'en', t: (k) => k },
  }
  const exports = {}
  const fn = new Function(
    'require',
    'exports',
    'setInterval',
    'clearInterval',
    'document',
    outputText,
  )
  fn((name) => modules[name] || {}, exports, env.setInterval, env.clearInterval, env.document)
  return exports
}

function createHarness() {
  const slots = []
  const effects = []
  let cursor = 0

  const depsEqual = (a, b) => a && b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))

  const react = {
    Children: {},
    Component: class {},
    Fragment: Symbol('Fragment'),
    createContext: (v) => ({ _v: v, Provider: () => null }),
    isValidElement: () => false,
    useContext: (ctx) => ctx._v,
    useId: () => 'id',
    useLayoutEffect: () => {},
    useState(initial) {
      const idx = cursor++
      if (!(idx in slots)) slots[idx] = typeof initial === 'function' ? initial() : initial
      return [slots[idx], (next) => { slots[idx] = typeof next === 'function' ? next(slots[idx]) : next }]
    },
    useRef(initial) {
      const idx = cursor++
      if (!(idx in slots)) slots[idx] = { current: initial }
      return slots[idx]
    },
    useCallback(fn, deps) {
      const idx = cursor++
      const prev = slots[idx]
      if (!prev || !depsEqual(prev.deps, deps)) {
        slots[idx] = { fn, deps }
      }
      return slots[idx].fn
    },
    useEffect(effect, deps) {
      const idx = cursor++
      const prev = slots[idx]
      if (!prev || !deps || !depsEqual(prev.deps, deps)) {
        effects.push({ idx, effect, deps, prevCleanup: prev?.cleanup })
      }
    },
  }

  let nextTimerId = 1
  const intervals = new Map()
  const listeners = new Map()
  const doc = {
    hidden: false,
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set())
      listeners.get(type).add(fn)
    },
    removeEventListener(type, fn) {
      listeners.get(type)?.delete(fn)
    },
    dispatch(type) {
      for (const fn of [...(listeners.get(type) || [])]) fn()
    },
  }

  const env = {
    setInterval(fn, ms) {
      const id = nextTimerId++
      intervals.set(id, { fn, ms })
      return id
    },
    clearInterval(id) {
      intervals.delete(id)
    },
    document: doc,
  }

  const { useLoad } = loadUi(react, env)

  return {
    intervals,
    listeners,
    doc,
    render(fn, deps, refreshMs, opts) {
      cursor = 0
      effects.length = 0
      const res = useLoad(fn, deps, refreshMs, opts)
      for (const item of effects) {
        if (typeof item.prevCleanup === 'function') item.prevCleanup()
        const cleanup = item.effect()
        slots[item.idx] = { deps: item.deps, cleanup }
      }
      return res
    },
    unmount() {
      for (const slot of slots) {
        if (slot && typeof slot.cleanup === 'function') slot.cleanup()
      }
    },
  }
}

test('useLoad starts, updates, and stops polling when refreshMs changes with static deps', async () => {
  cache.clearAllCache()
  const h = createHarness()
  const flush = () => new Promise((resolve) => setImmediate(resolve))
  let calls = 0
  const loader = async () => ({ seq: ++calls })

  // 1. Initial mount with refreshMs = 0: initial load runs, no polling timer registered.
  h.render(loader, [], 0, { cacheKey: 'vycheck-test', staleTimeMs: 2000 })
  await flush()
  assert.equal(calls, 1)
  assert.equal(h.intervals.size, 0)
  assert.equal(h.listeners.get('visibilitychange')?.size || 0, 0)

  // 2. Dynamic switch refreshMs: 0 -> 2000 with empty deps must register polling without refetching immediately.
  h.render(loader, [], 2000, { cacheKey: 'vycheck-test', staleTimeMs: 2000 })
  await flush()
  assert.equal(calls, 1)
  assert.equal(h.intervals.size, 1)
  const [firstTimer] = [...h.intervals.values()]
  assert.equal(firstTimer.ms, 2000)

  // 3. Interval tick triggers background refresh when tab is visible, skips when hidden.
  firstTimer.fn()
  await flush()
  assert.equal(calls, 2)

  h.doc.hidden = true
  firstTimer.fn()
  await flush()
  assert.equal(calls, 2)

  // 4. Returning tab to visible immediately triggers a background refresh.
  h.doc.hidden = false
  h.doc.dispatch('visibilitychange')
  await flush()
  assert.equal(calls, 3)

  // 5. Updating refreshMs: 2000 -> 15000 replaces the interval timer.
  h.render(loader, [], 15000, { cacheKey: 'vycheck-test', staleTimeMs: 2000 })
  assert.equal(h.intervals.size, 1)
  const [secondTimer] = [...h.intervals.values()]
  assert.equal(secondTimer.ms, 15000)

  // 6. Disabling polling (refreshMs: 0) cleans up timer and visibility listener.
  h.render(loader, [], 0, { cacheKey: 'vycheck-test', staleTimeMs: 2000 })
  assert.equal(h.intervals.size, 0)
  assert.equal(h.listeners.get('visibilitychange')?.size || 0, 0)

  h.unmount()
})
