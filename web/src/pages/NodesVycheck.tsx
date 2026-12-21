import { Fragment, useEffect, useMemo, useState } from 'react'
import {
  get,
  post,
  VycheckBatchView,
  VycheckFamily,
  VycheckMode,
  VycheckMTRTarget,
  VycheckNodeRow,
  VycheckReport,
  VycheckServiceResult,
  VycheckStackReport,
} from '../api'
import { ago, bytes } from '../format'
import { lang, t } from '../i18n'
import { scrubDemoText, useDemo } from '../mode'
import { Badge, CopyField, Empty, Icon, Loading, useAction, useLoad, useToast } from '../ui'

const KEY_SERVICES = ['chatgpt', 'openai', 'claude', 'gemini', 'youtube', 'netflix', 'google_captcha']

function pickPrimaryStack(rep?: VycheckReport): VycheckStackReport | undefined {
  if (!rep) return undefined
  if (rep.ipv4?.online) return rep.ipv4
  if (rep.ipv6?.online) return rep.ipv6
  return rep.ipv4 || rep.ipv6
}

function fmtDurationSec(sec: number): string {
  const s = Math.max(0, Math.floor(sec))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  const r = s % 60
  return `${m}m ${r}s`
}

function fmtMs(v?: number): string {
  if (v === undefined || v === null || v <= 0) return '—'
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ms`
}

function fmtMbps(v?: number): string {
  if (!v || v <= 0) return '—'
  return v >= 100 ? `${Math.round(v)}` : v.toFixed(1)
}

function maskIpForDemo(ip?: string, demo?: boolean): string {
  if (!ip) return '—'
  if (!demo) return ip
  if (ip.includes(':')) return '2001:db8::*'
  const parts = ip.split('.')
  if (parts.length === 4) return `${parts[0]}.${parts[1]}.*.*`
  return '***'
}

function stateBadge(row: VycheckNodeRow, nowSec: number): { color?: string; label: string; spinning?: boolean } {
  const elapsed = row.startedAt ? Math.max(0, (row.finishedAt || nowSec) - row.startedAt) : 0
  switch (row.state) {
    case 'queued':
      return { color: 'amber', label: t('nodes.vycheck_state_queued'), spinning: true }
    case 'downloading':
      return {
        color: 'amber',
        label: `${t('nodes.vycheck_state_downloading')} · ${fmtDurationSec(elapsed)}`,
        spinning: true,
      }
    case 'running':
      return {
        color: 'amber',
        label: `${t('nodes.vycheck_state_running')} · ${fmtDurationSec(elapsed)}`,
        spinning: true,
      }
    case 'done': {
      const dur = row.report?.duration_ms ? `${(row.report.duration_ms / 1000).toFixed(1)}s` : fmtDurationSec(elapsed)
      return { color: 'green', label: `${t('nodes.vycheck_state_done')} · ${dur}` }
    }
    case 'error':
      return { color: 'red', label: t('nodes.vycheck_state_error') }
    case 'canceled':
      return { color: 'amber', label: t('nodes.vycheck_state_canceled') }
    case 'offline':
      return { label: t('nodes.vycheck_state_offline') }
    case 'unsupported':
      return { color: 'amber', label: t('nodes.vycheck_state_unsupported') }
    default:
      if (!row.online) return { label: t('nodes.vycheck_state_offline') }
      if (!row.supported) return { color: 'amber', label: t('nodes.vycheck_state_unsupported') }
      return { label: '—' }
  }
}

function modeLabel(m?: string): string {
  if (m === 'med') return t('nodes.vycheck_mode_med')
  if (m === 'full') return t('nodes.vycheck_mode_full')
  return t('nodes.vycheck_mode_min')
}

function modeDesc(m: VycheckMode): string {
  if (m === 'med') return t('nodes.vycheck_mode_med_desc')
  if (m === 'full') return t('nodes.vycheck_mode_full_desc')
  return t('nodes.vycheck_mode_min_desc')
}

function familyLabel(f?: string): string {
  if (f === 'v4') return t('nodes.vycheck_family_v4')
  if (f === 'v6') return t('nodes.vycheck_family_v6')
  return t('nodes.vycheck_family_both')
}

function ruVerdictBadge(verdict?: string): { color?: string; label: string } {
  switch (verdict) {
    case 'ok':
      return { color: 'green', label: t('nodes.vycheck_ru_ok') }
    case 'partial':
      return { color: 'amber', label: t('nodes.vycheck_ru_partial') }
    case 'blocked_ru':
      return { color: 'red', label: t('nodes.vycheck_ru_blocked') }
    case 'registry_warn':
      return { color: 'amber', label: t('nodes.vycheck_ru_registry') }
    case 'closed_firewall':
    case 'port_closed':
      return { label: t('nodes.vycheck_ru_closed') }
    default:
      return { label: verdict || '—' }
  }
}

function riskColor(level?: string): string | undefined {
  switch ((level || '').toLowerCase()) {
    case 'low':
      return 'green'
    case 'medium':
      return 'amber'
    case 'high':
    case 'critical':
      return 'red'
    default:
      return undefined
  }
}

function serviceColor(state?: string): string | undefined {
  switch (state) {
    case 'available':
      return 'green'
    case 'restricted':
    case 'challenged':
      return 'amber'
    case 'blocked':
      return 'red'
    default:
      return undefined
  }
}

function mtrVerdictColor(verdict?: string): string | undefined {
  switch (verdict) {
    case 'direct':
    case 'peered':
      return 'green'
    case 'transit':
      return 'amber'
    case 'detour':
    case 'intercepted':
    case 'unreachable':
      return 'red'
    default:
      return undefined
  }
}

function pickBestSpeed(rep?: VycheckReport, group?: string): { down: number; up: number } | null {
  const nodes = rep?.speedtest?.nodes
  if (!nodes || nodes.length === 0) return null
  const matching = nodes.filter((n) => n.status === 'ok' && (!group || n.region_group === group))
  if (matching.length === 0) return null
  let best = matching[0]
  for (const n of matching) {
    if (n.download_mbps > best.download_mbps) best = n
  }
  return { down: best.download_mbps, up: best.upload_mbps }
}

function pickKeyServices(services?: VycheckServiceResult[]): { key: VycheckServiceResult[]; avail: number; total: number } {
  if (!services || services.length === 0) return { key: [], avail: 0, total: 0 }
  const avail = services.filter((s) => s.state === 'available').length
  const byId = new Map<string, VycheckServiceResult>()
  for (const s of services) {
    byId.set(s.id.toLowerCase(), s)
  }
  const picked: VycheckServiceResult[] = []
  for (const id of KEY_SERVICES) {
    const found = byId.get(id)
    if (found) picked.push(found)
    if (picked.length >= 4) break
  }
  if (picked.length === 0) {
    picked.push(...services.slice(0, 4))
  }
  return { key: picked, avail, total: services.length }
}

export function NodesVycheck() {
  const { demo } = useDemo()
  const act = useAction()
  const toast = useToast()

  const [pollMs, setPollMs] = useState(15000)
  const batch = useLoad<VycheckBatchView>(
    () => get<VycheckBatchView>('nodes/vycheck'),
    [],
    pollMs,
    { cacheKey: 'nodes-vycheck', staleTimeMs: 2000 },
  )

  const data = batch.data
  const running = !!data?.running

  useEffect(() => {
    setPollMs(running ? 2000 : 15000)
  }, [running])

  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000))
  useEffect(() => {
    if (!running) return
    const id = setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 1000)
    return () => clearInterval(id)
  }, [running])

  const [mode, setMode] = useState<VycheckMode>('min')
  const [family, setFamily] = useState<VycheckFamily>('both')
  const [selectedIds, setSelectedIds] = useState<number[] | null>(null)
  const [detailNodeId, setDetailNodeId] = useState<number | null>(null)
  const [busy, setBusy] = useState(false)

  const nodes = useMemo(() => data?.nodes || [], [data])

  useEffect(() => {
    if (!data) return
    if (data.runId && (data.mode === 'min' || data.mode === 'med' || data.mode === 'full')) {
      setMode(data.mode)
    }
    if (data.runId && (data.family === 'both' || data.family === 'v4' || data.family === 'v6')) {
      setFamily(data.family)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [data?.runId])

  const effectiveSelected = useMemo(() => {
    if (selectedIds !== null) return new Set(selectedIds)
    const defaults = nodes.filter((n) => n.enabled && n.online && n.supported).map((n) => n.nodeId)
    if (defaults.length > 0) return new Set(defaults)
    return new Set(nodes.filter((n) => n.enabled).map((n) => n.nodeId))
  }, [nodes, selectedIds])

  const toggleNode = (id: number) => {
    const next = new Set(effectiveSelected)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    setSelectedIds(Array.from(next))
  }

  const selectAllOnline = () => {
    setSelectedIds(nodes.filter((n) => n.online && n.supported).map((n) => n.nodeId))
  }

  const selectAll = () => {
    setSelectedIds(nodes.map((n) => n.nodeId))
  }

  const startRun = async () => {
    const ids = Array.from(effectiveSelected)
    if (ids.length === 0) {
      toast(t('nodes.vycheck_pick_at_least_one'), true)
      return
    }
    setBusy(true)
    const res = await act(() =>
      post<VycheckBatchView>('nodes/vycheck', {
        mode,
        family,
        lang: lang(),
        nodeIds: ids,
      }),
    )
    setBusy(false)
    if (res) {
      batch.setData(res)
      setPollMs(res.running ? 2000 : 15000)
    }
  }

  const cancelRun = async () => {
    setBusy(true)
    const res = await act(() => post<VycheckBatchView>('nodes/vycheck/cancel'), t('nodes.vycheck_canceled_toast'))
    setBusy(false)
    if (res) {
      batch.setData(res)
      setPollMs(15000)
    }
  }

  const exportJSON = () => {
    if (!data) return
    const payload = demo
      ? {
          ...data,
          nodes: data.nodes.map((n) => ({
            ...n,
            primaryIp: n.primaryIp ? maskIpForDemo(n.primaryIp, true) : undefined,
          })),
        }
      : data
    const blob = new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `vycheck-${data.runId || 'report'}.json`
    a.click()
    URL.revokeObjectURL(url)
  }

  const stats = useMemo(() => {
    const included = nodes.filter((n) => n.included)
    let done = 0
    let errors = 0
    let findings = 0
    let drifts = 0
    let ruProblems = 0
    let hasSpeedOrKernel = false
    let hasHW = false
    for (const n of included) {
      if (n.state === 'done') done++
      if (n.state === 'error') errors++
      const rep = n.report
      if (!rep) continue
      if (rep.findings) {
        findings += rep.findings.filter((f) => f.severity === 'alert' || f.severity === 'warn').length
      }
      if (rep.ipv4?.google_geo?.drift_detected || rep.ipv6?.google_geo?.drift_detected) drifts++
      const st = pickPrimaryStack(rep)
      if (st?.ru_access && (st.ru_access.verdict === 'blocked_ru' || st.ru_access.verdict === 'partial' || st.ru_access.cheburcheck?.blocked)) {
        ruProblems++
      }
      if (rep.kernel_net || (rep.speedtest?.nodes && rep.speedtest.nodes.length > 0)) hasSpeedOrKernel = true
      if (rep.hwbench) hasHW = true
    }
    return { total: included.length, done, errors, findings, drifts, ruProblems, hasSpeedOrKernel, hasHW }
  }, [nodes])

  const showNetworkCols = data?.mode === 'med' || data?.mode === 'full' || stats.hasSpeedOrKernel
  const showHWCol = data?.mode === 'full' || stats.hasHW

  const detailNode = useMemo(
    () => (detailNodeId != null ? nodes.find((n) => n.nodeId === detailNodeId) || null : null),
    [nodes, detailNodeId],
  )

  const modeTimeoutLabel = (m: VycheckMode) => {
    if (m === 'med') return t('nodes.vycheck_timeout_40m')
    if (m === 'full') return t('nodes.vycheck_timeout_60m')
    return t('nodes.vycheck_timeout_15m')
  }

  if (!data && batch.loading) {
    return (
      <div className="card card-pad">
        <Loading error={batch.error} onRetry={batch.reload} />
      </div>
    )
  }

  if (batch.error && !data) {
    return (
      <div className="card card-pad">
        <Loading error={batch.error} onRetry={batch.reload} />
      </div>
    )
  }

  if (nodes.length === 0) {
    return (
      <div className="card">
        <Empty>{t('nodes.no_nodes')}</Empty>
      </div>
    )
  }

  const displayedNodes = data?.runId ? nodes.filter((n) => n.included) : nodes

  return (
    <div className="cards">
      {/* Control card */}
      <div className="card">
        <div className="card-head">
          <div>
            <h3>{t('nodes.vycheck_title')}</h3>
            <div className="muted small" style={{ marginTop: 2 }}>{t('nodes.vycheck_subtitle')}</div>
          </div>
          <div className="row" style={{ gap: 8 }}>
            <button type="button" className="btn sm ghost" onClick={batch.reload} title={t('nodes.inv_refresh')} aria-label={t('nodes.inv_refresh')}>
              <Icon name="refresh" size={14} />
            </button>
            {data?.runId && (
              <button type="button" className="btn sm" onClick={exportJSON}>
                <Icon name="download" size={14} /> {t('nodes.vycheck_export_json')}
              </button>
            )}
            {running ? (
              <button type="button" className="btn sm danger" disabled={busy} onClick={cancelRun}>
                {busy ? <span className="spinner" /> : <Icon name="close" size={14} />} {t('nodes.vycheck_stop')}
              </button>
            ) : (
              <button
                type="button"
                className="btn sm primary"
                disabled={busy || effectiveSelected.size === 0}
                onClick={startRun}
              >
                {busy ? <span className="spinner" /> : <Icon name="search" size={14} />} {t('nodes.vycheck_run')}
              </button>
            )}
          </div>
        </div>

        <div className="card-pad">
          <div className="vycheck-controls">
            <div>
              <div className="k small muted" style={{ marginBottom: 6 }}>{t('nodes.vycheck_mode_label')}</div>
              <div className="vycheck-seg">
                {(['min', 'med', 'full'] as VycheckMode[]).map((m) => (
                  <button
                    key={m}
                    type="button"
                    className={mode === m ? 'active' : ''}
                    disabled={running}
                    onClick={() => setMode(m)}
                  >
                    {modeLabel(m)}
                  </button>
                ))}
              </div>
            </div>

            <div>
              <div className="k small muted" style={{ marginBottom: 6 }}>{t('nodes.vycheck_family_label')}</div>
              <div className="vycheck-seg">
                {(['both', 'v4', 'v6'] as VycheckFamily[]).map((f) => (
                  <button
                    key={f}
                    type="button"
                    className={family === f ? 'active' : ''}
                    disabled={running}
                    onClick={() => setFamily(f)}
                  >
                    {familyLabel(f)}
                  </button>
                ))}
              </div>
            </div>

            <div className="muted small" style={{ maxWidth: 460 }}>
              <div>{modeDesc(mode)}</div>
              <div className="num" style={{ marginTop: 2 }}>{t('nodes.vycheck_timeout_hint', { v: modeTimeoutLabel(mode) })}</div>
            </div>
          </div>

          <div className="row between" style={{ marginTop: 14, gap: 8, flexWrap: 'wrap' }}>
            <span className="small muted">
              {t('nodes.vycheck_nodes_selected', { n: effectiveSelected.size, total: nodes.length })}
            </span>
            <div className="row" style={{ gap: 6 }}>
              <button type="button" className="btn sm ghost" disabled={running} onClick={selectAllOnline}>
                {t('nodes.vycheck_pick_online')}
              </button>
              <button type="button" className="btn sm ghost" disabled={running} onClick={selectAll}>
                {t('nodes.vycheck_pick_all')}
              </button>
            </div>
          </div>

          <div className="vycheck-node-picks">
            {nodes.map((n) => {
              const checked = effectiveSelected.has(n.nodeId)
              const dim = !n.online || !n.supported
              return (
                <label
                  key={n.nodeId}
                  className={`vycheck-pick${checked ? ' selected' : ''}${dim ? ' dim' : ''}`}
                  title={!n.online ? t('nodes.vycheck_state_offline') : !n.supported ? t('nodes.vycheck_state_unsupported') : undefined}
                >
                  <input
                    type="checkbox"
                    checked={checked}
                    disabled={running}
                    onChange={() => toggleNode(n.nodeId)}
                  />
                  <span>{n.flag || '•'}</span>
                  <span>{n.name}</span>
                  <span className="muted mono small">{n.code}</span>
                  {!n.online && <Badge>{t('nodes.vycheck_state_offline')}</Badge>}
                  {n.online && !n.supported && <Badge color="amber">{t('nodes.vycheck_agent_old_short')}</Badge>}
                </label>
              )
            })}
          </div>
        </div>
      </div>

      {/* Summary strip when a run exists */}
      {data?.runId && (
        <div className="card node-live-strip">
          <div className="node-live-cell">
            <div className="row between">
              <span className="k">{t('nodes.vycheck_summary_progress')}</span>
              <b className="num">{stats.done} / {stats.total}</b>
            </div>
            <div className="muted small num">
              {running
                ? `${t('nodes.vycheck_running_elapsed', { v: fmtDurationSec(data.startedAt ? nowSec - data.startedAt : 0) })}`
                : data.finishedAt
                  ? t('nodes.vycheck_finished_ago', { v: ago(data.finishedAt) })
                  : '—'}
              {stats.errors > 0 ? ` · ${t('nodes.vycheck_errors_count', { n: stats.errors })}` : ''}
            </div>
          </div>

          <div className="node-live-cell">
            <div className="row between">
              <span className="k">{t('nodes.vycheck_summary_findings')}</span>
              <b className="num">{stats.findings}</b>
            </div>
            <div className="muted small">
              {stats.findings > 0 ? t('nodes.vycheck_findings_attention') : t('nodes.vycheck_findings_clean')}
            </div>
          </div>

          <div className="node-live-cell">
            <div className="row between">
              <span className="k">{t('nodes.vycheck_summary_google_drift')}</span>
              <b className="num">{stats.drifts}</b>
            </div>
            <div className="muted small">
              {stats.drifts > 0 ? t('nodes.vycheck_drift_detected_short') : t('nodes.vycheck_drift_none')}
            </div>
          </div>

          <div className="node-live-cell">
            <div className="row between">
              <span className="k">{t('nodes.vycheck_summary_ru')}</span>
              <b className="num">{stats.ruProblems}</b>
            </div>
            <div className="muted small">
              {stats.ruProblems > 0 ? t('nodes.vycheck_ru_issues_short') : t('nodes.vycheck_ru_ok_short')}
            </div>
          </div>
        </div>
      )}

      {/* Comparison table */}
      <div className="card">
        <div className="card-head">
          <div className="row" style={{ gap: 8 }}>
            <h3>{t('nodes.vycheck_results_title')}</h3>
            {data?.runId && (
              <Badge color={running ? 'amber' : 'green'} dot>
                {modeLabel(data.mode)} · {familyLabel(data.family)}
              </Badge>
            )}
          </div>
          {data?.runId && (
            <span className="muted small">{t('nodes.vycheck_click_row_hint')}</span>
          )}
        </div>

        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>{t('nodes.vycheck_col_node')}</th>
                <th>{t('nodes.vycheck_col_status')}</th>
                <th>{t('nodes.vycheck_col_geo')}</th>
                <th>{t('nodes.vycheck_col_ru')}</th>
                <th>{t('nodes.vycheck_col_reputation')}</th>
                <th>{t('nodes.vycheck_col_services')}</th>
                <th>{t('nodes.vycheck_col_network')}</th>
                {showHWCol && <th>{t('nodes.vycheck_col_hw')}</th>}
              </tr>
            </thead>
            <tbody>
              {displayedNodes.map((row) => {
                const st = stateBadge(row, nowSec)
                const rep = row.report
                const stack = pickPrimaryStack(rep)
                const svcs = pickKeyServices(stack?.services)
                const euSpeed = pickBestSpeed(rep, 'EU')
                const ruSpeed = pickBestSpeed(rep, 'RU')
                const isSelected = detailNodeId === row.nodeId
                const canInspect = !!rep

                return (
                  <tr
                    key={row.nodeId}
                    className={`${canInspect ? 'vycheck-row-clickable' : ''}${isSelected ? ' vycheck-row-selected' : ''}`}
                    onClick={() => {
                      if (!canInspect) return
                      setDetailNodeId(isSelected ? null : row.nodeId)
                    }}
                  >
                    <td>
                      <div className="row" style={{ gap: 6 }}>
                        <span>{row.flag || <Icon name="globe" size={14} />}</span>
                        <div>
                          <div>
                            <b>{row.name}</b> <span className="muted mono small">{row.code}</span>
                          </div>
                          <div className="muted mono small">
                            {maskIpForDemo(stack?.identity?.ip || row.primaryIp, demo)}
                            {stack?.identity?.asn ? ` · AS${stack.identity.asn}` : ''}
                          </div>
                        </div>
                      </div>
                    </td>

                    <td>
                      <div className="row" style={{ gap: 6 }}>
                        {st.spinning && <span className="spinner" />}
                        <Badge color={st.color} dot={!st.spinning && !!st.color}>{st.label}</Badge>
                      </div>
                      {row.error && (
                        <div className="small pink-text" style={{ marginTop: 4, maxWidth: 260 }}>
                          {demo ? scrubDemoText(row.error) : row.error}
                        </div>
                      )}
                      {row.vycheckVersion && !row.error && (
                        <div className="muted mono small" style={{ marginTop: 2 }}>{row.vycheckVersion}</div>
                      )}
                    </td>

                    <td>
                      {stack ? (
                        <div>
                          <div className="row" style={{ gap: 4, flexWrap: 'wrap' }}>
                            <b className="mono">{stack.geo.country || '—'}</b>
                            {stack.geo.total_answered > 0 && (
                              <span className="muted small num">{stack.geo.agree_count}/{stack.geo.total_answered}</span>
                            )}
                            {stack.geo.matches_expected === false && (
                              <Badge color="amber">{t('nodes.vycheck_mismatch')}</Badge>
                            )}
                          </div>
                          <div className="row small" style={{ gap: 4, marginTop: 3, flexWrap: 'wrap' }}>
                            <span className="muted">Google:</span>
                            <span className="mono">{stack.google_geo.primary_country || '—'}</span>
                            {stack.google_geo.ggc_iata && <span className="muted mono">({stack.google_geo.ggc_iata})</span>}
                            {stack.google_geo.drift_detected && (
                              <Badge color="red">Drift</Badge>
                            )}
                          </div>
                        </div>
                      ) : <span className="muted">—</span>}
                    </td>

                    <td>
                      {stack?.ru_access ? (
                        <div>
                          <div className="row" style={{ gap: 4, flexWrap: 'wrap' }}>
                            <Badge color={ruVerdictBadge(stack.ru_access.verdict).color} dot>
                              {ruVerdictBadge(stack.ru_access.verdict).label}
                            </Badge>
                            {stack.ru_access.cheburcheck?.rkn_listed && <Badge color="red">RKN</Badge>}
                          </div>
                          {stack.ru_access.ru_total > 0 && (
                            <div className="muted small num" style={{ marginTop: 3 }}>
                              RU {stack.ru_access.ru_open}/{stack.ru_access.ru_total}
                            </div>
                          )}
                        </div>
                      ) : <span className="muted">—</span>}
                    </td>

                    <td>
                      {stack?.reputation ? (
                        <div>
                          <div className="row" style={{ gap: 4, flexWrap: 'wrap' }}>
                            <Badge color={riskColor(stack.reputation.risk_level)}>
                              {stack.reputation.space_type || '—'}
                            </Badge>
                            <span className="num small">{stack.reputation.risk_score}/100</span>
                          </div>
                          {stack.reputation.dnsbl && (
                            <div className="muted small num" style={{ marginTop: 3 }}>
                              DNSBL: {stack.reputation.dnsbl.listed > 0
                                ? <span className="pink-text">{stack.reputation.dnsbl.listed}/{stack.reputation.dnsbl.checked}</span>
                                : `0/${stack.reputation.dnsbl.checked}`}
                            </div>
                          )}
                        </div>
                      ) : <span className="muted">—</span>}
                    </td>

                    <td>
                      {svcs.total > 0 ? (
                        <div>
                          <div className="vycheck-svc-chips">
                            {svcs.key.map((s) => (
                              <Badge key={s.id} color={serviceColor(s.state)}>
                                {s.name}{s.region ? ` ${s.region}` : ''}
                              </Badge>
                            ))}
                          </div>
                          <div className="muted small num" style={{ marginTop: 3 }}>
                            {svcs.avail}/{svcs.total} {t('nodes.vycheck_services_ok')}
                          </div>
                        </div>
                      ) : <span className="muted">—</span>}
                    </td>

                    <td className="num">
                      {stack?.mtr || rep?.kernel_net || euSpeed || ruSpeed ? (
                        <div>
                          {stack?.mtr && (
                            <div className="small">
                              MTR <b>{stack.mtr.score}</b> · {fmtMs(stack.mtr.median_rtt_ms)}
                            </div>
                          )}
                          {showNetworkCols && rep?.kernel_net && (
                            <div className="row small" style={{ gap: 4, marginTop: 3, flexWrap: 'wrap' }}>
                              <Badge color={rep.kernel_net.bbr_enabled && rep.kernel_net.fq_enabled ? 'green' : 'amber'}>
                                {rep.kernel_net.congestion_control || '?'}/{rep.kernel_net.default_qdisc || '?'}
                              </Badge>
                            </div>
                          )}
                          {(euSpeed || ruSpeed) && (
                            <div className="muted small" style={{ marginTop: 3 }}>
                              {euSpeed ? `EU ↓${fmtMbps(euSpeed.down)} ↑${fmtMbps(euSpeed.up)}` : ''}
                              {euSpeed && ruSpeed ? ' · ' : ''}
                              {ruSpeed ? `RU ↓${fmtMbps(ruSpeed.down)} ↑${fmtMbps(ruSpeed.up)}` : ''}
                            </div>
                          )}
                        </div>
                      ) : <span className="muted">—</span>}
                    </td>

                    {showHWCol && (
                      <td className="num">
                        {rep?.hwbench ? (
                          <div className="small">
                            <div>
                              <b>{rep.hwbench.estimated_core_pct}%</b> CPU
                              <span className="muted"> · st {rep.hwbench.cpu_steal_pct.toFixed(1)}%</span>
                            </div>
                            <div className="muted" style={{ marginTop: 2 }}>
                              AES {rep.hwbench.aes128_gcm_single_gbps.toFixed(1)} Gbps
                              {rep.hwbench.disk_blocks?.[0] ? ` · 4K ${Math.round(rep.hwbench.disk_blocks[0].total_iops)} IOPS` : ''}
                            </div>
                          </div>
                        ) : <span className="muted">—</span>}
                      </td>
                    )}
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      </div>

      {/* Detailed report drawer/card for the selected node */}
      {detailNode?.report && (
        <VycheckNodeDetail
          row={detailNode}
          report={detailNode.report}
          demo={demo}
          onClose={() => setDetailNodeId(null)}
        />
      )}
    </div>
  )
}

function VycheckNodeDetail({
  row,
  report,
  demo,
  onClose,
}: {
  row: VycheckNodeRow
  report: VycheckReport
  demo: boolean
  onClose: () => void
}) {
  const hasV4 = !!report.ipv4?.online
  const hasV6 = !!report.ipv6?.online
  const [stackTab, setStackTab] = useState<'v4' | 'v6'>(hasV4 ? 'v4' : 'v6')
  const [openMtrId, setOpenMtrId] = useState<string | null>(null)

  useEffect(() => {
    setStackTab(report.ipv4?.online ? 'v4' : 'v6')
    setOpenMtrId(null)
  }, [row.nodeId, report.ipv4?.online])

  const stack = stackTab === 'v4' ? (report.ipv4 || report.ipv6) : (report.ipv6 || report.ipv4)

  const serviceGroups = useMemo(() => {
    const map = new Map<string, VycheckServiceResult[]>()
    for (const s of stack?.services || []) {
      const cat = s.category || 'other'
      const list = map.get(cat) || []
      list.push(s)
      map.set(cat, list)
    }
    return Array.from(map.entries())
  }, [stack])

  return (
    <div className="card">
      <div className="card-head vycheck-detail-head">
        <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
          <span>{row.flag || <Icon name="globe" size={16} />}</span>
          <h3>{row.name}</h3>
          <span className="muted mono small">{row.code}</span>
          <Badge>{report.version || 'vycheck'}</Badge>
          <Badge>{modeLabel(report.mode)}</Badge>
          <span className="muted small num">{(report.duration_ms / 1000).toFixed(1)}s</span>
        </div>
        <div className="row" style={{ gap: 8 }}>
          {hasV4 && hasV6 && (
            <div className="vycheck-seg">
              <button type="button" className={stackTab === 'v4' ? 'active' : ''} onClick={() => setStackTab('v4')}>IPv4</button>
              <button type="button" className={stackTab === 'v6' ? 'active' : ''} onClick={() => setStackTab('v6')}>IPv6</button>
            </div>
          )}
          <button type="button" className="btn sm ghost" onClick={onClose}>
            <Icon name="close" size={14} /> {t('common.close')}
          </button>
        </div>
      </div>

      <div className="card-pad cards">
        {/* Findings */}
        {report.findings && report.findings.length > 0 && (
          <div className="cards" style={{ gap: 8 }}>
            {report.findings.map((f, idx) => (
              <div
                key={`${f.id}-${idx}`}
                className={`alert ${f.severity === 'alert' ? 'pink' : f.severity === 'warn' ? 'amber' : ''}`}
              >
                <div><b>{demo ? scrubDemoText(f.title) : f.title}</b></div>
                {f.detail && <div className="small" style={{ marginTop: 2 }}>{demo ? scrubDemoText(f.detail) : f.detail}</div>}
                {f.hint && <div className="small muted" style={{ marginTop: 4 }}>{f.hint}</div>}
              </div>
            ))}
          </div>
        )}

        {/* Identity + Google Geo + GeoIP */}
        {stack && (
          <div className="cols-2">
            <div className="card">
              <div className="card-head">
                <h3>{t('nodes.vycheck_detail_identity')}</h3>
                {stack.identity.nat_detected && <Badge color="amber">NAT</Badge>}
              </div>
              <div className="card-pad">
                <div className="kv inv-kv">
                  <div className="k">IP</div>
                  <div className="mono">{maskIpForDemo(stack.identity.ip, demo)}</div>

                  <div className="k">ASN</div>
                  <div className="mono">
                    {stack.identity.asn ? `AS${stack.identity.asn}` : '—'}
                    {stack.identity.as_name ? ` · ${stack.identity.as_name}` : ''}
                    {stack.identity.as_country ? ` (${stack.identity.as_country})` : ''}
                  </div>

                  {!demo && stack.identity.ptr && (
                    <>
                      <div className="k">PTR</div>
                      <div className="mono small">{stack.identity.ptr}</div>
                    </>
                  )}

                  {!demo && stack.identity.bgp_prefix && (
                    <>
                      <div className="k">BGP</div>
                      <div className="mono small">{stack.identity.bgp_prefix}</div>
                    </>
                  )}

                  <div className="k">GeoIP</div>
                  <div>
                    <b className="mono">{stack.geo.country || '—'}</b>
                    {stack.geo.total_answered > 0 && (
                      <span className="muted small num"> · {stack.geo.agree_count}/{stack.geo.total_answered} ({stack.geo.agreement_pct}%)</span>
                    )}
                    {stack.geo.outliers && stack.geo.outliers.length > 0 && (
                      <div className="muted small" style={{ marginTop: 4 }}>
                        {t('nodes.vycheck_geo_outliers')}: {stack.geo.outliers.map((o) => `${o.name}=${o.country}`).join(', ')}
                      </div>
                    )}
                  </div>
                </div>
              </div>
            </div>

            <div className="card">
              <div className="card-head">
                <h3>{t('nodes.vycheck_detail_google')}</h3>
                {stack.google_geo.drift_detected
                  ? <Badge color="red" dot>Google DB Drift</Badge>
                  : <Badge color="green" dot>{stack.google_geo.primary_country || 'OK'}</Badge>}
              </div>
              <div className="card-pad">
                {stack.google_geo.drift_note && (
                  <div className="alert pink small" style={{ marginBottom: 10 }}>{stack.google_geo.drift_note}</div>
                )}
                <div className="kv inv-kv">
                  <div className="k">GGC</div>
                  <div className="mono small">
                    {stack.google_geo.ggc_iata || '—'}
                    {stack.google_geo.ggc_city ? ` · ${stack.google_geo.ggc_city}` : ''}
                    {stack.google_geo.ggc_country ? ` (${stack.google_geo.ggc_country})` : ''}
                  </div>
                  {(stack.google_geo.signals || []).map((sig) => (
                    <Fragment key={sig.id}>
                      <div className="k">{sig.name}</div>
                      <div className="mono small">
                        <b>{sig.country || '—'}</b>
                        {sig.detail ? <span className="muted"> · {sig.detail}</span> : null}
                        {sig.error ? <span className="pink-text"> · {sig.error}</span> : null}
                      </div>
                    </Fragment>
                  ))}
                </div>
              </div>
            </div>
          </div>
        )}

        {/* RU Access & Reputation */}
        {stack && (stack.ru_access || stack.reputation) && (
          <div className="cols-2">
            {stack.ru_access && (
              <div className="card">
                <div className="card-head">
                  <h3>{t('nodes.vycheck_detail_ru')}</h3>
                  <Badge color={ruVerdictBadge(stack.ru_access.verdict).color} dot>
                    {ruVerdictBadge(stack.ru_access.verdict).label}
                  </Badge>
                </div>
                <div className="card-pad">
                  {stack.ru_access.summary && (
                    <div className="small" style={{ marginBottom: 10 }}>{stack.ru_access.summary}</div>
                  )}
                  <div className="kv inv-kv">
                    <div className="k">Cheburcheck</div>
                    <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}>
                      {stack.ru_access.cheburcheck.rkn_listed && <Badge color="red">RKN</Badge>}
                      {stack.ru_access.cheburcheck.blocked && <Badge color="red">{t('nodes.vycheck_ru_blocked')}</Badge>}
                      {stack.ru_access.cheburcheck.whitelisted && <Badge color="green">Whitelist</Badge>}
                      {!stack.ru_access.cheburcheck.blocked && !stack.ru_access.cheburcheck.rkn_listed && (
                        <Badge color="green">{t('nodes.vycheck_clean')}</Badge>
                      )}
                      {stack.ru_access.cheburcheck.complaints_30d > 0 && (
                        <span className="muted num">30d: {stack.ru_access.cheburcheck.complaints_30d}</span>
                      )}
                    </div>

                    <div className="k">SSH</div>
                    <div className="mono small">
                      :{stack.ru_access.ssh_port} ({stack.ru_access.local_ssh_open ? 'open' : 'closed'}) · RU {stack.ru_access.ru_open}/{stack.ru_access.ru_total} · EU {stack.ru_access.eu_control_ok ? 'OK' : 'FAIL'}
                    </div>
                  </div>

                  {stack.ru_access.probes && stack.ru_access.probes.length > 0 && (
                    <div className="table-wrap" style={{ marginTop: 10 }}>
                      <table className="table">
                        <thead>
                          <tr>
                            <th>{t('nodes.vycheck_probe_net')}</th>
                            <th>{t('nodes.vycheck_probe_city')}</th>
                            <th>{t('nodes.vycheck_col_status')}</th>
                            <th className="num">RTT</th>
                          </tr>
                        </thead>
                        <tbody>
                          {stack.ru_access.probes.map((p, i) => (
                            <tr key={i}>
                              <td className="small">{p.network}{p.asn ? ` (AS${p.asn})` : ''}</td>
                              <td className="small muted">{p.city || '—'}</td>
                              <td>
                                <Badge color={p.state === 'open' ? 'green' : p.state === 'rst' ? 'amber' : 'red'}>
                                  {p.state}
                                </Badge>
                              </td>
                              <td className="num small">{fmtMs(p.rtt_ms)}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              </div>
            )}

            {stack.reputation && (
              <div className="card">
                <div className="card-head">
                  <h3>{t('nodes.vycheck_detail_reputation')}</h3>
                  <Badge color={riskColor(stack.reputation.risk_level)} dot>
                    {stack.reputation.risk_score}/100 ({stack.reputation.risk_level})
                  </Badge>
                </div>
                <div className="card-pad">
                  <div className="kv inv-kv">
                    <div className="k">{t('nodes.vycheck_rep_type')}</div>
                    <div className="small">
                      <b>{stack.reputation.space_type}</b>
                      {stack.reputation.double_isp ? ' · Double ISP' : ''}
                      {stack.reputation.operator ? ` · ${stack.reputation.operator}` : ''}
                    </div>

                    {stack.reputation.flags && stack.reputation.flags.length > 0 && (
                      <>
                        <div className="k">{t('nodes.vycheck_rep_flags')}</div>
                        <div className="row" style={{ gap: 4, flexWrap: 'wrap' }}>
                          {stack.reputation.flags.map((fl) => <Badge key={fl} color="amber">{fl}</Badge>)}
                        </div>
                      </>
                    )}

                    {stack.reputation.dnsbl && (
                      <>
                        <div className="k">DNSBL</div>
                        <div className="small num">
                          {stack.reputation.dnsbl.listed}/{stack.reputation.dnsbl.checked}
                          {stack.reputation.dnsbl.listed_zones && stack.reputation.dnsbl.listed_zones.length > 0 && (
                            <div className="pink-text small">{stack.reputation.dnsbl.listed_zones.join(', ')}</div>
                          )}
                        </div>
                      </>
                    )}
                  </div>

                  {stack.reputation.sources && stack.reputation.sources.length > 0 && (
                    <div className="table-wrap" style={{ marginTop: 10 }}>
                      <table className="table">
                        <thead>
                          <tr>
                            <th>{t('nodes.vycheck_rep_source')}</th>
                            <th>{t('nodes.vycheck_rep_type')}</th>
                            <th className="num">Score</th>
                          </tr>
                        </thead>
                        <tbody>
                          {stack.reputation.sources.map((src, i) => (
                            <tr key={i}>
                              <td className="small">{src.name}</td>
                              <td className="small muted">{src.type || src.detail || '—'}</td>
                              <td className="num small">{src.score >= 0 ? src.score : '—'}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              </div>
            )}
          </div>
        )}

        {/* Services availability */}
        {serviceGroups.length > 0 && (
          <div className="card">
            <div className="card-head">
              <h3>{t('nodes.vycheck_detail_services')}</h3>
            </div>
            <div className="card-pad cards" style={{ gap: 12 }}>
              {serviceGroups.map(([cat, list]) => (
                <div key={cat}>
                  <div className="small muted" style={{ marginBottom: 6, fontWeight: 500 }}>{cat}</div>
                  <div className="vycheck-svc-grid">
                    {list.map((s) => (
                      <div key={s.id} className="vycheck-svc-item">
                        <span className="ellipsis" title={s.detail || s.name}>{s.name}</span>
                        <Badge color={serviceColor(s.state)}>
                          {s.region ? `${s.state} · ${s.region}` : s.state}
                        </Badge>
                      </div>
                    ))}
                  </div>
                </div>
              ))}
            </div>
          </div>
        )}

        {/* Speedtest & Kernel audit */}
        {(report.speedtest?.nodes?.length || report.kernel_net) && (
          <div className="cols-2">
            {report.speedtest?.nodes && report.speedtest.nodes.length > 0 && (
              <div className="card">
                <div className="card-head">
                  <h3>{t('nodes.vycheck_detail_speed')}</h3>
                </div>
                <div className="card-pad">
                  {report.speedtest.diagnostic && (
                    <div className="small muted" style={{ marginBottom: 8 }}>{report.speedtest.diagnostic}</div>
                  )}
                  <div className="table-wrap">
                    <table className="table">
                      <thead>
                        <tr>
                          <th>{t('nodes.vycheck_speed_hub')}</th>
                          <th>Proto</th>
                          <th className="num">↓ Mbps</th>
                          <th className="num">↑ Mbps</th>
                          <th className="num">RTT / Retr</th>
                        </tr>
                      </thead>
                      <tbody>
                        {report.speedtest.nodes.map((sp) => (
                          <tr key={sp.id}>
                            <td className="small">
                              <b>{sp.name}</b> <span className="muted">({sp.region_group})</span>
                            </td>
                            <td className="mono small">{sp.protocol}</td>
                            <td className="num small">{sp.status === 'ok' ? fmtMbps(sp.download_mbps) : <Badge color="amber">{sp.status}</Badge>}</td>
                            <td className="num small">{sp.status === 'ok' ? fmtMbps(sp.upload_mbps) : '—'}</td>
                            <td className="num small">{sp.status === 'ok' ? `${fmtMs(sp.rtt_ms)} / ${sp.retransmits}` : (sp.error || '—')}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>
              </div>
            )}

            {report.kernel_net && (
              <div className="card">
                <div className="card-head">
                  <h3>{t('nodes.vycheck_detail_kernel')}</h3>
                  <Badge color={report.kernel_net.bbr_enabled && report.kernel_net.fq_enabled ? 'green' : 'amber'} dot>
                    {report.kernel_net.congestion_control} / {report.kernel_net.default_qdisc}
                  </Badge>
                </div>
                <div className="card-pad">
                  <div className="kv inv-kv">
                    <div className="k">BBR / FQ</div>
                    <div className="small">
                      BBR: <b>{report.kernel_net.bbr_enabled ? 'on' : 'off'}</b> · FQ: <b>{report.kernel_net.fq_enabled ? 'on' : 'off'}</b>
                    </div>
                    <div className="k">UDP Buffers</div>
                    <div className="num small">
                      rmem {bytes(report.kernel_net.rmem_max)} · wmem {bytes(report.kernel_net.wmem_max)}
                      {report.kernel_net.udp_buffers_optimal ? ' (OK)' : ''}
                    </div>
                    {report.kernel_net.primary_iface && (
                      <>
                        <div className="k">Interface / MTU</div>
                        <div className="mono small">{report.kernel_net.primary_iface}{report.kernel_net.mtu ? ` · MTU ${report.kernel_net.mtu}` : ''}</div>
                      </>
                    )}
                    {report.kernel_net.port25_outbound && (
                      <>
                        <div className="k">SMTP :25</div>
                        <div className="mono small">{report.kernel_net.port25_outbound}</div>
                      </>
                    )}
                  </div>
                  {report.kernel_net.bbr_command_hint && (
                    <div style={{ marginTop: 10 }}>
                      <div className="small muted" style={{ marginBottom: 4 }}>{t('nodes.vycheck_kernel_fix_bbr')}</div>
                      <CopyField value={report.kernel_net.bbr_command_hint} wrap />
                    </div>
                  )}
                  {report.kernel_net.udp_buf_command_hint && (
                    <div style={{ marginTop: 8 }}>
                      <div className="small muted" style={{ marginBottom: 4 }}>{t('nodes.vycheck_kernel_fix_udp')}</div>
                      <CopyField value={report.kernel_net.udp_buf_command_hint} wrap />
                    </div>
                  )}
                </div>
              </div>
            )}
          </div>
        )}

        {/* MTR table */}
        {stack?.mtr?.targets && stack.mtr.targets.length > 0 && (
          <div className="card">
            <div className="card-head">
              <h3>{t('nodes.vycheck_detail_mtr')}</h3>
              <span className="muted small num">
                Score {stack.mtr.score} · median {fmtMs(stack.mtr.median_rtt_ms)} · {stack.mtr.method}
              </span>
            </div>
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('nodes.vycheck_mtr_target')}</th>
                    <th>{t('nodes.vycheck_mtr_verdict')}</th>
                    <th className="num">RTT</th>
                    <th className="num">Jitter</th>
                    <th className="num">Loss</th>
                    <th>Transits</th>
                  </tr>
                </thead>
                <tbody>
                  {stack.mtr.targets.map((trg: VycheckMTRTarget) => {
                    const hasHops = !!(trg.hops && trg.hops.length > 0)
                    const expanded = openMtrId === trg.id
                    return (
                      <Fragment key={trg.id}>
                        <tr
                          className={hasHops ? 'vycheck-row-clickable' : ''}
                          onClick={() => hasHops && setOpenMtrId(expanded ? null : trg.id)}
                        >
                          <td className="small">
                            <b>{trg.name}</b> <span className="muted">({trg.group})</span>
                          </td>
                          <td>
                            <Badge color={mtrVerdictColor(trg.verdict)}>{trg.verdict}</Badge>
                          </td>
                          <td className="num small">{fmtMs(trg.rtt_ms)}</td>
                          <td className="num small">{fmtMs(trg.jitter_ms)}</td>
                          <td className="num small">{trg.loss_pct.toFixed(1)}%</td>
                          <td className="small muted">{(trg.transits || []).join(', ') || '—'}</td>
                        </tr>
                        {expanded && trg.hops?.map((hop) => (
                          <tr key={`${trg.id}-hop-${hop.ttl}`} className="vycheck-hop-row">
                            <td className="mono">#{hop.ttl} {hop.responded ? maskIpForDemo(hop.address, demo) : '*'}</td>
                            <td className="mono">{hop.asn ? `AS${hop.asn} ${hop.as_name || ''}` : '—'}</td>
                            <td className="num">{fmtMs(hop.avg_ms)}</td>
                            <td className="num">{fmtMs(hop.jitter_ms)}</td>
                            <td className="num">{hop.loss_pct.toFixed(0)}%</td>
                            <td className="muted">{hop.as_country || ''}</td>
                          </tr>
                        ))}
                      </Fragment>
                    )
                  })}
                </tbody>
              </table>
            </div>
          </div>
        )}

        {/* DNS Ping */}
        {report.dns_ping && report.dns_ping.length > 0 && (
          <div className="card">
            <div className="card-head">
              <h3>{t('nodes.vycheck_detail_dns')}</h3>
            </div>
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th>DNS</th>
                    <th>IP</th>
                    <th className="num">Min / Avg</th>
                    <th className="num">Jitter</th>
                    <th className="num">DoT</th>
                    <th className="num">Loss</th>
                  </tr>
                </thead>
                <tbody>
                  {report.dns_ping.map((d) => (
                    <tr key={`${d.id}-${d.family}`}>
                      <td className="small"><b>{d.name}</b> <span className="muted">{d.family}</span></td>
                      <td className="mono small">{d.address}</td>
                      <td className="num small">{d.reachable ? `${fmtMs(d.udp_ms_min)} / ${fmtMs(d.udp_ms_avg)}` : <Badge color="red">fail</Badge>}</td>
                      <td className="num small">{d.reachable ? fmtMs(d.jitter_ms) : '—'}</td>
                      <td className="num small">{fmtMs(d.tcp_dot_ms)}</td>
                      <td className="num small">{d.loss_pct.toFixed(0)}%</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        )}

        {/* HWBench */}
        {report.hwbench && (
          <div className="card">
            <div className="card-head">
              <h3>{t('nodes.vycheck_detail_hw')}</h3>
              <Badge color={report.hwbench.estimated_core_pct >= 80 ? 'green' : report.hwbench.estimated_core_pct >= 50 ? 'amber' : 'red'}>
                {report.hwbench.estimated_core_pct}% CPU · {report.hwbench.cpu_allocation_grade}
              </Badge>
            </div>
            <div className="card-pad">
              <div className="kv inv-kv">
                {report.sysinfo && (
                  <>
                    <div className="k">CPU</div>
                    <div className="small">
                      <b>{report.sysinfo.cpu_model}</b> ({report.sysinfo.cpu_cores} cores · {report.sysinfo.virtualization})
                    </div>
                  </>
                )}
                <div className="k">CPU Bench</div>
                <div className="num small">
                  1T {Math.round(report.hwbench.cpu_single_events_sec)} · NT {Math.round(report.hwbench.cpu_multi_events_sec)} · Steal {report.hwbench.cpu_steal_pct.toFixed(1)}%
                  {report.hwbench.cgroup_quota_pct ? ` · cgroup ${report.hwbench.cgroup_quota_pct.toFixed(0)}%` : ''}
                </div>
                <div className="k">VPN Crypto</div>
                <div className="num small">
                  AES-128-GCM: {report.hwbench.aes128_gcm_single_gbps.toFixed(2)} / {report.hwbench.aes128_gcm_multi_gbps.toFixed(2)} Gbps · ChaCha20: {report.hwbench.chacha20_single_gbps.toFixed(2)} / {report.hwbench.chacha20_multi_gbps.toFixed(2)} Gbps
                </div>
                <div className="k">RAM</div>
                <div className="num small">
                  Read {Math.round(report.hwbench.ram_read_mbps)} MB/s · Write {Math.round(report.hwbench.ram_write_mbps)} MB/s
                </div>
              </div>

              {report.hwbench.disk_blocks && report.hwbench.disk_blocks.length > 0 && (
                <div className="table-wrap" style={{ marginTop: 10 }}>
                  <table className="table">
                    <thead>
                      <tr>
                        <th>Block ({report.hwbench.disk_mechanism})</th>
                        <th className="num">Read MB/s</th>
                        <th className="num">Write MB/s</th>
                        <th className="num">Total IOPS</th>
                        <th className="num">Avg Lat</th>
                      </tr>
                    </thead>
                    <tbody>
                      {report.hwbench.disk_blocks.map((b) => (
                        <tr key={b.block_size}>
                          <td className="mono small">{b.block_size} ({b.mode})</td>
                          <td className="num small">{b.read_mbps.toFixed(1)}</td>
                          <td className="num small">{b.write_mbps.toFixed(1)}</td>
                          <td className="num small">{Math.round(b.total_iops)}</td>
                          <td className="num small">{fmtMs(b.avg_lat_ms)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
              {report.hwbench.disk_skipped_reason && (
                <div className="muted small" style={{ marginTop: 8 }}>{report.hwbench.disk_skipped_reason}</div>
              )}
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
