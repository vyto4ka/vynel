import { FormEvent, useEffect, useMemo, useRef, useState } from 'react'
import { del, get, Group, Inbound, JoinInfo, Node, NodeWizard, patch, post, SelfHost, XrayTemplateInfo } from '../api'
import { invalidateCache, prefetch } from '../cache'
import { CodeEditor, parseObject, pretty } from '../code'
import { NodeConfigApplyModal } from '../components/NodeConfigApplyModal'
import { NodeNeedsSummary } from '../components/PortRulesEditor'
import { ago, bps, bytes, fmtVersion, nodeStateInfo, uptime } from '../format'
import { t, Trans } from '../i18n'
import { scrubDemoText, useAdvanced, useDemo, useEngineer } from '../mode'
import { confirmPageLeave } from '../unsaved'
import { Badge, Bar, CopyField, copyText, Empty, Field, Icon, Loading, Menu, MenuItem, Modal, Select, Switch, useAction, useConfirm, useLoad, useToast } from '../ui'
import { LogTarget, UpdateChip, UpdateLog, useCheckUpdates, useRunUpdate, useUpdates } from '../updates'
import { ProviderIcon } from './Billing'
import { CertsList, NodeDetailTab, NodeInspector, summarizeCerts } from './NodeInspector'

type NodesViewMode = 'cards' | 'table'
type NodesFilter = 'all' | 'issues' | 'outdated_tpl' | 'updates'

const NODES_VIEW_KEY = 'vynel.nodes.view'
const VALID_NODE_TABS = new Set<NodeDetailTab>([
  'system',
  'access',
  'interfaces',
  'warp',
  'settings',
  'certs',
  'xray',
  'inbounds',
  'base',
  'compiled',
])

function loadNodesView(): NodesViewMode {
  try {
    return localStorage.getItem(NODES_VIEW_KEY) === 'table' ? 'table' : 'cards'
  } catch {
    return 'cards'
  }
}

function tabFromHash(nodeId: number | null): NodeDetailTab | null {
  if (nodeId == null || typeof location === 'undefined') return null
  const raw = location.hash.replace(/^#\/?/, '').split('?')[0]
  const parts = raw.split('/')
  if (parts[0] === 'nodes' && parts[1] === String(nodeId) && parts[2] && VALID_NODE_TABS.has(parts[2] as NodeDetailTab)) {
    return parts[2] as NodeDetailTab
  }
  return null
}

function hasNodeIssue(n: Node): boolean {
  return (n.problems?.length || 0) > 0 || !n.enabled || (n.state !== 'in sync' && n.state !== 'syncing')
}

export function Nodes({ route, onRouteChange }: { route?: string; onRouteChange?: (route?: string) => void }) {
  const { demo } = useDemo()
  const eng = typeof useEngineer === 'function' ? useEngineer() : true
  const toast = useToast()
  const nodes = useLoad(() => get<Node[]>('nodes'), [], 10000, 'nodes')
  const selfHost = useLoad(() => get<SelfHost>('self-host'), [], 30000, 'self-host')
  const templates = useLoad(() => get<XrayTemplateInfo[]>('xray/templates'), [], 0, 'xray/templates')
  const [adding, setAdding] = useState(route === 'new')
  const inspectId = route && /^\d+$/.test(route) ? Number(route) : null
  const [inspectTab, setInspectTab] = useState<NodeDetailTab>(() => tabFromHash(inspectId) || 'system')
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState<NodesFilter>('all')
  const [viewMode, setViewModeState] = useState<NodesViewMode>(loadNodesView)
  const [selectedIds, setSelectedIds] = useState<number[]>([])
  const [bulkBusy, setBulkBusy] = useState<'resync' | 'xray' | null>(null)
  const [join, setJoin] = useState<JoinInfo | null>(null)
  const [checkOf, setCheckOf] = useState<Node | null>(null)
  const [applyTarget, setApplyTarget] = useState<{ node: Node; mode: 'template' | 'paste' } | null>(null)
  const [wizardOf, setWizardOf] = useState<Node | null>(null)
  const [hostOf, setHostOf] = useState<Inbound | null>(null)
  const act = useAction()
  const confirm = useConfirm()
  const reload = () => {
    invalidateCache(['nodes', 'xray/templates', 'groups', 'subscription', 'balancers', 'cascades'])
    nodes.reload()
    selfHost.reload()
    templates.reload()
  }
  const updates = useUpdates(15000)
  const checkUpd = useCheckUpdates()
  const [updLog, setUpdLog] = useState<LogTarget[] | null>(null)
  const upd = useRunUpdate(updates.data, () => { updates.reload(); reload() }, (targets) => setUpdLog(targets))
  const updOf = (n: Node) => n.local ? updates.data?.panel : updates.data?.nodes.find((x) => x.id === n.id)

  const setViewMode = (next: NodesViewMode) => {
    setViewModeState(next)
    try { localStorage.setItem(NODES_VIEW_KEY, next) } catch { /* ignore */ }
  }

  const replaceNode = (id: number | null, tab: NodeDetailTab = 'system') => {
    setInspectTab(tab)
    onRouteChange?.(id != null ? String(id) : undefined)
    if (typeof history !== 'undefined') {
      const nextHash = id != null ? (tab === 'system' ? `#/nodes/${id}` : `#/nodes/${id}/${tab}`) : '#/nodes'
      history.replaceState(history.state, '', nextHash)
    }
  }
  const openNode = (id: number | null, tab: NodeDetailTab = 'system') => {
    if (confirmPageLeave()) replaceNode(id, tab)
  }

  const handleInspectorTabChange = (nextTab: NodeDetailTab) => {
    setInspectTab(nextTab)
    if (inspectId == null || typeof history === 'undefined') return
    const nextHash = `#/nodes/${inspectId}/${nextTab}`
    if (typeof location === 'undefined' || location.hash !== nextHash) {
      history.replaceState(history.state, '', nextHash)
    }
  }

  useEffect(() => {
    if (inspectId == null) return
    const parsed = tabFromHash(inspectId)
    if (parsed) setInspectTab(parsed)
    if (typeof window === 'undefined') return
    const onHash = () => {
      const tHash = tabFromHash(inspectId)
      if (tHash) setInspectTab(tHash)
    }
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [inspectId])

  useEffect(() => {
    if (route === 'new') setAdding(true)
  }, [route])

  useEffect(() => {
    if (route !== 'edit-local' || !nodes.data) return
    const local = nodes.data.find((x) => x.local)
    if (local) openNode(local.id, 'settings')
    else openNode(null)
  }, [route, nodes.data])

  // Drop stale selected IDs when nodes list updates
  useEffect(() => {
    if (!nodes.data) return
    const valid = new Set(nodes.data.map((n) => n.id))
    setSelectedIds((prev) => {
      const next = prev.filter((id) => valid.has(id))
      return next.length === prev.length ? prev : next
    })
  }, [nodes.data])

  const filterCounts = useMemo(() => {
    const list = nodes.data || []
    let issues = 0
    let outdatedTpl = 0
    let hasUpdates = 0
    for (const n of list) {
      if (hasNodeIssue(n)) issues++
      if (n.templateOutdated) outdatedTpl++
      if (updOf(n)?.available) hasUpdates++
    }
    return { all: list.length, issues, outdated_tpl: outdatedTpl, updates: hasUpdates }
  }, [nodes.data, updates.data]) // eslint-disable-line react-hooks/exhaustive-deps

  const visibleNodes = useMemo(() => {
    const list = nodes.data || []
    const q = search.trim().toLowerCase()
    return list.filter((n) => {
      if (filter === 'issues' && !hasNodeIssue(n)) return false
      if (filter === 'outdated_tpl' && !n.templateOutdated) return false
      if (filter === 'updates' && !updOf(n)?.available) return false
      if (!q) return true
      if (n.name?.toLowerCase().includes(q) || n.code?.toLowerCase().includes(q)) return true
      if (!demo) {
        if (n.domain?.toLowerCase().includes(q)) return true
        if (n.primaryIp?.toLowerCase().includes(q)) return true
        if (n.addresses?.some((a) => a.ip.toLowerCase().includes(q))) return true
      }
      return false
    })
  }, [nodes.data, updates.data, filter, search, demo]) // eslint-disable-line react-hooks/exhaustive-deps

  const toggleSelect = (id: number) => {
    setSelectedIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
  }

  const allVisibleSelected = visibleNodes.length > 0 && visibleNodes.every((n) => selectedIds.includes(n.id))
  const toggleSelectAllVisible = () => {
    if (allVisibleSelected) {
      const visibleSet = new Set(visibleNodes.map((n) => n.id))
      setSelectedIds((prev) => prev.filter((id) => !visibleSet.has(id)))
    } else {
      setSelectedIds((prev) => Array.from(new Set([...prev, ...visibleNodes.map((n) => n.id)])))
    }
  }

  const runBulkAction = async (action: 'resync' | 'xray') => {
    if (selectedIds.length === 0 || bulkBusy) return
    const text = action === 'resync'
      ? t('nodes.bulk_resync_confirm', { n: selectedIds.length })
      : t('nodes.bulk_restart_xray_confirm', { n: selectedIds.length })
    const okLabel = action === 'resync' ? t('nodes.bulk_resync') : t('nodes.bulk_restart_xray')
    if (!(await confirm(text, okLabel, action === 'xray'))) return
    setBulkBusy(action)
    let okCount = 0
    let failCount = 0
    for (const id of selectedIds) {
      try {
        await post(`nodes/${id}/action`, { action })
        okCount++
      } catch {
        failCount++
      }
    }
    setBulkBusy(null)
    toast(
      failCount > 0
        ? t('nodes.bulk_done_summary', { ok: okCount, failed: failCount })
        : t('nodes.bulk_done_ok', { ok: okCount }),
      failCount > 0,
    )
    setSelectedIds([])
    reload()
  }

  const nodeAction = async (n: Node, action: string, done: string, warn?: React.ReactNode, ok?: string) => {
    if (warn && !(await confirm(warn, ok || t('common.yes')))) return
    await act(() => post(`nodes/${n.id}/action`, { action }), done)
    reload()
  }

  const nodeMenuItems = (n: Node): MenuItem[] => {
    const online = n.state === 'in sync' || n.state === 'syncing'
    return [
      { label: t('nodes.apply_template_btn'), icon: 'profiles', onClick: () => setApplyTarget({ node: n, mode: 'template' }) },
      ...(eng ? [{ label: t('nodes.paste_config_btn'), icon: 'code', onClick: () => setApplyTarget({ node: n, mode: 'paste' }) }] : []),
      { label: t('nodes.check_connection_config_dns'), icon: 'search', onClick: () => setCheckOf(n) },
      { label: n.enabled ? t('nodes.node_turned_off') : t('nodes.node_turned_on'), icon: 'power', onClick: async () => {
        if (n.enabled && !(await confirm(`${n.name}: ${t('nodes.node_turned_off')}?`, t('common.yes')))) return
        act(() => patch(`nodes/${n.id}`, { enabled: !n.enabled }), !n.enabled ? t('nodes.node_turned_on') : t('nodes.node_turned_off')).then(reload)
      } },
      'divider',
      { label: t('nodes.resend_the_config'), icon: 'nodes', disabled: !online, onClick: () => nodeAction(n, 'resync', t('nodes.config_sent')) },
      { label: t('nodes.restart_xray'), icon: 'refresh', disabled: !online, onClick: () => nodeAction(n, 'xray', t('nodes.xray_restarted')) },
      ...(!n.manual ? [{ label: t('nodes.restart_the_web_server'), icon: 'refresh', disabled: !online, onClick: () => nodeAction(n, 'caddy', t('nodes.web_server_restarted')) }] : []),
      { label: updOf(n)?.available ? t('nodes.update_to', { latest: updates.data?.latest }) : t('nodes.update_vynel_xray_and_nginx'), icon: 'refresh', disabled: !online || !!updOf(n)?.updating,
        onClick: async () => {
          if (await confirm(n.local ? t('nodes.update_the_panel_and_the') : <><Trans k="nodes.update_the_node_it_will" v={{ name: n.name }} /></>, t('nodes.update'), false))
            upd.run(n.local ? 'panel' : 'node', n.id)
        } },
      { label: t('nodes.update_log'), icon: 'audit', onClick: () => setUpdLog([{ id: n.local ? 0 : n.id, name: n.local ? (updates.data?.panel.name || t('common.panel')) : n.name, initial: updOf(n) }]) },
      { label: n.local ? t('nodes.restart_the_service_and_the') : t('nodes.restart_the_vynel_service'), icon: 'power', disabled: !online,
        onClick: () => nodeAction(n, 'service', t('nodes.the_service_is_restarting'),
          n.local ? t('nodes.restart_the_vynel_service_the') : t('nodes.restart_the_vynel_service_on'), t('nodes.restart')) },
      ...(!n.local ? [{ label: t('nodes.new_join_token'), icon: 'key', onClick: async () => {
        if (await confirm(t('nodes.issue_a_new_token_the'), t('nodes.issue'))) {
          const j = await act(() => post<JoinInfo>(`nodes/${n.id}/token`))
          if (j) { setJoin(j); reload() }
        }
      } }] : []),
      'divider',
      { label: t('nodes.reboot_the_server'), icon: 'power', danger: true, disabled: !online,
        onClick: () => nodeAction(n, 'reboot', t('nodes.the_server_is_rebooting'),
          <><Trans k="nodes.reboot_the_server_2" v={{ name: n.name }} />{n.local ? t('nodes.this_is_the_panel_server') : t('nodes.the_vpn_on_it_goes')}</>, t('nodes.reboot')) },
      ...(!n.local ? [{ label: t('nodes.delete_the_node'), icon: 'trash', danger: true, onClick: async () => {
        if (await confirm(<><Trans k="nodes.delete_the_node_its_inbounds" v={{ name: n.name }} /></>, t('common.delete'))) {
          const result = await act(() => del(`nodes/${n.id}`), t('nodes.node_deleted'))
          if (result === undefined) return
          if (typeof location !== 'undefined' && (location.hash === `#/nodes/${n.id}` || location.hash.startsWith(`#/nodes/${n.id}/`))) replaceNode(null)
          reload()
        }
      } }] : []),
    ]
  }

  const sharedModals = (
    <>
      {adding && (
        <AddNode
          templates={templates.data || []}
          onClose={() => {
            setAdding(false)
            if (route === 'new') openNode(null)
          }}
          onAdded={(j) => {
            setAdding(false)
            if (route === 'new') openNode(null)
            setJoin(j)
            reload()
          }}
        />
      )}
      {join && (
        <NodeSetup
          j={join}
          onClose={() => {
            setJoin(null)
            reload()
          }}
          onDone={(n) => {
            setJoin(null)
            if (!n.hasConfig && n.inbounds.length === 0) {
              setApplyTarget({ node: n, mode: 'template' })
            } else if (n.setupStep > 0) {
              setWizardOf(n)
            }
            reload()
          }}
        />
      )}
      {wizardOf && (
        <NodeWizardModal
          node={wizardOf}
          templates={templates.data || []}
          onClose={() => {
            setWizardOf(null)
            reload()
          }}
        />
      )}
      {updLog && updLog.length > 0 && (
        <UpdateLog
          id={updLog[0].id}
          name={updLog[0].name}
          targets={updLog}
          onClose={() => {
            setUpdLog(null)
            updates.reload()
          }}
        />
      )}
      {checkOf && (
        <NodeSetup
          node={checkOf}
          onClose={() => {
            setCheckOf(null)
            reload()
          }}
        />
      )}
      {applyTarget && (
        <NodeConfigApplyModal
          node={applyTarget.node}
          initialMode={applyTarget.mode}
          initialTemplateId={applyTarget.node.templateId}
          onClose={() => setApplyTarget(null)}
          onApplied={reload}
        />
      )}
      {hostOf && (
        <HostForm
          i={hostOf}
          onClose={() => setHostOf(null)}
          onSaved={() => {
            setHostOf(null)
            reload()
          }}
        />
      )}
    </>
  )

  const inspectedNode = inspectId != null ? nodes.data?.find((x) => x.id === inspectId) : null
  if (inspectedNode) {
    return (
      <>
        <NodeInspector
          node={inspectedNode}
          initialTab={inspectTab}
          actionsMenu={nodeMenuItems(inspectedNode)}
          onBack={() => openNode(null)}
          onTabChange={handleInspectorTabChange}
          onEditHost={(inb) => setHostOf(inb)}
          onReload={reload}
        />
        {sharedModals}
      </>
    )
  }

  const hasFilters = search.trim() !== '' || filter !== 'all'

  return (
    <>
      <div className="toolbar">
        <div className="grow search-box">
          <input
            className="input"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t('nodes.search_nodes')}
          />
          <span className="muted search-icon"><Icon name="search" size={18} /></span>
        </div>
        <div className="seg sm" role="group" aria-label={t('common.nodes')}>
          <button type="button" className={viewMode === 'cards' ? 'on' : ''} onClick={() => setViewMode('cards')}>
            {t('nodes.view_cards')}
          </button>
          <button type="button" className={viewMode === 'table' ? 'on' : ''} onClick={() => setViewMode('table')}>
            {t('nodes.view_table')}
          </button>
        </div>
        <a className="btn" href="#/nodes/vycheck">
          <Icon name="search" />{' '}{t('nodes.vycheck_btn')}
        </a>
        <button
          className="btn"
          disabled={checkUpd.checking}
          onClick={checkUpd.check}
          title={updates.data?.checkedAt ? t('updates.last_checked', { v: ago(updates.data.checkedAt) }) : undefined}
        >
          {checkUpd.checking ? <span className="spinner" /> : <Icon name="refresh" />}{' '}{t('nodes.check_updates')}
        </button>
        {(updates.data?.count || 0) > 0 && (
          <button
            className="btn"
            onClick={async () => {
              if (await confirm(<><Trans k="nodes.update_all_outdated_servers" v={{ latest: updates.data!.latest }} /></>, t('nodes.update_all'), false))
                upd.run('all')
            }}
          >
            <Icon name="refresh" />{' '}<Trans k="nodes.update_all_2" v={{ count: updates.data!.count }} />
          </button>
        )}
        <button className="btn primary" onClick={() => setAdding(true)}>
          <Icon name="plus" />{' '}{t('nodes.add_a_server')}
        </button>
      </div>

      {nodes.data && nodes.data.length > 0 && (
        <div className="chips-scroll" style={{ marginBottom: 12 }}>
          {(
            [
              ['all', t('nodes.filter_all'), filterCounts.all],
              ['issues', t('nodes.filter_issues'), filterCounts.issues],
              ['outdated_tpl', t('nodes.filter_template_outdated'), filterCounts.outdated_tpl],
              ['updates', t('nodes.filter_updates'), filterCounts.updates],
            ] as [NodesFilter, string, number][]
          ).map(([id, label, count]) => (
            <button
              key={id}
              type="button"
              className={'chip-btn' + (filter === id ? ' on' : '')}
              onClick={() => setFilter(id)}
            >
              {label}
              {count > 0 && <span className="muted small num" style={{ marginLeft: 5 }}>{count}</span>}
            </button>
          ))}
        </div>
      )}

      {selectedIds.length > 0 && (
        <div className="card card-pad row between" style={{ marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
          <div className="row" style={{ gap: 8 }}>
            <b>{t('nodes.bulk_selected', { n: selectedIds.length })}</b>
            <button type="button" className="btn sm ghost" disabled={!!bulkBusy} onClick={() => setSelectedIds([])}>
              {t('profiles.clear_selection')}
            </button>
          </div>
          <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
            <button
              type="button"
              className="btn sm"
              disabled={!!bulkBusy}
              onClick={() => void runBulkAction('resync')}
            >
              {bulkBusy === 'resync' ? <span className="spinner" /> : <Icon name="nodes" />} {t('nodes.bulk_resync')}
            </button>
            <button
              type="button"
              className="btn sm"
              disabled={!!bulkBusy}
              onClick={() => void runBulkAction('xray')}
            >
              {bulkBusy === 'xray' ? <span className="spinner" /> : <Icon name="refresh" />} {t('nodes.bulk_restart_xray')}
            </button>
          </div>
        </div>
      )}

      {selfHost.data && !hasFilters && (
        <SelfHostCard
          sh={selfHost.data}
          panelUpd={updates.data?.panel}
          latest={updates.data?.latest || ''}
          onUpdate={async () => {
            if (await confirm(t('nodes.update_the_panel_and_the'), t('nodes.update'), false)) upd.run('panel')
          }}
          onLog={() => setUpdLog([{ id: 0, name: updates.data?.panel.name || t('common.panel'), initial: updates.data?.panel }])}
          onReload={reload}
        />
      )}

      {!nodes.data ? (
        <Loading error={nodes.error} onRetry={reload} />
      ) : nodes.data.length === 0 ? (
        <div className="card">
          <Empty
            action={
              <button className="btn primary" onClick={() => setAdding(true)}>
                <Icon name="plus" />{' '}{t('nodes.add_a_server')}
              </button>
            }
          >
            {t('nodes.no_nodes')}
          </Empty>
        </div>
      ) : visibleNodes.length === 0 ? (
        <div className="card">
          <Empty
            action={
              <button
                type="button"
                className="btn sm"
                onClick={() => {
                  setSearch('')
                  setFilter('all')
                }}
              >
                {t('nodes.reset_filters')}
              </button>
            }
          >
            {t('nodes.no_nodes_match')}
          </Empty>
        </div>
      ) : viewMode === 'table' ? (
        <div className="card">
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th style={{ width: 34 }}>
                    <input
                      type="checkbox"
                      checked={allVisibleSelected}
                      aria-label={t('nodes.vycheck_pick_all')}
                      onChange={toggleSelectAllVisible}
                    />
                  </th>
                  <th>{t('nodes.col_status')}</th>
                  <th>{t('common.node')}</th>
                  <th>{t('nodes.col_load')}</th>
                  <th className="hide-sm">{t('nodes.col_version')}</th>
                  <th style={{ width: 120 }} />
                </tr>
              </thead>
              <tbody>
                {visibleNodes.map((n) => {
                  const st = nodeStateInfo[n.state] || { label: n.state, color: '' }
                  const m = n.metrics
                  const checked = selectedIds.includes(n.id)
                  const tplNames = n.templateTitles?.length ? n.templateTitles : n.templateTitle ? [n.templateTitle] : []
                  const u = updOf(n)
                  return (
                    <tr
                      key={n.id}
                      className={'click' + (checked ? ' selected' : '')}
                      onMouseEnter={() => prefetch(`node-inv:${n.id}`, () => get(`nodes/${n.id}/inventory`), 15000)}
                      onClick={() => openNode(n.id, 'system')}
                    >
                      <td onClick={(e) => e.stopPropagation()}>
                        <input
                          type="checkbox"
                          checked={checked}
                          aria-label={t('nodes.bulk_select_node', { name: n.name })}
                          onChange={() => toggleSelect(n.id)}
                        />
                      </td>
                      <td className="nowrap">
                        <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                          <Badge color={st.color} dot>{st.label}</Badge>
                          {!n.enabled && <Badge color="amber">{t('nodes.node_turned_off')}</Badge>}
                          {n.problems.length > 0 && <Badge color="pink">{n.problems.length}</Badge>}
                        </div>
                      </td>
                      <td>
                        <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                          <span>{n.flag || <Icon name="globe" size={16} />}</span>
                          <b>{n.name}</b>
                          <span className="muted small mono">{n.code}</span>
                          {n.local && <Badge>{t('nodes.on_the_panel_server')}</Badge>}
                          {n.manual && <Badge>{t('nodes.manual_node')}</Badge>}
                        </div>
                        <div className="muted small">
                          {demo
                            ? t('nodes.contact', { v: ago(n.lastSeenAt) }).replace(/^·\s*/, '')
                            : <>{n.domain || n.primaryIp || t('nodes.no_domain')}{' '}<Trans k="nodes.contact" v={{ v: ago(n.lastSeenAt) }} /></>}
                        </div>
                      </td>
                      <td className="nowrap num small">
                        {m ? (
                          <>
                            <div>CPU {m.cpu.toFixed(0)}% · RAM {m.memTotal ? Math.round((100 * m.memUsed) / m.memTotal) : 0}%</div>
                            <div className="muted">{t('common.online')}: {m.online}</div>
                          </>
                        ) : (
                          <span className="muted">—</span>
                        )}
                      </td>
                      <td className="hide-sm small">
                        <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                          {tplNames.map((title) => <Badge key={title}>{title}</Badge>)}
                          {n.templateOutdated && (
                            <button
                              type="button"
                              className="badge-btn"
                              onClick={(e) => {
                                e.stopPropagation()
                                setApplyTarget({ node: n, mode: 'template' })
                              }}
                            >
                              <Badge color="amber" dot>{t('nodes.template_outdated_badge')}</Badge>
                            </button>
                          )}
                          {u?.available && (
                            <span onClick={(e) => e.stopPropagation()}>
                              <UpdateChip
                                n={u}
                                latest={updates.data!.latest}
                                onLog={() => setUpdLog([{ id: n.local ? 0 : n.id, name: n.local ? (updates.data?.panel.name || t('common.panel')) : n.name, initial: u }])}
                              />
                            </span>
                          )}
                        </div>
                        <div className="muted mono" style={{ marginTop: 2 }}>
                          Xray {n.xrayVersion || '—'} · {n.agentVersion || '—'}
                        </div>
                      </td>
                      <td onClick={(e) => e.stopPropagation()}>
                        <div className="row" style={{ gap: 4, justifyContent: 'flex-end', flexWrap: 'nowrap' }}>
                          <button
                            type="button"
                            className="btn sm ghost icon"
                            title={t('nodes.apply_template_btn')}
                            onClick={() => setApplyTarget({ node: n, mode: 'template' })}
                          >
                            <Icon name="profiles" />
                          </button>
                          <Menu title={t('common.actions')} items={nodeMenuItems(n)} />
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        </div>
      ) : (
        <div className="cards">
          {visibleNodes.map((n) => {
            const st = nodeStateInfo[n.state] || { label: n.state, color: '' }
            const m = n.metrics
            const certsSummary = summarizeCerts(n.certs)
            const checked = selectedIds.includes(n.id)
            return (
              <div key={n.id} className="card">
                <div className="card-head node-card-head">
                  <div className="node-head-col">
                    <div className="row" style={{ gap: 8, alignItems: 'center', flexWrap: 'nowrap' }}>
                      <input
                        type="checkbox"
                        checked={checked}
                        aria-label={t('nodes.bulk_select_node', { name: n.name })}
                        onClick={(e) => e.stopPropagation()}
                        onChange={() => toggleSelect(n.id)}
                      />
                      <button
                        type="button"
                        className="node-title-btn"
                        title={t('nodes.open_node_card')}
                        onMouseEnter={() => prefetch(`node-inv:${n.id}`, () => get(`nodes/${n.id}/inventory`), 15000)}
                        onClick={() => openNode(n.id, 'system')}
                      >
                        <span className="flag">{n.flag || <Icon name="globe" size={18} />}</span>
                        <div className="node-title-main">
                          <h3>
                            <span className="node-title-name">{n.name}</span>
                            <span className="muted small">{n.code}</span>
                            {!n.enabled && <Badge color="amber">{t('nodes.node_turned_off')}</Badge>}
                            {n.local && <Badge>{t('nodes.on_the_panel_server')}</Badge>}
                            {n.manual && <Badge>{t('nodes.manual_node')}</Badge>}
                            {(n.templateTitles?.length ? n.templateTitles : n.templateTitle ? [n.templateTitle] : []).map((title) => (
                              <Badge key={title}>{title}</Badge>
                            ))}
                            {n.configModified && <Badge>{t('nodes.config_modified_badge')}</Badge>}
                          </h3>
                          <div className="card-sub">
                            {demo
                              ? t('nodes.contact', { v: ago(n.lastSeenAt) }).replace(/^·\s*/, '')
                              : <>{n.domain || t('nodes.no_domain')}{' '}<Trans k="nodes.contact" v={{ v: ago(n.lastSeenAt) }} /></>}
                          </div>
                        </div>
                        <span className="node-title-arrow" aria-hidden>
                          <Icon name="expand" size={16} />
                        </span>
                      </button>
                    </div>
                    {!demo && (n.primaryIp || n.provider) && (
                      <div className="row small node-meta-row">
                        {n.primaryIp && (
                          <button
                            type="button"
                            className="ip-pill mono"
                            title={t('nodes.copy_ip')}
                            onClick={() => copyText(n.primaryIp!).then(() => toast(t('ui.copied')))}
                          >
                            <span>{n.primaryIp}</span>
                            <Icon name="copy" size={12} />
                          </button>
                        )}
                        {n.addresses.length > 1 && (
                          <button
                            type="button"
                            className="ip-pill"
                            onClick={() => openNode(n.id, 'interfaces')}
                          >
                            {t('nodes.more_ips', { n: n.addresses.length - 1 })}
                          </button>
                        )}
                        {n.provider && (
                          <a
                            className="provider-chip"
                            href={n.provider.loginUrl || n.provider.url || '#/billing'}
                            target={n.provider.loginUrl || n.provider.url ? '_blank' : undefined}
                            rel="noreferrer"
                            title={n.provider.loginUrl ? t('nodes.sign_in_to_the_provider') : t('nodes.provider_s_site')}
                          >
                            <ProviderIcon p={n.provider} size={16} />{n.provider.name}
                          </a>
                        )}
                      </div>
                    )}
                  </div>
                  <div className="row node-card-actions">
                    {updOf(n) && (
                      <UpdateChip
                        n={updOf(n)!}
                        latest={updates.data!.latest}
                        onLog={() => setUpdLog([{ id: n.local ? 0 : n.id, name: n.local ? (updates.data?.panel.name || t('common.panel')) : n.name, initial: updOf(n) }])}
                      />
                    )}
                    {n.templateOutdated && (
                      <button
                        type="button"
                        className="badge-btn"
                        onClick={() => setApplyTarget({ node: n, mode: 'template' })}
                      >
                        <Badge color="amber" dot>{t('nodes.template_outdated_badge')}</Badge>
                      </button>
                    )}
                    {certsSummary && (
                      <button type="button" className="badge-btn" onClick={() => openNode(n.id, 'certs')} title={t('nodes.certs_title')}>
                        <Badge color={certsSummary.color} dot>{certsSummary.label}</Badge>
                      </button>
                    )}
                    {n.warp?.enabled && (
                      <button
                        type="button"
                        className="badge-btn"
                        onClick={() => openNode(n.id, 'warp')}
                        title={n.warp.colo ? `${t('warp.title')} · ${n.warp.colo}` : t('warp.title')}
                      >
                        <Badge color="green" dot>
                          {n.warp.ruleMode === 'all' ? t('warp.badge_all') : t('warp.badge_rules', { count: n.warp.rulesCount })}
                        </Badge>
                      </button>
                    )}
                    <Badge color={st.color} dot>{st.label}</Badge>
                    {eng && (
                      <button className="btn sm" onClick={() => openNode(n.id, 'xray')}>
                        <Icon name="code" /> {t('nodes.xray_btn_short')}
                      </button>
                    )}
                    <Menu title={t('common.actions')} items={nodeMenuItems(n)} />
                  </div>
                </div>

                <div className="card-pad">
                  {n.manual && (
                    <div className="alert amber" style={{ marginBottom: 14 }}>{t('nodes.auto_setup_disabled')}</div>
                  )}
                  {n.problems.length > 0 && (
                    <div className="alert pink" style={{ marginBottom: 14 }}>
                      <ul className="list-plain" style={{ color: 'inherit' }}>
                        {n.problems.map((p, i) => <li key={i}>{demo ? scrubDemoText(p) : p}</li>)}
                      </ul>
                    </div>
                  )}
                  {n.state === 'pending' && (
                    <div className="alert amber row between" style={{ marginBottom: 14 }}>
                      <span>{t('nodes.the_node_has_not_connected')}</span>
                      <button className="btn sm" onClick={() => setCheckOf(n)}>{t('nodes.checklist')}</button>
                    </div>
                  )}
                  {n.setupStep > 0 && (
                    <div className="alert amber row between" style={{ marginBottom: 14 }}>
                      <span><Trans k="nodes.setup_not_finished" v={{ n: Math.max(1, 5 - n.setupStep) }} /></span>
                      <button className="btn sm" onClick={() => setWizardOf(n)}>
                        <Icon name="edit" />{' '}{t('nodes.continue_setup')}
                      </button>
                    </div>
                  )}

                  <div className="node-body-grid">
                    <div>
                      {m ? (
                        <>
                          <div className="meter"><span>CPU</span><Bar value={m.cpu} max={100} /><span className="num">{m.cpu.toFixed(0)}%</span></div>
                          <div className="meter"><span>RAM</span><Bar value={m.memUsed} max={m.memTotal} /><span className="num">{m.memTotal ? Math.round((100 * m.memUsed) / m.memTotal) : 0}%</span></div>
                          <div className="kv kv-sm small" style={{ marginTop: 10 }}>
                            <div className="k">{t('common.online')}</div><div className="num">{m.online}</div>
                            <div className="k">{t('nodes.network')}</div><div className="num">↓ {bps(m.rxBps)} · ↑ {bps(m.txBps)}</div>
                            <div className="k">{t('nodes.today')}</div><div className="num">{bytes(n.todayBytes)}</div>
                            <div className="k">{t('nodes.uptime')}</div><div className="num">{uptime(m.uptime)}</div>
                          </div>
                        </>
                      ) : (
                        <div className="muted small">{t('nodes.no_metrics_yet')}</div>
                      )}
                      <div className="muted small" style={{ marginTop: 10 }}>
                        <Trans
                          k="nodes.xray_agent"
                          v={{
                            v: n.xrayVersion || '—',
                            v2: n.agentVersion || '—',
                            v3: !n.manual && n.nginxVersion ? ` · nginx ${n.nginxVersion}` : !n.manual && n.caddyVersion && ` · Caddy ${n.caddyVersion}`,
                          }}
                        />
                      </div>
                      {!demo && n.addresses.length > 1 && (
                        <div className="row small" style={{ marginTop: 8, gap: 6 }}>
                          {n.addresses.filter((a) => a.ip !== n.primaryIp).map((a) => (
                            <button
                              key={a.id}
                              type="button"
                              className="chip static mono iface-addr-btn"
                              title={t('nodes.copy_ip')}
                              onClick={() => copyText(a.ip).then(() => toast(t('ui.copied')))}
                            >
                              {a.ip}{!a.onInterface && t('nodes.not_on_the_interface')}
                            </button>
                          ))}
                        </div>
                      )}
                    </div>

                    <div>
                      <div className="row between" style={{ marginBottom: 8, gap: 6, flexWrap: 'wrap' }}>
                        <span className="label">{t('nodes.inbounds')}</span>
                        <div className="row" style={{ gap: 6 }}>
                          <button
                            type="button"
                            className={n.inbounds.length === 0 ? 'btn sm primary' : 'btn sm'}
                            onClick={() => setApplyTarget({ node: n, mode: 'template' })}
                          >
                            <Icon name="profiles" />{' '}{t('nodes.apply_template_btn')}
                          </button>
                          {eng && (
                            <button
                              type="button"
                              className="btn sm ghost"
                              onClick={() => setApplyTarget({ node: n, mode: 'paste' })}
                            >
                              <Icon name="code" />{' '}{t('nodes.paste_config_short')}
                            </button>
                          )}
                        </div>
                      </div>

                      {n.inbounds.length === 0 && (
                        <div className="muted small">{t('nodes.none_nothing_to_connect_to')}</div>
                      )}

                      {n.inbounds.map((i) => (
                        <div key={i.id} className="inb">
                          <div className="row between">
                            <div>
                              <b className="mono">{i.tag}</b>{' '}
                              {i.profileName && <span className="muted small">· {i.profileName}</span>}
                              <div className="small text-2 mono num">
                                {demo
                                  ? `:${i.port}${i.host ? `${i.host.port !== i.port ? ` → :${i.host.port}` : ''} · ${i.host.network}/${i.host.security}` : ''}`
                                  : `${i.listen}:${i.port}${i.host ? ` → ${i.host.address}:${i.host.port} · ${i.host.network}/${i.host.security}` : ''}`}
                              </div>
                              {i.host && (
                                <div className="small muted">
                                  «{demo ? scrubDemoText(i.host.remark) : i.host.remark}»{!demo && i.host.sni && ` · SNI ${i.host.sni}`}{i.host.hidden && t('nodes.hidden_from_subscriptions')}
                                </div>
                              )}
                              {i.error && <div className="small pink-text">{demo ? scrubDemoText(i.error) : i.error}</div>}
                            </div>
                            <Switch
                              checked={i.enabled}
                              onChange={(v) =>
                                act(
                                  () => patch(`inbounds/${i.id}/binding`, { enabled: v }),
                                  v ? t('nodes.inbound_turned_on') : t('nodes.inbound_turned_off'),
                                ).then(reload)
                              }
                            />
                          </div>
                          <div className="row" style={{ marginTop: 8, gap: 6, flexWrap: 'wrap' }}>
                            <button type="button" className="btn sm" onClick={() => setHostOf(i)}>
                              <Icon name="edit" />{' '}{t('nodes.connection_point')}
                            </button>
                            {eng && (
                              <button type="button" className="btn sm ghost" onClick={() => openNode(n.id, 'xray')}>
                                <Icon name="code" />{' '}{t('nodes.xray_btn_short')}
                              </button>
                            )}
                            {i.host?.security === 'reality' && (
                              <button
                                type="button"
                                className="btn sm ghost"
                                onClick={async () => {
                                  if (await confirm(t('nodes.generate_new_reality_keys_and'), t('nodes.generate')))
                                    act(() => post(`inbounds/${i.id}/rekey`), t('nodes.keys_updated')).then(reload)
                                }}
                              >
                                <Icon name="key" />{' '}{t('nodes.new_keys')}
                              </button>
                            )}
                            {(n.inbounds.length > 1 || !!i.error) && (
                              <button
                                type="button"
                                className="btn sm ghost"
                                onClick={async () => {
                                  if (await confirm(<><Trans k="nodes.delete_inbound_confirm" v={{ tag: i.tag }} /></>, t('common.delete')))
                                    act(() => del(`inbounds/${i.id}`), t('nodes.inbound_deleted')).then(reload)
                                }}
                              >
                                <Icon name="trash" />{' '}{t('common.delete')}
                              </button>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                  </div>
                </div>
              </div>
            )
          })}
        </div>
      )}

      {sharedModals}
    </>
  )
}

function SelfHostCard({ sh, panelUpd, latest, onUpdate, onLog, onReload }: {
  sh: SelfHost
  panelUpd?: import('../api').UpdateNode
  latest: string
  onUpdate: () => void
  onLog: () => void
  onReload: () => void
}) {
  const { demo } = useDemo()
  const act = useAction()
  const confirm = useConfirm()
  const [busyDomain, setBusyDomain] = useState<string | null>(null)
  const domains = sh.domains || []
  const certs = sh.certs || []

  const renew = async (domain: string) => {
    const label = demo ? 'TLS' : (domain || domains.join(', '))
    if (!(await confirm(t('nodes.cert_reissue_confirm', { v: label }), t('nodes.cert_reissue'), false))) return
    setBusyDomain(domain || '*')
    const r = await act(() => post('self-host/certs/renew', { domain }), t('nodes.cert_reissued'))
    setBusyDomain(null)
    if (r !== undefined) onReload()
  }

  return (
    <div className="card selfhost-card">
      <div className="card-head">
        <div className="node-head">
          <span className="flag"><Icon name="nodes" size={20} /></span>
          <div>
            <h3>{t('nodes.panel_this_server')}</h3>
            {!demo && (
              <div className="card-sub">
                {domains.length > 0 ? domains.join(' · ') : t('nodes.no_domain')}
              </div>
            )}
          </div>
        </div>
        <div className="row" style={{ gap: 6 }}>
          {!sh.withNode && panelUpd && <UpdateChip n={panelUpd} latest={latest} onLog={onLog} />}
          {sh.withNode ? <Badge color="green" dot>{t('nodes.panel_with_node')}</Badge> : <Badge dot>{t('nodes.panel_without_node')}</Badge>}
          {!sh.withNode && (
            <Menu title={t('common.actions')} items={[
              { label: panelUpd?.available ? t('nodes.update_to', { latest }) : t('nodes.update_vynel_xray_and_nginx'), icon: 'refresh', disabled: !!panelUpd?.updating, onClick: onUpdate },
              { label: t('nodes.update_log'), icon: 'audit', onClick: onLog },
            ]} />
          )}
        </div>
      </div>
      <div className="card-pad">
        {certs.length > 0 ? (
          <div className="selfhost-grid">
            <div>
              <div className="kv kv-sm small">
                <div className="k">{t('nodes.panel_version')}</div><div className="mono">{fmtVersion(sh.version)}</div>
                <div className="k">{t('nodes.uptime')}</div><div className="num">{uptime(sh.uptime)}</div>
              </div>
              <div className="muted small" style={{ marginTop: 12 }}>{t('nodes.panel_hosts_the_web')}</div>
            </div>
            <div>
              <div className="row between" style={{ marginBottom: 8 }}>
                <span className="label">{t('nodes.certs_title')}</span>
                {sh.renewSupported && certs.length > 1 && (
                  <button type="button" className="btn sm ghost" disabled={busyDomain !== null} onClick={() => renew('')}>
                    {busyDomain === '*' ? <span className="spinner" /> : <Icon name="refresh" />} {t('nodes.cert_reissue_all')}
                  </button>
                )}
              </div>
              <CertsList certs={certs} canRenew={!!sh.renewSupported} busyDomain={busyDomain} onRenew={renew} />
            </div>
          </div>
        ) : (
          <div className="selfhost-inline">
            <div className="selfhost-kv"><span className="k">{t('nodes.panel_version')}</span><span className="mono">{fmtVersion(sh.version)}</span></div>
            <div className="selfhost-kv"><span className="k">{t('nodes.uptime')}</span><span className="num">{uptime(sh.uptime)}</span></div>
            <div className="muted small grow">{t('nodes.panel_hosts_the_web')}</div>
          </div>
        )}
      </div>
    </div>
  )
}

function AddNode({
  templates,
  onClose,
  onAdded,
}: {
  templates: XrayTemplateInfo[]
  onClose: () => void
  onAdded: (j: JoinInfo) => void
}) {
  const [name, setName] = useState('')
  const [country, setCountry] = useState('')
  const [domain, setDomain] = useState('')
  const [manual, setManual] = useState(false)
  const [templateId, setTemplateId] = useState(() => templates[0]?.id || '')
  const [saving, setSaving] = useState(false)
  const submitting = useRef(false)
  const submitButton = useRef<HTMLButtonElement>(null)
  const act = useAction()
  const chosenTpl = templates.find((x) => x.id === templateId)
  const missingDomain = !!chosenTpl?.needs.needsDomain && !domain.trim()
  const dirty = !!(name.trim() || country.trim() || domain.trim() || manual)
  const close = () => { if (!submitting.current) onClose() }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (submitting.current || missingDomain) return
    submitting.current = true
    setSaving(true)
    try {
      const j = await act(
        () =>
          post<JoinInfo>('nodes', {
            name,
            country,
            domain,
            manual,
            ...(templateId ? { templateId } : {}),
          }),
        t('nodes.node_created'),
      )
      if (j) onAdded(j)
      else requestAnimationFrame(() => { if (!submitting.current) submitButton.current?.focus() })
    } finally {
      submitting.current = false
      setSaving(false)
    }
  }

  return (
    <Modal
      title={t('nodes.add_a_server_step_1')}
      onClose={close}
      dirty={dirty && !saving}
      footer={
        <>
          <button className="btn ghost" onClick={close} disabled={saving}>{t('common.cancel')}</button>
          <button
            ref={submitButton}
            className="btn primary"
            form="add-node"
            disabled={saving || missingDomain}
          >
            {saving ? t('nodes.creating_node') : t('nodes.next_install_command')}
          </button>
        </>
      }
    >
      <WizardSteps at={0} all />
      <form id="add-node" onSubmit={submit} inert={saving} aria-busy={saving}>
        <Field label={t('nodes.initial_template_label')} help={chosenTpl?.summary || t('nodes.initial_template_help')}>
          <Select className="input" value={templateId} onChange={(e) => setTemplateId(e.target.value)}>
            <option value="">{t('nodes.choose_template_later')}</option>
            {templates.map((tpl) => (
              <option key={tpl.id} value={tpl.id}>
                {tpl.title}
              </option>
            ))}
          </Select>
        </Field>
        {chosenTpl && (
          <div style={{ marginBottom: 12 }}>
            <NodeNeedsSummary needs={chosenTpl.needs} compact />
          </div>
        )}
        <Field
          label={
            <>
              {t('nodes.node_domain')}
              {chosenTpl?.needs.needsDomain && <span className="pink-text"> *</span>}
            </>
          }
          help={t('nodes.an_a_record_to_the')}
          info={t('nodes.reality_self_steal_poses_as')}
        >
          <input className="input" autoFocus value={domain} onChange={(e) => setDomain(e.target.value)} placeholder="de.example.com" />
        </Field>
        <div className="grid2">
          <Field label={t('nodes.name_shown_in_apps')}>
            <input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={t('nodes.detected_during_installation')} />
          </Field>
          <Field label={t('nodes.country_code')} help={t('nodes.empty_detected_from_the_server')}>
            <input className="input" maxLength={2} value={country} onChange={(e) => setCountry(e.target.value.toUpperCase())} placeholder={t('nodes.auto')} />
          </Field>
        </div>
        <label className="check">
          <input type="checkbox" checked={manual} onChange={(e) => setManual(e.target.checked)} />{' '}{t('nodes.manual_node_help')}
        </label>
      </form>
    </Modal>
  )
}

interface Step { key: string; title: string; state: 'ok' | 'wait' | 'fail' | 'skip'; detail?: string }

function WizardSteps({ at, all = true }: { at: number; all?: boolean }) {
  const names = all
    ? [t('nodes.server'), t('nodes.installation'), t('common.template'), t('nodes.checks')]
    : [t('nodes.server'), t('nodes.installation_and_check')]
  return (
    <div className="wizard-steps">
      {names.map((n, i) => <div key={n} className={i < at ? 'done' : i === at ? 'on' : ''}><span>{i < at ? '✓' : i + 1}</span>{n}</div>)}
    </div>
  )
}

const stepIcon = { ok: '✓', wait: '', fail: '!', skip: '–' }

function NodeWizardModal({
  node: initial,
  templates,
  onClose,
}: {
  node: Node
  templates: XrayTemplateInfo[]
  onClose: () => void
}) {
  const { demo } = useDemo()
  const [node, setNode] = useState(initial)
  const [step, setStep] = useState(() => (initial.hasConfig || initial.inbounds.length > 0 ? 3 : 2))
  const { data: wizard, error } = useLoad(
    () => (step === 3 ? get<NodeWizard>(`nodes/${initial.id}/wizard`) : Promise.resolve(null)),
    [initial.id, step === 3],
    step === 3 ? 5000 : 0,
  )
  const nodes = useLoad(() => get<Node[]>('nodes'), [initial.id], 6000)
  const [selection, setSelection] = useState<string[] | null>(null)
  const [domainDraft, setDomainDraft] = useState(initial.domain || '')
  const [grantDefaultGroup, setGrantDefaultGroup] = useState(false)
  const [busy, setBusy] = useState(false)
  const act = useAction()

  const cur = nodes.data?.find((n) => n.id === initial.id) || node
  const firstConfig = !cur.hasConfig && !cur.inbounds?.length
  const groups = useLoad(() => get<Group[]>('groups'), [], 0, {
    cacheKey: 'groups',
    staleTimeMs: 15000,
    enabled: firstConfig,
  })
  const defaultGroup = groups.data?.find((g) => g.name === 'Основная')
  const defaultGroupCovered = groups.data != null && (
    !defaultGroup ||
    defaultGroup.rules?.some((r) =>
      r.kind === 'all' || r.kind === 'all_everything' ||
      ((r.kind === 'node' || r.kind === 'node_exclude') && r.refId === cur.id),
    )
  )
  const showGrantDefaultGroup = firstConfig && !defaultGroupCovered
  useEffect(() => {
    const found = nodes.data?.find((n) => n.id === initial.id)
    if (found) setNode(found)
  }, [nodes.data, initial.id])

  const selectedIds = selection ?? templates.slice(0, 1).map((tpl) => tpl.id)
  const needsDomain = templates.some((tpl) => selectedIds.includes(tpl.id) && tpl.needs.needsDomain)

  const applyTplStep = async () => {
    if (selectedIds.length === 0) return
    setBusy(true)
    const r = await act(
      () =>
        post(`nodes/${cur.id}/xray-config/apply`, {
          templateIds: selectedIds,
          grantDefaultGroup: showGrantDefaultGroup && grantDefaultGroup,
          ...(domainDraft.trim() && domainDraft.trim() !== cur.domain ? { domain: domainDraft.trim() } : {}),
        }),
      t('nodes.config_applied_ok'),
    )
    setBusy(false)
    if (r !== undefined) {
      invalidateCache(['nodes', 'xray/templates', 'groups', 'subscription', 'balancers', 'cascades'])
      setStep(3)
    }
  }

  const confirmChecks = async () => {
    setBusy(true)
    const r = await act(() => post(`nodes/${cur.id}/confirm-requirements`, { confirm: true }), t('common.saved'))
    setBusy(false)
    if (r !== undefined) {
      const online = cur.state === 'in sync' || cur.state === 'syncing'
      if (online) {
        await act(() => post(`nodes/${cur.id}/action`, { action: 'resync' }), t('nodes.config_sent'))
      }
      onClose()
    }
  }

  return (
    <Modal
      title={t('nodes.node', { code: cur.code })}
      onClose={onClose}
      wide
      footer={
        <>
          <span className="muted small grow">{t('nodes.wizard_saved_on_each_step')}</span>
          <button className="btn ghost" onClick={onClose}>{t('common.close')}</button>
        </>
      }
    >
      <WizardSteps at={step} all />
      {step === 2 ? (
        <div>
          <Field label={t('nodes.select_templates')}>
            <div className="check-list">
              {templates.map((tpl) => (
                <div key={tpl.id}>
                  <label className="check">
                    <input
                      type="checkbox"
                      checked={selectedIds.includes(tpl.id)}
                      onChange={(e) => setSelection(e.target.checked
                        ? [...selectedIds, tpl.id]
                        : selectedIds.filter((id) => id !== tpl.id))}
                    />
                    {tpl.title}
                  </label>
                  {selectedIds.includes(tpl.id) && (
                    <>
                      <div className="muted small">{tpl.summary}</div>
                      <NodeNeedsSummary needs={tpl.needs} compact />
                    </>
                  )}
                </div>
              ))}
            </div>
          </Field>
          {needsDomain && !cur.domain && (
            <Field label={t('nodes.node_domain')} help={t('nodes.an_a_record_to_the')}>
              <input className="input mono" value={domainDraft} onChange={(e) => setDomainDraft(e.target.value)} placeholder="nl.example.com" />
            </Field>
          )}
          {showGrantDefaultGroup && (
            <label className="check">
              <input type="checkbox" checked={grantDefaultGroup} onChange={(e) => setGrantDefaultGroup(e.target.checked)} />
              {t('nodes.grant_default_group')}
            </label>
          )}
          <div className="row" style={{ marginTop: 14, gap: 8 }}>
            <button
              type="button"
              className="btn primary"
              disabled={busy || selectedIds.length === 0 || (needsDomain && !cur.domain && !domainDraft.trim())}
              onClick={applyTplStep}
            >
              {t('nodes.next_checks')}
            </button>
          </div>
        </div>
      ) : (
        <div>
          <p className="text-2" style={{ marginTop: 0 }}>{cur.manual ? t('nodes.checks_manual_intro') : t('nodes.checks_intro')}</p>
          {!wizard ? (
            <Loading error={error as string | undefined} />
          ) : (
            <div className="checklist">
              {wizard.steps.map((s) => (
                <div key={s.key} className={'check-step ' + s.state}>
                  <span className="check-icon">{stepIcon[s.state]}</span>
                  <div>
                    <div>{s.title}</div>
                    {s.detail && <div className={'small ' + (s.state === 'fail' ? 'pink-text' : 'muted')}>{demo ? scrubDemoText(s.detail) : s.detail}</div>}
                  </div>
                </div>
              ))}
            </div>
          )}
          <div className="row" style={{ gap: 8, marginTop: 14 }}>
            <button type="button" className="btn ghost" disabled={busy} onClick={() => setStep(2)}>
              {t('common.back')}
            </button>
            <button type="button" className="btn primary" disabled={busy} onClick={confirmChecks}>
              {cur.manual
                ? t('nodes.confirm_checked')
                : wizard?.steps.some((x) => x.state === 'fail')
                  ? t('nodes.confirm_anyway')
                  : t('nodes.confirm_checks')}
            </button>
          </div>
        </div>
      )}
    </Modal>
  )
}

const installStepKeys = new Set(['joined', 'online', 'applied', 'xray', 'web'])

function NodeSetup({ j, node, onClose, onDone }: { j?: JoinInfo; node?: Node; onClose: () => void; onDone?: (n: Node) => void }) {
  const { demo } = useDemo()
  const id = j?.id ?? node!.id
  const title = j ? t('nodes.add_a_server_step_2') : t('nodes.checking_the_node', { name: node!.name })
  const { data, error } = useLoad(() => get<Step[]>(`nodes/${id}/checklist`), [id], 5000)
  const nodes = useLoad(() => get<Node[]>('nodes'), [id], 5000)
  const cur = nodes.data?.find((n) => n.id === id)
  const visible = j ? data?.filter((s) => s.key !== 'inbounds' && s.key !== 'site') : data
  const done = data?.every((s) => s.state === 'ok' || s.state === 'skip')
  const installReady = !!j && !!onDone && !!data && data.filter((s) => installStepKeys.has(s.key)).every((s) => s.state === 'ok' || s.state === 'skip')
  const hasWarnings = !!((j?.warnings && j.warnings.length > 0) || j?.error || visible?.some((s) => s.state === 'fail'))
  const firstOpen = visible?.findIndex((s) => s.state !== 'ok' && s.state !== 'skip') ?? -1
  const advanced = useRef(false)

  const proceed = async () => {
    if (!onDone || advanced.current) return
    advanced.current = true
    if (cur) {
      onDone(cur)
      return
    }
    try {
      const list = await get<Node[]>('nodes')
      const found = list.find((n) => n.id === id)
      if (found) {
        onDone(found)
        return
      }
    } catch {
      // allow manual retry
    }
    advanced.current = false
  }

  useEffect(() => {
    if (installReady && !hasWarnings) {
      void proceed()
    }
  }, [installReady, hasWarnings, cur])

  return (
    <Modal title={title} onClose={onClose} wide footer={(done || installReady) && onDone
      ? <><button className="btn ghost" onClick={onClose}>{t('nodes.finish_later')}</button><button className="btn primary" onClick={proceed}>{hasWarnings ? t('nodes.continue_btn') : t('nodes.next_step_setup')}</button></>
      : <button className="btn primary" autoFocus={!!j} onClick={onClose}>{done ? t('common.done') : t('common.close')}</button>}>
      {j && <WizardSteps at={1} all />}
      {j?.warnings && j.warnings.length > 0 && <div className="alert amber" style={{ marginBottom: 14 }}>{demo ? scrubDemoText(j.warnings.join(' · ')) : j.warnings.join(' · ')}</div>}
      {j && (j.error ? <div className="alert pink">{demo ? scrubDemoText(j.error) : j.error}</div> : (!demo && (
        <>
          <p className="text-2" style={{ marginTop: 0 }}>{t('nodes.on_the_new_server_ubuntu')}</p>
          <CopyField value={j.command || ''} wrap />
          <p className="muted small"><Trans k="nodes.the_command_is_single_use" v={{ ttl: j.ttl }} /></p>
        </>
      )))}
      <div className="checklist">
        {!visible ? <Loading error={error} /> : visible.map((s, i) => (
          <div key={s.key} className={'check-step ' + s.state + (i === firstOpen && s.state === 'wait' ? ' current' : '')}>
            <span className="check-icon">{i === firstOpen && s.state === 'wait' ? <span className="spinner" /> : stepIcon[s.state]}</span>
            <div>
              <div>{s.title}</div>
              {s.detail && <div className={'small ' + (s.state === 'fail' ? 'pink-text' : 'muted')}>{demo ? scrubDemoText(s.detail) : s.detail}</div>}
            </div>
          </div>
        ))}
      </div>
      {installReady && hasWarnings && (
        <div className="alert amber" style={{ marginTop: 12 }}>{t('nodes.install_ready_warnings')}</div>
      )}
      {done && !j && <div className="alert green" style={{ marginTop: 12 }}>{t('nodes.the_node_works_users_get')}</div>}
    </Modal>
  )
}

const fragmentMask = { tcp: [{ type: 'fragment', settings: { packets: 'tlshello', length: '10-20', delay: '10-20' } }] }

function HostForm({ i, onClose, onSaved }: { i: Inbound; onClose: () => void; onSaved: () => void }) {
  const { demo } = useDemo()
  const o = i.hostOverride || {}
  const h = i.host
  const hasOverrideRemark = typeof o.remark === 'string' && o.remark.trim() !== ''
  const defaultRemark = demo ? (h?.remark ? scrubDemoText(h.remark) : '') : (h?.remark ?? '')
  const initRemark = hasOverrideRemark ? String(o.remark) : defaultRemark
  const initAddress = String(o.address ?? '')
  const initPort = o.port != null ? String(o.port) : ''
  const initSni = String(o.sni ?? '')
  const initFp = String(o.fingerprint ?? '')
  const initHidden = !!o.hidden
  const initMaskText = o.finalmask ? pretty(o.finalmask) : ''
  const [remark, setRemark] = useState(initRemark)
  const [address, setAddress] = useState(initAddress)
  const [port, setPort] = useState(initPort)
  const [sni, setSni] = useState(initSni)
  const [fp, setFp] = useState(initFp)
  const [hidden, setHidden] = useState(initHidden)
  const [maskText, setMaskText] = useState(initMaskText)
  const mask = parseObject(maskText)
  const adv = typeof useAdvanced === 'function' ? useAdvanced() : true
  const act = useAction()
  const dirty =
    remark !== initRemark ||
    address !== initAddress ||
    port !== initPort ||
    sni !== initSni ||
    fp !== initFp ||
    hidden !== initHidden ||
    maskText !== initMaskText
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (mask.error) return
    const v = (s: string) => (s.trim() === '' ? null : s.trim())
    const trimmedRemark = remark.trim()
    const nextRemark =
      trimmedRemark === '' || (!hasOverrideRemark && (trimmedRemark === (h?.remark || '') || trimmedRemark === defaultRemark))
        ? null
        : trimmedRemark
    const host = {
      remark: nextRemark,
      address: v(address),
      port: port ? Number(port) : null,
      sni: v(sni),
      fingerprint: v(fp),
      hidden: hidden || null,
      finalmask: mask.value && Object.keys(mask.value).length ? mask.value : null,
    }
    const r = await act(() => patch(`inbounds/${i.id}/binding`, { host }), t('nodes.connection_point_saved'))
    if (r !== undefined) onSaved()
  }
  return (
    <Modal title={t('nodes.connection_point_2', { tag: i.tag })} onClose={onClose} dirty={dirty}
      footer={<><button className="btn ghost" onClick={onClose}>{t('common.cancel')}</button><button className="btn primary" form="host-form">{t('common.save')}</button></>}>
      <form id="host-form" onSubmit={submit}>
        <Field label={t('nodes.name_in_the_app')} info={t('nodes.point_info')}><input className="input" value={remark} onChange={(e) => setRemark(e.target.value)} placeholder={defaultRemark} /></Field>
        <div className="grid2">
          {!demo && <Field label={t('nodes.address')} help={t('nodes.subscription_address_help')}><input className="input" value={address} onChange={(e) => setAddress(e.target.value)} placeholder={h?.address} /></Field>}
          <Field label={t('nodes.port')} help={t('nodes.subscription_port_help')}><input className="input" inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value.replace(/\D/g, ''))} placeholder={String(h?.port ?? '')} /></Field>
          {!demo && <Field label="SNI"><input className="input" value={sni} onChange={(e) => setSni(e.target.value)} placeholder={h?.sni} /></Field>}
          <Field label="Fingerprint"><input className="input" value={fp} onChange={(e) => setFp(e.target.value)} placeholder={h?.fingerprint} /></Field>
        </div>
        <label className="check"><input type="checkbox" checked={hidden} onChange={(e) => setHidden(e.target.checked)} />{' '}{t('nodes.hide_from_subscriptions')}</label>
        {(adv || maskText) && (
          <>
            <Field label="Final Mask" info={t('nodes.streamsettings_finalmask_for')}
              help={mask.error ? <span className="pink-text">{mask.error}</span> : t('nodes.a_json_object_tcp_udp')}>
              <CodeEditor lang="json" value={maskText} onChange={setMaskText} height={140} />
            </Field>
            <button type="button" className="btn ghost sm" onClick={() => setMaskText(pretty(fragmentMask))}>{t('nodes.insert_clienthello_fragmentation')}</button>
          </>
        )}
      </form>
    </Modal>
  )
}
