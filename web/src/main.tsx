import { ReactElement, StrictMode, useCallback, useEffect, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import './styles.css'
import { get, post, setUnauthorizedHandler, UpdateInfo } from './api'
import { getUIState, prefetch, setCacheEntry, setUIState } from './cache'
import { clearLoadCache, ConfirmProvider, Icon, Logo, Modal, PageErrorBoundary, SideTooltip, Switch, Tabs, ToastProvider, useAction, useEscape, useLoad } from './ui'
import { fmtVersion } from './format'
import { initTelegramMiniApp, openExternal } from './telegram'
import { Login } from './pages/Login'
import { Overview } from './pages/Overview'
import { Stats } from './pages/Stats'
import { ServerLoad } from './pages/ServerLoad'
import { Insights } from './pages/Insights'
import { Billing } from './pages/Billing'
import { Users } from './pages/Users'
import { Groups } from './pages/Groups'
import { Templates } from './pages/Templates'
import { Nodes } from './pages/Nodes'
import { NodesVycheck } from './pages/NodesVycheck'
import { XrayTemplatesPage } from './pages/Profiles'
import { BalancerList, CascadeList } from './extras'
import { Xray } from './pages/Xray'
import { Settings } from './pages/Settings'
import { Subscription } from './pages/Subscription'
import { Audit } from './pages/Audit'
import { Telegram } from './pages/Telegram'
import { Api } from './pages/Api'
import { Account } from './pages/Account'
import { GeoFiles } from './pages/GeoFiles'
import { languages, lang, setLang, t } from './i18n'
import { Mode, ModeProvider, isMigrant, markModeChosen, modeChosen, modeRank, setMigrant, useDemo, useEngineer, useMode } from './mode'
import { confirmPageLeave } from './unsaved'
import { routeHistoryIndex } from './routeHistory'

type RouteTarget = { page: string; sub?: string }

function defaultUsersPath(): string {
  let sort: { key: string; desc: boolean } = { key: '', desc: false }
  try {
    const raw = localStorage.getItem('vynel.users.sort')
    if (raw) sort = JSON.parse(raw)
  } catch { /* ignore */ }
  return `users?search=&status=&sort=${sort.key || ''}&dir=${sort.desc ? 'desc' : 'asc'}&limit=200&offset=0`
}

function prefetchSection(id: string) {
  switch (id) {
    case 'overview':
      prefetch('overview', () => get('overview'), 10000)
      break
    case 'users': {
      const p = defaultUsersPath()
      prefetch(p, () => get(p), 10000)
      prefetch('groups', () => get('groups'), 20000)
      break
    }
    case 'nodes':
      prefetch('nodes', () => get('nodes'), 10000)
      prefetch('self-host', () => get('self-host'), 20000)
      prefetch('xray/templates', () => get('xray/templates'), 30000)
      break
    case 'protocols':
      prefetch('xray/templates', () => get('xray/templates'), 30000)
      prefetch('nodes', () => get('nodes'), 15000)
      break
    case 'subscription':
      prefetch('subscription', () => get('subscription'), 30000)
      prefetch('users:200', () => get('users?limit=200'), 15000)
      break
    case 'system':
      prefetch('settings', () => get('settings'), 30000)
      break
  }
}

// 6 цельных разделов вместо 16 разрозненных пунктов.
type PageDef = { id: string; title: string; short?: string; icon: string; min?: Mode; el: (sub?: string, onSubChange?: (sub?: string) => void) => ReactElement }

const navPages: PageDef[] = [
  { id: 'overview', title: t('main.dashboard'), icon: 'dashboard', el: (sub, onSub) => <OverviewHub initialTab={sub} onSubChange={onSub} /> },
  { id: 'users', title: t('common.users'), icon: 'users', el: (sub, onSub) => <UsersHub initialTab={sub} onSubChange={onSub} /> },
  { id: 'nodes', title: t('common.nodes'), icon: 'nodes', el: (sub, onSub) => <NodesHub initialTab={sub} onSubChange={onSub} /> },
  { id: 'protocols', title: t('main.protocols'), short: t('main.protocols_short'), icon: 'profiles', el: (sub, onSub) => <ProtocolsHub initialTab={sub} onSubChange={onSub} /> },
  { id: 'subscription', title: t('common.subscription'), icon: 'sub', el: (sub, onSub) => <Subscription initialTab={sub} onSubChange={onSub} /> },
  { id: 'system', title: t('main.system'), icon: 'settings', el: (sub, onSub) => <SystemHub initialTab={sub} onSubChange={onSub} /> },
]

// Совместимость со всеми старыми ссылками (#/groups, #/billing, #/xray и т.д.).
const legacyMap: Record<string, RouteTarget> = {
  stats: { page: 'overview', sub: 'connections' },
  insights: { page: 'overview', sub: 'analytics' },
  groups: { page: 'users', sub: 'groups' },
  templates: { page: 'users', sub: 'tariffs' },
  billing: { page: 'nodes', sub: 'billing' },
  profiles: { page: 'protocols', sub: 'templates' },
  balancers: { page: 'protocols', sub: 'balancers' },
  xray: { page: 'protocols', sub: 'xray' },
  externals: { page: 'subscription', sub: 'externals' },
  settings: { page: 'system', sub: 'settings' },
  telegram: { page: 'system', sub: 'telegram' },
  api: { page: 'system', sub: 'api' },
  audit: { page: 'system', sub: 'audit' },
  account: { page: 'system', sub: 'account' },
}

function parseRoute(): RouteTarget {
  const parts = location.hash.replace(/^#\/?/, '').split('/')
  const id = parts[0] || 'overview'
  const sub = parts[1]
  if (legacyMap[id]) return legacyMap[id]
  if (navPages.some((p) => p.id === id)) return { page: id, sub }
  return { page: 'overview' }
}

function useSyncSavedTab(page: string, initialTab: string | undefined, tab: string, def: string, onSubChange?: (sub?: string) => void) {
  useEffect(() => {
    if (!initialTab && tab !== def) {
      history.replaceState(history.state, '', `#/${page}/${tab}`)
      onSubChange?.(tab)
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps
}

function OverviewHub({ initialTab, onSubChange }: { initialTab?: string; onSubChange?: (sub?: string) => void }) {
  const eng = useEngineer()
  const valid = new Set(['summary', 'connections', 'servers', ...(eng ? ['analytics'] : [])])
  const saved = getUIState('hub.overview', 'summary')
  const [tab, setTab] = useState(initialTab && valid.has(initialTab) ? initialTab : valid.has(saved) ? saved : 'summary')
  useSyncSavedTab('overview', initialTab, tab, 'summary', onSubChange)
  const prevInitial = useRef(initialTab)
  useEffect(() => {
    const changed = prevInitial.current !== initialTab
    prevInitial.current = initialTab
    if (initialTab && valid.has(initialTab)) {
      setUIState('hub.overview', initialTab)
      setTab(initialTab)
    } else if (changed && !initialTab) {
      setUIState('hub.overview', 'summary')
      setTab('summary')
    } else if (!eng && tab === 'analytics') {
      setUIState('hub.overview', 'summary')
      setTab('summary')
    }
  }, [initialTab, eng, tab])
  const pick = (next: string) => {
    setUIState('hub.overview', next)
    const sub = next === 'summary' ? undefined : next
    history.replaceState(history.state, '', sub ? `#/overview/${sub}` : '#/overview')
    onSubChange?.(sub)
    setTab(next)
  }
  return (
    <>
      <Tabs
        value={tab}
        onChange={pick}
        onHover={(id) => {
          if (id === 'summary') prefetch('overview', () => get('overview'), 10000)
          if (id === 'connections') {
            const r = load('vynel.stats.range', '7d')
            prefetch(`stats:${r}`, () => get(`stats?range=${r}`), 25000)
          }
          if (id === 'servers') {
            const r = load('vynel.load.range', '24h')
            prefetch(`stats/load:${r}`, () => get(`stats/load?range=${r}`), 60000)
            const ar = load('vynel.avail.range', '7d')
            prefetch(`stats/availability:${ar}`, () => get(`stats/availability?range=${ar}`), 30000)
          }
          if (id === 'analytics') {
            const r = load('vynel.insights.range', '30d')
            prefetch(`insights/traffic:${r}:0`, () => get(`insights/traffic?range=${r}`), 60000)
          }
        }}
        items={[
          { id: 'summary', label: t('dashboard.summary') },
          { id: 'connections', label: t('dashboard.connections') },
          { id: 'servers', label: t('common.servers') },
          ...(eng ? [{ id: 'analytics', label: t('main.analytics') }] : []),
        ]}
      />
      {tab === 'summary' && <Overview />}
      {tab === 'connections' && <Stats />}
      {tab === 'servers' && <ServerLoad />}
      {tab === 'analytics' && eng && <Insights />}
    </>
  )
}

function UsersHub({ initialTab, onSubChange }: { initialTab?: string; onSubChange?: (sub?: string) => void }) {
  const saved = getUIState('hub.users', 'list')
  const isSubTab = initialTab === 'groups' || initialTab === 'tariffs'
  const [tab, setTabState] = useState(isSubTab ? initialTab : initialTab ? 'list' : saved)
  useSyncSavedTab('users', initialTab, tab, 'list', onSubChange)
  const prevInitial = useRef(initialTab)
  const pick = (next: string) => {
    setUIState('hub.users', next)
    const sub = next === 'list' ? undefined : next
    history.replaceState(history.state, '', sub ? `#/users/${sub}` : '#/users')
    onSubChange?.(sub)
    setTabState(next)
  }
  useEffect(() => {
    const changed = prevInitial.current !== initialTab
    prevInitial.current = initialTab
    if (initialTab === 'groups' || initialTab === 'tariffs') {
      setUIState('hub.users', initialTab)
      setTabState(initialTab)
    } else if (initialTab || (changed && !initialTab)) {
      setUIState('hub.users', 'list')
      setTabState('list')
    }
  }, [initialTab])
  return (
    <>
      <Tabs
        value={tab}
        onChange={pick}
        onHover={(id) => {
          if (id === 'list') prefetchSection('users')
          if (id === 'groups') {
            prefetch('groups', () => get('groups'), 20000)
            prefetch('nodes', () => get('nodes'), 10000)
            prefetch('xray/templates', () => get('xray/templates'), 30000)
            prefetch('grants', () => get('grants'), 20000)
            prefetch('externals', () => get('externals'), 30000)
            prefetch('cascades', () => get('cascades'), 30000)
            prefetch('balancers', () => get('balancers'), 30000)
          }
          if (id === 'tariffs') {
            prefetch('templates', () => get('templates'), 30000)
            prefetch('groups', () => get('groups'), 20000)
          }
        }}
        items={[
          { id: 'list', label: t('common.users') },
          { id: 'groups', label: t('common.groups') },
          { id: 'tariffs', label: t('main.tariffs') },
        ]}
      />
      {tab === 'list' && <Users />}
      {tab === 'groups' && <Groups />}
      {tab === 'tariffs' && <Templates />}
    </>
  )
}

function NodesHub({ initialTab, onSubChange }: { initialTab?: string; onSubChange?: (sub?: string) => void }) {
  const valid = new Set(['servers', 'vycheck', 'billing'])
  const saved = getUIState('hub.nodes', 'servers')
  const initTab = initialTab === 'billing' ? 'billing' : initialTab === 'vycheck' ? 'vycheck' : initialTab ? 'servers' : (valid.has(saved) ? saved : 'servers')
  const [tab, setTabState] = useState(initTab)
  useSyncSavedTab('nodes', initialTab, tab, 'servers', onSubChange)
  const prevInitial = useRef(initialTab)
  const pick = (next: string) => {
    if (next === tab || !confirmPageLeave()) return
    setUIState('hub.nodes', next)
    const sub = next === 'servers' ? undefined : next
    history.replaceState(history.state, '', sub ? `#/nodes/${sub}` : '#/nodes')
    onSubChange?.(sub)
    setTabState(next)
  }
  useEffect(() => {
    const changed = prevInitial.current !== initialTab
    prevInitial.current = initialTab
    if (initialTab === 'billing' || initialTab === 'vycheck') {
      setUIState('hub.nodes', initialTab)
      setTabState(initialTab)
    } else if (initialTab || (changed && !initialTab)) {
      setUIState('hub.nodes', 'servers')
      setTabState('servers')
    }
  }, [initialTab])
  return (
    <>
      <Tabs
        value={tab}
        onChange={pick}
        onHover={(id) => {
          if (id === 'servers') prefetchSection('nodes')
          if (id === 'vycheck') prefetch('nodes-vycheck', () => get('nodes/vycheck'), 2000)
          if (id === 'billing') prefetch('billing', () => get('billing'), 20000)
        }}
        items={[
          { id: 'servers', label: t('common.nodes') },
          { id: 'vycheck', label: t('main.nodes_vycheck') },
          { id: 'billing', label: t('main.billing') },
        ]}
      />
      {tab === 'servers' && <Nodes route={initialTab} onRouteChange={onSubChange} />}
      {tab === 'vycheck' && <NodesVycheck />}
      {tab === 'billing' && <Billing />}
    </>
  )
}

function ProtocolsHub({ initialTab, onSubChange }: { initialTab?: string; onSubChange?: (sub?: string) => void }) {
  const norm = (x?: string) => (x === 'profiles' ? 'templates' : x)
  const valid = new Set(['templates', 'cascades', 'balancers', 'xray'])
  const saved = norm(getUIState('hub.protocols', 'templates')) || 'templates'
  const init = norm(initialTab)
  const [tab, setTabState] = useState(init && valid.has(init) ? init : valid.has(saved) ? saved : 'templates')
  useSyncSavedTab('protocols', initialTab, tab, 'templates', onSubChange)
  const prevInitial = useRef(initialTab)
  const pick = (next: string) => {
    if (next === tab || !confirmPageLeave()) return
    setUIState('hub.protocols', next)
    const sub = next === 'templates' ? undefined : next
    history.replaceState(history.state, '', sub ? `#/protocols/${sub}` : '#/protocols')
    onSubChange?.(sub)
    setTabState(next)
  }
  useEffect(() => {
    const changed = prevInitial.current !== initialTab
    prevInitial.current = initialTab
    const n = norm(initialTab)
    if (n && valid.has(n)) {
      setUIState('hub.protocols', n)
      setTabState(n)
    } else if (changed && !initialTab) {
      setUIState('hub.protocols', 'templates')
      setTabState('templates')
    }
  }, [initialTab])
  return (
    <>
      <Tabs
        value={tab}
        onChange={pick}
        onHover={(id) => {
          if (id === 'templates') prefetchSection('protocols')
          if (id === 'cascades') {
            prefetch('cascades', () => get('cascades'), 30000)
            prefetch('nodes', () => get('nodes'), 10000)
          }
          if (id === 'balancers') {
            prefetch('balancers', () => get('balancers'), 30000)
            prefetch('nodes', () => get('nodes'), 10000)
            prefetch('cascades', () => get('cascades'), 30000)
          }
          if (id === 'xray') prefetch('xray/base', () => get('xray/base'), 30000)
        }}
        items={[
          { id: 'templates', label: t('profiles.xray_templates_tab') },
          { id: 'cascades', label: t('profiles.cascades') },
          { id: 'balancers', label: t('profiles.balancers') },
          { id: 'xray', label: t('xray.default_routing_tab') },
        ]}
      />
      {tab === 'templates' && <XrayTemplatesPage />}
      {tab === 'cascades' && <CascadeList />}
      {tab === 'balancers' && <BalancerList />}
      {tab === 'xray' && <Xray />}
    </>
  )
}

function SystemHub({ initialTab, onSubChange }: { initialTab?: string; onSubChange?: (sub?: string) => void }) {
  const eng = useEngineer()
  const valid = new Set(['settings', 'resources', 'telegram', 'account', ...(eng ? ['api', 'audit'] : [])])
  const saved = getUIState('hub.system', 'settings')
  const [tab, setTabState] = useState(initialTab && valid.has(initialTab) ? initialTab : valid.has(saved) ? saved : 'settings')
  useSyncSavedTab('system', initialTab, tab, 'settings', onSubChange)
  const prevInitial = useRef(initialTab)
  const pick = (next: string) => {
    setUIState('hub.system', next)
    const sub = next === 'settings' ? undefined : next
    history.replaceState(history.state, '', sub ? `#/system/${sub}` : '#/system')
    onSubChange?.(sub)
    setTabState(next)
  }
  useEffect(() => {
    const changed = prevInitial.current !== initialTab
    prevInitial.current = initialTab
    if (initialTab && valid.has(initialTab)) {
      setUIState('hub.system', initialTab)
      setTabState(initialTab)
    } else if (changed && !initialTab) {
      setUIState('hub.system', 'settings')
      setTabState('settings')
    } else if (!valid.has(tab)) {
      setUIState('hub.system', 'settings')
      setTabState('settings')
    }
  }, [initialTab, eng, tab])
  const items = [
    { id: 'settings', label: t('common.settings') },
    { id: 'resources', label: t('main.resources') },
    { id: 'telegram', label: 'Telegram' },
    ...(eng ? [
      { id: 'api', label: t('integrations.title') },
      { id: 'audit', label: t('main.log') },
    ] : []),
    { id: 'account', label: t('main.account') },
  ]
  return (
    <>
      <Tabs
        value={tab}
        onChange={pick}
        onHover={(id) => {
          if (id === 'settings') prefetch('settings', () => get('settings'), 30000)
          if (id === 'resources') prefetch('geo-files', () => get('geo/files'), 15000)
          if (id === 'telegram') prefetch('bot', () => get('bot'), 10000)
          if (id === 'api') prefetch('integrations', () => get('integrations'), 15000)
          if (id === 'audit') prefetch('audit:300', () => get('audit?limit=300'), 15000)
          if (id === 'account') {
            prefetch('session', () => get('session'), 30000)
            prefetch('sessions', () => get('sessions'), 15000)
          }
        }}
        items={items}
      />
      {tab === 'settings' && <Settings />}
      {tab === 'resources' && <GeoFiles />}
      {tab === 'telegram' && <Telegram />}
      {tab === 'api' && eng && <Api />}
      {tab === 'audit' && eng && <Audit />}
      {tab === 'account' && <Account />}
    </>
  )
}

function load(key: string, def: string): string {
  try { return localStorage.getItem(key) ?? def } catch { return def }
}
function save(key: string, v: string) {
  try { localStorage.setItem(key, v) } catch { /* приватный режим */ }
}

function useIsMobile(maxWidth = 860): boolean {
  const [mobile, setMobile] = useState(() => typeof window !== 'undefined' && window.matchMedia(`(max-width: ${maxWidth}px)`).matches)
  useEffect(() => {
    const mq = window.matchMedia(`(max-width: ${maxWidth}px)`)
    const update = () => setMobile(mq.matches)
    update()
    mq.addEventListener('change', update)
    return () => mq.removeEventListener('change', update)
  }, [maxWidth])
  return mobile
}

function Shell({ login, version, onLogout, inTelegram }: { login: string; version: string; onLogout: () => void; inTelegram?: boolean }) {
  const [route, setRoute] = useState(parseRoute)
  const routeIndex = useRef(0)
  const [collapsed, setCollapsed] = useState(() => load('vynel.sidebar', 'open') === 'collapsed')
  const [mobileOpen, setMobileOpen] = useState(false)
  const isMobile = useIsMobile(860)
  const [bpReady, setBpReady] = useState<'mobile' | 'desktop' | null>(null)
  const railTip = collapsed && !isMobile
  const [scrolled, setScrolled] = useState(false)
  const updates = useLoad(() => get<UpdateInfo>('updates'), [], 300000, { cacheKey: 'updates', staleTimeMs: 15000 })

  useEscape(mobileOpen, () => setMobileOpen(false))
  useEffect(() => {
    setBpReady(null)
    if (!isMobile && mobileOpen) setMobileOpen(false)
    const target = isMobile ? 'mobile' : 'desktop'
    const id = requestAnimationFrame(() => setBpReady(target))
    return () => cancelAnimationFrame(id)
  }, [isMobile]) // eslint-disable-line react-hooks/exhaustive-deps

  // Фоновый прогрев частых вкладок в свободное время браузера сразу после входа.
  useEffect(() => {
    const t = setTimeout(() => {
      prefetch('nodes', () => get('nodes'), 15000)
      prefetch('profiles', () => get('profiles'), 30000)
      prefetch('subscription', () => get('subscription'), 30000)
      const p = defaultUsersPath()
      prefetch(p, () => get(p), 15000)
    }, 600)
    return () => clearTimeout(t)
  }, [])

  useEffect(() => {
    let acted = false
    const mark = () => { acted = true }
    const kinds = ['pointerdown', 'keydown', 'wheel', 'touchstart']
    kinds.forEach((k) => window.addEventListener(k, mark, { capture: true, passive: true }))
    const ping = () => {
      const active = acted
      acted = false
      post('session/ping', { active }).catch(() => {})
    }
    const timer = setInterval(ping, 30000)
    const closing = () => {
      fetch('api/session/closing', { method: 'POST', keepalive: true, credentials: 'same-origin', headers: { 'X-Vynel': '1' } }).catch(() => {})
    }
    const back = (e: PageTransitionEvent) => { if (e.persisted) ping() }
    window.addEventListener('pagehide', closing)
    window.addEventListener('pageshow', back)
    return () => {
      kinds.forEach((k) => window.removeEventListener(k, mark, { capture: true }))
      clearInterval(timer)
      window.removeEventListener('pagehide', closing)
      window.removeEventListener('pageshow', back)
    }
  }, [])

  useEffect(() => {
    const h = () => setScrolled(window.scrollY > 4)
    h()
    window.addEventListener('scroll', h, { passive: true })
    return () => window.removeEventListener('scroll', h)
  }, [])

  useEffect(() => {
    routeIndex.current = routeHistoryIndex(routeIndex.current)
    const h = () => {
      const index = routeHistoryIndex(routeIndex.current + 1)
      const next = parseRoute()
      if (next.page === route.page && next.sub === route.sub) {
        routeIndex.current = index
        return
      }
      const leavingEditor = next.page !== route.page || next.page === 'nodes' || (next.page === 'protocols' && next.sub !== 'xray')
      if (leavingEditor && !confirmPageLeave()) {
        const delta = routeIndex.current - index
        if (delta) history.go(delta)
        return
      }
      routeIndex.current = index
      setRoute(next)
      setMobileOpen(false)
    }
    window.addEventListener('hashchange', h)
    return () => window.removeEventListener('hashchange', h)
  }, [route.page, route.sub])

  const syncSub = useCallback((page: string, sub?: string) => {
    setRoute((cur) => (cur.page !== page || cur.sub === sub ? cur : { page, sub }))
  }, [])

  const { mode, setMode } = useMode()
  const p = navPages.find((x) => x.id === route.page) ?? navPages[0]
  useEffect(() => {
    document.title = `${p.title} · vynel`
  }, [p])

  const rankOf = modeRank[mode]
  const visible = (x: PageDef) => x.id === route.page || rankOf >= modeRank[x.min ?? 'basic']

  const toggle = () => {
    setCollapsed((c) => {
      save('vynel.sidebar', c ? 'open' : 'collapsed')
      return !c
    })
  }

  const curLang = languages.find((l) => l.code === lang()) ?? languages[0]
  const nextLang = languages.find((l) => l.code !== curLang.code) ?? languages[0]
  const ver = fmtVersion(version)

  return (
    <div className={'app' + (collapsed ? ' collapsed' : '') + (mobileOpen ? ' mobile-open' : '') + (bpReady === 'mobile' ? ' mobile-ready' : bpReady === 'desktop' ? ' desktop-ready' : '')}>
      <aside className="sidebar">
        <div className="brand">
          <Logo size={32} />
          <div className="brand-name">vyn<span>el</span></div>
        </div>
        <nav className="nav">
          {navPages.filter(visible).map((x) => (
            <SideTooltip key={x.id} label={x.title} active={railTip}>
              <a
                href={'#/' + x.id}
                className={'nav-item' + (x.id === route.page ? ' active' : '')}
                aria-label={x.title}
                onMouseEnter={() => prefetchSection(x.id)}
                onFocus={() => prefetchSection(x.id)}
                onClick={(e) => {
                  setMobileOpen(false)
                  if (x.id === route.page && location.hash === '#/' + x.id) {
                    e.preventDefault()
                    if (route.sub) setRoute({ page: x.id })
                  }
                }}
              >
                <Icon name={x.icon} />
                <span className="nav-label">{x.title}</span>
                {x.id === 'nodes' && (updates.data?.count || 0) > 0 && (
                  <span className="nav-badge" title={t('main.update_available')}>{updates.data!.count}</span>
                )}
              </a>
            </SideTooltip>
          ))}
        </nav>
        <div className="side-foot">
          <div className="side-controls">
            <div className="side-mode" role="group" aria-label={t('main.mode_basic')}>
              <button type="button" className={mode === 'basic' ? 'on' : ''} title={t('main.mode_basic_info')} onClick={() => setMode('basic')}>
                {t('main.mode_basic')}
              </button>
              <button type="button" className={mode === 'engineer' ? 'on' : ''} title={t('main.mode_engineer_info')} onClick={() => setMode('engineer')}>
                {t('main.mode_engineer')}
              </button>
            </div>
            <div className="side-meta">
              <span className="side-foot-text" title={login}>{login}</span>
              <div className="side-lang" title={t('main.language')}>
                {languages.map((l) => (
                  <button key={l.code} type="button" className={lang() === l.code ? 'on' : ''} title={l.name}
                    onClick={() => { if (lang() !== l.code) setLang(l.code).then(() => location.reload()) }}>{l.short}</button>
                ))}
              </div>
            </div>
            <div className="side-version mono" title={ver}>{ver}</div>
          </div>
          <div className="side-rail-controls">
            <SideTooltip label={mode === 'engineer' ? t('main.mode_engineer') : t('main.mode_basic')} active={railTip}>
              <button type="button" className="nav-item" aria-label={mode === 'engineer' ? t('main.mode_engineer') : t('main.mode_basic')}
                onClick={() => setMode(mode === 'engineer' ? 'basic' : 'engineer')}>
                <Icon name={mode === 'engineer' ? 'code' : 'dashboard'} />
              </button>
            </SideTooltip>
            <SideTooltip label={`${t('main.language')}: ${curLang.name}`} active={railTip}>
              <button type="button" className="nav-item side-rail-btn" aria-label={t('main.language')}
                onClick={() => setLang(nextLang.code).then(() => location.reload())}>
                {curLang.short}
              </button>
            </SideTooltip>
            <SideTooltip label={`${login} · ${ver}`} active={railTip}>
              <a href="#/system/account" className="nav-item" aria-label={`${login} · ${ver}`} onClick={() => setMobileOpen(false)}>
                <Icon name="account" />
              </a>
            </SideTooltip>
          </div>
          <div className="side-actions">
            <SideTooltip label={t('main.log_out')} active={railTip}>
              <button className="nav-item" onClick={() => { if (confirmPageLeave()) { clearLoadCache(); onLogout() } }} aria-label={t('main.log_out')}>
                <Icon name="logout" />
                <span className="nav-label">{t('main.log_out')}</span>
              </button>
            </SideTooltip>
            <SideTooltip slim label={collapsed ? t('main.expand_menu') : t('main.collapse_menu')} active={railTip}>
              <button className="nav-item collapse-btn"
                onClick={toggle} title={collapsed ? undefined : t('main.collapse_menu')} aria-label={collapsed ? t('main.expand_menu') : t('main.collapse_menu')}>
                <Icon name={collapsed ? 'expand' : 'collapse'} />
              </button>
            </SideTooltip>
          </div>
        </div>
      </aside>
      <div className="scrim" onClick={() => setMobileOpen(false)} />
      <div className="main">
        <header className={'topbar' + (scrolled ? ' scrolled' : '')}>
          <button className="btn ghost icon burger" onClick={() => setMobileOpen(true)} aria-label={t('main.menu')}><Icon name="menu" /></button>
          <h1>{p.title}</h1>
          <div className="spacer" />
          {route.page === 'nodes' && <DemoModeToggle />}
          {inTelegram && <BrowserButton />}
        </header>
        <main className="content">
          <PageErrorBoundary resetKey={`${route.page}:${route.sub ?? ''}`}>
            {p.el(route.sub, (sub) => syncSub(p.id, sub))}
          </PageErrorBoundary>
        </main>
      </div>
    </div>
  )
}

function DemoModeToggle() {
  const { demo, setDemo } = useDemo()
  return (
    <div
      className={'demo-toggle' + (demo ? ' on' : '')}
      title={t('nodes.demo_mode_hint')}
      onClick={(e) => {
        if (!(e.target as HTMLElement).closest('.switch')) setDemo(!demo)
      }}
    >
      <Icon name={demo ? 'eye-off' : 'eye'} size={15} />
      <span className="demo-toggle-label">{t('nodes.demo_mode')}</span>
      <span className="demo-toggle-short">{t('nodes.demo_mode_short')}</span>
      <Switch checked={demo} onChange={setDemo} />
    </div>
  )
}

function BrowserButton() {
  const [busy, setBusy] = useState(false)
  const act = useAction()
  return (
    <button className="btn sm" disabled={busy} title={t('main.open_the_panel_in_a')} onClick={async () => {
      setBusy(true)
      const r = await act(() => post<{ url: string }>('login/browser-link'))
      setBusy(false)
      if (r?.url) openExternal(r.url)
    }}><Icon name="external" size={16} /> <span className="hide-sm">{t('main.in_browser')}</span><span className="show-sm">{t('main.browser')}</span></button>
  )
}

// Onboarding — одноразовый выбор из двух честных режимов при первом входе.
function Onboarding({ onDone }: { onDone: () => void }) {
  const { setMode } = useMode()
  const [migrant, setMigrantFlag] = useState(isMigrant())
  const pick = (m: Mode) => {
    setMode(m)
    setMigrant(migrant)
    markModeChosen()
    onDone()
  }
  const card = (m: Mode, icon: string, title: string, text: string) => (
    <button key={m} className="onboard-card" onClick={() => pick(m)}>
      <span className="onboard-icon"><Icon name={icon} size={22} /></span>
      <b>{title}</b>
      <span className="small text-2">{text}</span>
    </button>
  )
  return (
    <Modal title={t('main.onboarding_title')} onClose={() => pick('basic')}>
      <p className="text-2" style={{ marginTop: 0 }}>{t('main.onboarding_intro')}</p>
      <div className="onboard-cards">
        {card('basic', 'dashboard', t('main.mode_basic'), t('main.onboarding_basic'))}
        {card('engineer', 'code', t('main.mode_engineer'), t('main.onboarding_engineer'))}
      </div>
      <label className="check" style={{ marginTop: 16 }}>
        <input type="checkbox" checked={migrant} onChange={(e) => setMigrantFlag(e.target.checked)} />
        {' '}{t('main.onboarding_migrant')}
      </label>
    </Modal>
  )
}

function App() {
  const [session, setSession] = useState<{ login: string; version: string; method?: string; miniAppFullscreen?: boolean; showWelcome?: boolean } | null | undefined>(undefined)
  const [magicError, setMagicError] = useState('')
  const [onboardingDismissed, setOnboardingDismissed] = useState(false)
  const check = useCallback(() => {
    get('session').then((s) => { setCacheEntry('session', s); setSession(s) }, () => setSession(null))
  }, [])
  useEffect(() => {
    if (session && session.showWelcome === false && !modeChosen()) {
      markModeChosen()
    }
  }, [session])
  useEffect(() => {
    if (session?.method === 'telegram') {
      initTelegramMiniApp(!!session.miniAppFullscreen)
    }
  }, [session?.method, session?.miniAppFullscreen])
  useEffect(() => {
    setUnauthorizedHandler((message) => {
      clearLoadCache()
      if (message.startsWith(t('main.session'))) setMagicError(message)
      setSession(null)
    })
    const m = location.hash.match(/^#\/magic\/([A-Za-z0-9_-]+)/)
    if (m) {
      history.replaceState(null, '', location.pathname + '#/overview')
      post('login/magic', { token: m[1] }).then(check, (e) => {
        setMagicError(e.message)
        check()
      })
      return
    }
    const tg = location.hash.includes('tgWebAppData=') ? new URLSearchParams(location.hash.slice(1)).get('tgWebAppData') : null
    if (tg) {
      history.replaceState(null, '', location.pathname + '#/overview')
      get('session').then(setSession, () =>
        post('login/telegram', { initData: tg }).then(check, (e) => {
          setMagicError(e.message)
          check()
        }))
      return
    }
    check()
  }, [check])

  if (session === undefined) return null
  if (session === null) return <Login onLogin={() => { setMagicError(''); check() }} error={magicError} />
  const showOnboarding = !!session.showWelcome && !modeChosen() && !onboardingDismissed
  return (
    <>
      <Shell login={session.login} version={session.version} inTelegram={session.method === 'telegram'}
        onLogout={() => post('logout').finally(() => setSession(null))} />
      {showOnboarding && <Onboarding onDone={() => setOnboardingDismissed(true)} />}
    </>
  )
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <ToastProvider>
      <ConfirmProvider>
        <ModeProvider>
          <App />
        </ModeProvider>
      </ConfirmProvider>
    </ToastProvider>
  </StrictMode>,
)
