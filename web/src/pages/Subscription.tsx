import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import { ClientFragment, ClientRouting, ExternalSub, get, post, Profile, put, Setting, SubApp, SubBasics, SubConfig, SubEndpoint, SubHeader, SubPage, SubRule, SubServerItem, TemplateInfo, User } from '../api'
import { getUIState, invalidateCache, prefetch, setUIState } from '../cache'
import { CodeEditor } from '../code'
import { ExternalList } from '../extras'
import { PortCheckStatus, usePortCheck } from '../portcheck'
import { RoutingChain, RoutingForm } from '../routing'
import { Badge, ComboInput, copyText, Empty, Field, Icon, Info, Loading, Modal, Select, Switch, Tabs, useAction, useConfirm, useLoad, useToast } from '../ui'
import { lang, t, Trans } from '../i18n'
import { useUnsavedChanges } from '../unsaved'
import { useEngineer } from '../mode'

const HEX_COLOR_RE = /^#[0-9a-fA-F]{6}$/
const HTTPS_URL_RE = /^https:\/\/[^\s]+$/

// Вкладки по режимам: Обычный — общие, серверы, страница, приложения, маршруты, внешние, проверка;
// Инженерный — + заголовки и клиентские конфиги (YAML/JSON).
const allTabs: [string, string, 'basic' | 'engineer'][] = [
  ['basics', t('subscription.general'), 'basic'],
  ['servers', t('common.servers'), 'basic'],
  ['page', t('subscription.page'), 'basic'],
  ['apps', t('common.apps'), 'basic'],
  ['routing', t('subscription.routes'), 'basic'],
  ['externals', t('subscription.external'), 'basic'],
  ['rules', t('subscription.clients'), 'engineer'],
  ['headers', t('subscription.headers'), 'engineer'],
  ['test', t('subscription.check'), 'basic'],
]

const platformNames: Record<string, string> = { android: 'Android', ios: 'iOS', windows: 'Windows', macos: 'macOS', linux: 'Linux' }
const downloadPlatforms: ('ios' | 'android' | 'windows' | 'macos' | 'linux')[] = ['ios', 'android', 'windows', 'macos', 'linux']

const formatNames: Record<string, string> = {
  base64: t('subscription.vless_links_base64'), happ: 'Happ JSON', mihomo: 'Clash / Mihomo YAML', singbox: 'sing-box JSON', karing: 'Karing (sing-box)', xray: 'Xray JSON', html: t('subscription.browser_page'),
}

type PreviewState = 'active' | 'expired' | 'limited' | 'disabled' | 'hwid_full'

function initServerItems(list: SubServerItem[] | undefined): SubServerItem[] {
  return (list || []).map((s) =>
    s.kind === 'external' ? s : { ...s, remark: s.remark || s.defaultRemark },
  )
}

function normalizeServerRemark(s: SubServerItem): string {
  const trimmed = s.remark.trim()
  if (!trimmed || trimmed === s.defaultRemark.trim()) return ''
  return trimmed
}

function toServerEdits(list: SubServerItem[]) {
  return list.map((s) => ({
    key: s.key,
    remark: s.kind === 'external' ? s.remark : normalizeServerRemark(s),
    defaultRemark: s.defaultRemark,
    hidden: s.hidden,
  }))
}

// base64url для черновика в адресе предпросмотра
function encodeDraft(v: unknown): string {
  const bytes = new TextEncoder().encode(JSON.stringify(v))
  let s = ''
  bytes.forEach((b) => (s += String.fromCharCode(b)))
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export function Subscription({ initialTab, onSubChange }: { initialTab?: string; onSubChange?: (sub?: string) => void } = {}) {
  const cfg = useLoad(() => get<SubConfig>('subscription'), [], 0, { cacheKey: 'subscription', staleTimeMs: 30000 })
  const userPage = useLoad(() => get<{ users: User[] }>('users?limit=200'), [], 0, { cacheKey: 'users:200', staleTimeMs: 15000 })
  const users = { ...userPage, data: userPage.data?.users }
  const eng = useEngineer()
  const tabs = allTabs.filter(([, , min]) => min === 'basic' || eng)
  const validIds = new Set(tabs.map(([id]) => id))
  const [tab, setTabState] = useState(() => {
    if (location.hash.startsWith('#/externals')) return 'externals'
    if (initialTab && validIds.has(initialTab)) return initialTab
    const saved = getUIState('sub.tab', 'basics')
    return validIds.has(saved) ? saved : 'basics'
  })
  const prevInitial = useRef(initialTab)
  useEffect(() => {
    if (!initialTab && tab !== 'basics') {
      history.replaceState(history.state, '', `#/subscription/${tab}`)
      onSubChange?.(tab)
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps
  const setTab = (next: string) => {
    setUIState('sub.tab', next)
    const sub = next === 'basics' ? undefined : next
    history.replaceState(history.state, '', sub ? `#/subscription/${sub}` : '#/subscription')
    onSubChange?.(sub)
    setTabState(next)
  }
  useEffect(() => {
    const changed = prevInitial.current !== initialTab
    prevInitial.current = initialTab
    if (initialTab && tabs.some(([id]) => id === initialTab)) {
      setUIState('sub.tab', initialTab)
      setTabState(initialTab)
    } else if (changed && !initialTab) {
      setUIState('sub.tab', 'basics')
      setTabState('basics')
    } else if (!tabs.some(([id]) => id === tab)) {
      setUIState('sub.tab', 'basics')
      setTabState('basics')
    }
  }, [initialTab, tab, eng])
  const [basics, setBasics] = useState<SubBasics | null>(() => cfg.data?.basics ?? null)
  const [page, setPage] = useState<SubPage | null>(() => cfg.data?.page ?? null)
  const [headers, setHeaders] = useState<SubHeader[] | null>(() => cfg.data?.headers ?? null)
  const [rules, setRules] = useState<SubRule[] | null>(() => cfg.data?.rules ?? null)
  const [routing, setRouting] = useState<ClientRouting | null>(() => cfg.data?.routing ?? null)
  const [servers, setServers] = useState<SubServerItem[] | null>(() => (cfg.data ? initServerItems(cfg.data.servers) : null))
  const prevCfgRef = useRef<SubConfig | null>(cfg.data ?? null)
  const [userId, setUserId] = useState(0)
  const [previewMode, setPreviewMode] = useState<'mobile' | 'desktop'>('mobile')
  const [previewLang, setPreviewLang] = useState<'ru' | 'en'>(() => (lang() === 'en' ? 'en' : 'ru'))
  const [previewState, setPreviewState] = useState<PreviewState>('active')
  const [desktopModal, setDesktopModal] = useState(false)
  const previewBodyRef = useRef<HTMLDivElement>(null)
  const [previewBodySize, setPreviewBodySize] = useState({ w: 460, h: 600 })
  const lastValidAccentRef = useRef('#39c5bb')
  const act = useAction()
  const confirm = useConfirm()

  if (page && HEX_COLOR_RE.test(page.accent)) {
    lastValidAccentRef.current = page.accent
  }

  useEffect(() => {
    const next = cfg.data
    if (!next) return
    const prev = prevCfgRef.current
    if (prev === next && basics !== null && page !== null && headers !== null && rules !== null && routing !== null && servers !== null) return
    if (basics === null || (prev && JSON.stringify(basics) === JSON.stringify(prev.basics))) setBasics(next.basics)
    if (page === null || (prev && JSON.stringify(page) === JSON.stringify(prev.page))) setPage(next.page)
    if (headers === null || (prev && JSON.stringify(headers) === JSON.stringify(prev.headers))) setHeaders(next.headers)
    if (rules === null || (prev && JSON.stringify(rules) === JSON.stringify(prev.rules))) setRules(next.rules)
    if (routing === null || (prev && JSON.stringify(routing) === JSON.stringify(prev.routing))) setRouting(next.routing)
    if (servers === null || (prev && JSON.stringify(toServerEdits(servers)) === JSON.stringify(toServerEdits(prev.servers || [])))) {
      setServers(initServerItems(next.servers))
    }
    prevCfgRef.current = next
  }, [cfg.data]) // eslint-disable-line react-hooks/exhaustive-deps

  const dirty = useMemo(() => {
    if (!cfg.data || !basics || !page || !headers || !rules || !routing || !servers) return false
    return JSON.stringify(basics) !== JSON.stringify(cfg.data.basics) || JSON.stringify(page) !== JSON.stringify(cfg.data.page) ||
      JSON.stringify(headers) !== JSON.stringify(cfg.data.headers) || JSON.stringify(rules) !== JSON.stringify(cfg.data.rules) ||
      JSON.stringify(routing) !== JSON.stringify(cfg.data.routing) ||
      JSON.stringify(toServerEdits(servers)) !== JSON.stringify(toServerEdits(cfg.data.servers || []))
  }, [cfg.data, basics, page, headers, rules, routing, servers])

  useUnsavedChanges(dirty)
  const [saving, setSaving] = useState(false)
  const draftRef = useRef('')
  draftRef.current = JSON.stringify({ basics, page, headers, rules, routing, servers: servers ? toServerEdits(servers) : undefined })

  const showPreview = tab === 'basics' || tab === 'page' || tab === 'apps'

  useEffect(() => {
    const el = previewBodyRef.current
    if (!showPreview || !el || typeof ResizeObserver === 'undefined') return
    const update = () => {
      const r = el.getBoundingClientRect()
      if (r.width > 0 && r.height > 0) setPreviewBodySize({ w: r.width, h: r.height })
    }
    update()
    const ro = new ResizeObserver(update)
    ro.observe(el)
    return () => ro.disconnect()
  }, [showPreview, previewMode])

  // Первый рендер предпросмотра — сразу без задержки (чтобы карточка не схлопывалась),
  // дальнейшие правки черновика — с паузой 400 мс. Невалидный промежуточный HEX-цвет или logoUrl не ломают превью.
  const [previewSrc, setPreviewSrc] = useState('')
  const [previewReady, setPreviewReady] = useState(false)
  const previewInited = useRef(false)
  useEffect(() => {
    if (!basics || !page) return
    const safeAccent = HEX_COLOR_RE.test(page.accent) ? page.accent : lastValidAccentRef.current
    const trimmedLogo = (page.logoUrl || '').trim()
    const safeLogoUrl = !trimmedLogo || HTTPS_URL_RE.test(trimmedLogo) ? trimmedLogo : ''
    const safePage: SubPage = { ...page, accent: safeAccent, logoUrl: safeLogoUrl }
    const nextUrl = `api/subscription/preview?user=${userId}&lang=${previewLang}&state=${previewState}&draft=${encodeDraft({ basics, page: safePage })}`
    if (!previewInited.current) {
      previewInited.current = true
      setPreviewSrc(nextUrl)
      return
    }
    const timer = setTimeout(() => setPreviewSrc(nextUrl), 400)
    return () => clearTimeout(timer)
  }, [basics, page, userId, previewLang, previewState])

  if (!cfg.data || !basics || !page || !headers || !rules || !routing || !servers) return <Loading error={cfg.error} />
  const c = cfg.data

  const save = async () => {
    const submitted = draftRef.current
    setSaving(true)
    try {
      const r = await act(() => put<SubConfig>('subscription', JSON.parse(submitted)), t('subscription.saved_apps_pick_up_the'))
      if (r) {
        invalidateCache(['nodes', 'balancers', 'cascades'])
        prevCfgRef.current = r
        cfg.setData(r)
        if (draftRef.current === submitted) {
          setBasics(r.basics); setPage(r.page); setHeaders(r.headers); setRules(r.rules); setRouting(r.routing); setServers(initServerItems(r.servers))
        }
      }
    } finally { setSaving(false) }
  }
  const reset = async (part: 'headers' | 'page' | 'rules' | 'routing' | 'servers', scope?: 'page' | 'apps' | 'all') => {
    const promptText =
      part === 'page' && scope === 'page' ? t('subscription.reset_page_appearance_confirm')
        : part === 'page' && scope === 'apps' ? t('subscription.reset_apps_list_confirm')
          : ({
            headers: t('subscription.reset_the_headers_to_the'),
            page: t('subscription.reset_page_appearance_confirm'),
            rules: t('subscription.reset_the_format_rules_to'),
            routing: t('subscription.reset_the_routes_to_the'),
            servers: t('subscription.reset_servers_order_confirm'),
          })[part]
    if (!(await confirm(promptText, t('subscription.reset')))) return
    const payload = scope ? { part, scope } : { part }
    const r = await act(() => post<SubConfig>('subscription/reset', payload), t('subscription.reset_to_defaults'))
    if (r) {
      if (part === 'servers') invalidateCache(['nodes', 'balancers', 'cascades'])
      prevCfgRef.current = r
      cfg.setData(r)
      if (part === 'headers') setHeaders(r.headers)
      if (part === 'page') {
        if (scope === 'page') setPage((cur) => cur ? { ...r.page, apps: cur.apps } : r.page)
        else if (scope === 'apps') setPage((cur) => cur ? { ...cur, apps: r.page.apps } : r.page)
        else setPage(r.page)
      }
      if (part === 'rules') setRules(r.rules)
      if (part === 'routing') setRouting(r.routing)
      if (part === 'servers') setServers(initServerItems(r.servers))
    }
  }

  const desktopW = 1040
  const desktopScale = Math.min(1, Math.max(0.25, previewBodySize.w / desktopW))
  const desktopH = Math.max(560, Math.ceil(previewBodySize.h / desktopScale))

  return (
    <>
      <Tabs
        value={tab}
        onChange={setTab}
        onHover={(id) => {
          if (id === 'routing') prefetch('profiles', () => get<Profile[]>('profiles'), 30000)
          if (id === 'externals') prefetch('externals', () => get<ExternalSub[]>('externals'), 30000)
        }}
        items={tabs.map(([id, label]) => ({ id, label }))}
        right={tab !== 'externals' && (
          <>
            {dirty && <span className="amber-text small">{t('subscription.there_are_unsaved_changes')}</span>}
            {dirty && (
              <button className="btn ghost sm" onClick={() => { setBasics(c.basics); setPage(c.page); setHeaders(c.headers); setRules(c.rules); setRouting(c.routing); setServers(initServerItems(c.servers)) }}>
                {t('common.revert')}
              </button>
            )}
            <button className="btn primary sm" disabled={!dirty || saving} onClick={save}>{t('common.save')}</button>
          </>
        )}
      />

      {tab === 'externals' ? <ExternalList onChanged={cfg.reload} /> : (
        <div className={showPreview ? 'sub-split' : ''}>
          <div className="cards">
            {tab === 'basics' && <BasicsTab b={basics} set={setBasics} endpoint={c.endpoint} onEndpointSaved={cfg.reload} />}
            {tab === 'servers' && <ServersTab items={servers} set={setServers} onReset={() => reset('servers')} />}
            {tab === 'page' && <PageTab p={page} set={setPage} lastValidAccent={lastValidAccentRef.current} onReset={() => reset('page', 'page')} />}
            {tab === 'apps' && <AppsTab p={page} set={setPage} catalog={c.appCatalog} onReset={() => reset('page', 'apps')} />}
            {tab === 'headers' && <HeadersTab hs={headers} set={setHeaders} cfg={c} onReset={() => reset('headers')} />}
            {tab === 'rules' && <ClientsTab rules={rules} set={setRules} routing={routing} setRouting={setRouting} onReset={() => reset('rules')} />}
            {tab === 'routing' && <RoutingTab r={routing} set={setRouting} onReset={() => reset('routing')} onTest={() => setTab('test')} />}
            {tab === 'test' && <TestTab routing={routing} page={page} headers={headers} basics={basics} users={users.data || []} rules={rules} servers={servers} dirty={dirty} />}
          </div>
          {showPreview && (
            <div className="card sub-preview">
              <div className="card-head" style={{ gap: 8 }}>
                <div className="row" style={{ gap: 6, flexWrap: 'nowrap' }}>
                  <h3>{t('subscription.preview')}</h3>
                  <Info>{t('subscription.preview_hint')}</Info>
                </div>
                <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                  <div className="seg sm">
                    <button type="button" className={previewMode === 'mobile' ? 'on' : ''} onClick={() => setPreviewMode('mobile')}>{t('subscription.preview_mobile')}</button>
                    <button type="button" className={previewMode === 'desktop' ? 'on' : ''} onClick={() => setPreviewMode('desktop')}>{t('subscription.preview_desktop')}</button>
                  </div>
                  <div className="seg sm">
                    <button type="button" className={previewLang === 'ru' ? 'on' : ''} onClick={() => setPreviewLang('ru')}>RU</button>
                    <button type="button" className={previewLang === 'en' ? 'on' : ''} onClick={() => setPreviewLang('en')}>EN</button>
                  </div>
                  {previewMode === 'desktop' && (
                    <button type="button" className="btn ghost icon sm" title={t('subscription.preview_expand')} onClick={() => setDesktopModal(true)}>
                      <Icon name="fullscreen" />
                    </button>
                  )}
                </div>
                <div className="row" style={{ gap: 6, flexWrap: 'wrap', width: '100%' }}>
                  <Select className="input sm" style={{ flex: '1 1 130px', minWidth: 110 }} value={userId} onChange={(e) => setUserId(Number(e.target.value))}>
                    <option value={0}>{t('subscription.first_user')}</option>
                    {(users.data || []).map((u) => <option key={u.id} value={u.id}>{u.username}</option>)}
                  </Select>
                  <Select className="input sm" style={{ flex: '1 1 130px', minWidth: 120 }} value={previewState} onChange={(e) => setPreviewState(e.target.value as PreviewState)}>
                    <option value="active">{t('subscription.preview_state_active')}</option>
                    <option value="expired">{t('subscription.preview_state_expired')}</option>
                    <option value="limited">{t('subscription.preview_state_limited')}</option>
                    <option value="disabled">{t('subscription.preview_state_disabled')}</option>
                    <option value="hwid_full">{t('subscription.preview_state_hwid_full')}</option>
                  </Select>
                  <a
                    className={dirty ? 'btn ghost sm' : 'btn ghost icon sm'}
                    href={`api/subscription/preview?user=${userId}&open=1`}
                    target="_blank"
                    rel="noopener noreferrer"
                    title={dirty ? t('subscription.open_saved_page_dirty') : t('subscription.open_saved_page')}
                  >
                    <Icon name="external" />
                    {dirty && <span className="amber-text small">{t('subscription.saved_version_short')}</span>}
                  </a>
                </div>
              </div>
              <div className="sub-preview-body" ref={previewBodyRef}>
                {!previewReady && <div className="sub-preview-loading"><span className="spinner" /></div>}
                {previewSrc && previewMode === 'desktop' ? (
                  <div style={{ width: '100%', height: '100%', overflow: 'hidden', position: 'relative' }}>
                    <iframe
                      title={t('subscription.subscription_page')}
                      src={previewSrc}
                      allow="clipboard-write"
                      onLoad={() => setPreviewReady(true)}
                      style={{ width: desktopW, height: desktopH, transform: `scale(${desktopScale})`, transformOrigin: 'top left' }}
                    />
                  </div>
                ) : previewSrc ? (
                  <iframe title={t('subscription.subscription_page')} src={previewSrc} allow="clipboard-write" onLoad={() => setPreviewReady(true)} />
                ) : null}
              </div>
            </div>
          )}
        </div>
      )}
      {desktopModal && previewSrc && (
        <Modal title={t('subscription.preview')} xl onClose={() => setDesktopModal(false)}>
          <div style={{ height: '75vh', minHeight: 520, borderRadius: 'var(--shape-sm)', overflow: 'hidden', background: '#0f1215' }}>
            <iframe title={t('subscription.subscription_page')} src={previewSrc} allow="clipboard-write" style={{ width: '100%', height: '100%', border: 0, display: 'block' }} />
          </div>
        </Modal>
      )}
    </>
  )
}

const serverKindBadge: Record<SubServerItem['kind'], { label: string; color?: 'green' | 'amber' | 'pink' }> = {
  node_inbound: { label: t('subscription.server_kind_node') },
  balancer: { label: t('extras.balancer'), color: 'green' },
  cascade: { label: t('extras.cascade') },
  external: { label: t('subscription.external') },
}

function ServersTab({ items, set, onReset }: { items: SubServerItem[]; set: (next: SubServerItem[]) => void; onReset: () => void }) {
  const [dragArmed, setDragArmed] = useState<number | null>(null)
  const [dragIdx, setDragIdx] = useState<number | null>(null)
  const [overIdx, setOverIdx] = useState<number | null>(null)

  const move = (from: number, to: number) => {
    if (from === to || to < 0 || to >= items.length) return
    const next = [...items]
    const [moved] = next.splice(from, 1)
    next.splice(to, 0, moved)
    set(next)
  }

  const update = (idx: number, patch: Partial<SubServerItem>) => {
    set(items.map((item, i) => (i === idx ? { ...item, ...patch } : item)))
  }

  return (
    <>
      <div className="card">
        <div className="card-head">
          <div>
            <h3>{t('subscription.servers_tab_title')}</h3>
            <div className="card-sub">{t('subscription.servers_tab_help')}</div>
          </div>
          {items.length > 1 && (
            <button className="btn ghost sm" onClick={onReset}>{t('subscription.reset_servers_order')}</button>
          )}
        </div>
        {items.length === 0 ? (
          <Empty>{t('subscription.no_sub_servers')}</Empty>
        ) : (
          <div className="sub-server-list">
            {items.map((item, idx) => {
              const kb = serverKindBadge[item.kind]
              const isDragging = dragIdx === idx
              const isOver = overIdx === idx && dragIdx !== null && dragIdx !== idx
              return (
                <div
                  key={item.key}
                  className={'sub-server-row' + (item.hidden ? ' is-hidden' : '') + (isDragging ? ' dragging' : '') + (isOver ? ' drop-over' : '')}
                  draggable={dragArmed === idx || isDragging}
                  onDragStart={(e) => {
                    setDragIdx(idx)
                    e.dataTransfer.effectAllowed = 'move'
                    e.dataTransfer.setData('text/plain', item.key)
                  }}
                  onDragOver={(e) => {
                    e.preventDefault()
                    e.dataTransfer.dropEffect = 'move'
                    if (overIdx !== idx) setOverIdx(idx)
                  }}
                  onDrop={(e) => {
                    e.preventDefault()
                    if (dragIdx !== null) move(dragIdx, idx)
                    setDragArmed(null)
                    setDragIdx(null)
                    setOverIdx(null)
                  }}
                  onDragEnd={() => {
                    setDragArmed(null)
                    setDragIdx(null)
                    setOverIdx(null)
                  }}
                >
                  <span
                    className="sub-server-grip"
                    title={t('subscription.drag_to_reorder')}
                    onMouseEnter={() => setDragArmed(idx)}
                    onMouseLeave={() => { if (dragIdx !== idx) setDragArmed(null) }}
                    onPointerDown={() => setDragArmed(idx)}
                  >
                    <Icon name="grip" size={16} />
                  </span>
                  <span className="sub-server-idx mono muted small">{idx + 1}</span>
                  <div className="sub-server-meta">
                    <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                      <Badge color={kb.color}>{kb.label}</Badge>
                      {!item.enabled && <Badge>{t('extras.off')}</Badge>}
                      {item.hidden && <Badge color="amber">{t('subscription.server_hidden_badge')}</Badge>}
                    </div>
                    <div className="small muted ellipsis" title={item.label}>
                      {item.label}
                      {item.kind === 'balancer' && item.count ? ` · ${t('extras.balancer_members_count', { count: item.count })}` : ''}
                      {item.kind === 'external' && item.count !== undefined ? ` · ${t('extras.servers', { length: item.count })}` : ''}
                    </div>
                  </div>
                  <div className="sub-server-name">
                    {item.kind === 'external' ? (
                      <div className="small muted">{t('subscription.external_names_from_source')}</div>
                    ) : (
                      <div className="row" style={{ gap: 4, flexWrap: 'nowrap' }}>
                        <input
                          className="input sm"
                          value={item.remark}
                          onChange={(e) => update(idx, { remark: e.target.value })}
                          placeholder={item.defaultRemark}
                          aria-label={t('common.server_name_in_apps')}
                        />
                        {item.remark.trim() !== item.defaultRemark.trim() && (
                          <button
                            type="button"
                            className="btn ghost icon sm"
                            title={t('subscription.reset_server_name')}
                            onClick={() => update(idx, { remark: item.defaultRemark })}
                          >
                            <Icon name="close" size={14} />
                          </button>
                        )}
                      </div>
                    )}
                  </div>
                  <div className="sub-server-actions">
                    {item.kind === 'node_inbound' && (
                      <button
                        type="button"
                        className={'btn ghost icon sm' + (item.hidden ? ' amber-text' : '')}
                        title={item.hidden ? t('subscription.show_in_sub') : t('subscription.hide_in_sub')}
                        onClick={() => update(idx, { hidden: !item.hidden })}
                      >
                        <Icon name={item.hidden ? 'eye-off' : 'eye'} />
                      </button>
                    )}
                    <button type="button" className="btn ghost icon sm" disabled={idx === 0} title={t('subscription.up')} onClick={() => move(idx, idx - 1)}>
                      <Icon name="arrow-up" />
                    </button>
                    <button type="button" className="btn ghost icon sm" disabled={idx === items.length - 1} title={t('subscription.down')} onClick={() => move(idx, idx + 1)}>
                      <Icon name="arrow-down" />
                    </button>
                  </div>
                </div>
              )
            })}
          </div>
        )}
      </div>
      <div className="card card-pad small text-2">
        {t('subscription.servers_hidden_balancer_note')}
      </div>
    </>
  )
}

function RoutingTab({ r, set, onReset, onTest }: { r: ClientRouting; set: (r: ClientRouting) => void; onReset: () => void; onTest?: () => void }) {
  return (
    <>
      <RoutingChain r={r} onTest={onTest} />
      <div className="card card-pad">
        <h3 style={{ marginTop: 0 }}>{t('subscription.routes_in_apps')}{' '}<Info>{t('subscription.routes_go_along_with_the')}</Info></h3>
        <div className="card-sub" style={{ marginBottom: 14 }}>{t('subscription.xray_json_mihomo_and_sing')}</div>
        <RoutingForm r={r} set={set} />
      </div>
      <FragmentCard f={r.fragment ?? defaultFragment} set={(fragment) => set({ ...r, fragment })} />
      <div className="card card-pad small text-2 row">
        <button className="btn ghost sm" onClick={onReset}>{t('subscription.reset_the_routes_to_the_2')}</button>
        <span>{t('subscription.a_profile_s_own_routes')}{' '}<Info>{t('subscription.a_profile_can_turn_on')}</Info></span>
      </div>
    </>
  )
}

const defaultFragment: ClientFragment = { enabled: false, packets: 'tlshello', length: '10-20', delay: '10-20' }

function FragmentCard({ f, set }: { f: ClientFragment; set: (f: ClientFragment) => void }) {
  const field = (k: 'packets' | 'length' | 'delay') => (e: React.ChangeEvent<HTMLInputElement>) => set({ ...f, [k]: e.target.value })
  return (
    <div className="card card-pad">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h3 style={{ margin: 0 }}>{t('subscription.clienthello_fragmentation')}{' '}<Info>{t('subscription.the_app_sends_the_start')}</Info></h3>
        <Switch checked={f.enabled} onChange={(enabled) => set({ ...f, enabled })} />
      </div>
      <div className="card-sub" style={{ margin: '4px 0 14px' }}>{t('subscription.for_operators_that_cut_tls')}</div>
      {f.enabled && (
        <div className="grid3">
          <Field label={t('subscription.packets')} info={t('subscription.tlshello_the_clienthello_only')}>
            <input className="input mono" value={f.packets} onChange={field('packets')} placeholder="tlshello" />
          </Field>
          <Field label={t('subscription.piece_length_bytes')} info={t('subscription.the_size_of_each_piece')}>
            <input className="input mono" value={f.length} onChange={field('length')} placeholder="10-20" />
          </Field>
          <Field label={t('subscription.pause_ms')} info={t('subscription.the_pause_between_pieces_0')}>
            <input className="input mono" value={f.delay} onChange={field('delay')} placeholder="10-20" />
          </Field>
        </div>
      )}
    </div>
  )
}

function SubPortCard({ endpoint, onSaved }: { endpoint: SubEndpoint; onSaved: () => void }) {
  const initial = endpoint.port ?? ''
  const [portVal, setPortVal] = useState(initial)
  const [checkedOnce, setCheckedOnce] = useState(false)
  const [saving, setSaving] = useState(false)
  const act = useAction()
  const confirm = useConfirm()

  useEffect(() => {
    setPortVal(endpoint.port ?? '')
    setCheckedOnce(false)
  }, [endpoint.port])

  const trimmed = portVal.trim()
  const dirty = trimmed !== initial.trim()
  const check = usePortCheck('sub.port', portVal, dirty || checkedOnce, endpoint.address || undefined)
  const canApply = dirty && !saving && !check.checking && !check.error && !!check.result?.available

  const previewPort = trimmed === '' ? 443 : (/^\d+$/.test(trimmed) ? Number(trimmed) : endpoint.effectivePort)
  const previewUrl = endpoint.domain
    ? `https://${endpoint.domain}${previewPort && previewPort !== 443 ? `:${previewPort}` : ''}${endpoint.prefix || '/s/'}…`
    : ''

  const apply = async () => {
    if (!canApply) return
    if (endpoint.panelShared && !(await confirm(t('settings.the_panel_will_move_to_2'), t('common.change'), false))) return
    setSaving(true)
    try {
      const r = await act(() => put<{ webUrl: string }>('settings', { key: 'sub.port', value: trimmed }), t('common.saved'))
      if (r === undefined) return
      invalidateCache(['settings', 'session', 'subscription', 'network'])
      if (endpoint.panelShared && r.webUrl && r.webUrl !== location.origin + location.pathname) {
        location.href = r.webUrl + '#/subscription'
        return
      }
      onSaved()
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="card">
      <div className="card-head">
        <div>
          <h3>{t('subscription.endpoint_title')}</h3>
          <div className="card-sub">
            {previewUrl
              ? <span className="mono" style={{ fontVariantNumeric: 'tabular-nums' }}>{previewUrl}</span>
              : t('subscription.endpoint_no_domain')}
          </div>
        </div>
      </div>
      <div className="card-pad">
        <Field
          label={<><span>{t('subscription.endpoint_port_label')}</span><span className="muted mono" style={{ fontWeight: 400 }}>sub.port</span></>}
          help={t('subscription.endpoint_port_help')}
          info={t('subscription.endpoint_port_info')}
        >
          <div className="input-row">
            <input
              className="input mono"
              inputMode="numeric"
              style={{ fontVariantNumeric: 'tabular-nums' }}
              value={portVal}
              onChange={(e) => setPortVal(e.target.value.replace(/[^\d]/g, ''))}
              placeholder="443"
              onKeyDown={(e) => e.key === 'Enter' && canApply && apply()}
            />
            <button
              type="button"
              className="btn ghost"
              disabled={check.checking}
              onClick={() => { setCheckedOnce(true); check.recheck() }}
            >
              {t('settings.port_check_btn')}
            </button>
            {dirty && (
              <button type="button" className="btn primary" disabled={!canApply} onClick={apply}>
                {t('subscription.endpoint_apply')}
              </button>
            )}
            {dirty && (
              <button type="button" className="btn ghost" onClick={() => { setPortVal(initial); setCheckedOnce(false) }}>
                {t('common.cancel')}
              </button>
            )}
          </div>
          <PortCheckStatus state={check} />
          {endpoint.panelShared && dirty && (
            <div className="amber-text small" style={{ marginTop: 8 }}>{t('subscription.endpoint_panel_shared_warn')}</div>
          )}
        </Field>
      </div>
    </div>
  )
}

function BasicsTab({ b, set, endpoint, onEndpointSaved }: { b: SubBasics; set: (b: SubBasics) => void; endpoint?: SubEndpoint; onEndpointSaved: () => void }) {
  const pro = useEngineer()
  const f = (k: keyof SubBasics) => (e: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) =>
    set({ ...b, [k]: k === 'updateHours' ? Number(e.target.value.replace(/\D/g, '')) || 0 : e.target.value })
  return (
    <>
      {endpoint && <SubPortCard endpoint={endpoint} onSaved={onEndpointSaved} />}
      <div className="card card-pad">
        <Field label={t('subscription.subscription_name')} info={t('subscription.this_is_how_the_subscription')}>
          <input className="input" value={b.title} onChange={f('title')} placeholder="VPN" />
        </Field>
        <div className="grid2">
          <Field label={t('subscription.refresh_hours')} info={t('subscription.the_profile_update_interval')}>
            <input className="input" inputMode="numeric" value={b.updateHours || ''} onChange={f('updateHours')} placeholder="12" />
          </Field>
          <Field label={t('subscription.support')} info={t('subscription.the_support_url_header_the')}>
            <input className="input" value={b.supportUrl} onChange={f('supportUrl')} placeholder="https://t.me/your_support" />
          </Field>
        </div>
        <div className="row" style={{ justifyContent: 'space-between', alignItems: 'flex-start', gap: 12, marginTop: 12 }}>
          <div>
            <div style={{ fontWeight: 500 }}>{t('subscription.first_config_username')}{' '}<Info>{t('subscription.first_config_username_info')}</Info></div>
            <div className="muted small" style={{ marginTop: 4 }}>{t('subscription.first_config_username_help')}</div>
          </div>
          <Switch checked={b.firstConfigUsername !== false} onChange={(firstConfigUsername) => set({ ...b, firstConfigUsername })} />
        </div>
        {pro && (
          <Field label={t('subscription.karing_dns_label')} info={t('subscription.karing_dns_help')}>
            <textarea className="input mono" rows={3} value={(b.karingDns || []).join('\n')} onChange={(e) => set({ ...b, karingDns: e.target.value.split('\n') })} placeholder={'udp://8.8.8.8\nhttps://dns.google/dns-query'} />
          </Field>
        )}
      </div>
      <div className="card card-pad">
        <Field label={t('subscription.announcement')} help={t('subscription.empty_not_shown')} info={t('subscription.the_announce_header_a_line')}>
          <textarea className="input" rows={2} value={b.announce} onChange={f('announce')} placeholder={t('subscription.e_g_maintenance_on_saturday')} />
        </Field>
        <Field label={t('subscription.announcement_link')} info={t('subscription.the_announce_url_header_where')}>
          <input className="input" value={b.announceUrl} onChange={f('announceUrl')} placeholder="https://t.me/your_channel" />
        </Field>
        <Field label={t('subscription.open_in_browser_page')} help={t('subscription.empty_this_subscription_s_page')} info={t('subscription.the_profile_web_page_url')}>
          <input className="input" value={b.pageUrl} onChange={f('pageUrl')} placeholder={t('subscription.subscription_page_2')} />
        </Field>
      </div>
    </>
  )
}

const PAGE_VARS = ['{username}', '{used}', '{limit}', '{left}', '{expire_date}', '{days_left}', '{status}'] as const
type PageTextField = 'heading' | 'description' | 'instructions' | 'footer' | 'inviteTemplate'

function PageTab({ p, set, lastValidAccent, onReset }: { p: SubPage; set: (p: SubPage) => void; lastValidAccent: string; onReset: () => void }) {
  const settings = useLoad(() => get<Setting[]>('settings'), [], 0, { cacheKey: 'settings', staleTimeMs: 30000 })
  const [togglingPage, setTogglingPage] = useState(false)
  const act = useAction()
  const toast = useToast()
  const activeFieldRef = useRef<{ key: PageTextField; el: HTMLInputElement | HTMLTextAreaElement } | null>(null)

  const f = (k: PageTextField | 'theme' | 'accent' | 'logoUrl') => (e: { target: { value: string } }) => set({ ...p, [k]: e.target.value })
  const bindFocus = (key: PageTextField) => (e: React.FocusEvent<HTMLInputElement | HTMLTextAreaElement>) => {
    activeFieldRef.current = { key, el: e.currentTarget }
  }

  const insertOrCopyVar = (token: string) => {
    const active = activeFieldRef.current
    if (active && active.el.isConnected && document.activeElement === active.el) {
      const el = active.el
      const cur = (p[active.key] || '') as string
      const start = el.selectionStart ?? cur.length
      const end = el.selectionEnd ?? cur.length
      const next = cur.slice(0, start) + token + cur.slice(end)
      set({ ...p, [active.key]: next })
      requestAnimationFrame(() => {
        el.focus()
        const pos = start + token.length
        try { el.setSelectionRange(pos, pos) } catch { /* unsupported input type */ }
      })
      return
    }
    copyText(token).then(() => toast(t('subscription.var_copied', { v: token })))
  }

  const pageSetting = settings.data?.find((s) => s.key === 'sub.page_enabled')
  const pageEnabled = pageSetting ? (pageSetting.set ? pageSetting.value : pageSetting.default) !== 'false' : true
  const setPageEnabled = async (next: boolean) => {
    setTogglingPage(true)
    try {
      const r = await act(() => put('settings', { key: 'sub.page_enabled', value: next ? 'true' : 'false' }), t('common.saved'))
      if (r !== undefined) {
        invalidateCache(['settings'])
        settings.reload()
      }
    } finally {
      setTogglingPage(false)
    }
  }

  const accents = ['#39c5bb', '#ff5fa2', '#7c9cff', '#f2b84b', '#4ade80', '#e2e8f0']
  const accentValid = p.accent === '' || HEX_COLOR_RE.test(p.accent)
  const trimmedLogo = (p.logoUrl || '').trim()
  const logoInvalid = trimmedLogo !== '' && !HTTPS_URL_RE.test(trimmedLogo)

  return (
    <div className="card card-pad">
      {settings.data && !pageEnabled && (
        <div className="alert amber alert-row" style={{ marginBottom: 14 }}>
          <span className="grow">{t('subscription.page_disabled_banner')}</span>
          <button type="button" className="btn primary sm" disabled={togglingPage} onClick={() => setPageEnabled(true)}>
            {t('subscription.enable_sub_page')}
          </button>
        </div>
      )}
      {settings.data && pageEnabled && (
        <div className="row between" style={{ marginBottom: 14, paddingBottom: 12, borderBottom: '1px solid var(--outline-variant)' }}>
          <div className="row" style={{ gap: 8 }}>
            <span>{t('subscription.page_status_label')}</span>
            <Badge color="green" dot>{t('subscription.page_status_on')}</Badge>
            <Info>{t('subscription.this_is_the_page_a')}</Info>
          </div>
          <Switch checked={pageEnabled} disabled={togglingPage} onChange={(v) => setPageEnabled(v)} />
        </div>
      )}

      <div style={{ marginBottom: 14 }}>
        <div className="muted small" style={{ marginBottom: 6 }}>
          {t('subscription.var_chips_hint')}{' '}{!settings.data && <Info>{t('subscription.this_is_the_page_a')}</Info>}
        </div>
        <div className="row" style={{ gap: 6 }}>
          {PAGE_VARS.map((v) => (
            <button key={v} type="button" className="chip mono" onMouseDown={(e) => e.preventDefault()} onClick={() => insertOrCopyVar(v)}>
              {v}
            </button>
          ))}
        </div>
      </div>

      <Field label={t('subscription.title')} help={t('subscription.empty_the_subscription_name')}>
        <input className="input" value={p.heading} onChange={f('heading')} onFocus={bindFocus('heading')} placeholder={t('subscription.as_in_general')} />
      </Field>
      <Field label={t('subscription.description_under_the_title')}>
        <textarea className="input" rows={2} value={p.description} onChange={f('description')} onFocus={bindFocus('description')} placeholder={t('subscription.e_g_hi_subscription_until')} />
      </Field>
      <div className="grid2">
        <Field label={t('subscription.theme')}>
          <Select className="input" value={p.theme} onChange={f('theme')}>
            <option value="dark">{t('subscription.dark')}</option>
            <option value="light">{t('subscription.light')}</option>
            <option value="auto">{t('subscription.as_in_the_system')}</option>
          </Select>
        </Field>
        <Field label={t('subscription.accent_colour')}>
          <div className="row" style={{ flexWrap: 'nowrap' }}>
            <input type="color" value={HEX_COLOR_RE.test(p.accent) ? p.accent : lastValidAccent} onChange={f('accent')} style={{ width: 44, height: 36, border: 0, background: 'none', padding: 0 }} />
            <input className="input mono" value={p.accent} onChange={f('accent')} placeholder="#39c5bb" />
          </div>
          {!accentValid && <div className="small pink-text" style={{ marginTop: 4 }}>{t('subscription.accent_hex_hint')}</div>}
          <div className="row" style={{ gap: 6, marginTop: 6 }}>
            {accents.map((a) => <button key={a} type="button" title={a} onClick={() => set({ ...p, accent: a })}
              style={{ width: 22, height: 22, borderRadius: 6, border: '1px solid var(--border-2)', background: a, cursor: 'pointer' }} />)}
          </div>
        </Field>
      </div>
      <Field label={t('subscription.logo_url')} help={logoInvalid ? <span className="pink-text">{t('subscription.logo_url_invalid')}</span> : t('subscription.logo_url_help')}>
        <input className="input mono" type="url" value={p.logoUrl || ''} onChange={f('logoUrl')} placeholder="https://example.com/logo.png" />
      </Field>
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(210px, 1fr))', gap: '4px 16px', marginBottom: 14 }}>
        <label className="check"><input type="checkbox" checked={p.showQr} onChange={(e) => set({ ...p, showQr: e.target.checked })} />{' '}{t('subscription.qr_code')}</label>
        <label className="check"><input type="checkbox" checked={p.showTraffic} onChange={(e) => set({ ...p, showTraffic: e.target.checked })} />{' '}{t('subscription.status_traffic_and_expiry')}</label>
        <label className="check"><input type="checkbox" checked={p.showChart !== false} onChange={(e) => set({ ...p, showChart: e.target.checked })} />{' '}{t('subscription.show_chart')}</label>
        <label className="check"><input type="checkbox" checked={p.showDevices !== false} onChange={(e) => set({ ...p, showDevices: e.target.checked })} />{' '}{t('subscription.show_devices')}</label>
        <label className="check"><input type="checkbox" checked={p.showInstructions !== false} onChange={(e) => set({ ...p, showInstructions: e.target.checked })} />{' '}{t('subscription.show_instructions')}</label>
        <label className="check"><input type="checkbox" checked={Boolean(p.showLocations)} onChange={(e) => set({ ...p, showLocations: e.target.checked })} />{' '}{t('subscription.show_locations')}</label>
      </div>
      <Field label={t('subscription.how_to_connect_instructions')} help={t('subscription.instructions_help')}>
        <textarea className="input" rows={4} value={p.instructions} onChange={f('instructions')} onFocus={bindFocus('instructions')} />
      </Field>
      <Field label={t('subscription.footer')}>
        <input className="input" value={p.footer} onChange={f('footer')} onFocus={bindFocus('footer')} placeholder={t('subscription.e_g_mikuvpn')} />
      </Field>
      <Field label={t('subscription.invite_template')} help={t('subscription.invite_template_help')}>
        <textarea className="input" rows={3} value={p.inviteTemplate || ''} onChange={f('inviteTemplate')} onFocus={bindFocus('inviteTemplate')} placeholder={t('subscription.invite_template_placeholder')} />
      </Field>
      <button type="button" className="btn ghost sm" onClick={onReset}>{t('subscription.reset_page_appearance')}</button>
    </div>
  )
}

function AppsTab({ p, set, catalog, onReset }: { p: SubPage; set: (p: SubPage) => void; catalog: SubApp[]; onReset: () => void }) {
  const [edit, setEdit] = useState<number | null>(null)
  const [dragArmed, setDragArmed] = useState<number | null>(null)
  const [dragIdx, setDragIdx] = useState<number | null>(null)
  const [overIdx, setOverIdx] = useState<number | null>(null)
  const apps = p.apps
  const update = (i: number, a: SubApp) => set({ ...p, apps: apps.map((x, j) => (j === i ? a : x)) })
  const moveItem = (from: number, to: number) => {
    if (from === to || to < 0 || to >= apps.length) return
    const next = [...apps]
    const [moved] = next.splice(from, 1)
    next.splice(to, 0, moved)
    set({ ...p, apps: next })
  }
  return (
    <div className="card">
      <div className="card-head">
        <div>
          <h3>{t('subscription.app_buttons')}</h3>
          <div className="card-sub">{t('subscription.the_first_enabled_one_is')}{' '}<Info>{t('subscription.on_a_phone_the_apps')}</Info></div>
        </div>
        <div className="row" style={{ gap: 6 }}>
          <button type="button" className="btn ghost sm" onClick={onReset}>{t('subscription.reset_apps_list')}</button>
          <button type="button" className="btn sm" onClick={() => { set({ ...p, apps: [...apps, { id: '', name: t('subscription.new_app'), link: 'app://import/{url}', download: '', platforms: ['android'], enabled: true }] }); setEdit(apps.length) }}>
            <Icon name="plus" />{' '}{t('subscription.custom')}</button>
        </div>
      </div>
      <div className="table-wrap">
        <table className="table">
          <tbody>
            {apps.map((a, i) => {
              const firstFor = a.enabled
                ? a.platforms.filter((plat) => !apps.slice(0, i).some((prev) => prev.enabled && prev.platforms.includes(plat)))
                : []
              const isDragging = dragIdx === i
              const isOver = overIdx === i && dragIdx !== null && dragIdx !== i
              return (
                <tr
                  key={(a.id || 'custom') + '-' + i}
                  draggable={dragArmed === i || isDragging}
                  style={{
                    opacity: isDragging ? 0.45 : undefined,
                    borderTop: isOver ? '2px solid var(--primary)' : undefined,
                  }}
                  onDragStart={(e) => {
                    setDragIdx(i)
                    e.dataTransfer.effectAllowed = 'move'
                    e.dataTransfer.setData('text/plain', String(i))
                  }}
                  onDragOver={(e) => {
                    e.preventDefault()
                    e.dataTransfer.dropEffect = 'move'
                    if (overIdx !== i) setOverIdx(i)
                  }}
                  onDrop={(e) => {
                    e.preventDefault()
                    if (dragIdx !== null) moveItem(dragIdx, i)
                    setDragArmed(null)
                    setDragIdx(null)
                    setOverIdx(null)
                  }}
                  onDragEnd={() => {
                    setDragArmed(null)
                    setDragIdx(null)
                    setOverIdx(null)
                  }}
                >
                  <td style={{ width: 28, paddingRight: 0 }}>
                    <span
                      className="sub-server-grip"
                      title={t('subscription.drag_to_reorder')}
                      onMouseEnter={() => setDragArmed(i)}
                      onMouseLeave={() => { if (dragIdx !== i) setDragArmed(null) }}
                      onPointerDown={() => setDragArmed(i)}
                    >
                      <Icon name="grip" size={16} />
                    </span>
                  </td>
                  <td style={{ width: 50 }}><Switch checked={a.enabled} onChange={(v) => update(i, { ...a, enabled: v })} /></td>
                  <td>
                    <div className="row" style={{ gap: 6 }}>
                      <b>{a.name}</b>
                      {firstFor.length > 0 && (
                        <Badge color="green">{t('subscription.first_for_os', { list: firstFor.map((x) => platformNames[x] || x).join(', ') })}</Badge>
                      )}
                    </div>
                    <div className="small muted mono ellipsis" style={{ maxWidth: 330 }}>{a.link}</div>
                    <div className="small text-2">{a.platforms.map((x) => platformNames[x] || x).join(', ')}{a.note && ` · ${a.note}`}</div>
                  </td>
                  <td className="nowrap" style={{ width: 110 }}>
                    <button type="button" className="btn ghost icon sm" disabled={i === 0} title={t('subscription.up')} onClick={() => moveItem(i, i - 1)}><Icon name="arrow-up" /></button>
                    <button type="button" className="btn ghost icon sm" disabled={i === apps.length - 1} title={t('subscription.down')} onClick={() => moveItem(i, i + 1)}><Icon name="arrow-down" /></button>
                    <button type="button" className="btn ghost icon sm" title={t('common.edit')} onClick={() => setEdit(i)}><Icon name="edit" /></button>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
      {edit !== null && apps[edit] && (
        <AppForm
          a={apps[edit]}
          defaultApp={catalog.find((x) => x.id === apps[edit].id)}
          onClose={() => setEdit(null)}
          onSave={(a) => { update(edit, a); setEdit(null) }}
          onDelete={() => { set({ ...p, apps: apps.filter((_, j) => j !== edit) }); setEdit(null) }}
        />
      )}
    </div>
  )
}

function AppForm({ a, defaultApp, onClose, onSave, onDelete }: { a: SubApp; defaultApp?: SubApp; onClose: () => void; onSave: (a: SubApp) => void; onDelete: () => void }) {
  const [v, setV] = useState<SubApp>(a)
  const known = Boolean(defaultApp)
  const dirty = JSON.stringify(v) !== JSON.stringify(a)
  const perOsCount = downloadPlatforms.filter((os) => Boolean(v.downloads?.[os]?.trim())).length

  const setOsDownload = (os: string, val: string) => {
    const next: Record<string, string> = { ...(v.downloads || {}) }
    if (val.trim()) next[os] = val
    else delete next[os]
    setV({ ...v, downloads: Object.keys(next).length > 0 ? next : undefined })
  }

  return (
    <Modal title={a.name} onClose={onClose} dirty={dirty}
      footer={<>
        {!known && <button type="button" className="btn danger" onClick={onDelete}>{t('common.delete')}</button>}
        {defaultApp && (
          <button
            type="button"
            className="btn ghost"
            onClick={() => setV({
              ...defaultApp,
              platforms: [...defaultApp.platforms],
              downloads: defaultApp.downloads ? { ...defaultApp.downloads } : undefined,
            })}
          >
            {t('subscription.reset_app_default')}
          </button>
        )}
        <div className="grow" />
        <button type="button" className="btn ghost" onClick={onClose}>{t('common.cancel')}</button>
        <button type="button" className="btn primary" onClick={() => onSave(v)}>{t('common.done')}</button>
      </>}>
      <Field label={t('common.name')}><input className="input" value={v.name} onChange={(e) => setV({ ...v, name: e.target.value })} /></Field>
      <Field label={t('subscription.add_link')} help={t('subscription.variables_the_subscription')}>
        <input className="input mono" value={v.link} onChange={(e) => setV({ ...v, link: e.target.value })} />
      </Field>
      <Field label={t('subscription.where_to_download_optional')}><input className="input" value={v.download} onChange={(e) => setV({ ...v, download: e.target.value })} placeholder="https://…" /></Field>
      <details className="form-section" open={perOsCount > 0}>
        <summary>
          {t('subscription.per_os_downloads')}
          {perOsCount > 0 && <span className="muted small">({perOsCount})</span>}
        </summary>
        <div className="form-section-body">
          <div className="muted small" style={{ marginBottom: 10 }}>{t('subscription.per_os_downloads_help')}</div>
          {downloadPlatforms.map((os) => (
            <Field key={os} label={platformNames[os]}>
              <input
                className="input mono"
                value={v.downloads?.[os] || ''}
                onChange={(e) => setOsDownload(os, e.target.value)}
                placeholder={v.download || 'https://…'}
              />
            </Field>
          ))}
        </div>
      </details>
      <Field label={t('subscription.label')}><input className="input" value={v.note || ''} onChange={(e) => setV({ ...v, note: e.target.value })} /></Field>
      <Field label={t('common.platforms')}>
        <div className="row">
          {Object.entries(platformNames).map(([k, n]) => (
            <label key={k} className="check">
              <input type="checkbox" checked={v.platforms.includes(k)} onChange={(e) => setV({ ...v, platforms: e.target.checked ? [...v.platforms, k] : v.platforms.filter((x) => x !== k) })} />
              {n}
            </label>
          ))}
        </div>
      </Field>
    </Modal>
  )
}

function HeadersTab({ hs, set, cfg, onReset }: { hs: SubHeader[]; set: (h: SubHeader[]) => void; cfg: SubConfig; onReset: () => void }) {
  const [edit, setEdit] = useState<number | null>(null)
  const [catalogOpen, setCatalogOpen] = useState(false)
  const update = (i: number, h: SubHeader) => set(hs.map((x, j) => (j === i ? h : x)))
  const presetFor = (h: SubHeader) => cfg.headerCatalog.find((p) => p.name.toLowerCase() === h.name.toLowerCase())
  return (
    <>
      <div className="card">
        <div className="card-head">
          <div>
            <h3>{t('subscription.subscription_response_headers')}</h3>
            <div className="card-sub">{t('subscription.an_empty_value_is_not')}{' '}<Info>{t('subscription.apps_read_the_http_response')}</Info></div>
          </div>
          <div className="row" style={{ gap: 6 }}>
            <button className="btn sm" onClick={() => setCatalogOpen(true)}><Icon name="plus" />{' '}{t('subscription.from_the_catalogue')}</button>
            <button className="btn sm" onClick={() => { set([...hs, { name: 'X-My-Header', value: '', base64: false, clients: '', enabled: true }]); setEdit(hs.length) }}>
              <Icon name="plus" />{' '}{t('subscription.custom_2')}</button>
          </div>
        </div>
        <div className="table-wrap">
          <table className="table">
            <thead><tr><th></th><th>{t('subscription.header')}</th><th>{t('subscription.value')}</th><th>{t('subscription.for')}</th><th></th></tr></thead>
            <tbody>
              {hs.length === 0 && <tr><td colSpan={5} className="muted">{t('subscription.no_headers_apps_will_see')}</td></tr>}
              {hs.map((h, i) => {
                const p = presetFor(h)
                return (
                  <tr key={i}>
                    <td style={{ width: 50 }}><Switch checked={h.enabled} onChange={(v) => update(i, { ...h, enabled: v })} /></td>
                    <td className="nowrap">
                      <b className="mono">{h.name}</b>
                      {p && <div className="small muted" style={{ maxWidth: 260, whiteSpace: 'normal' }}>{p.description}</div>}
                    </td>
                    <td>
                      <span className="mono small">{h.value || <span className="muted">{t('subscription.empty')}</span>}</span>
                      {h.base64 && <> <Badge>base64</Badge></>}
                      {!h.base64 && /[^\x20-\x7e]/.test(h.value) && <div className="small pink-text">{t('subscription.not_latin_turn_on_base64')}</div>}
                    </td>
                    <td className="small text-2">{h.clients ? <span className="mono">{h.clients}</span> : t('subscription.everyone')}{p && <div className="muted">{p.apps}</div>}</td>
                    <td className="nowrap" style={{ width: 80 }}>
                      <button className="btn ghost icon sm" title={t('common.edit')} onClick={() => setEdit(i)}><Icon name="edit" /></button>
                      <button className="btn ghost icon sm" title={t('common.remove')} onClick={() => set(hs.filter((_, j) => j !== i))}><Icon name="trash" /></button>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      </div>

      <div className="card card-pad">
        <div className="label" style={{ marginBottom: 8 }}>{t('subscription.variables_in_values')}</div>
        <div className="kv kv-sm small">
          {cfg.variables.map((v) => <Fragment key={v.name}><div className="mono miku-text">{'{' + v.name + '}'}</div><div className="text-2">{v.description} <span className="muted">· {v.example}</span></div></Fragment>)}
        </div>
        <div className="row" style={{ marginTop: 14 }}>
          <button className="btn ghost sm" onClick={onReset}>{t('subscription.reset_the_headers_to_the_2')}</button>
        </div>
      </div>

      {edit !== null && hs[edit] && (
        <HeaderForm h={hs[edit]} onClose={() => setEdit(null)} onSave={(h) => { update(edit, h); setEdit(null) }} />
      )}
      {catalogOpen && (
        <Modal title={t('subscription.header_catalogue')} wide onClose={() => setCatalogOpen(false)}>
          <p className="muted small" style={{ marginTop: 0 }}>{t('subscription.some_work_only_with_a')}{' '}<Info>{t('subscription.known_headers_of_popular_apps')}</Info></p>
          <div className="table-wrap">
            <table className="table">
              <tbody>
                {cfg.headerCatalog.map((p) => {
                  const added = hs.some((h) => h.name.toLowerCase() === p.name.toLowerCase() && h.clients === p.clients)
                  return (
                    <tr key={p.name + p.clients}>
                      <td>
                        <b className="mono">{p.name}</b> <span className="small muted">· {p.apps}</span>
                        <div className="small text-2">{p.description}</div>
                        <div className="small mono muted">{p.value || t('subscription.the_value_is_yours_to')}</div>
                      </td>
                      <td style={{ width: 120 }}>
                        <button className="btn sm" disabled={added} onClick={() => {
                          set([...hs, { name: p.name, value: p.value, base64: p.base64, clients: p.clients, enabled: true }])
                          if (!p.value || p.value.includes('…')) setEdit(hs.length)
                          setCatalogOpen(false)
                        }}>{added ? t('subscription.already_there') : t('common.add')}</button>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        </Modal>
      )}
    </>
  )
}

function HeaderForm({ h, onClose, onSave }: { h: SubHeader; onClose: () => void; onSave: (h: SubHeader) => void }) {
  const [v, setV] = useState(h)
  const presets: [string, string][] = [['', t('subscription.all_apps')], ['(?i)\\bhapp\\b', 'Happ'], ['(?i)\\b(happ|incy)\\b', t('subscription.happ_and_incy')], ['(?i)v2raytun', 'v2RayTun'],
    ['(?i)keqdroid', 'KeqDroid'], ['(?i)hiddify', 'Hiddify'], ['(?i)clash|mihomo|stash|flclash|koala', t('subscription.clash_clients')]]
  return (
    <Modal title={h.name} onClose={onClose}
      footer={<><button className="btn ghost" onClick={onClose}>{t('common.cancel')}</button><button className="btn primary" onClick={() => onSave(v)}>{t('common.done')}</button></>}>
      <Field label={t('subscription.header_name')}><input className="input mono" value={v.name} onChange={(e) => setV({ ...v, name: e.target.value })} /></Field>
      <Field label={t('subscription.value')} help={t('subscription.variables_are_allowed_empty')}>
        <textarea className="input mono" rows={3} value={v.value} onChange={(e) => setV({ ...v, value: e.target.value })} />
      </Field>
      <label className="check" style={{ marginBottom: 14 }}>
        <input type="checkbox" checked={v.base64} onChange={(e) => setV({ ...v, base64: e.target.checked })} />{t('subscription.send_as_base64')}{' '}<Info>{t('subscription.needed_for_russian_text_and')}</Info>
      </label>
      <Field label={t('subscription.which_apps')} help={t('subscription.empty_all')} info={t('subscription.a_regular_expression_on_the')}>
        <Select className="input" value={presets.some(([p]) => p === v.clients) ? v.clients : '__custom'} onChange={(e) => e.target.value !== '__custom' && setV({ ...v, clients: e.target.value })}>
          {presets.map(([p, n]) => <option key={p} value={p}>{n}</option>)}
          <option value="__custom">{t('subscription.your_own_expression')}</option>
        </Select>
        <input className="input mono" style={{ marginTop: 8 }} value={v.clients} onChange={(e) => setV({ ...v, clients: e.target.value })} placeholder="(?i)happ" />
      </Field>
    </Modal>
  )
}

const BROWSER_PRESET_LABEL = 'Browser (Safari iOS / Chrome)'
const BROWSER_PRESET_UA = 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/131.0.0.0 Mobile/15E148 Safari/604.1'

function TestTab({ headers, basics, users, rules, servers, dirty, routing, page }: { routing: ClientRouting; page: SubPage; headers: SubHeader[]; basics: SubBasics; users: User[]; rules: SubRule[]; servers: SubServerItem[]; dirty: boolean }) {
  const uas = [
    'keqdroid/0.39.3',
    'keqwrt/0.2.2 (Xray)',
    'Happ/4.8.0',
    'INCY/3.6.5',
    'v2RayTun/5.25.82',
    'karing/1.2.26.2934',
    'Hiddify/4.1.1 (android)',
    'clash-verge/v2.2.3',
    'FlClashX/0.5.8 core/1.19.34',
    'SFA/1.14.0',
    'Streisand/1.6.76',
    'v2rayNG/2.2.6',
    'v2rayN/7.19.3',
    BROWSER_PRESET_LABEL,
  ]
  const [ua, setUa] = useState(uas[0])
  const [userId, setUserId] = useState(0)
  const [hwid, setHwid] = useState('')
  const [requestIP, setRequestIP] = useState('')
  const [explicitFormat, setExplicitFormat] = useState('')
  const serverEdits = toServerEdits(servers)
  const effectiveUa = ua === BROWSER_PRESET_LABEL ? BROWSER_PRESET_UA : ua
  const { data: result, error, loading } = useLoad(() => post<{ user: string; format: string; client: string; ownTemplate: boolean; body?: string; decodedUris?: string; selection: { allowed: boolean; reason: string; hwid: { off: boolean; noHwid: boolean; count: number; limit: number }; servers: { name: string; node: string; protocol: string; network: string; excluded?: string }[] }; routingProfile: unknown; routingProfileFormat?: string; appLinks: { name: string; value: string }[]; headers: { name: string; value: string }[] }>('subscription/test', { userId, userAgent: effectiveUa, hwid, ip: requestIP, format: explicitFormat, headers, basics, rules, routing, page, servers: serverEdits }),
    [effectiveUa, userId, hwid, requestIP, explicitFormat, JSON.stringify(headers), JSON.stringify(basics), JSON.stringify(rules), JSON.stringify(routing), JSON.stringify(page), JSON.stringify(serverEdits)])
  const data = loading || error ? null : result
  const bodyLang: 'yaml' | 'json' = data?.format === 'mihomo' ? 'yaml' : 'json'
  const renderedBody = data?.decodedUris || data?.body || ''
  const routingProfileApp: Record<string, string> = { happ: 'Happ', incy: 'INCY', keqdroid: 'KeqDroid', v2raytun: 'v2RayTun' }
  const routingHeading = data?.routingProfileFormat && routingProfileApp[data.routingProfileFormat]
    ? t('subscription.routing_profile_title', { app: routingProfileApp[data.routingProfileFormat] })
    : t('subscription.happ_routing_profile')
  return (
    <>
      <div className="card card-pad">
        <div className="muted small" style={{ marginBottom: 12 }}>
          {dirty ? <span className="amber-text">{t('subscription.with_unsaved_changes')}</span> : t('subscription.as_saved')} <Info>{t('subscription.what_the_app_will_get')}</Info>
        </div>
        <div className="grid3">
          <Field label={t('subscription.app_user_agent')}>
            <ComboInput
              className="input mono"
              options={uas}
              value={ua}
              onChange={(e) => setUa(e.target.value === BROWSER_PRESET_LABEL ? BROWSER_PRESET_UA : e.target.value)}
            />
          </Field>
          <Field label={t('common.user')}>
            <Select className="input" value={userId} onChange={(e) => setUserId(Number(e.target.value))}>
              <option value={0}>{t('subscription.first_user')}</option>
              {users.map((u) => <option key={u.id} value={u.id}>{u.username}</option>)}
            </Select>
          </Field>
          <Field label={t('subscription.explicit_format')}>
            <Select className="input" value={explicitFormat} onChange={(e) => setExplicitFormat(e.target.value)}>
              <option value="">{t('subscription.auto_format')}</option>
              {Object.entries(formatNames).map(([key, label]) => <option key={key} value={label ? key : key}>{label}</option>)}
            </Select>
          </Field>
        </div>
        <div className="grid2">
          <Field label="HWID" help={t('subscription.hwid_preview_help')}><input className="input mono" value={hwid} onChange={(e) => setHwid(e.target.value)} /></Field>
          <Field label={t('subscription.request_ip')} help={t('subscription.request_ip_help')}><input className="input mono" value={requestIP} onChange={(e) => setRequestIP(e.target.value)} /></Field>
        </div>
        <p className="small muted" style={{ margin: 0 }}>{t('subscription.inspection_cached')}</p>
      </div>

      <div className={renderedBody ? 'sim-grid' : 'cards'}>
        <div className="cards">
          <div className="card">
            <div className="card-head">
              <div><h3>{t('subscription.response')}</h3>{data && <div className="card-sub">{data.client ? t('subscription.client', { client: data.client }) : t('subscription.client_not_recognised')}{data.ownTemplate ? t('subscription.own_template') : ''}</div>}</div>
              {data && <Badge color="green">{formatNames[data.format] || data.format}</Badge>}
            </div>
            {!data ? <div className="card-pad"><Loading error={error} /></div> : (
              <pre className="code" style={{ border: 0, borderRadius: 0, maxHeight: 'none' }}>
                {data.headers.length === 0 ? t('subscription.no_headers') : data.headers.map((h) => `${h.name}: ${h.value}`).join('\n')}
                {'\nCache-Control: no-store'}
              </pre>
            )}
          </div>
          {data && data.format !== 'html' && <div className="card card-pad">
            <h3 style={{ marginTop: 0 }}>{t('subscription.delivery_diagnostics')}</h3>
            <p role="status">{data.selection.allowed ? t('subscription.delivery_allowed') : data.selection.reason}</p>
            <p className="small">{data.selection.hwid.off ? t('subscription.hwid_check_off') : hwid ? t('subscription.hwid_provided') : t('subscription.hwid_missing')}
              {' · '}{t('subscription.server_counts', { available: data.selection.servers.filter((s) => !s.excluded).length, total: data.selection.servers.length })}</p>
            <div className="table-wrap"><table className="table"><tbody>
              {data.selection.servers.map((s, i) => <tr key={i}>
                <td>{s.name}<div className="small muted">{s.node} · {s.protocol} · {s.network}</div></td>
                <td>{s.excluded ? ({ hidden: t('subscription.excluded_hidden'), balancer: t('subscription.excluded_balancer'), xhttp: t('subscription.excluded_xhttp'), raw: t('subscription.excluded_raw'), format: t('subscription.excluded_format') }[s.excluded as 'hidden' | 'balancer' | 'xhttp' | 'raw' | 'format'] || s.excluded) : t('subscription.server_included')}</td>
              </tr>)}
            </tbody></table></div>
          </div>}
        </div>
        {renderedBody && (
          <div className="card">
            <div className="card-head">
              <h3>Body ({data?.format})</h3>
              <Badge>{renderedBody.length} chars</Badge>
            </div>
            <div className="card-pad" style={{ paddingTop: 0 }}>
              {data?.format === 'mihomo' || data?.format === 'singbox' || data?.format === 'karing' || data?.format === 'happ' || data?.format === 'xray' ? (
                <CodeEditor lang={bodyLang} value={renderedBody} readOnly height={460} />
              ) : (
                <pre className="code" style={{ maxHeight: 460 }}>{renderedBody}</pre>
              )}
            </div>
          </div>
        )}
      </div>
      {/happ/i.test(ua) && <div className="card card-pad small">{t('subscription.happ_routing_limits')}</div>}
      {/karing/i.test(ua) && <div className="card card-pad small">{t('subscription.karing_routing_setup')}</div>}
      {data && data.appLinks.length > 0 && <div className="card card-pad">
        <h3>{t('subscription.import_links')}</h3>
        <pre className="code">{data.appLinks.map((a) => `${a.name}: ${a.value}`).join('\n')}</pre>
      </div>}
      {data?.routingProfile != null && <div className="card card-pad">
        <h3>{routingHeading}</h3>
        <pre className="code">{JSON.stringify(data.routingProfile, null, 2)}</pre>
      </div>}
      <div className="card">
        <div className="card-head"><h3>{t('subscription.how_the_format_is_chosen')}</h3></div>
        <div className="card-pad small text-2">
          <ol className="list-plain">
            <li><Trans k="subscription.the_format_at_the_end" /></li>
            <li>{t('subscription.otherwise_by_user_agent_first')}</li>
          </ol>
          <div className="kv kv-rules mono" style={{ marginTop: 8 }}>
            {rules.filter((r) => r.enabled).map((r, i) => <Fragment key={i}><div>{r.note || r.pattern}</div><div className="miku-text">{formatNames[r.format] || r.format}{r.template ? ' ✦' : ''}</div></Fragment>)}
          </div>
          <div style={{ marginTop: 8 }}>{t('subscription.a_browser_gets_the_page')}</div>
        </div>
      </div>
    </>
  )
}

// Что можно отдавать клиенту: ссылки — галочка «просто ссылками» для любого приложения.
const clientFormats: [string, string, string][] = [
  ['base64', t('subscription.links'), t('subscription.vless_hysteria2_understood')],
  ['happ', 'Happ JSON', t('subscription.happ_json_format')],
  ['xray', 'Xray JSON', t('subscription.a_full_config_with_routes')],
  ['mihomo', 'Mihomo', 'Clash Meta YAML (FlClashX, Clash Verge, Koala)'],
  ['singbox', 'sing-box', t('subscription.json_for_sing_box_and')],
  ['karing', 'Karing', t('subscription.karing_import_profile')],
  ['html', t('subscription.page'), t('subscription.a_page_with_qr_and')],
]
const templateFormats = ['mihomo', 'singbox', 'happ', 'xray']

const happStarterTemplate = JSON.stringify({
  meta: {
    serverDescription: '',
  },
  log: {
    loglevel: 'warning',
  },
  inbounds: [
    {
      tag: 'socks',
      listen: '127.0.0.1',
      port: 10808,
      protocol: 'socks',
      settings: { udp: true, auth: 'noauth' },
      sniffing: { enabled: true, routeOnly: true, destOverride: ['http', 'tls', 'quic'] },
    },
    {
      tag: 'http',
      listen: '127.0.0.1',
      port: 10809,
      protocol: 'http',
      sniffing: { enabled: true, routeOnly: true, destOverride: ['http', 'tls'] },
    },
  ],
  outbounds: [
    { tag: 'proxy' },
    { tag: 'direct', protocol: 'freedom' },
    { tag: 'block', protocol: 'blackhole', settings: { response: { type: 'http' } } },
    { tag: 'dns-out', protocol: 'dns' },
  ],
}, null, 2)

// ClientsTab — приложения по User-Agent: что каждому отдавать и, при желании, свой шаблон конфига.
function ClientsTab({ rules, set, routing, setRouting, onReset }: {
  rules: SubRule[]; set: (r: SubRule[]) => void; routing: ClientRouting; setRouting: (r: ClientRouting) => void; onReset: () => void
}) {
  const [cur, setCur] = useState(0)
  const [info, setInfo] = useState<TemplateInfo | null>(null)
  const act = useAction()
  const i = Math.min(cur, rules.length - 1)
  const r = rules[i]
  const update = (x: SubRule) => set(rules.map((y, j) => (j === i ? x : y)))
  const move = (d: number) => {
    const j = i + d
    if (j < 0 || j >= rules.length) return
    const next = [...rules]
    ;[next[i], next[j]] = [next[j], next[i]]
    set(next)
    setCur(j)
  }
  const bad = (p: string) => {
    try {
      new RegExp(p.replace(/^\(\?i\)/, ''))
      return false
    } catch {
      return true
    }
  }
  const read = async () => {
    if (!r?.template?.trim()) return
    const x = await act(() => post<TemplateInfo>('subscription/template', { format: r.format, text: r.template }))
    if (x) setInfo(x)
  }
  // Перенос маршрутов шаблона в вкладку «Маршруты»: списки дополняются, DNS — если найден.
  const takeRouting = (t: ClientRouting) => {
    const merge = (a: string[], b: string[]) => [...a, ...b.filter((x) => !a.includes(x))]
    setRouting({
      ...routing,
      ruDirect: routing.ruDirect || t.ruDirect,
      ruDirectIp: Boolean(routing.ruDirectIp || t.ruDirectIp),
      blockAds: routing.blockAds || t.blockAds,
      dnsDirect: t.dnsDirect.length ? t.dnsDirect : routing.dnsDirect, dnsProxy: t.dnsProxy.length ? t.dnsProxy : routing.dnsProxy,
      direct: merge(routing.direct, t.direct), proxy: merge(routing.proxy, t.proxy), block: merge(routing.block, t.block),
    })
  }
  const tplFormatLabel = r?.format === 'mihomo' ? 'Mihomo YAML' : r?.format === 'singbox' ? 'sing-box JSON' : r?.format === 'happ' ? 'Happ JSON' : 'Xray JSON'
  return (
    <>
      <div className="card card-pad">
        <div className="row between" style={{ marginBottom: 10 }}>
          <div className="small text-2">{t('subscription.an_app_is_recognised_by')}</div>
          <button className="btn sm" onClick={() => { set([...rules, { pattern: '(?i)', format: 'base64', enabled: true, note: t('subscription.new_app') }]); setCur(rules.length); setInfo(null) }}>
            <Icon name="plus" />{' '}{t('common.client')}</button>
        </div>
        <div className="chips-scroll">
          {rules.map((x, j) => (
            <button key={j} className={'chip-btn' + (j === i ? ' on' : '') + (x.enabled ? '' : ' off')} onClick={() => { setCur(j); setInfo(null) }}>
              {x.note || x.pattern}{x.template ? ' ✦' : ''}
            </button>
          ))}
          {rules.length === 0 && <span className="muted small">{t('subscription.no_clients_apps_get_links')}</span>}
        </div>
      </div>

      {r && (
        <div className="card">
          <div className="card-head">
            <div className="row" style={{ gap: 10 }}>
              <Switch checked={r.enabled} onChange={(v) => update({ ...r, enabled: v })} />
              <h3>{r.note || r.pattern}</h3>
            </div>
            <div className="row" style={{ gap: 2 }}>
              <button className="btn ghost icon sm" title={t('subscription.up_checked_earlier')} disabled={i === 0} onClick={() => move(-1)}><Icon name="arrow-up" /></button>
              <button className="btn ghost icon sm" title={t('subscription.down')} disabled={i === rules.length - 1} onClick={() => move(1)}><Icon name="arrow-down" /></button>
              <button className="btn ghost icon sm" title={t('common.remove')} onClick={() => { set(rules.filter((_, j) => j !== i)); setCur(Math.max(0, i - 1)) }}><Icon name="trash" /></button>
            </div>
          </div>
          <div className="card-pad">
            <div className="grid2">
              <Field label={t('common.name')}><input className="input" value={r.note || ''} onChange={(e) => update({ ...r, note: e.target.value })} placeholder="FlClashX" /></Field>
              <Field label="User-Agent" help={bad(r.pattern) ? <span className="pink-text">{t('subscription.expression_with_an_error')}</span> : t('subscription.a_regular_expression_i_case')}>
                <input className="input mono" value={r.pattern} onChange={(e) => update({ ...r, pattern: e.target.value })} />
              </Field>
            </div>
            <div className="label" style={{ marginBottom: 8 }}>{t('subscription.what_to_serve')}</div>
            <div className="format-pick">
              {clientFormats.map(([f, label, hint]) => (
                <label key={f} className={'format-opt' + (r.format === f ? ' on' : '')}>
                  <input type="radio" name={'fmt' + i} checked={r.format === f} onChange={() => { update({ ...r, format: f }); setInfo(null) }} />
                  <b>{label}</b><span className="small muted">{hint}</span>
                </label>
              ))}
            </div>
            {templateFormats.includes(r.format) && (
              <div style={{ marginTop: 16 }}>
                <Field
                  label={r.format === 'happ' ? t('subscription.happ_json_template_label') : t('subscription.own_template_2')}
                  help={r.format === 'happ' ? t('subscription.happ_template_help') : t('subscription.empty_the_panel_builds_the')}
                  info={r.format === 'happ' ? t('subscription.happ_template_info') : <><Trans k="subscription.paste_a_ready_config_for" v={{ v: tplFormatLabel }} />{' '}{r.format === 'mihomo' ? t('subscription.into_proxies_and_into_all') :
                    r.format === 'singbox' ? t('subscription.into_outbounds_where_selector') : t('subscription.in_place_of_the_outbound')}.</>}
                >
                  <CodeEditor
                    lang={r.format === 'mihomo' ? 'yaml' : 'json'}
                    value={r.template || ''}
                    onChange={(v) => { update({ ...r, template: v }); setInfo(null) }}
                    height={320}
                  />
                </Field>
                <div className="row" style={{ gap: 8 }}>
                  {r.format === 'happ' && !r.template?.trim() && (
                    <button type="button" className="btn sm" onClick={() => { update({ ...r, template: happStarterTemplate }); setInfo(null) }}>
                      {t('subscription.fill_happ_template')}
                    </button>
                  )}
                  {r.template?.trim() && (
                    <>
                      <button type="button" className="btn sm" onClick={read}>{t('subscription.parse_the_template')}</button>
                      <button type="button" className="btn sm ghost" onClick={() => { update({ ...r, template: '' }); setInfo(null) }}>{t('subscription.remove_the_template')}</button>
                    </>
                  )}
                </div>
                {info && (
                  <div className="template-info">
                    <ul>{info.summary.map((x, k) => <li key={k}>{x}</li>)}</ul>
                    {info.routing && (
                      <>
                        <div className="small"><Trans k="subscription.in_the_routes_fields_that" v={{ length: info.routing.direct.length, length2: info.routing.proxy.length, length3: info.routing.block.length }} />{info.routing.ruDirect ? t('subscription.russia_direct') : ''}{info.routing.blockAds ? t('subscription.ad_blocking') : ''}
                          {info.routing.dnsProxy.length ? `, DNS: ${info.routing.dnsProxy.join(', ')}` : ''}.</div>
                        <div className="row" style={{ marginTop: 8, gap: 0 }}>
                          <button className="btn sm primary" onClick={() => takeRouting(info.routing!)}>{t('subscription.move_to_the_routes_tab')}</button>
                          <Info>{t('subscription.other_apps_get_the_routes')}</Info>
                        </div>
                      </>
                    )}
                    {info.skipped.length > 0 && (
                      <details className="small" style={{ marginTop: 8 }}>
                        <summary><Trans k="subscription.rules_without_a_field_on" v={{ length: info.skipped.length }} /></summary>
                        <div className="mono small">{info.skipped.slice(0, 50).map((x, k) => <div key={k}>{x}</div>)}</div>
                      </details>
                    )}
                  </div>
                )}
              </div>
            )}
          </div>
        </div>
      )}

      <div className="card card-pad small text-2 row">
        <button className="btn ghost sm" onClick={onReset}>{t('subscription.reset_the_clients_to_the')}</button>
        <span>{t('subscription.how_the_format_is_chosen')}{' '}<Info>
          <p><Trans k="subscription.the_format_at_the_end_2" /></p>
          <p>{t('subscription.to_see_what_a_specific')}</p>
        </Info></span>
      </div>
    </>
  )
}
