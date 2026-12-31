import { FormEvent, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { AnalyzedConfig, AvailabilityReport, Billing as BillingT, CertInfo, del, get, Inbound, Node, NodeInventoryView, NodeNetInterface, NodeXrayConfigDetail, patch, PortRule, post } from '../api'
import { fmtUptime, uptimeColor } from '../availability'
import { CodeEditor, parseObject, pretty } from '../code'
import { NodeAccessTab } from '../components/NodeAccessTab'
import { InboundPickerModal, mergeInboundIntoConfig, NodeConfigApplyModal } from '../components/NodeConfigApplyModal'
import { NodeWarpPanel } from '../components/NodeWarpModal'
import { extractInboundTagsFromJson, NodeNeedsSummary, PortRulesEditor, TokenBar } from '../components/PortRulesEditor'
import { ago, bps, bytes, date, dateTime, fmtVersion, nodeStateInfo, uptime } from '../format'
import { t, Trans } from '../i18n'
import { scrubDemoText, useDemo, useEngineer } from '../mode'
import { fmtPeriodShort, money, NodeBillingEditor, PaidLeft, ProviderIcon } from './Billing'
import { LoadT, NodeLoadCharts } from './ServerLoad'
import { Badge, Bar, CopyField, copyText, Field, Icon, Loading, Menu, MenuItem, Select, Switch, Tabs, useAction, useConfirm, useEscape, useLoad, useToast } from '../ui'
import { confirmPageLeave, useUnsavedChanges } from '../unsaved'

export type NodeDetailTab = 'system' | 'access' | 'interfaces' | 'warp' | 'settings' | 'certs' | 'xray' | 'inbounds' | 'base' | 'compiled'

export function certRoleLabel(role: string): string {
  if (role === 'panel') return t('nodes.cert_role_panel')
  if (role === 'sub') return t('nodes.cert_role_sub')
  if (role === 'node') return t('nodes.cert_role_node')
  return role
}

export function certStatusBadge(c: CertInfo): { color: string; label: string } {
  if (!c.ok) return { color: 'red', label: t('nodes.cert_missing') }
  if (c.placeholder) return { color: 'amber', label: t('nodes.panel_cert_placeholder') }
  if (c.daysLeft <= 7) return { color: 'red', label: t('nodes.cert_days_left', { n: Math.max(0, c.daysLeft) }) }
  if (c.daysLeft < 30) return { color: 'amber', label: t('nodes.cert_days_left', { n: c.daysLeft }) }
  return { color: 'green', label: t('nodes.cert_days_left', { n: c.daysLeft }) }
}

export function summarizeCerts(certs?: CertInfo[]): { color: string; label: string } | null {
  if (!certs || certs.length === 0) return null
  const bad = certs.find((c) => !c.ok || c.placeholder)
  if (bad) {
    return { color: bad.ok ? 'amber' : 'red', label: bad.ok ? t('nodes.cert_badge_pending') : t('nodes.cert_badge_missing') }
  }
  const minDays = Math.min(...certs.map((c) => c.daysLeft))
  const color = minDays <= 7 ? 'red' : minDays < 30 ? 'amber' : 'green'
  return { color, label: t('nodes.cert_badge_days', { n: Math.max(0, minDays) }) }
}

export function CertsList({ certs, canRenew, busyDomain, onRenew }: {
  certs: CertInfo[]
  canRenew: boolean
  busyDomain: string | null
  onRenew: (domain: string) => void
}) {
  const { demo } = useDemo()
  if (certs.length === 0) {
    return <div className="muted small">{t('nodes.certs_empty')}</div>
  }
  return (
    <div className="cert-list">
      {certs.map((c) => {
        const st = certStatusBadge(c)
        const busy = busyDomain === c.domain || busyDomain === '*'
        return (
          <div key={c.domain} className="cert-row">
            <div className="grow" style={{ minWidth: 0 }}>
              <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                {!demo && <b className="mono">{c.domain}</b>}
                <Badge color={st.color} dot>{st.label}</Badge>
                {(c.roles || []).map((r) => <Badge key={r}>{certRoleLabel(r)}</Badge>)}
              </div>
              <div className="muted small cert-meta">
                {c.ok && !c.placeholder && c.notAfter > 0 && (
                  <>
                    <Trans k="nodes.panel_cert_expires" v={{ v: new Date(c.notAfter * 1000).toLocaleDateString() }} />
                    {c.issuer ? ` · ${c.issuer}` : ''}
                  </>
                )}
                {c.ok && c.placeholder && t('nodes.cert_placeholder_hint')}
                {!c.ok && t('nodes.cert_missing_hint')}
              </div>
              {c.lastError && (
                <div className="small pink-text" style={{ marginTop: 4 }}>{demo ? scrubDemoText(c.lastError) : c.lastError}</div>
              )}
            </div>
            {canRenew && (
              <button type="button" className="btn sm" disabled={busyDomain !== null} onClick={() => onRenew(c.domain)}>
                {busy ? <span className="spinner" /> : <Icon name="refresh" />} {t('nodes.cert_reissue')}
              </button>
            )}
          </div>
        )
      })}
    </div>
  )
}

function fmtOSAge(installedAt?: number): string {
  if (!installedAt || installedAt <= 0) return '—'
  const sec = Math.max(0, Math.floor(Date.now() / 1000 - installedAt))
  const days = Math.floor(sec / 86400)
  if (days >= 365) {
    const y = Math.floor(days / 365)
    const d = days % 365
    return t('nodes.inv_os_age_years_days', { y, d })
  }
  if (days >= 1) return t('nodes.inv_os_age_days', { n: days })
  return t('nodes.inv_os_age_hours', { n: Math.max(1, Math.floor(sec / 3600)) })
}

function fmtLinkSpeed(mbps?: number): string {
  if (!mbps || mbps <= 0) return ''
  if (mbps >= 1000) {
    const g = mbps / 1000
    return `${Number.isInteger(g) ? g : g.toFixed(1)} Gbps`
  }
  return `${mbps} Mbps`
}

export function NodeInspector({
  node,
  initialTab = 'system',
  actionsMenu,
  onBack,
  onTabChange,
  onEditHost,
  onReload,
}: {
  node: Node
  initialTab?: NodeDetailTab
  actionsMenu?: MenuItem[]
  onBack: () => void
  onTabChange?: (tab: NodeDetailTab) => void
  onAttach?: () => void
  onEditHost: (inb: Inbound) => void
  onEditConfig?: (inb: Inbound) => void
  onReload: () => void
}) {
  const { demo } = useDemo()
  const eng = typeof useEngineer === 'function' ? useEngineer() : true
  const act = useAction()
  const confirm = useConfirm()
  const toast = useToast()

  const normalizeTab = (want: NodeDetailTab): NodeDetailTab => {
    if (want === 'certs' && node.manual) return 'settings'
    if (want === 'inbounds' || want === 'base' || want === 'compiled') return 'xray'
    return want
  }

  const [tab, setTab] = useState<NodeDetailTab>(() => normalizeTab(initialTab))
  const [accessCount, setAccessCount] = useState<number | undefined>(undefined)
  useEffect(() => {
    setTab(normalizeTab(initialTab))
  }, [initialTab])
  useEffect(() => {
    setTab((cur) => normalizeTab(cur))
  }, [node.manual])
  useEffect(() => {
    setAccessCount(undefined)
  }, [node.id])

  const switchTab = (next: NodeDetailTab) => {
    const norm = normalizeTab(next)
    setTab(norm)
    onTabChange?.(norm)
  }

  useEscape(true, onBack)

  const st = nodeStateInfo[node.state] || { label: node.state, color: '' }
  const online = node.state === 'in sync' || node.state === 'syncing'
  const m = node.metrics

  // Inventory (OS, hardware, disks, network interfaces)
  const inv = useLoad<NodeInventoryView>(
    () => get<NodeInventoryView>(`nodes/${node.id}/inventory`),
    [node.id],
    0,
    { cacheKey: `node-inv:${node.id}`, staleTimeMs: 15000 },
  )
  const [refreshingInv, setRefreshingInv] = useState(false)
  const refreshInventory = async () => {
    setRefreshingInv(true)
    const fresh = await act(() => get<NodeInventoryView>(`nodes/${node.id}/inventory?live=1`))
    setRefreshingInv(false)
    if (fresh) inv.setData(fresh)
    onReload()
  }

  // 7-day load & availability for the System tab
  const load7d = useLoad<LoadT>(
    () => get<LoadT>(`stats/load?range=7d&node=${node.id}`),
    [node.id, tab === 'system'],
    5 * 60 * 1000,
    { cacheKey: `stats/load:7d:${node.id}`, staleTimeMs: 60000, enabled: tab === 'system' },
  )
  const avail7d = useLoad<AvailabilityReport>(
    () => get<AvailabilityReport>(`stats/availability?range=7d&node=${node.id}`),
    [node.id, tab === 'system'],
    60 * 1000,
    { cacheKey: `stats/availability:7d:${node.id}`, staleTimeMs: 30000, enabled: tab === 'system' },
  )

  // Billing data (shared by System summary and Settings inline billing editor)
  const needBilling = tab === 'settings' || tab === 'system'
  const billing = useLoad<BillingT>(
    () => get<BillingT>('billing'),
    [needBilling],
    0,
    { cacheKey: 'billing', staleTimeMs: 20000, enabled: needBilling },
  )
  const billingNode = useMemo(
    () => billing.data?.nodes.find((x) => x.id === node.id) || null,
    [billing.data, node.id],
  )

  const snap = inv.data?.snapshot
  const os = snap?.os
  const hw = snap?.hardware
  const disks = snap?.disks || []
  const rootDisk = disks.find((d) => d.mount === '/') || disks[0]
  const allIfaces = snap?.interfaces || []
  const hasVirtualIfaces = allIfaces.some((x) => x.kind !== 'physical')
  const [showVirtual, setShowVirtual] = useState(true)
  const visibleIfaces = showVirtual ? allIfaces : allIfaces.filter((x) => x.kind === 'physical' || x.primary)

  // Node general settings form state
  const [name, setName] = useState(node.name)
  const [country, setCountry] = useState(node.country)
  const [domain, setDomain] = useState(node.domain)
  const [decoyPath, setDecoyPath] = useState(node.decoyPath || '')
  const [enabled, setEnabled] = useState(node.enabled)
  const [savedGeneral, setSavedGeneral] = useState({
    name: node.name,
    country: node.country,
    domain: node.domain,
    decoyPath: node.decoyPath || '',
    enabled: node.enabled,
  })
  const [billingDirty, setBillingDirty] = useState(false)

  useEffect(() => {
    setName(node.name)
    setCountry(node.country)
    setDomain(node.domain)
    setDecoyPath(node.decoyPath || '')
    setEnabled(node.enabled)
    setSavedGeneral({
      name: node.name,
      country: node.country,
      domain: node.domain,
      decoyPath: node.decoyPath || '',
      enabled: node.enabled,
    })
  }, [node.id, node.name, node.country, node.domain, node.decoyPath, node.enabled])

  useEffect(() => {
    if (tab !== 'settings') setBillingDirty(false)
  }, [tab, node.id])

  const generalDirty =
    name !== savedGeneral.name ||
    country !== savedGeneral.country ||
    domain !== savedGeneral.domain ||
    enabled !== savedGeneral.enabled ||
    (!node.manual && decoyPath !== savedGeneral.decoyPath)

  useUnsavedChanges(tab === 'settings' && (generalDirty || billingDirty))

  const saveSettings = async (e: FormEvent) => {
    e.preventDefault()
    const r = await act(async () => {
      await patch(`nodes/${node.id}`, {
        name,
        country,
        domain,
        enabled,
        ...(!node.manual ? { decoyPath } : {}),
      })
      return true
    }, t('common.saved'))
    if (r !== undefined) {
      setSavedGeneral({ name, country, domain, decoyPath, enabled })
      onReload()
    }
  }

  // Certificates tab state
  const [busyDomain, setBusyDomain] = useState<string | null>(null)
  const [liveCerts, setLiveCerts] = useState<CertInfo[] | null>(null)
  useEffect(() => { setLiveCerts(null) }, [node.id])
  const certs = liveCerts ?? node.certs ?? []
  const canRenew = !node.manual && !!node.certsSupported && (node.local || online)

  const renewCerts = async (targetDomain: string) => {
    const label = demo ? 'TLS' : (targetDomain || certs.map((c) => c.domain).join(', '))
    if (!(await confirm(t('nodes.cert_reissue_confirm', { v: label }), t('nodes.cert_reissue'), false))) return
    setBusyDomain(targetDomain || '*')
    const r = await act(() => post<{ detail?: string; certs?: CertInfo[] }>(`nodes/${node.id}/certs/renew`, { domain: targetDomain }), t('nodes.cert_reissued'))
    setBusyDomain(null)
    if (r) {
      if (r.certs) setLiveCerts(r.certs)
      onReload()
    }
  }

  const memTotal = hw?.memTotal || m?.memTotal || 0
  const memUsed = m?.memUsed ?? hw?.memUsed ?? 0
  const uptimeSec = inv.data?.live && os?.uptime ? os.uptime : m?.uptime || os?.uptime || 0
  const ifaceCount = allIfaces.length || (demo ? undefined : node.addresses.length) || undefined
  const loadNode = load7d.data?.nodes.find((x) => x.id === node.id) || load7d.data?.nodes[0]
  const availNode = avail7d.data?.nodes.find((x) => x.id === node.id) || avail7d.data?.nodes[0]

  return (
    <div>
      <div className="inspector-head">
        <div className="inspector-title">
          <button type="button" className="btn sm ghost" onClick={onBack}>← {t('common.nodes')}</button>
          <span className="flag">{node.flag || <Icon name="globe" size={20} />}</span>
          <div style={{ minWidth: 0 }}>
            <div className="row" style={{ gap: 8 }}>
              <h2>{node.name}</h2>
              <span className="muted mono small">{node.code}</span>
              <Badge color={st.color} dot>{st.label}</Badge>
              {!node.enabled && <Badge color="amber">{t('nodes.node_turned_off')}</Badge>}
              {node.local && <Badge>{t('nodes.on_the_panel_server')}</Badge>}
              {node.manual && <Badge>{t('nodes.manual_node')}</Badge>}
              {(node.templateTitles?.length ? node.templateTitles : node.templateTitle ? [node.templateTitle] : []).map((title) => (
                <Badge key={title}>{title}</Badge>
              ))}
              {node.templateOutdated && <Badge color="amber">{t('nodes.template_outdated_badge')}</Badge>}
              {node.configModified && <Badge>{t('nodes.config_modified_badge')}</Badge>}
              {node.warp?.enabled && (
                <Badge color="green" dot>
                  {node.warp.ruleMode === 'all' ? t('warp.badge_all') : t('warp.badge_rules', { count: node.warp.rulesCount })}
                </Badge>
              )}
            </div>
            <div className="row muted small" style={{ gap: 8, marginTop: 4 }}>
              {!demo && node.primaryIp && (
                <button
                  type="button"
                  className="ip-pill mono"
                  title={t('nodes.copy_ip')}
                  onClick={() => copyText(node.primaryIp!).then(() => toast(t('ui.copied')))}
                >
                  <span>{node.primaryIp}</span>
                  <Icon name="copy" size={12} />
                </button>
              )}
              <span>
                {demo
                  ? t('nodes.contact', { v: ago(node.lastSeenAt) }).replace(/^·\s*/, '')
                  : <>{node.domain || t('nodes.no_domain')}{' '}<Trans k="nodes.contact" v={{ v: ago(node.lastSeenAt) }} /></>}
                {uptimeSec > 0 ? ` · ${t('nodes.uptime').toLowerCase()} ${uptime(uptimeSec)}` : ''}
              </span>
            </div>
          </div>
        </div>
        <div className="row" style={{ gap: 8 }}>
          <button
            type="button"
            className="btn sm"
            disabled={refreshingInv}
            onClick={refreshInventory}
            title={snap ? (inv.data?.live ? t('nodes.inv_collected_live') : t('nodes.inv_collected_cached', { v: ago(snap.collectedAt) })) : undefined}
          >
            {refreshingInv ? <span className="spinner" /> : <Icon name="refresh" />} {t('nodes.inv_refresh')}
          </button>
          {actionsMenu && <Menu title={t('common.actions')} items={actionsMenu} />}
        </div>
      </div>

      {node.problems.length > 0 && (
        <div className="alert pink" style={{ marginBottom: 16 }}>
          <ul className="list-plain" style={{ color: 'inherit' }}>{node.problems.map((p, i) => <li key={i}>{demo ? scrubDemoText(p) : p}</li>)}</ul>
        </div>
      )}

      <Tabs
        value={tab}
        onChange={(v) => { if (v !== tab && confirmPageLeave()) switchTab(v as NodeDetailTab) }}
        items={[
          { id: 'system', label: t('nodes.tab_system') },
          { id: 'access', label: t('nodes.tab_access'), count: accessCount },
          { id: 'interfaces', label: t('nodes.tab_interfaces'), count: ifaceCount },
          { id: 'warp', label: t('nodes.tab_warp') },
          { id: 'settings', label: t('nodes.tab_settings') },
          ...(!node.manual ? [{ id: 'certs', label: t('nodes.certs_title'), count: certs.length }] : []),
          ...(eng || tab === 'xray' ? [{ id: 'xray', label: t('nodes.tab_xray_config'), count: node.inbounds.length || undefined }] : []),
        ]}
      />

      {tab === 'system' && (
        <div className="cards">
          {/* Compact live resource strip */}
          <div className="card node-live-strip">
            <div className="node-live-cell">
              <div className="row between">
                <span className="k">{t('nodes.inv_cpu')}</span>
                <b className="num">{m ? `${m.cpu.toFixed(1)}%` : hw ? t('nodes.inv_cpu_cores', { n: hw.cpuCores }) : '—'}</b>
              </div>
              {m && <Bar value={m.cpu} max={100} />}
              <div className="muted small ellipsis num" title={hw?.cpuModel || ''}>
                {hw ? `${t('nodes.inv_cpu_cores', { n: hw.cpuCores })}${m ? ` · load ${m.load1.toFixed(2)}` : ''}` : (m ? `load ${m.load1.toFixed(2)}` : '—')}
              </div>
            </div>

            <div className="node-live-cell">
              <div className="row between">
                <span className="k">{t('nodes.inv_ram')}</span>
                <b className="num">{memTotal ? `${Math.round((memUsed / memTotal) * 100)}%` : '—'}</b>
              </div>
              {memTotal > 0 && <Bar value={memUsed} max={memTotal} />}
              <div className="muted small num">
                {memTotal ? `${bytes(memUsed)} / ${bytes(memTotal)}` : '—'}
              </div>
            </div>

            <div className="node-live-cell">
              <div className="row between">
                <span className="k">{t('nodes.inv_disk_root', { mount: rootDisk?.mount || '/' })}</span>
                <b className="num">
                  {rootDisk && rootDisk.totalBytes > 0 ? `${Math.round((rootDisk.usedBytes / rootDisk.totalBytes) * 100)}%` : '—'}
                </b>
              </div>
              {rootDisk && rootDisk.totalBytes > 0 && <Bar value={rootDisk.usedBytes} max={rootDisk.totalBytes} />}
              <div className="muted small num">
                {rootDisk ? `${bytes(rootDisk.usedBytes)} / ${bytes(rootDisk.totalBytes)}` : '—'}
              </div>
            </div>

            <div className="node-live-cell">
              <div className="row between">
                <span className="k">{t('nodes.network')}</span>
                <b className="num">{m ? `${t('common.online').toLowerCase()}: ${m.online}` : '—'}</b>
              </div>
              <div className="num small" style={{ color: 'var(--on-surface)' }}>
                {m ? `↓ ${bps(m.rxBps)} · ↑ ${bps(m.txBps)}` : '—'}
              </div>
              <div className="muted small num">
                {t('nodes.today')}: {bytes(node.todayBytes)}
              </div>
            </div>
          </div>

          {/* Compact 7-day load statistics */}
          <div className="card">
            <div className="card-head nowrap">
              <div className="row" style={{ gap: 8 }}>
                <h3>{t('nodes.stats_7d_title')}</h3>
                {availNode && (
                  <a href="#/overview/servers/availability" className="badge-btn">
                    <Badge color={uptimeColor(availNode.uptimePct)} dot>
                      {t('nodes.stats_7d_uptime', { v: fmtUptime(availNode) })}
                      {availNode.totalOutages > 0 ? ` · ${t('nodes.stats_7d_outages', { n: availNode.totalOutages })}` : ''}
                    </Badge>
                  </a>
                )}
              </div>
              <a href="#/overview/servers/load" className="btn sm ghost nowrap">
                {t('nodes.stats_7d_open_servers')} <Icon name="expand" size={14} />
              </a>
            </div>
            {!load7d.data ? (
              <div className="card-pad"><Loading error={load7d.error} /></div>
            ) : !loadNode || loadNode.points.length === 0 ? (
              <div className="card-pad muted small">{t('serverload.no_data_for_the_period')}</div>
            ) : (
              <NodeLoadCharts n={loadNode} d={load7d.data} compact />
            )}
          </div>

          {inv.loading && !snap ? (
            <div className="card card-pad"><Loading error={inv.error} /></div>
          ) : !snap && inv.data && !inv.data.supported ? (
            <div className="alert amber">{t('nodes.inv_update_hint')}</div>
          ) : null}

          <div className="cols-2">
            <div className="card">
              <div className="card-head">
                <h3>{t('nodes.inv_os_card')}</h3>
                {snap && (
                  <span className="muted small">
                    {inv.data?.live ? t('nodes.inv_collected_live') : t('nodes.inv_collected_cached', { v: ago(snap.collectedAt) })}
                  </span>
                )}
              </div>
              <div className="card-pad">
                <div className="kv inv-kv">
                  {!demo && node.primaryIp && (
                    <>
                      <div className="k">{t('nodes.ip_address')}</div>
                      <div className="row" style={{ gap: 6 }}>
                        <button
                          type="button"
                          className="ip-pill mono"
                          title={t('nodes.copy_ip')}
                          onClick={() => copyText(node.primaryIp!).then(() => toast(t('ui.copied')))}
                        >
                          <span>{node.primaryIp}</span>
                          <Icon name="copy" size={12} />
                        </button>
                        {node.addresses.length > 1 && (
                          <button type="button" className="ip-pill" onClick={() => switchTab('interfaces')}>
                            {t('nodes.more_ips', { n: node.addresses.length - 1 })}
                          </button>
                        )}
                      </div>
                    </>
                  )}

                  <div className="k">{t('nodes.inv_os_distro')}</div>
                  <div><b>{os?.distro || '—'}</b></div>

                  <div className="k">{t('nodes.inv_os_kernel')}</div>
                  <div className="mono">{os?.kernel || '—'}</div>

                  <div className="k">{t('nodes.inv_os_arch')}</div>
                  <div className="mono">{os?.arch || '—'}</div>

                  <div className="k">{t('nodes.inv_os_age')}</div>
                  <div className="num">
                    {os?.installedAt ? (
                      <>
                        <b>{fmtOSAge(os.installedAt)}</b>
                        <span className="muted small"> · {t('nodes.inv_os_installed', { v: date(os.installedAt) })}</span>
                      </>
                    ) : '—'}
                  </div>

                  <div className="k">{t('nodes.uptime')}</div>
                  <div className="num">
                    {uptimeSec > 0 ? uptime(uptimeSec) : '—'}
                    {os?.bootedAt ? <span className="muted small"> · {t('nodes.inv_os_booted', { v: dateTime(os.bootedAt) })}</span> : null}
                  </div>

                  <div className="k">{t('nodes.inv_os_virt')}</div>
                  <div>{os?.virtualization ? <Badge>{os.virtualization}</Badge> : '—'}</div>

                  {!demo && (
                    <>
                      <div className="k">{t('nodes.inv_os_hostname')}</div>
                      <div className="mono">{os?.hostname || '—'}</div>
                    </>
                  )}

                  <div className="k">{t('nodes.inv_os_tz_ntp')}</div>
                  <div className="row" style={{ gap: 8 }}>
                    {os?.timezone && <span className="mono small">{os.timezone}</span>}
                    {os?.ntpSync !== undefined && (
                      <Badge color={os.ntpSync ? 'green' : 'amber'} dot>
                        {os.ntpSync ? t('nodes.inv_ntp_ok') : t('nodes.inv_ntp_no')}
                      </Badge>
                    )}
                    {!os?.timezone && os?.ntpSync === undefined && '—'}
                  </div>

                  <div className="k">{t('nodes.inv_sysctl')}</div>
                  <div className="mono small">
                    {os?.congestionControl || os?.qdisc ? (
                      <>
                        {os.congestionControl ? `cc=${os.congestionControl}` : ''}
                        {os.qdisc ? ` · qdisc=${os.qdisc}` : ''}
                        {os.tcpFastopen ? ` · tfo=${os.tcpFastopen}` : ''}
                      </>
                    ) : '—'}
                  </div>
                </div>
              </div>
            </div>

            <div className="card">
              <div className="card-head nowrap">
                <h3>{t('nodes.inv_hw_card')}</h3>
                <button type="button" className="btn sm ghost nowrap" onClick={() => switchTab('settings')}>
                  <Icon name="wallet" size={14} /> {t('nodes.billing_configure_btn')}
                </button>
              </div>
              <div className="card-pad">
                <div className="kv inv-kv">
                  <div className="k">{t('nodes.inv_cpu')}</div>
                  <div>
                    <div><b>{hw?.cpuModel || '—'}</b></div>
                    {hw && (
                      <div className="muted small num">
                        {t('nodes.inv_cpu_cores', { n: hw.cpuCores })}
                        {hw.cpuPhysical ? ` (${t('nodes.inv_cpu_phys', { n: hw.cpuPhysical })})` : ''}
                        {hw.cpuMhz ? ` · ${Math.round(hw.cpuMhz)} MHz` : ''}
                        {hw.cpuCache ? ` · L3 ${hw.cpuCache}` : ''}
                      </div>
                    )}
                  </div>

                  <div className="k">{t('nodes.inv_cpu_aes')}</div>
                  <div>
                    {hw ? (
                      <Badge color={hw.aesHardware ? 'green' : undefined}>
                        {hw.aesHardware ? t('nodes.inv_aes_yes') : t('nodes.inv_aes_no')}
                      </Badge>
                    ) : '—'}
                  </div>

                  <div className="k">{t('nodes.inv_load')}</div>
                  <div className="mono num">
                    {hw ? `${hw.load1.toFixed(2)} · ${hw.load5.toFixed(2)} · ${hw.load15.toFixed(2)}` : (m ? m.load1.toFixed(2) : '—')}
                  </div>

                  <div className="k">{t('nodes.inv_swap')}</div>
                  <div className="num">
                    {hw ? (hw.swapTotal > 0 ? `${bytes(hw.swapUsed)} / ${bytes(hw.swapTotal)}` : <span className="muted">{t('nodes.inv_swap_off')}</span>) : '—'}
                  </div>

                  {!demo && (hw?.vendor || hw?.product) && (
                    <>
                      <div className="k">{t('nodes.inv_platform')}</div>
                      <div>{[hw?.vendor, hw?.product].filter(Boolean).join(' · ')}</div>
                    </>
                  )}

                  <div className="k">{t('nodes.settings_billing_title')}</div>
                  <div className="row small" style={{ gap: 8 }}>
                    {!demo && node.provider && (
                      <a
                        className="provider-chip small"
                        href={node.provider.loginUrl || node.provider.url || '#/billing'}
                        target={node.provider.loginUrl || node.provider.url ? '_blank' : undefined}
                        rel="noreferrer"
                      >
                        <ProviderIcon p={node.provider} size={15} />
                        {node.provider.name}
                      </a>
                    )}
                    {billingNode && billingNode.cost > 0 && (
                      <span className="num">
                        {money(billingNode.cost)} {billingNode.currency}
                        <span className="muted"> / {fmtPeriodShort(billingNode.costEvery || 1, billingNode.costPeriod)}</span>
                      </span>
                    )}
                    {billingNode?.paidUntil ? (
                      <span className="num">
                        {date(billingNode.paidUntil)} · <PaidLeft ts={billingNode.paidUntil} />
                      </span>
                    ) : null}
                    {(!billingNode || (billingNode.cost <= 0 && !billingNode.paidUntil)) && (demo || !node.provider) && (
                      <span className="muted">{t('nodes.billing_not_configured')}</span>
                    )}
                  </div>

                  <div className="k">{t('nodes.inv_services')}</div>
                  <div className="mono small">
                    vynel {fmtVersion(node.agentVersion)} · Xray {node.xrayVersion || '—'}
                    {!node.manual && node.nginxVersion ? ` · nginx ${node.nginxVersion}` : !node.manual && node.caddyVersion ? ` · Caddy ${node.caddyVersion}` : ''}
                  </div>
                </div>
              </div>
            </div>
          </div>

          {disks.length > 0 && (
            <div className="card">
              <div className="card-head">
                <h3>{t('nodes.inv_disks_card')}</h3>
              </div>
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th>Mount</th>
                      <th>Device / FS</th>
                      <th style={{ minWidth: 180 }}>{t('nodes.disk_usage_col')}</th>
                      <th style={{ textAlign: 'right' }}>{t('nodes.inv_disk_free', { v: '' }).trim()}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {disks.map((d) => {
                      const pct = d.totalBytes ? Math.round((d.usedBytes / d.totalBytes) * 100) : 0
                      return (
                        <tr key={d.mount}>
                          <td className="mono">
                            <b>{d.mount}</b>
                            {d.kind && <> <Badge>{d.kind}</Badge></>}
                          </td>
                          <td className="mono small text-2">
                            {d.device || '—'}{d.fsType ? ` · ${d.fsType}` : ''}
                          </td>
                          <td>
                            <div className="row num" style={{ gap: 10, flexWrap: 'nowrap' }}>
                              <div style={{ flex: 1, minWidth: 90 }}><Bar value={d.usedBytes} max={d.totalBytes} /></div>
                              <span className="small text-2 nowrap">{bytes(d.usedBytes)} / {bytes(d.totalBytes)} ({pct}%)</span>
                            </div>
                          </td>
                          <td className="num nowrap" style={{ textAlign: 'right' }}>
                            {bytes(d.freeBytes)}
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          )}
        </div>
      )}

      {tab === 'access' && (
        <NodeAccessTab nodeId={node.id} onCountChange={setAccessCount} />
      )}

      {tab === 'interfaces' && (
        <div className="cards">
          {allIfaces.length > 0 ? (
            <div className="card">
              <div className="card-head">
                <div>
                  <h3>{t('nodes.ifaces_title')}</h3>
                  <div className="card-sub">{t('nodes.ifaces_sub')}</div>
                </div>
                {hasVirtualIfaces && (
                  <label className="check small">
                    <input type="checkbox" checked={showVirtual} onChange={(e) => setShowVirtual(e.target.checked)} />
                    <span>{t('nodes.ifaces_show_virtual')}</span>
                  </label>
                )}
              </div>
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('nodes.ifaces_col_name')}</th>
                      {!demo && <th>{t('nodes.ifaces_col_addrs')}</th>}
                      <th>{t('nodes.ifaces_col_link')}</th>
                      <th style={{ textAlign: 'right' }}>{t('nodes.ifaces_col_traffic')}</th>
                      <th style={{ textAlign: 'right' }}>{t('nodes.ifaces_col_errors')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {visibleIfaces.map((ifc: NodeNetInterface) => {
                      const errs = ifc.rxErrors + ifc.txErrors
                      const drops = ifc.rxDrops + ifc.txDrops
                      const speed = fmtLinkSpeed(ifc.speedMbps)
                      return (
                        <tr key={ifc.name}>
                          <td className="nowrap">
                            <div className="row" style={{ gap: 6 }}>
                              <b className="mono">{ifc.name}</b>
                              <Badge color={ifc.up ? 'green' : undefined} dot>{ifc.up ? 'UP' : 'DOWN'}</Badge>
                              {ifc.primary && <Badge color="green">{t('nodes.iface_primary')}</Badge>}
                              {ifc.kind === 'virtual' && <Badge>{t('nodes.iface_kind_virtual')}</Badge>}
                              {ifc.kind === 'loopback' && <Badge>{t('nodes.iface_kind_loopback')}</Badge>}
                            </div>
                          </td>
                          {!demo && (
                            <td>
                              {ifc.addresses.length === 0 ? (
                                <span className="muted small">—</span>
                              ) : (
                                <div className="row" style={{ gap: 6 }}>
                                  {ifc.addresses.map((addr) => {
                                    const plainIp = addr.split('/')[0]
                                    return (
                                      <button
                                        key={addr}
                                        type="button"
                                        className="chip static mono iface-addr-btn"
                                        title={t('ui.copy')}
                                        onClick={() => copyText(plainIp).then(() => toast(t('ui.copied')))}
                                      >
                                        {addr}
                                      </button>
                                    )
                                  })}
                                </div>
                              )}
                              {ifc.defaultGateway && (
                                <div className="muted small mono" style={{ marginTop: 4 }}>
                                  {t('nodes.iface_gateway', { v: ifc.defaultGateway })}
                                </div>
                              )}
                            </td>
                          )}
                          <td className="small">
                            <div className="num">
                              MTU {ifc.mtu}
                              {speed ? ` · ${speed}` : ''}
                            </div>
                            {!demo && ifc.mac && <div className="muted mono">{ifc.mac}</div>}
                          </td>
                          <td className="num nowrap" style={{ textAlign: 'right' }}>
                            <div>↓ {bytes(ifc.rxBytes)} · ↑ {bytes(ifc.txBytes)}</div>
                            <div className="muted small">
                              {t('nodes.iface_packets', { rx: ifc.rxPackets.toLocaleString(), tx: ifc.txPackets.toLocaleString() })}
                            </div>
                          </td>
                          <td className="num nowrap" style={{ textAlign: 'right' }}>
                            {errs + drops > 0 ? (
                              <Badge color="amber">err {errs} · drop {drops}</Badge>
                            ) : (
                              <span className="muted">0</span>
                            )}
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          ) : inv.loading ? (
            <div className="card card-pad"><Loading error={inv.error} /></div>
          ) : !inv.data?.supported ? (
            <div className="alert amber">{t('nodes.inv_update_hint')}</div>
          ) : null}

          {!demo && (
            <div className="card">
              <div className="card-head">
                <div>
                  <h3>{t('nodes.panel_addrs_title')}</h3>
                  <div className="card-sub">{t('nodes.panel_addrs_sub')}</div>
                </div>
              </div>
              <div className="card-pad">
                {node.addresses.length === 0 ? (
                  <div className="muted small">{t('settings.the_node_has_not_reported')}</div>
                ) : (
                  <div className="row" style={{ gap: 8 }}>
                    {node.addresses.map((a) => (
                      <button
                        key={a.id}
                        type="button"
                        className="chip static mono iface-addr-btn"
                        title={t('ui.copy')}
                        onClick={() => copyText(a.ip).then(() => toast(t('ui.copied')))}
                      >
                        <span>{a.ip}</span>
                        {a.interface && <span className="muted">· {a.interface}</span>}
                        {a.primary && <span className="miku-text">★</span>}
                        {!a.onInterface && <span className="amber-text">{t('nodes.not_on_the_interface')}</span>}
                      </button>
                    ))}
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      )}

      {tab === 'warp' && (
        <div className="card card-pad">
          <NodeWarpPanel node={node} onSaved={onReload} />
        </div>
      )}

      {tab === 'settings' && (
        <div className="settings-grid">
          <div className="card">
            <div className="card-head">
              <h3>{t('nodes.settings_general_title')}</h3>
            </div>
            <div className="card-pad">
              <form onSubmit={saveSettings}>
                <div className="row" style={{ justifyContent: 'space-between', padding: '12px 14px', marginBottom: 16, borderRadius: 'var(--shape-md)', background: 'var(--container-low)', border: '1px solid var(--outline-variant)' }}>
                  <label className="row" style={{ gap: 10, cursor: 'pointer', fontWeight: 500 }}>
                    <Switch checked={enabled} onChange={setEnabled} />
                    <span>{t('nodes.settings_enabled_label')}</span>
                  </label>
                  <Badge color={enabled ? 'green' : 'amber'}>{enabled ? t('nodes.node_turned_on') : t('nodes.node_turned_off')}</Badge>
                </div>

                <div className="grid2">
                  <Field label={t('common.name')}>
                    <input className="input" value={name} onChange={(e) => setName(e.target.value)} />
                  </Field>
                  <Field label={t('nodes.country_code')}>
                    <input className="input" maxLength={2} value={country} onChange={(e) => setCountry(e.target.value.toUpperCase())} />
                  </Field>
                </div>

                {!demo && (
                  <Field label={t('nodes.domain')} info={t('nodes.changing_the_domain_changes')}>
                    <input className="input" value={domain} onChange={(e) => setDomain(e.target.value)} />
                  </Field>
                )}

                {!node.manual && (
                  <Field
                    label={t('nodes.decoy_path')}
                    info={node.local ? t('nodes.decoy_path_local_info') : t('nodes.decoy_path_info')}
                    help={t('nodes.decoy_path_help')}
                  >
                    <input className="input mono" value={decoyPath} onChange={(e) => setDecoyPath(e.target.value)} placeholder="/var/www/site" />
                  </Field>
                )}

                <div className="row" style={{ justifyContent: 'flex-end', paddingTop: 4 }}>
                  <button type="submit" className="btn primary">
                    <Icon name="check" /> {t('common.save')}
                  </button>
                </div>
              </form>
            </div>
          </div>

          <div className="card">
            <div className="card-head nowrap">
              <div>
                <h3>{t('nodes.settings_billing_title')}</h3>
                <div className="card-sub">{t('nodes.settings_billing_sub')}</div>
              </div>
              <a href="#/nodes/billing" className="btn sm ghost nowrap">
                {t('nodes.settings_billing_open_all')} <Icon name="expand" size={14} />
              </a>
            </div>
            <div className="card-pad">
              {!billing.data ? (
                <Loading error={billing.error} onRetry={billing.reload} />
              ) : billingNode ? (
                <NodeBillingEditor
                  key={billingNode.id}
                  n={billingNode}
                  providers={billing.data.providers || []}
                  margin={billing.data.margin}
                  remindDays={billing.data.remindDays}
                  formId={`node-billing-inline-${node.id}`}
                  inlineSubmit
                  onSaved={() => {
                    setBillingDirty(false)
                    billing.reload()
                    onReload()
                  }}
                  onDirtyChange={setBillingDirty}
                  onProviderCreated={(provider) => {
                    billing.setData((data) => data && {
                      ...data,
                      providers: [...data.providers.filter((p) => p.id !== provider.id), provider],
                    })
                    void billing.reload()
                  }}
                />
              ) : (
                <div className="muted small">{t('nodes.billing_not_configured')}</div>
              )}
            </div>
          </div>
        </div>
      )}

      {tab === 'certs' && !node.manual && (
        <div className="card">
          <div className="card-head">
            <div>
              <h3>{t('nodes.certs_title')}</h3>
              {certs.length > 0 && <div className="card-sub">{t('nodes.certs_le_rate_hint')}</div>}
            </div>
            {canRenew && certs.length > 1 && (
              <button type="button" className="btn sm" disabled={busyDomain !== null} onClick={() => renewCerts('')}>
                {busyDomain === '*' ? <span className="spinner" /> : <Icon name="refresh" />} {t('nodes.cert_reissue_all')}
              </button>
            )}
          </div>
          <div className="card-pad">
            {!node.certsSupported && (
              <div className="alert amber" style={{ marginBottom: 14 }}>{t('nodes.certs_update_node_hint')}</div>
            )}
            {node.certsSupported && !node.local && !online && (
              <div className="alert amber" style={{ marginBottom: 14 }}>{t('nodes.certs_offline_hint')}</div>
            )}
            <CertsList certs={certs} canRenew={canRenew} busyDomain={busyDomain} onRenew={renewCerts} />
          </div>
        </div>
      )}

      {tab === 'xray' && (
        <NodeXrayConfigTab key={node.id} node={node} onEditHost={onEditHost} onReload={onReload} />
      )}
    </div>
  )
}

function NodeXrayConfigTab({
  node,
  onEditHost,
  onReload,
}: {
  node: Node
  onEditHost: (inb: Inbound) => void
  onReload: () => void
}) {
  const { demo } = useDemo()
  const eng = typeof useEngineer === 'function' ? useEngineer() : true
  const [showSecrets, setShowSecrets] = useState(false)
  const detail = useLoad<NodeXrayConfigDetail>(
    (signal) => get<NodeXrayConfigDetail>(`nodes/${node.id}/xray-config?secrets=${!demo && showSecrets ? 1 : 0}`, signal),
    [node.id, showSecrets, demo],
    0,
  )
  const [view, setView] = useState<'edit' | 'compiled' | 'nginx'>('edit')
  const [configText, setConfigText] = useState('')
  const [ports, setPorts] = useState<PortRule[]>([])
  const [dirty, setDirty] = useState(false)
  const [syntaxErr, setSyntaxErr] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [detecting, setDetecting] = useState(false)
  const [applyModal, setApplyModal] = useState<'template' | 'paste' | null>(null)
  const [pickerOpen, setPickerOpen] = useState(false)
  const [pickedTemplates, setPickedTemplates] = useState<Record<string, { templateId: string; templateTag: string }>>({})
  const act = useAction()
  const confirm = useConfirm()
  const revision = useRef(0)
  const savePending = useRef(false)
  useUnsavedChanges(dirty)
  const markEdited = () => {
    revision.current++
    setDirty(true)
  }

  useEffect(() => {
    if (!detail.data || dirty) return
    setConfigText(detail.data.configJson || '{\n  "inbounds": []\n}')
    setPorts(detail.data.ports || [])
    // Apply each loaded version once, so clearing dirty after a save cannot load the old version.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [detail.data])

  const inboundTags = useMemo(() => extractInboundTagsFromJson(configText), [configText])

  const saveConfig = async () => {
    if (demo || !detail.data || !dirty || syntaxErr || savePending.current) return
    const savedRevision = revision.current
    savePending.current = true
    setSaving(true)
    const activeTags = new Set(inboundTags)
    const inboundTemplates = Object.fromEntries(
      Object.entries(pickedTemplates).filter(([tag]) => activeTags.has(tag)),
    )
    const res = await act(
      () =>
        post(`nodes/${node.id}/xray-config/apply`, {
          configJson: configText,
          ports,
          ...(Object.keys(inboundTemplates).length > 0 ? { inboundTemplates } : {}),
        }),
      t('nodes.config_applied_ok'),
    )
    savePending.current = false
    setSaving(false)
    if (res !== undefined) {
      if (savedRevision === revision.current) {
        setPickedTemplates({})
        setDirty(false)
      }
      detail.reload()
      onReload()
    }
  }

  useLayoutEffect(() => {
    const h = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
        if (applyModal || pickerOpen || document.querySelector('.modal-back')) return
        e.preventDefault()
        if (dirty && !syntaxErr && !saving) void saveConfig()
      }
    }
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [node.id, demo, detail.data, dirty, syntaxErr, saving, configText, ports, pickedTemplates, applyModal, pickerOpen])

  const detectRules = async () => {
    setDetecting(true)
    const res = await act(() => post<AnalyzedConfig>('xray/analyze', { raw: configText, forTemplate: false }))
    setDetecting(false)
    if (res) {
      setPorts(res.ports || [])
      markEdited()
    }
  }

  const formatJson = () => {
    const p = parseObject(configText)
    if (!('error' in p) && p.value) {
      setConfigText(pretty(p.value))
      markEdited()
    }
  }

  if (!detail.data) return <div className="card card-pad"><Loading error={detail.error} /></div>
  const d = detail.data

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      {/* Action toolbar */}
      <div className="card card-pad" style={{ padding: '12px 16px' }}>
        <div className="row between" style={{ gap: 12, flexWrap: 'wrap' }}>
          <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
            {d.templateId ? (
              <>
                <span className="muted small">{t('common.template')}:</span>
                <b>{d.templateTitle || d.templateId}</b>
                {d.templateVersion ? <span className="muted mono small">v{d.templateVersion}</span> : null}
                {d.templateOutdated && (
                  <button
                    type="button"
                    className="btn sm"
                    onClick={() => setApplyModal('template')}
                  >
                    <Icon name="refresh" /> {t('nodes.update_from_template_btn', { v: d.latestTemplateVersion || '' })}
                  </button>
                )}
                {d.modified && <Badge>{t('nodes.config_modified_badge')}</Badge>}
              </>
            ) : d.templateTitles?.length ? (
              <>
                <span className="muted small">{t('nodes.templates_label')}:</span>
                {d.templateTitles.map((title) => <Badge key={title}>{title}</Badge>)}
                {d.modified && <Badge>{t('nodes.config_modified_badge')}</Badge>}
              </>
            ) : d.hasConfig ? (
              <span className="muted small">{t('nodes.custom_node_config_label')}</span>
            ) : (
              <span className="amber-text small">{t('nodes.no_xray_config_yet')}</span>
            )}
          </div>

          <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
            <button type="button" className="btn sm" onClick={() => setApplyModal('template')}>
              <Icon name="profiles" /> {t('nodes.apply_template_btn')}
            </button>
            {eng && (
              <button type="button" className="btn sm" onClick={() => setApplyModal('paste')}>
                <Icon name="code" /> {t('nodes.paste_config_btn')}
              </button>
            )}
            {eng && !demo && (
              <button type="button" className="btn sm" onClick={() => setPickerOpen(true)}>
                <Icon name="plus" /> {t('profiles.add_inbound_from_template')}
              </button>
            )}
            {eng && dirty && !demo && (
              <button
                type="button"
                className="btn sm ghost"
                disabled={saving || detail.loading}
                onClick={() => {
                  setConfigText(d.configJson || '{\n  "inbounds": []\n}')
                  setPorts(d.ports || [])
                  setPickedTemplates({})
                  setDirty(false)
                }}
              >
                {t('common.revert')}
              </button>
            )}
            {eng && (
              <button
                type="button"
                className="btn sm primary"
                disabled={demo || !dirty || !!syntaxErr || saving}
                onClick={saveConfig}
              >
                {saving ? <span className="spinner" /> : <Icon name="check" />} {t('common.save')}
              </button>
            )}
          </div>
        </div>
      </div>

      {d.lastError && <div className="alert pink">{demo ? scrubDemoText(d.lastError) : d.lastError}</div>}

      <div className={eng ? 'editor-split' : 'cards'}>
        {/* Left: node config.json / compiled xray / compiled nginx (Engineer mode) */}
        {eng && (
          <div className="card">
            <div className="card-head">
              <div className="seg sm">
                <button type="button" className={view === 'edit' ? 'on' : ''} onClick={() => setView('edit')}>
                  {t('nodes.node_config_json')}
                </button>
                <button type="button" className={view === 'compiled' ? 'on' : ''} onClick={() => setView('compiled')}>
                  {t('nodes.compiled_xray_on_node')}
                </button>
                <button type="button" className={view === 'nginx' ? 'on' : ''} onClick={() => setView('nginx')}>
                  nginx.conf
                </button>
              </div>
              <div className="row" style={{ gap: 8 }}>
                {view === 'edit' && !demo && (
                  <button type="button" className="btn sm ghost" onClick={formatJson}>
                    {t('nodes.format_json_btn')}
                  </button>
                )}
                {view === 'edit' && demo && (
                  <span className="muted small">{t('nodes.demo_hidden_readonly')}</span>
                )}
                {view === 'compiled' && !demo && (
                  <label className="check small">
                    <input
                      type="checkbox"
                      checked={showSecrets}
                      onChange={(e) => setShowSecrets(e.target.checked)}
                    />
                    <span>{t('nodes.show_keys_and_uuids')}</span>
                  </label>
                )}
                {d.revision && (
                  <span className="muted mono small">rev {d.revision.slice(0, 8)}</span>
                )}
              </div>
            </div>
            <div className="card-pad">
              {view === 'edit' ? (
                demo ? (
                  <CodeEditor
                    lang="json"
                    value={scrubDemoText(configText)}
                    readOnly
                    height="max(440px, calc(100vh - 340px))"
                  />
                ) : (
                  <>
                    <TokenBar />
                    <CodeEditor
                      lang="json"
                      value={configText}
                      onChange={(v) => {
                        setConfigText(v)
                        markEdited()
                      }}
                      onValidity={setSyntaxErr}
                      height="max(440px, calc(100vh - 340px))"
                    />
                    {syntaxErr && (
                      <div className="small pink-text" style={{ marginTop: 6 }}>
                        {syntaxErr}
                      </div>
                    )}
                  </>
                )
              ) : view === 'compiled' ? (
                <CodeEditor
                  lang="json"
                  value={demo ? scrubDemoText(d.compiledXray) : d.compiledXray}
                  readOnly
                  height="max(440px, calc(100vh - 340px))"
                />
              ) : (
                <pre className="code" style={{ maxHeight: 'calc(100vh - 340px)', fontSize: 12.5, lineHeight: 1.55 }}>
                  {demo ? scrubDemoText(d.compiledNginx) : d.compiledNginx}
                </pre>
              )}
            </div>
          </div>
        )}

        {/* Right: Ports & Forwarding + Node Needs + Subscription Endpoints */}
        <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          {eng && !demo && (
            <PortRulesEditor
              rules={ports}
              onChange={(next) => {
                setPorts(next)
                markEdited()
              }}
              inboundTags={inboundTags}
              needs={d.needs}
              onDetect={detectRules}
              detecting={detecting}
            />
          )}

          <NodeNeedsSummary needs={d.needs} checklist={d.checklist} />

          <div className="card">
            <div className="card-head">
              <h3>{t('nodes.subscription_endpoints')}</h3>
            </div>
            <div className="card-pad">
              {d.inbounds.length === 0 ? (
                <div className="muted small">{t('nodes.none_nothing_to_connect_to')}</div>
              ) : (
                d.inbounds.map((ep) => {
                  const fullInb = node.inbounds.find((x) => x.id === ep.nodeInboundId || x.tag === ep.tag)
                  return (
                    <div key={ep.tag} className="inb">
                      <div className="row between" style={{ gap: 8 }}>
                        <div>
                          <b className="mono">{ep.tag}</b>{' '}
                          <span className="muted small">
                            · {ep.protocol}/{ep.network}
                            {ep.security ? `/${ep.security}` : ''}
                          </span>
                          <div className="small text-2 mono num">
                            {demo ? `:${ep.port}` : `${ep.address}:${ep.port}${ep.sni ? ` · SNI ${ep.sni}` : ''}`}
                          </div>
                          <div className="small muted">
                            «{demo ? scrubDemoText(ep.remark) : ep.remark}»{ep.hidden ? t('nodes.hidden_from_subscriptions') : ''}
                          </div>
                        </div>
                        {ep.nodeInboundId ? (
                          <Switch
                            checked={ep.enabled}
                            onChange={(v) =>
                              act(
                                () => patch(`inbounds/${ep.nodeInboundId}/binding`, { enabled: v }),
                                v ? t('nodes.inbound_turned_on') : t('nodes.inbound_turned_off'),
                              ).then(() => {
                                detail.reload()
                                onReload()
                              })
                            }
                          />
                        ) : null}
                      </div>

                      {!demo && node.addresses.length > 1 && ep.nodeInboundId && (
                        <div className="grid2" style={{ gap: 8, marginTop: 8 }}>
                          <Field label={t('nodes.listen_ip')}>
                            <Select
                              className="input sm"
                              value={ep.listenAddressId || 0}
                              onChange={(e) => {
                                const lid = Number(e.target.value)
                                act(
                                  () =>
                                    patch(`inbounds/${ep.nodeInboundId}/binding`, {
                                      clearAddresses: true,
                                      ...(lid ? { listenAddressId: lid } : {}),
                                      ...(ep.egressAddressId ? { egressAddressId: ep.egressAddressId } : {}),
                                    }),
                                  t('common.saved'),
                                ).then(() => {
                                  detail.reload()
                                  onReload()
                                })
                              }}
                            >
                              <option value={0}>{t('common.all_addresses')}</option>
                              {node.addresses.map((a) => (
                                <option key={a.id} value={a.id}>
                                  {a.ip}
                                  {a.primary ? t('nodes.primary') : ''}
                                </option>
                              ))}
                            </Select>
                          </Field>
                          <Field label={t('nodes.exit_ip')}>
                            <Select
                              className="input sm"
                              value={ep.egressAddressId || 0}
                              onChange={(e) => {
                                const eid = Number(e.target.value)
                                act(
                                  () =>
                                    patch(`inbounds/${ep.nodeInboundId}/binding`, {
                                      clearAddresses: true,
                                      ...(ep.listenAddressId ? { listenAddressId: ep.listenAddressId } : {}),
                                      ...(eid ? { egressAddressId: eid } : {}),
                                    }),
                                  t('common.saved'),
                                ).then(() => {
                                  detail.reload()
                                  onReload()
                                })
                              }}
                            >
                              <option value={0}>{t('common.default')}</option>
                              {node.addresses.map((a) => (
                                <option key={a.id} value={a.id}>
                                  {a.ip}
                                </option>
                              ))}
                            </Select>
                          </Field>
                        </div>
                      )}

                      {!demo && ep.sampleLink && (
                        <div style={{ marginTop: 8 }}>
                          <CopyField value={ep.sampleLink} />
                        </div>
                      )}

                      <div className="row" style={{ marginTop: 8, gap: 6, flexWrap: 'wrap' }}>
                        {fullInb && (
                          <button type="button" className="btn sm" onClick={() => onEditHost(fullInb)}>
                            <Icon name="edit" /> {t('nodes.connection_point')}
                          </button>
                        )}
                        {ep.hasRealityKey && ep.nodeInboundId && (
                          <button
                            type="button"
                            className="btn sm ghost"
                            onClick={async () => {
                              if (await confirm(t('nodes.generate_new_reality_keys_and'), t('nodes.generate'))) {
                                act(() => post(`inbounds/${ep.nodeInboundId}/rekey`), t('nodes.keys_updated')).then(() => {
                                  detail.reload()
                                  onReload()
                                })
                              }
                            }}
                          >
                            <Icon name="key" /> {t('nodes.new_keys')}
                          </button>
                        )}
                        {d.inbounds.length > 1 && ep.nodeInboundId ? (
                          <button
                            type="button"
                            className="btn sm ghost"
                            onClick={async () => {
                              if (await confirm(<><Trans k="nodes.delete_inbound_confirm" v={{ tag: ep.tag }} /></>, t('common.delete'))) {
                                act(() => del(`inbounds/${ep.nodeInboundId}`), t('nodes.inbound_deleted')).then((r) => {
                                  if (r !== undefined) {
                                    setPickedTemplates({})
                                    setDirty(false)
                                    detail.reload()
                                    onReload()
                                  }
                                })
                              }
                            }}
                          >
                            <Icon name="trash" /> {t('common.delete')}
                          </button>
                        ) : null}
                      </div>
                    </div>
                  )
                })
              )}
            </div>
          </div>
        </div>
      </div>

      {applyModal && (
        <NodeConfigApplyModal
          node={node}
          initialMode={applyModal}
          initialTemplateId={d.templateId}
          onClose={() => setApplyModal(null)}
          onApplied={() => {
            setPickedTemplates({})
            setDirty(false)
            detail.reload()
            onReload()
          }}
        />
      )}

      {pickerOpen && (
        <InboundPickerModal
          onClose={() => setPickerOpen(false)}
          onPick={(inbObj, inbPorts, source) => {
            const merged = mergeInboundIntoConfig(configText, ports, inbObj, inbPorts)
            setConfigText(merged.configJson)
            setPorts(merged.ports)
            if (source) {
              setPickedTemplates((prev) => ({ ...prev, [merged.tag]: source }))
            }
            markEdited()
            setView('edit')
          }}
        />
      )}
    </div>
  )
}
