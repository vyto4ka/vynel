import { Children, Component, createContext, CSSProperties, Fragment, InputHTMLAttributes, isValidElement, ReactNode, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Day } from './api'
import { fmtBytes, TimeChart } from './charts'
import { clearAllCache, fetchCached, getCacheEntry, isCacheFresh, setCacheEntry, subscribeCache } from './cache'
import { bytes } from './format'
import { Link, useLinkHandlers } from './jsonlink'
import { fmtDate, locale, t } from './i18n'
import { setTelegramClosingGuard } from './telegram'

// ---------- иконки ----------

const paths: Record<string, ReactNode> = {
  dashboard: <><rect x="3" y="3" width="7" height="9" rx="1.5" /><rect x="14" y="3" width="7" height="5" rx="1.5" /><rect x="14" y="12" width="7" height="9" rx="1.5" /><rect x="3" y="16" width="7" height="5" rx="1.5" /></>,
  users: <><circle cx="9" cy="8" r="3.5" /><path d="M2.5 20c.6-3.6 3.3-5.5 6.5-5.5s5.9 1.9 6.5 5.5" /><path d="M16 4.5a3.5 3.5 0 0 1 0 7M18 14.8c1.9.6 3.2 2.3 3.5 5.2" /></>,
  groups: <><rect x="3" y="4" width="18" height="6" rx="2" /><rect x="3" y="14" width="18" height="6" rx="2" /><circle cx="7" cy="7" r=".8" /><circle cx="7" cy="17" r=".8" /></>,
  templates: <><path d="M6 3h9l4 4v14H6z" /><path d="M15 3v4h4M9 12h7M9 16h5" /></>,
  nodes: <><rect x="3" y="4" width="18" height="7" rx="2" /><rect x="3" y="13" width="18" height="7" rx="2" /><path d="M7 7.5h.01M7 16.5h.01M11 7.5h6M11 16.5h6" /></>,
  profiles: <><path d="M12 3 3 8l9 5 9-5z" /><path d="m3 13 9 5 9-5" /></>,
  settings: <><circle cx="12" cy="12" r="3" /><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z" /></>,
  audit: <><path d="M12 7v5l3 2" /><circle cx="12" cy="12" r="9" /></>,
  account: <><circle cx="12" cy="8" r="4" /><path d="M4 21c1-4 4-6 8-6s7 2 8 6" /></>,
  logout: <><path d="M15 4h3a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-3" /><path d="M10 17l-5-5 5-5M5 12h11" /></>,
  plus: <path d="M12 5v14M5 12h14" />,
  close: <path d="M6 6l12 12M18 6 6 18" />,
  menu: <path d="M4 7h16M4 12h16M4 17h16" />,
  collapse: <path d="m15 6-6 6 6 6" />,
  expand: <path d="m9 6 6 6-6 6" />,
  copy: <><rect x="9" y="9" width="11" height="11" rx="2" /><path d="M5 15V5a2 2 0 0 1 2-2h10" /></>,
  refresh: <><path d="M20 11a8 8 0 1 0-2.3 5.7" /><path d="M20 4v7h-7" /></>,
  trash: <><path d="M4 7h16M10 11v6M14 11v6" /><path d="M6 7l1 13h10l1-13M9 7V4h6v3" /></>,
  edit: <><path d="M4 20h4L19 9l-4-4L4 16z" /><path d="m13.5 6.5 4 4" /></>,
  search: <><circle cx="11" cy="11" r="7" /><path d="m20 20-3.5-3.5" /></>,
  key: <><circle cx="8" cy="15" r="4" /><path d="m11 12 9-9M17 6l3 3" /></>,
  link: <><path d="M10 14a5 5 0 0 0 7 0l3-3a5 5 0 0 0-7-7l-1 1" /><path d="M14 10a5 5 0 0 0-7 0l-3 3a5 5 0 0 0 7 7l1-1" /></>,
  telegram: <path d="M21 4 3 11l6 2.5M21 4l-4 16-8-6.5M21 4 9 13.5V19l3-3.5" />,
  code: <path d="m8 7-5 5 5 5M16 7l5 5-5 5" />,
  xray: <><path d="M12 2.5 20 7v10l-8 4.5L4 17V7z" /><path d="m9 9.5 6 5M15 9.5l-6 5" /></>,
  check: <path d="m5 12.5 4.5 4.5L19 7.5" />,
  chart: <><path d="M4 4v16h16" /><path d="m7 14 4-4 3 3 5-6" /></>,
  wallet: <><rect x="3" y="6" width="18" height="14" rx="2.5" /><path d="M3 10h18M16 15h2M6 6l9-3 2 3" /></>,
  external: <><path d="M14 4h6v6M20 4l-9 9" /><path d="M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" /></>,
  more: <><circle cx="12" cy="5" r="1.3" /><circle cx="12" cy="12" r="1.3" /><circle cx="12" cy="19" r="1.3" /></>,
  power: <><path d="M12 3v8" /><path d="M6.3 7.3a8 8 0 1 0 11.4 0" /></>,
  plug: <><path d="M9 3v5M15 3v5" /><path d="M6 8h12v3a6 6 0 0 1-12 0z" /><path d="M12 17v4" /></>,
  sub: <><rect x="6" y="2.5" width="12" height="19" rx="2.5" /><path d="M10 6h4M9.5 11h5M9.5 14.5h5M11 18h2" /></>,
  move: <><path d="M5 12h14M13 6l6 6-6 6" /><path d="M11 4H6a1 1 0 0 0-1 1v14a1 1 0 0 0 1 1h5" /></>,
  download: <><path d="M12 4v11M7 11l5 5 5-5" /><path d="M5 20h14" /></>,
  upload: <><path d="M12 16V5M7 9l5-5 5 5" /><path d="M5 20h14" /></>,
  help: <><circle cx="12" cy="12" r="9" /><path d="M9.2 9a2.9 2.9 0 0 1 5.7.9c0 1.9-2.9 2.4-2.9 4.1" /><path d="M12 17.5h.01" /></>,
  chevron: <path d="m6 9 6 6 6-6" />,
  grip: <><circle cx="9" cy="6" r="1.2" /><circle cx="15" cy="6" r="1.2" /><circle cx="9" cy="12" r="1.2" /><circle cx="15" cy="12" r="1.2" /><circle cx="9" cy="18" r="1.2" /><circle cx="15" cy="18" r="1.2" /></>,
  qr: <><rect x="3" y="3" width="7" height="7" rx="1" /><rect x="14" y="3" width="7" height="7" rx="1" /><rect x="3" y="14" width="7" height="7" rx="1" /><path d="M14 14h3v3h-3zM18 18h3v3h-3zM14 20h2" /></>,
  fullscreen: <path d="M8 3H5a2 2 0 0 0-2 2v3m18 0V5a2 2 0 0 0-2-2h-3m0 18h3a2 2 0 0 0 2-2v-3M3 16v3a2 2 0 0 0 2 2h3" />,
  shield: <path d="M12 3 5 6v6c0 4.5 3 7.7 7 9 4-1.3 7-4.5 7-9V6l-7-3z" />,
  globe: <><circle cx="12" cy="12" r="9" /><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18" /></>,
  cloud: <path d="M17.5 19H7a4.5 4.5 0 0 1-.5-8.97A5.5 5.5 0 0 1 17.2 8.6 4 4 0 0 1 17.5 19z" />,
  'arrow-up': <path d="M12 19V5M6 11l6-6 6 6" />,
  'arrow-down': <path d="M12 5v14M6 13l6 6 6-6" />,
  calendar: <><rect x="3.5" y="4.5" width="17" height="16" rx="2.5" /><path d="M8 3v3M16 3v3M3.5 9.5h17" /></>,
  eye: <><path d="M2 12s3.6-6.5 10-6.5S22 12 22 12s-3.6 6.5-10 6.5S2 12 2 12z" /><circle cx="12" cy="12" r="2.8" /></>,
  'eye-off': <><path d="M10.6 5.6A10.7 10.7 0 0 1 12 5.5c6.4 0 10 6.5 10 6.5a17.6 17.6 0 0 1-3.2 4.1M6.3 6.3C3.7 8.1 2 12 2 12s3.6 6.5 10 6.5c1.9 0 3.6-.5 5-1.3" /><path d="M9.9 9.9a3 3 0 0 0 4.2 4.2" /><path d="M3 3l18 18" /></>,
}

export function Icon({ name, size }: { name: string; size?: number }) {
  return (
    <svg viewBox="0 0 24 24" width={size} height={size} fill="none" stroke="currentColor" strokeWidth={1.75} strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      {paths[name]}
    </svg>
  )
}

// Логотип vynel — тот же, что в README (docs/images/logo.svg).
export function Logo({ size = 36 }: { size?: number }) {
  const id = useId()
  return (
    <svg className="brand-logo" width={size} height={size} viewBox="0 0 96 96" role="img" aria-label="vynel">
      <defs>
        <linearGradient id={id} x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#39c5bb" />
          <stop offset="1" stopColor="#ff5fa2" />
        </linearGradient>
      </defs>
      <rect x="4" y="4" width="88" height="88" rx="24" fill={`url(#${id})`} />
      <path d="M30 34 L48 66 L66 34" fill="none" stroke="var(--inverse-on-surface)" strokeWidth="9" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

// ---------- уведомления ----------

type Toast = { id: number; text: string; err?: boolean }
const ToastCtx = createContext<(text: string, err?: boolean) => void>(() => {})
export const useToast = () => useContext(ToastCtx)

function ToastItem({ item, onDismiss }: { item: Toast; onDismiss: (id: number) => void }) {
  const [paused, setPaused] = useState(false)
  const remainingRef = useRef(item.err ? 6000 : 3000)
  const startedAtRef = useRef(0)

  useEffect(() => {
    if (paused) return
    startedAtRef.current = Date.now()
    const timer = setTimeout(() => onDismiss(item.id), remainingRef.current)
    return () => clearTimeout(timer)
  }, [paused, item.id, onDismiss])

  const pause = () => {
    if (paused) return
    const elapsed = Date.now() - startedAtRef.current
    remainingRef.current = Math.max(400, remainingRef.current - elapsed)
    setPaused(true)
  }

  return (
    <div
      className={'toast' + (item.err ? ' err' : '')}
      onMouseEnter={pause}
      onMouseLeave={() => setPaused(false)}
    >
      <span className="toast-text">{item.text}</span>
      <button
        type="button"
        className="toast-close"
        onClick={() => onDismiss(item.id)}
        aria-label={t('common.close')}
      >
        <Icon name="close" size={14} />
      </button>
    </div>
  )
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [list, setList] = useState<Toast[]>([])
  const dismiss = useCallback((id: number) => {
    setList((l) => l.filter((item) => item.id !== id))
  }, [])
  const push = useCallback((text: string, err?: boolean) => {
    const id = Date.now() + Math.random()
    setList((l) => [...l, { id, text, err }])
  }, [])
  return (
    <ToastCtx.Provider value={push}>
      {children}
      <div className="toasts">
        {list.map((item) => (
          <ToastItem key={item.id} item={item} onDismiss={dismiss} />
        ))}
      </div>
    </ToastCtx.Provider>
  )
}

// Выполнить действие с уведомлением об ошибке/успехе.
export function useAction() {
  const toast = useToast()
  return useCallback(
    async <T,>(fn: () => Promise<T>, ok?: string): Promise<T | undefined> => {
      try {
        const r = await fn()
        if (ok) toast(ok)
        return r
      } catch (e: any) {
        toast(e?.message || String(e), true)
        return undefined
      }
    },
    [toast],
  )
}

// ---------- загрузка данных ----------

export type LoadOptions = {
  cacheKey?: string
  staleTimeMs?: number
  keepPreviousData?: boolean
  enabled?: boolean
}

export function clearLoadCache() { clearAllCache() }

export function useLoad<T>(
  fn: (signal?: AbortSignal) => Promise<T>,
  deps: unknown[] = [],
  refreshMs = 0,
  cacheOrOpts?: string | LoadOptions,
) {
  const opts: LoadOptions = typeof cacheOrOpts === 'string' ? { cacheKey: cacheOrOpts } : (cacheOrOpts || {})
  const { cacheKey, staleTimeMs = 10000, keepPreviousData = true, enabled = true } = opts
  const warmEntry = getCacheEntry<T>(cacheKey)
  const [loading, setLoading] = useState(() => enabled && !warmEntry)
  const [data, setDataState] = useState<T | null>(() => warmEntry ? warmEntry.data : null)
  const dataRef = useRef<T | null>(data)
  dataRef.current = data
  const [error, setError] = useState<string | null>(null)
  const requestId = useRef(0)
  const controller = useRef<AbortController | null>(null)
  const inFlight = useRef(false)
  const fnRef = useRef(fn)
  fnRef.current = fn
  const cacheKeyRef = useRef(cacheKey)
  const prevCacheKey = useRef(cacheKey)

  // Синхронное переключение данных при смене cacheKey (например stats:7d -> stats:30d) без моргания в <Loading />.
  if (prevCacheKey.current !== cacheKey) {
    prevCacheKey.current = cacheKey
    cacheKeyRef.current = cacheKey
    const nextEntry = getCacheEntry<T>(cacheKey)
    if (nextEntry) {
      if (data !== nextEntry.data) setDataState(nextEntry.data)
      if (loading) setLoading(false)
      if (error) setError(null)
    } else if (!keepPreviousData && data !== null) {
      setDataState(null)
      if (enabled && !loading) setLoading(true)
    }
  } else {
    cacheKeyRef.current = cacheKey
  }

  // Синхронизация всех смонтированных компонентов с одинаковым cacheKey (например Shell и Nodes по 'updates').
  useEffect(() => {
    if (!cacheKey) return
    return subscribeCache(cacheKey, () => {
      const cur = getCacheEntry<T>(cacheKey)
      setDataState(cur ? cur.data : null)
      if (cur) {
        setLoading(false)
        setError(null)
      }
    })
  }, [cacheKey])

  const setData = useCallback((next: T | null | ((prev: T | null) => T | null)) => {
    const key = cacheKeyRef.current
    const prev = key ? (getCacheEntry<T>(key)?.data ?? dataRef.current) : dataRef.current
    const val = typeof next === 'function' ? (next as (p: T | null) => T | null)(prev) : next
    dataRef.current = val
    setDataState(val)
    if (key) {
      setCacheEntry(key, val)
    }
  }, [])

  // Новый явный запрос прерывает предыдущий; фоновый опрос пропускается, если запрос уже летит.
  const runLoad = useCallback(async (background: boolean, force = false) => {
    if (background && inFlight.current) return
    const key = cacheKeyRef.current
    const id = ++requestId.current
    controller.current?.abort()
    const ac = new AbortController()
    controller.current = ac
    inFlight.current = true
    if (!background) {
      setLoading(true)
      setError(null)
    }
    try {
      const result = key
        ? await fetchCached<T>(key, () => fnRef.current(), force)
        : await fnRef.current(ac.signal)
      if (id !== requestId.current) return
      // The subscription publishes cached reads only if a newer request or write hasn't superseded them.
      if (!key) setDataState(result)
      setError(null)
    } catch (e: any) {
      if (id !== requestId.current || ac.signal.aborted) return
      setError(e?.message || String(e))
    } finally {
      if (id === requestId.current) {
        inFlight.current = false
        setLoading(false)
      }
    }
  }, [])

  const reload = useCallback(() => runLoad(false, true), [runLoad])

  useEffect(() => {
    if (!enabled) {
      inFlight.current = false
      setLoading(false)
      return
    }
    inFlight.current = false
    const key = cacheKeyRef.current
    const entry = getCacheEntry<T>(key)
    if (entry) {
      setDataState(entry.data)
      setLoading(false)
    }
    if (!isCacheFresh(key, staleTimeMs)) {
      const hasWarm = !!entry || (keepPreviousData && data !== null)
      runLoad(hasWarm, false)
    }
    return () => { requestId.current++; inFlight.current = false; controller.current?.abort() }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, ...deps])

  useEffect(() => {
    if (!enabled || !refreshMs) return
    const tick = () => {
      if (typeof document === 'undefined' || !document.hidden) runLoad(true, true)
    }
    const timer = setInterval(tick, refreshMs)
    const onVis = () => {
      if (typeof document !== 'undefined' && !document.hidden) runLoad(true, true)
    }
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onVis)
    return () => {
      clearInterval(timer)
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVis)
    }
  }, [enabled, refreshMs, runLoad])

  const effectiveData = cacheKey && warmEntry && data === null ? warmEntry.data : data
  return { data: effectiveData, error, loading, reload, setData }
}

export function Loading({ error, onRetry }: { error?: string | null; onRetry?: () => void }) {
  if (error) {
    return (
      <div className="alert pink alert-row">
        <span className="grow">{error}</span>
        {onRetry && (
          <button type="button" className="btn sm" onClick={onRetry}>
            <Icon name="refresh" size={14} />{' '}{t('ui.retry')}
          </button>
        )}
      </div>
    )
  }
  return <div className="empty">{t('common.loading')}</div>
}

export class PageErrorBoundary extends Component<
  { resetKey?: string; children: ReactNode },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null }

  static getDerivedStateFromError(error: Error) {
    return { error }
  }

  componentDidUpdate(prevProps: { resetKey?: string }) {
    if (this.state.error && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ error: null })
    }
  }

  render() {
    if (this.state.error) {
      return (
        <div className="card card-pad">
          <div className="alert pink" style={{ marginBottom: 12 }}>
            <div><b>{t('ui.page_error_title')}</b></div>
            {this.state.error.message && <div className="small muted" style={{ marginTop: 4 }}>{this.state.error.message}</div>}
          </div>
          <div className="row" style={{ gap: 8 }}>
            <button type="button" className="btn primary sm" onClick={() => this.setState({ error: null })}>
              <Icon name="refresh" size={14} />{' '}{t('ui.retry')}
            </button>
            <button type="button" className="btn sm" onClick={() => location.reload()}>
              {t('ui.reload_page')}
            </button>
          </div>
        </div>
      )
    }
    return this.props.children
  }
}

// ---------- оверлеи и горячие клавиши ----------

const escapeStack: Array<() => void> = []
const escapeListeners = new Set<(depth: number) => void>()
let escapeListenerAttached = false

function notifyEscapeStack() {
  const depth = escapeStack.length
  escapeListeners.forEach((fn) => fn(depth))
}

export function getEscapeStackDepth(): number {
  return escapeStack.length
}

export function onEscapeStackChange(fn: (depth: number) => void): () => void {
  escapeListeners.add(fn)
  fn(escapeStack.length)
  return () => { escapeListeners.delete(fn) }
}

export function popEscape(): boolean {
  if (escapeStack.length === 0) return false
  const top = escapeStack[escapeStack.length - 1]
  top()
  return true
}

function handleGlobalEscape(e: KeyboardEvent) {
  if (e.key !== 'Escape' || escapeStack.length === 0) return
  e.preventDefault()
  e.stopPropagation()
  popEscape()
}

// useEscape регистрирует обработчик Escape в общем стеке: закрывается только верхний оверлей.
export function useEscape(active: boolean, onClose: () => void) {
  const ref = useRef(onClose)
  ref.current = onClose
  useEffect(() => {
    if (!active) return
    if (!escapeListenerAttached) {
      window.addEventListener('keydown', handleGlobalEscape, true)
      escapeListenerAttached = true
    }
    const fn = () => ref.current()
    escapeStack.push(fn)
    notifyEscapeStack()
    return () => {
      const idx = escapeStack.lastIndexOf(fn)
      if (idx >= 0) {
        escapeStack.splice(idx, 1)
        notifyEscapeStack()
      }
    }
  }, [active])
}

// isEditable — фокус в поле ввода / редакторе, где глобальные хоткеи не должны мешать.
export function isEditable(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  if (target.isContentEditable) return true
  const tag = target.tagName
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || !!target.closest('.cm-editor')
}

// useRangeSelection — выделение элементов списка с поддержкой Shift+Click (диапазон).
export function useRangeSelection<T>(items: T[], selected: T[], setSelected: (next: T[] | ((prev: T[]) => T[])) => void) {
  const anchorRef = useRef<T | null>(null)
  const toggleItem = useCallback((id: T, shiftKey: boolean) => {
    const idx = items.indexOf(id)
    if (shiftKey && anchorRef.current !== null && idx >= 0) {
      const aIdx = items.indexOf(anchorRef.current)
      if (aIdx >= 0) {
        const [from, to] = aIdx <= idx ? [aIdx, idx] : [idx, aIdx]
        const range = items.slice(from, to + 1)
        const anchorSelected = selected.includes(anchorRef.current)
        setSelected((prev) => {
          const set = new Set(prev)
          if (anchorSelected) range.forEach((x) => set.add(x))
          else range.forEach((x) => set.delete(x))
          return Array.from(set)
        })
        return
      }
    }
    anchorRef.current = id
    setSelected((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
  }, [items, selected, setSelected])

  const resetAnchor = useCallback(() => { anchorRef.current = null }, [])
  return { toggleItem, resetAnchor }
}

export function Modal({
  title,
  children,
  footer,
  onClose,
  wide,
  xl,
  dirty,
  confirmClose,
}: {
  title: ReactNode
  children: ReactNode
  footer?: ReactNode
  onClose: () => void
  wide?: boolean
  xl?: boolean
  dirty?: boolean
  confirmClose?: string
}) {
  const confirm = useConfirm()
  const guardId = useId()
  const backdropDown = useRef(false)
  const confirmingRef = useRef(false)

  useEffect(() => {
    if (!dirty) return
    const key = `modal:${guardId}`
    setTelegramClosingGuard(key, true)
    return () => setTelegramClosingGuard(key, false)
  }, [dirty, guardId])

  const requestClose = useCallback(() => {
    if (!dirty) {
      onClose()
      return
    }
    if (confirmingRef.current) return
    confirmingRef.current = true
    confirm(confirmClose || t('ui.unsaved_close_confirm'), t('ui.discard_close'), true).then((ok) => {
      confirmingRef.current = false
      if (ok) onClose()
    })
  }, [dirty, confirmClose, confirm, onClose])

  useEscape(true, requestClose)
  return (
    <div
      className="modal-back"
      onMouseDown={(e) => { backdropDown.current = e.target === e.currentTarget }}
      onClick={(e) => {
        const shouldClose = backdropDown.current && e.target === e.currentTarget
        backdropDown.current = false
        if (shouldClose) requestClose()
      }}
    >
      <div className={'modal' + (wide ? ' wide' : '') + (xl ? ' xl' : '')} role="dialog">
        <div className="modal-head">
          <h2>{title}</h2>
          <button type="button" className="btn ghost icon sm" onClick={requestClose} aria-label={t('common.close')}><Icon name="close" /></button>
        </div>
        <div className="modal-body">{children}</div>
        {footer && <div className="modal-foot">{footer}</div>}
      </div>
    </div>
  )
}

export function Drawer({ title, children, onClose, actions }: { title: ReactNode; children: ReactNode; onClose: () => void; actions?: ReactNode }) {
  useEscape(true, onClose)
  return (
    <>
      <div className="drawer-back" onClick={onClose} />
      <aside className="drawer">
        <div className="drawer-head">
          <h2 className="grow ellipsis">{title}</h2>
          {actions}
          <button className="btn ghost icon sm" onClick={onClose} aria-label={t('common.close')}><Icon name="close" /></button>
        </div>
        <div className="drawer-body">{children}</div>
      </aside>
    </>
  )
}

type ConfirmState = { text: ReactNode; ok: string; danger?: boolean; resolve: (v: boolean) => void } | null
const ConfirmCtx = createContext<(text: ReactNode, ok?: string, danger?: boolean) => Promise<boolean>>(async () => false)
export const useConfirm = () => useContext(ConfirmCtx)

export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [st, setSt] = useState<ConfirmState>(null)
  const ask = useCallback((text: ReactNode, ok = t('common.yes'), danger = true) => new Promise<boolean>((resolve) => setSt({ text, ok, danger, resolve })), [])
  const close = (v: boolean) => {
    st?.resolve(v)
    setSt(null)
  }
  return (
    <ConfirmCtx.Provider value={ask}>
      {children}
      {st && (
        <Modal title={t('ui.confirmation')} onClose={() => close(false)}
          footer={<><button type="button" className="btn ghost" autoFocus={!!st.danger} onClick={() => close(false)}>{t('common.cancel')}</button>
            <button type="button" className={'btn ' + (st.danger ? 'pink' : 'primary')} autoFocus={!st.danger} onClick={() => close(true)}>{st.ok}</button></>}>
          <div className="text-2">{st.text}</div>
        </Modal>
      )}
    </ConfirmCtx.Provider>
  )
}

// ---------- меню (портал в body, не обрезается таблицами и drawer) ----------

export type MenuItem = { label: ReactNode; icon?: string; danger?: boolean; disabled?: boolean; onClick: () => void } | 'divider'

function useMenuPos(open: boolean, anchor: React.RefObject<HTMLElement | null>, pop: React.RefObject<HTMLDivElement | null>) {
  const [pos, setPos] = useState<{ left: number; top: number } | null>(null)
  useLayoutEffect(() => {
    if (!open || !anchor.current) return setPos(null)
    const place = () => {
      if (!anchor.current) return
      const r = anchor.current.getBoundingClientRect()
      const w = pop.current?.offsetWidth || 220
      const h = pop.current?.offsetHeight || 200
      const left = Math.max(8, Math.min(r.right - w, window.innerWidth - w - 8))
      const up = r.bottom + 6 + h > window.innerHeight - 8 && r.top - 6 - h > 8
      const rawTop = up ? r.top - 6 - h : r.bottom + 6
      const top = Math.max(8, Math.min(rawTop, Math.max(8, window.innerHeight - h - 8)))
      setPos({ left, top })
    }
    place()
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
  }, [open, anchor, pop])
  return pos
}

// Меню по кнопке: рендерится в портал, закрывается кликом мимо, Esc и после выбора пункта.
export function Menu({ title, items, icon = 'more' }: { title: string; items: MenuItem[]; icon?: string }) {
  const [open, setOpen] = useState(false)
  const btn = useRef<HTMLButtonElement>(null)
  const pop = useRef<HTMLDivElement>(null)
  const pos = useMenuPos(open, btn, pop)
  useEscape(open, () => setOpen(false))
  useEffect(() => {
    if (!open) return
    const down = (e: PointerEvent) => {
      if (!btn.current?.contains(e.target as Node) && !pop.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', down)
    return () => document.removeEventListener('pointerdown', down)
  }, [open])
  return (
    <div className="menu-wrap">
      <button type="button" ref={btn} className={'btn ghost icon sm' + (open ? ' on' : '')} title={title} aria-haspopup="menu" aria-expanded={open}
        onClick={(e) => { e.stopPropagation(); setOpen((o) => !o) }}><Icon name={icon} /></button>
      {open && createPortal(
        <div ref={pop} className="menu portal-menu" role="menu"
          style={pos ? { left: pos.left, top: pos.top } : { left: -9999, top: -9999, visibility: 'hidden' }}
          onClick={(e) => e.stopPropagation()}>
          {items.map((it, i) => it === 'divider' ? <div key={i} className="menu-divider" /> : (
            <button key={i} type="button" role="menuitem" className={'menu-item' + (it.danger ? ' danger' : '')} disabled={it.disabled}
              onClick={() => { setOpen(false); it.onClick() }}>
              {it.icon && <Icon name={it.icon} />}<span>{it.label}</span>
            </button>
          ))}
        </div>,
        document.body,
      )}
    </div>
  )
}

// SideTooltip — мгновенный портальный тултип справа от иконки в свёрнутом сайдбаре.
export function SideTooltip({ label, active, slim, children }: { label: string; active: boolean; slim?: boolean; children: ReactNode }) {
  const [pos, setPos] = useState<{ left: number; top: number } | null>(null)
  const wrap = useRef<HTMLDivElement>(null)
  const show = () => {
    if (!active || !wrap.current || window.innerWidth <= 860) return
    const r = wrap.current.getBoundingClientRect()
    const side = wrap.current.closest('.sidebar')
    const edge = side ? Math.min(side.getBoundingClientRect().right, 64) : r.right
    const top = Math.max(16, Math.min(r.top + r.height / 2, window.innerHeight - 16))
    setPos({ left: edge + 10, top })
  }
  const hide = () => setPos(null)
  useEffect(() => { setPos(null) }, [active, label])
  useEffect(() => {
    if (!pos) return
    const onResize = () => { if (window.innerWidth <= 860) setPos(null) }
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [pos])
  return (
    <div ref={wrap} className={'side-tip-wrap' + (slim ? ' slim' : '')} onMouseEnter={show} onMouseLeave={hide} onFocus={show} onBlur={hide} onPointerDown={hide} onClick={hide}>
      {children}
      {active && pos && createPortal(
        <div className="side-tooltip" role="tooltip" style={{ left: pos.left, top: pos.top }}>{label}</div>,
        document.body,
      )}
    </div>
  )
}

// ---------- мелочи ----------

export function Badge({ color, children, dot }: { color?: string; children: ReactNode; dot?: boolean }) {
  return <span className={'badge ' + (color || '')}>{dot && <span className="dot" />}{children}</span>
}

// Info — тихая подсказка по наведению/клику без навязчивого кружка.
export function Info({ children, label = t('ui.what_is_this') }: { children: ReactNode; label?: string }) {
  const [open, setOpen] = useState<'hover' | 'click' | null>(null)
  const btn = useRef<HTMLButtonElement>(null)
  const pop = useRef<HTMLDivElement>(null)
  const [pos, setPos] = useState<{ left: number; top: number; up: boolean } | null>(null)
  useEscape(open === 'click', () => setOpen(null))
  useLayoutEffect(() => {
    if (!open || !btn.current) return setPos(null)
    const place = () => {
      if (!btn.current) return
      const r = btn.current.getBoundingClientRect()
      const w = pop.current?.offsetWidth || Math.min(320, window.innerWidth - 16)
      const h = pop.current?.offsetHeight || 0
      const up = r.bottom + 8 + h > window.innerHeight - 8 && r.top - 8 - h > 8
      const rawTop = up ? r.top - 8 - h : r.bottom + 8
      const top = Math.max(8, Math.min(rawTop, Math.max(8, window.innerHeight - h - 8)))
      const left = Math.max(8, Math.min(r.left + r.width / 2 - w / 2, Math.max(8, window.innerWidth - w - 8)))
      setPos({ left, top, up })
    }
    place()
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
  }, [open])
  useEffect(() => {
    if (open !== 'click') return
    const close = (e: Event) => {
      if (!btn.current?.contains(e.target as Node) && !pop.current?.contains(e.target as Node)) setOpen(null)
    }
    document.addEventListener('pointerdown', close)
    return () => {
      document.removeEventListener('pointerdown', close)
    }
  }, [open])
  return (
    <>
      <button type="button" ref={btn} className={'info-btn' + (open ? ' on' : '')} aria-label={label} aria-expanded={!!open}
        onClick={(e) => { e.preventDefault(); e.stopPropagation(); setOpen(open === 'click' ? null : 'click') }}
        onMouseEnter={() => { if (!open && matchMedia('(hover: hover)').matches) setOpen('hover') }}
        onMouseLeave={() => { if (open === 'hover') setOpen(null) }}>i</button>
      {open && createPortal(
        <div ref={pop} className={'info-pop' + (open === 'hover' ? ' hover' : '')} role="tooltip"
          style={pos ? { left: pos.left, top: pos.top } : { visibility: 'hidden', left: 0, top: 0 }}
          onClick={(e) => e.stopPropagation()}>{children}</div>,
        document.body,
      )}
    </>
  )
}

// PageInfo — спокойная строка контекста без навязчивых кнопок.
export function PageInfo({ children }: { children: ReactNode }) {
  return <div className="grow page-info"><Info label={t('ui.about_this_page')}>{children}</Info></div>
}

// Tabs — чистые линейные вкладки с плавным нижним подчёркиванием.
export type TabItem = { id: string; label: ReactNode; count?: number }
export function Tabs({ items, value, onChange, onHover, right }: { items: TabItem[]; value: string; onChange: (id: string) => void; onHover?: (id: string) => void; right?: ReactNode }) {
  return (
    <div className="tabs-bar" role="tablist">
      <div className="tabs-list">
        {items.map((it) => (
          <button key={it.id} type="button" role="tab" aria-selected={value === it.id}
            className={'tab-btn' + (value === it.id ? ' on' : '')}
            onMouseEnter={onHover ? () => onHover(it.id) : undefined}
            onFocus={onHover ? () => onHover(it.id) : undefined}
            onClick={() => onChange(it.id)}>
            <span>{it.label}</span>
            {it.count !== undefined && <span className="tab-count">{it.count}</span>}
          </button>
        ))}
      </div>
      {right && <div className="tabs-right">{right}</div>}
    </div>
  )
}

// SplitButton — главное действие + выпадающий список дополнительных вариантов (в портале).
export function SplitButton({ label, onClick, items, primary, disabled }: {
  label: ReactNode
  onClick: () => void
  items: { label: ReactNode; onClick: () => void }[]
  primary?: boolean
  disabled?: boolean
}) {
  const [open, setOpen] = useState(false)
  const box = useRef<HTMLDivElement>(null)
  const pop = useRef<HTMLDivElement>(null)
  const pos = useMenuPos(open, box, pop)
  useEscape(open, () => setOpen(false))
  useEffect(() => {
    if (!open) return
    const down = (e: PointerEvent) => {
      if (!box.current?.contains(e.target as Node) && !pop.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', down)
    return () => document.removeEventListener('pointerdown', down)
  }, [open])
  const cls = primary ? 'btn primary sm' : 'btn sm'
  return (
    <div className="split-btn" ref={box}>
      <button type="button" className={cls + ' split-main'} disabled={disabled} onClick={onClick}>{label}</button>
      <button type="button" className={cls + ' split-arrow'} disabled={disabled} aria-haspopup="menu" aria-expanded={open}
        onClick={() => setOpen((o) => !o)}><Icon name="chevron" size={14} /></button>
      {open && createPortal(
        <div ref={pop} className="menu portal-menu" role="menu"
          style={pos ? { left: pos.left, top: pos.top } : { left: -9999, top: -9999, visibility: 'hidden' }}>
          {items.map((it, i) => (
            <button key={i} type="button" role="menuitem" className="menu-item"
              onClick={() => { setOpen(false); it.onClick() }}><span>{it.label}</span></button>
          ))}
        </div>,
        document.body,
      )}
    </div>
  )
}

export function Field({ label, help, info, link, children }: { label: ReactNode; help?: ReactNode; info?: ReactNode; link?: Link; children: ReactNode }) {
  const h = useLinkHandlers(link)
  return (
    <div className="field" {...h}>
      <label>{label}{info && <Info>{info}</Info>}</label>
      {children}
      {help && <div className="help">{help}</div>}
    </div>
  )
}

export function TrafficLimitInput({ value, onChange, placeholder = '∞', className = 'input' }: {
  value: string; onChange: (value: string) => void; placeholder?: string; className?: string
}) {
  return <input className={className} inputMode="decimal" pattern="[0-9]+([.][0-9]*)?|[.][0-9]+" value={value}
    onChange={(e) => onChange(e.target.value.replace(',', '.'))} placeholder={placeholder} />
}

export function Switch({ checked, onChange, disabled }: { checked: boolean; onChange: (v: boolean) => void; disabled?: boolean }) {
  return (
    <label className="switch">
      <input type="checkbox" checked={checked} disabled={disabled} onChange={(e) => onChange(e.target.checked)} />
      <span />
    </label>
  )
}

export function CopyField({ value, wrap }: { value: string; wrap?: boolean }) {
  const toast = useToast()
  return (
    <div className={'copy' + (wrap ? ' wrap' : '')}>
      <code title={value}>{value}</code>
      <button className="btn sm" onClick={() => copyText(value).then(() => toast(t('ui.copied')))}>
        <Icon name="copy" />{' '}{t('ui.copy')}</button>
    </div>
  )
}

export async function copyText(text: string) {
  try {
    await navigator.clipboard.writeText(text)
  } catch {
    // http без TLS (SSH-туннель): запасной способ
    const ta = document.createElement('textarea')
    ta.value = text
    document.body.appendChild(ta)
    ta.select()
    document.execCommand('copy')
    ta.remove()
  }
}

export function Bar({ value, max }: { value: number; max: number | null }) {
  if (!max) return <div className="bar"><i style={{ width: '0%' }} /></div>
  const p = Math.min(100, (100 * value) / max)
  return <div className={'bar' + (p >= 90 ? ' warn' : '')}><i style={{ width: p + '%' }} /></div>
}

export function Empty({ icon, action, children }: { icon?: string; action?: ReactNode; children: ReactNode }) {
  return (
    <div className="empty">
      {icon && (paths[icon] ? <div className="empty-icon"><Icon name={icon} size={22} /></div> : <div className="big">{icon}</div>)}
      {children}
      {action && <div style={{ marginTop: 14 }}>{action}</div>}
    </div>
  )
}

export function TrafficChart({ days }: { days: Day[] }) {
  return (
    <TimeChart times={days.map((d) => d.day)} bucket={86400} kind="bars" stacked unit="bytes" format={fmtBytes} height={190}
      series={[
        { key: 'down', label: t('common.downloaded'), color: 'var(--s1)', values: days.map((d) => d.down) },
        { key: 'up', label: t('common.uploaded'), color: 'var(--s2)', values: days.map((d) => d.up) },
      ]} />
  )
}

export function ChartLegend() {
  return (
    <div className="legend">
      <span><i style={{ background: 'var(--s1)' }} />{t('common.downloaded')}</span>
      <span><i style={{ background: 'var(--s2)' }} />{t('common.uploaded')}</span>
    </div>
  )
}

// ---------- выпадающие списки и календарь в стиле панели ----------

export type SelectChangeEvent = { target: { value: string }; currentTarget: { value: string } }

type SelectItem =
  | { kind: 'group'; label: string }
  | { kind: 'option'; value: string; label: ReactNode; disabled?: boolean }

function nodeToText(n: ReactNode): string {
  if (n == null || typeof n === 'boolean') return ''
  if (typeof n === 'string' || typeof n === 'number') return String(n)
  if (Array.isArray(n)) return n.map(nodeToText).join('')
  if (isValidElement<{ children?: ReactNode }>(n)) return nodeToText(n.props.children)
  return ''
}

function collectSelectItems(nodes: ReactNode, out: SelectItem[] = []): SelectItem[] {
  type OptProps = { children?: ReactNode; label?: string; value?: string | number; disabled?: boolean }
  Children.forEach(nodes, (child) => {
    if (!isValidElement<OptProps>(child)) return
    const p = child.props
    if (child.type === Fragment) {
      collectSelectItems(p.children, out)
    } else if (child.type === 'optgroup') {
      if (p.label) out.push({ kind: 'group', label: String(p.label) })
      collectSelectItems(p.children, out)
    } else if (child.type === 'option') {
      const val = p.value !== undefined ? String(p.value) : nodeToText(p.children)
      out.push({ kind: 'option', value: val, label: p.children, disabled: !!p.disabled })
    }
  })
  return out
}

function useDropdownPos(open: boolean, anchor: React.RefObject<HTMLElement | null>, pop: React.RefObject<HTMLElement | null>, fixedWidth?: number) {
  const [pos, setPos] = useState<{ left: number; top: number; minWidth: number; maxHeight: number; up: boolean } | null>(null)
  useLayoutEffect(() => {
    if (!open || !anchor.current) return setPos(null)
    const place = () => {
      if (!anchor.current) return
      const r = anchor.current.getBoundingClientRect()
      const vw = window.innerWidth
      const vh = window.innerHeight
      const minWidth = fixedWidth || Math.min(Math.max(r.width, 136), vw - 16)
      const w = pop.current?.offsetWidth || minWidth
      const naturalH = pop.current?.scrollHeight || 240
      const spaceBelow = vh - r.bottom - 14
      const spaceAbove = r.top - 14
      const up = spaceBelow < Math.min(naturalH, 220) && spaceAbove > spaceBelow
      const maxHeight = Math.max(120, Math.min(320, up ? spaceAbove : spaceBelow))
      const renderedH = Math.min(naturalH, maxHeight)
      const top = up ? Math.max(8, r.top - 6 - renderedH) : Math.min(vh - renderedH - 8, r.bottom + 6)
      const left = Math.max(8, Math.min(r.left, vw - w - 8))
      setPos({ left, top, minWidth, maxHeight, up })
    }
    place()
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
  }, [open, anchor, pop, fixedWidth])
  return pos
}

function filterSelectItems(items: SelectItem[], rawQuery: string): SelectItem[] {
  const q = rawQuery.trim().toLowerCase()
  if (!q) return items
  const out: SelectItem[] = []
  let pendingGroup: SelectItem | null = null
  for (const it of items) {
    if (it.kind === 'group') {
      pendingGroup = it
      continue
    }
    const text = nodeToText(it.label).toLowerCase()
    if (text.includes(q) || it.value.toLowerCase().includes(q)) {
      if (pendingGroup) {
        out.push(pendingGroup)
        pendingGroup = null
      }
      out.push(it)
    }
  }
  return out
}

export function Select({
  value,
  onChange,
  children,
  className = 'input',
  style,
  disabled,
  title,
  id,
  searchable,
  searchPlaceholder,
}: {
  value: string | number
  onChange?: (e: SelectChangeEvent) => void
  children?: ReactNode
  className?: string
  style?: CSSProperties
  disabled?: boolean
  title?: string
  id?: string
  searchable?: boolean
  searchPlaceholder?: string
}) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const btn = useRef<HTMLButtonElement>(null)
  const pop = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLInputElement>(null)
  const items = collectSelectItems(children)
  const options = items.filter((it): it is Extract<SelectItem, { kind: 'option' }> => it.kind === 'option')
  const showSearch = searchable === true || (searchable !== false && options.length > 12)
  const visibleItems = showSearch ? filterSelectItems(items, query) : items
  const visibleOptions = visibleItems.filter((it): it is Extract<SelectItem, { kind: 'option' }> => it.kind === 'option')
  const strVal = String(value ?? '')
  const selectedIdx = options.findIndex((o) => o.value === strVal)
  const selected = selectedIdx >= 0 ? options[selectedIdx] : options[0]
  const visibleSelectedIdx = visibleOptions.findIndex((o) => o.value === strVal)
  const [focusIdx, setFocusIdx] = useState(0)
  const pos = useDropdownPos(open, btn, pop)

  useEscape(open, () => setOpen(false))

  useEffect(() => {
    if (!open) {
      setQuery('')
      return
    }
    setFocusIdx(selectedIdx >= 0 ? selectedIdx : 0)
    const down = (e: PointerEvent) => {
      if (!btn.current?.contains(e.target as Node) && !pop.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', down)
    return () => document.removeEventListener('pointerdown', down)
  }, [open, selectedIdx])

  useEffect(() => {
    if (!open) return
    if (query.trim()) {
      const firstEnabled = visibleOptions.findIndex((o) => !o.disabled)
      setFocusIdx(firstEnabled >= 0 ? firstEnabled : 0)
    } else {
      setFocusIdx(visibleSelectedIdx >= 0 ? visibleSelectedIdx : 0)
    }
  }, [query]) // eslint-disable-line react-hooks/exhaustive-deps

  useLayoutEffect(() => {
    if (!open || !pop.current) return
    if (showSearch) {
      searchRef.current?.focus({ preventScroll: true })
    }
    const active = pop.current.querySelector('.select-opt.on') as HTMLElement | null
    active?.scrollIntoView({ block: 'nearest' })
  }, [open, showSearch])

  const emit = (val: string) => {
    setOpen(false)
    onChange?.({ target: { value: val }, currentTarget: { value: val } })
  }

  const moveFocus = (delta: number) => {
    if (visibleOptions.length === 0) return
    let next = focusIdx >= visibleOptions.length ? -1 : focusIdx
    for (let step = 0; step < visibleOptions.length; step++) {
      next = (next + delta + visibleOptions.length) % visibleOptions.length
      if (!visibleOptions[next].disabled) {
        setFocusIdx(next)
        const el = pop.current?.querySelectorAll('.select-opt')[next] as HTMLElement | undefined
        el?.scrollIntoView({ block: 'nearest' })
        break
      }
    }
  }

  const onKeyDown = (e: React.KeyboardEvent, inSearch = false) => {
    if (disabled) return
    if (!open) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Enter' || e.key === ' ') {
        e.preventDefault()
        setOpen(true)
      }
      return
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      moveFocus(1)
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      moveFocus(-1)
    } else if (e.key === 'Enter' || (!inSearch && e.key === ' ')) {
      e.preventDefault()
      const opt = visibleOptions[focusIdx]
      if (opt && !opt.disabled) emit(opt.value)
    }
  }

  const isEmptyLabel = (n: ReactNode) => n == null || n === false || n === ''
  const displayLabel = selected
    ? (isEmptyLabel(selected.label) ? <span className="muted">—</span> : selected.label)
    : <span className="muted">—</span>

  let optCursor = -1
  return (
    <>
      <button
        id={id}
        ref={btn}
        type="button"
        disabled={disabled}
        title={title}
        aria-haspopup="listbox"
        aria-expanded={open}
        className={'select-btn ' + className + (open ? ' open' : '')}
        style={style}
        onClick={(e) => {
          e.stopPropagation()
          if (!disabled) setOpen((o) => !o)
        }}
        onKeyDown={(e) => onKeyDown(e, false)}
      >
        <span className="select-label">{displayLabel}</span>
        <span className={'select-chevron' + (open ? ' up' : '')} aria-hidden>
          <Icon name="chevron" size={16} />
        </span>
      </button>
      {open && createPortal(
        <div
          ref={pop}
          role="listbox"
          className={'select-pop' + (pos?.up ? ' up' : '') + (showSearch ? ' searchable' : '')}
          style={
            pos
              ? { left: pos.left, top: pos.top, minWidth: pos.minWidth, maxHeight: pos.maxHeight }
              : { left: -9999, top: -9999, visibility: 'hidden' }
          }
          onClick={(e) => e.stopPropagation()}
        >
          {showSearch && (
            <div className="select-search">
              <span className="select-search-icon" aria-hidden><Icon name="search" size={14} /></span>
              <input
                ref={searchRef}
                type="text"
                className="select-search-input"
                value={query}
                placeholder={searchPlaceholder || t('ui.search_placeholder')}
                onChange={(e) => setQuery(e.target.value)}
                onKeyDown={(e) => onKeyDown(e, true)}
              />
              {query && (
                <button
                  type="button"
                  className="select-search-clear"
                  aria-label={t('ui.date_clear')}
                  onClick={() => {
                    setQuery('')
                    searchRef.current?.focus({ preventScroll: true })
                  }}
                >
                  <Icon name="close" size={13} />
                </button>
              )}
            </div>
          )}
          {visibleOptions.length === 0 ? (
            <div className="select-empty muted small">{t('ui.nothing_found')}</div>
          ) : (
            visibleItems.map((it, idx) => {
              if (it.kind === 'group') {
                return <div key={`g-${idx}`} className="select-group">{it.label}</div>
              }
              optCursor++
              const myIdx = optCursor
              const isSelected = it.value === strVal
              const isFocused = myIdx === focusIdx
              const emptyLabel = isEmptyLabel(it.label)
              return (
                <button
                  key={`o-${idx}-${it.value}`}
                  type="button"
                  role="option"
                  aria-selected={isSelected}
                  disabled={it.disabled}
                  className={'select-opt' + (isSelected ? ' on' : '') + (isFocused ? ' focus' : '')}
                  onMouseEnter={() => setFocusIdx(myIdx)}
                  onClick={() => emit(it.value)}
                >
                  <span className="select-opt-text">{emptyLabel ? <span className="muted">—</span> : it.label}</span>
                  {isSelected && <Icon name="check" size={15} />}
                </button>
              )
            })
          )}
        </div>,
        document.body,
      )}
    </>
  )
}

export function ComboInput({
  value,
  onChange,
  options,
  className = 'input',
  style,
  ...rest
}: Omit<InputHTMLAttributes<HTMLInputElement>, 'value' | 'onChange'> & {
  value: string
  onChange: (e: SelectChangeEvent) => void
  options: string[]
}) {
  const [open, setOpen] = useState(false)
  const wrap = useRef<HTMLDivElement>(null)
  const pop = useRef<HTMLDivElement>(null)
  const pos = useDropdownPos(open, wrap, pop)

  useEscape(open, () => setOpen(false))

  useEffect(() => {
    if (!open) return
    const down = (e: PointerEvent) => {
      if (!wrap.current?.contains(e.target as Node) && !pop.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', down)
    return () => document.removeEventListener('pointerdown', down)
  }, [open])

  const emit = (val: string) => {
    onChange({ target: { value: val }, currentTarget: { value: val } })
  }

  return (
    <div ref={wrap} className={'combo-wrap' + (open ? ' open' : '')} style={style}>
      <input
        {...rest}
        className={className + ' combo-input'}
        value={value}
        onChange={(e) => emit(e.target.value)}
      />
      {options.length > 0 && (
        <button
          type="button"
          tabIndex={-1}
          className={'combo-toggle' + (open ? ' up' : '')}
          onClick={() => setOpen((o) => !o)}
          aria-label="options"
        >
          <Icon name="chevron" size={15} />
        </button>
      )}
      {open && options.length > 0 && createPortal(
        <div
          ref={pop}
          role="listbox"
          className={'select-pop' + (pos?.up ? ' up' : '')}
          style={
            pos
              ? { left: pos.left, top: pos.top, minWidth: pos.minWidth, maxHeight: pos.maxHeight }
              : { left: -9999, top: -9999, visibility: 'hidden' }
          }
          onClick={(e) => e.stopPropagation()}
        >
          {options.map((opt) => {
            const isSelected = opt === value
            return (
              <button
                key={opt}
                type="button"
                role="option"
                aria-selected={isSelected}
                className={'select-opt mono' + (isSelected ? ' on' : '')}
                onClick={() => {
                  emit(opt)
                  setOpen(false)
                }}
              >
                <span className="select-opt-text">{opt}</span>
                {isSelected && <Icon name="check" size={15} />}
              </button>
            )
          })}
        </div>,
        document.body,
      )}
    </div>
  )
}

function parseISODate(s: string): { y: number; m: number; d: number } | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s)
  if (!m) return null
  const y = Number(m[1])
  const mo = Number(m[2]) - 1
  const d = Number(m[3])
  const dt = new Date(y, mo, d, 12, 0, 0)
  if (dt.getFullYear() !== y || dt.getMonth() !== mo || dt.getDate() !== d) return null
  return { y, m: mo, d }
}

function toISODate(y: number, m: number, d: number): string {
  const dt = new Date(y, m, d, 12, 0, 0)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${dt.getFullYear()}-${p(dt.getMonth() + 1)}-${p(dt.getDate())}`
}

function capFirst(s: string): string {
  return s ? s.slice(0, 1).toUpperCase() + s.slice(1) : s
}

export function DatePicker({
  value,
  onChange,
  className = 'input',
  style,
  placeholder,
  disabled,
  title,
}: {
  value: string
  onChange: (e: SelectChangeEvent) => void
  className?: string
  style?: CSSProperties
  placeholder?: string
  disabled?: boolean
  title?: string
}) {
  const [open, setOpen] = useState(false)
  const parsed = parseISODate(value)
  const now = new Date()
  const todayISO = toISODate(now.getFullYear(), now.getMonth(), now.getDate())
  const [viewYear, setViewYear] = useState(() => parsed?.y ?? now.getFullYear())
  const [viewMonth, setViewMonth] = useState(() => parsed?.m ?? now.getMonth())
  const [pickingMonth, setPickingMonth] = useState(false)
  const wrap = useRef<HTMLDivElement>(null)
  const pop = useRef<HTMLDivElement>(null)
  const pos = useDropdownPos(open, wrap, pop, 280)

  useEscape(open, () => setOpen(false))

  useEffect(() => {
    if (!open) return
    const p = parseISODate(value)
    const base = p ?? { y: new Date().getFullYear(), m: new Date().getMonth(), d: 1 }
    setViewYear(base.y)
    setViewMonth(base.m)
    setPickingMonth(false)
    const down = (e: PointerEvent) => {
      if (!wrap.current?.contains(e.target as Node) && !pop.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', down)
    return () => document.removeEventListener('pointerdown', down)
  }, [open, value])

  const emit = (iso: string) => {
    onChange({ target: { value: iso }, currentTarget: { value: iso } })
  }

  const shiftMonth = (delta: number) => {
    const dt = new Date(viewYear, viewMonth + delta, 1, 12, 0, 0)
    setViewYear(dt.getFullYear())
    setViewMonth(dt.getMonth())
  }

  const loc = locale()
  const monthName = capFirst(new Intl.DateTimeFormat(loc, { month: 'long' }).format(new Date(viewYear, viewMonth, 1)))
  const weekdays = Array.from({ length: 7 }, (_, i) => {
    // 2024-01-01 was a Monday
    const raw = new Intl.DateTimeFormat(loc, { weekday: 'short' }).format(new Date(2024, 0, 1 + i)).replace(/\.$/, '')
    return capFirst(raw.slice(0, 2))
  })
  const shortMonths = Array.from({ length: 12 }, (_, m) =>
    capFirst(new Intl.DateTimeFormat(loc, { month: 'short' }).format(new Date(viewYear, m, 1)).replace(/\.$/, '')),
  )

  // Build 42-day Monday-first grid
  const firstDow = (new Date(viewYear, viewMonth, 1).getDay() + 6) % 7
  const cells = Array.from({ length: 42 }, (_, idx) => {
    const dayOffset = idx - firstDow + 1
    const dt = new Date(viewYear, viewMonth, dayOffset, 12, 0, 0)
    const iso = toISODate(dt.getFullYear(), dt.getMonth(), dt.getDate())
    return {
      iso,
      day: dt.getDate(),
      outside: dt.getMonth() !== viewMonth,
      isToday: iso === todayISO,
      isSelected: iso === value,
    }
  })

  const displayText = parsed
    ? fmtDate(new Date(parsed.y, parsed.m, parsed.d, 12, 0, 0), { day: '2-digit', month: '2-digit', year: 'numeric' })
    : ''

  return (
    <>
      <div
        ref={wrap}
        title={title}
        className={'date-field ' + className + (open ? ' open' : '') + (disabled ? ' disabled' : '')}
        style={style}
      >
        <button
          type="button"
          disabled={disabled}
          className="date-trigger"
          onClick={() => !disabled && setOpen((o) => !o)}
        >
          {displayText ? (
            <span className="num">{displayText}</span>
          ) : (
            <span className="muted">{placeholder || t('ui.date_placeholder')}</span>
          )}
        </button>
        {value && !disabled && (
          <button
            type="button"
            className="date-clear-btn"
            aria-label={t('ui.date_clear')}
            title={t('ui.date_clear')}
            onClick={(e) => {
              e.stopPropagation()
              emit('')
            }}
          >
            ×
          </button>
        )}
        <button
          type="button"
          tabIndex={-1}
          disabled={disabled}
          className="date-cal-icon"
          onClick={() => !disabled && setOpen((o) => !o)}
          aria-hidden
        >
          <Icon name="calendar" size={16} />
        </button>
      </div>
      {open && createPortal(
        <div
          ref={pop}
          className={'cal-pop' + (pos?.up ? ' up' : '')}
          style={pos ? { left: pos.left, top: pos.top } : { left: -9999, top: -9999, visibility: 'hidden' }}
          onClick={(e) => e.stopPropagation()}
        >
          <div className="cal-head">
            {pickingMonth ? (
              <>
                <button type="button" className="cal-nav-btn" onClick={() => setViewYear((y) => y - 1)}>
                  <Icon name="collapse" size={15} />
                </button>
                <button type="button" className="cal-title-btn num" onClick={() => setPickingMonth(false)}>
                  {viewYear}
                </button>
                <button type="button" className="cal-nav-btn" onClick={() => setViewYear((y) => y + 1)}>
                  <Icon name="expand" size={15} />
                </button>
              </>
            ) : (
              <>
                <button type="button" className="cal-title-btn" onClick={() => setPickingMonth(true)}>
                  <span>{monthName} <span className="num">{viewYear}</span></span>
                  <Icon name="chevron" size={14} />
                </button>
                <div className="row" style={{ gap: 2 }}>
                  <button type="button" className="cal-nav-btn" onClick={() => shiftMonth(-1)}>
                    <Icon name="collapse" size={15} />
                  </button>
                  <button type="button" className="cal-nav-btn" onClick={() => shiftMonth(1)}>
                    <Icon name="expand" size={15} />
                  </button>
                </div>
              </>
            )}
          </div>

          {pickingMonth ? (
            <div className="cal-months">
              {shortMonths.map((mLabel, mIdx) => (
                <button
                  key={mIdx}
                  type="button"
                  className={'cal-month-btn' + (mIdx === viewMonth ? ' on' : '')}
                  onClick={() => {
                    setViewMonth(mIdx)
                    setPickingMonth(false)
                  }}
                >
                  {mLabel}
                </button>
              ))}
            </div>
          ) : (
            <>
              <div className="cal-weekdays">
                {weekdays.map((w, i) => (
                  <div key={i}>{w}</div>
                ))}
              </div>
              <div className="cal-days">
                {cells.map((c) => (
                  <button
                    key={c.iso}
                    type="button"
                    className={
                      'cal-day num' +
                      (c.outside ? ' outside' : '') +
                      (c.isToday ? ' today' : '') +
                      (c.isSelected ? ' selected' : '')
                    }
                    onClick={() => {
                      emit(c.iso)
                      setOpen(false)
                    }}
                  >
                    {c.day}
                  </button>
                ))}
              </div>
            </>
          )}

          <div className="cal-foot">
            <button
              type="button"
              className="btn sm ghost"
              disabled={!value}
              onClick={() => {
                emit('')
                setOpen(false)
              }}
            >
              {t('ui.date_clear')}
            </button>
            <button
              type="button"
              className="btn sm ghost miku-text"
              onClick={() => {
                emit(todayISO)
                setOpen(false)
              }}
            >
              {t('ui.date_today')}
            </button>
          </div>
        </div>,
        document.body,
      )}
    </>
  )
}

