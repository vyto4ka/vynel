// Клиентский SWR-кэш данных и UI-состояния вкладок в памяти браузера.
// API панели намеренно отдаёт Cache-Control: no-store, поэтому мгновенное переключение
// вкладок обеспечивается этим модулем и полностью очищается при выходе из аккаунта.

type CacheEntry<T = unknown> = {
  data: T
  updatedAt: number
}

type InFlightEntry = {
  promise: Promise<unknown>
  startedAt: number
}

const IN_FLIGHT_MAX_MS = 30000

const entries = new Map<string, CacheEntry>()
const inFlight = new Map<string, InFlightEntry>()
const listeners = new Map<string, Set<() => void>>()
const uiStates = new Map<string, unknown>()
let epoch = 0

function notify(key: string) {
  const subs = listeners.get(key)
  if (!subs) return
  subs.forEach((fn) => fn())
}

export function getCacheEntry<T>(key?: string): CacheEntry<T> | undefined {
  if (!key) return undefined
  return entries.get(key) as CacheEntry<T> | undefined
}

export function setCacheEntry<T>(key: string, data: T | null) {
  // A mutation may finish while a read of the previous value is in flight.
  inFlight.delete(key)
  if (data === null) {
    entries.delete(key)
  } else {
    entries.set(key, { data, updatedAt: Date.now() })
  }
  notify(key)
}

export function isCacheFresh(key?: string, staleTimeMs = 0): boolean {
  if (!key || staleTimeMs <= 0) return false
  const e = entries.get(key)
  if (!e) return false
  return Date.now() - e.updatedAt < staleTimeMs
}

export function subscribeCache(key: string | undefined, listener: () => void): () => void {
  if (!key) return () => {}
  let subs = listeners.get(key)
  if (!subs) {
    subs = new Set()
    listeners.set(key, subs)
  }
  subs.add(listener)
  return () => {
    const s = listeners.get(key)
    if (!s) return
    s.delete(listener)
    if (s.size === 0) listeners.delete(key)
  }
}

// fetchCached дедуплицирует одновременные запросы с одним cacheKey и записывает ответ в кэш.
export function fetchCached<T>(key: string, fn: () => Promise<T>, force = false): Promise<T> {
  if (!force) {
    const existing = inFlight.get(key)
    if (existing && Date.now() - existing.startedAt < IN_FLIGHT_MAX_MS) {
      return existing.promise as Promise<T>
    }
  }
  const reqEpoch = epoch
  const entry: InFlightEntry = { promise: null as unknown as Promise<T>, startedAt: Date.now() }
  const p = fn()
    .then((res) => {
      if (reqEpoch === epoch && inFlight.get(key) === entry) {
        setCacheEntry(key, res)
      }
      return res
    })
    .finally(() => {
      if (inFlight.get(key) === entry) inFlight.delete(key)
    })
  entry.promise = p
  inFlight.set(key, entry)
  return p
}

// prefetch прогревает кэш в фоне (например, при наведении курсора на вкладку), если данных нет или они устарели.
export function prefetch<T>(key: string, fn: () => Promise<T>, staleTimeMs = 15000) {
  const existing = inFlight.get(key)
  if (isCacheFresh(key, staleTimeMs) || (existing && Date.now() - existing.startedAt < IN_FLIGHT_MAX_MS)) return
  fetchCached(key, fn).catch(() => {})
}

export function invalidateCache(matcher: string | string[] | RegExp) {
  if (Array.isArray(matcher)) {
    for (const m of matcher) invalidateCache(m)
    return
  }
  const matches = (k: string) =>
    typeof matcher === 'string' ? k === matcher || k.startsWith(matcher + ':') : matcher.test(k)
  for (const k of Array.from(inFlight.keys())) {
    if (matches(k)) inFlight.delete(k)
  }
  for (const k of Array.from(entries.keys())) {
    if (matches(k)) {
      const cur = entries.get(k)
      if (cur) entries.set(k, { data: cur.data, updatedAt: 0 })
    }
  }
}

export function getUIState<T>(key: string, fallback: T): T {
  return uiStates.has(key) ? (uiStates.get(key) as T) : fallback
}

export function setUIState<T>(key: string, value: T) {
  uiStates.set(key, value)
}

export function clearAllCache() {
  epoch++
  entries.clear()
  inFlight.clear()
  uiStates.clear()
}
