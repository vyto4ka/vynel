import { useEffect, useMemo, useState } from 'react'
import { AvailabilityEvent, AvailabilityReport, AvailabilitySummary, get, NodeAvailability } from '../api'
import { BarList, Legend, Segmented, SERIES, TimeChart } from '../charts'
import { ago, dateTime, duration, GiB } from '../format'
import { Badge, Empty, Icon, Info, Loading, Select, useLoad } from '../ui'
import { t, Trans } from '../i18n'

// Точка: t, CPU %, CPU max %, steal %, память (байты), rx, tx, rx max, tx max (байт/с).
export type LoadPoint = [number, number, number, number, number, number, number, number, number]

export interface LoadNodeSeries {
  id: number
  code: string
  name: string
  flag: string
  memTotal: number
  points: LoadPoint[]
}

export interface LoadT {
  range: string
  bucket: number
  from: number
  to: number
  nodes: LoadNodeSeries[]
}

type Mode = 'load' | 'availability'
const modes: [Mode, string][] = [
  ['load', t('serverload.mode_load')],
  ['availability', t('serverload.mode_availability')],
]

type Range = '24h' | '7d' | '30d' | '90d'
const ranges: { value: Range; label: string }[] = [
  { value: '24h', label: t('common.n24_hours') },
  { value: '7d', label: t('common.n7_days') },
  { value: '30d', label: t('common.n30_days') },
  { value: '90d', label: t('common.n90_days') },
]
const bucketWord: Record<number, string> = {
  300: t('serverload.n5_minutes'),
  1800: t('serverload.n30_minutes'),
  10800: t('serverload.n3_hours'),
  43200: t('serverload.n12_hours'),
}

function modeFromHash(): Mode {
  const parts = location.hash.replace(/^#\/?/, '').split('/')
  const sub = parts[0] === 'overview' && parts[1] === 'servers' ? parts[2] : ''
  return sub === 'availability' ? 'availability' : 'load'
}

function savedRange(storageKey: string, def: Range): Range {
  try {
    const v = localStorage.getItem(storageKey)
    if (v && ranges.some((r) => r.value === v)) return v as Range
  } catch { /* хранилище недоступно */ }
  return def
}

const pct = (v: number) => `${Math.round(v)}%`
const pct1 = (v: number) => `${v < 10 ? v.toFixed(1) : Math.round(v)}%`
const gb = (v: number) => t('serverload.gb', { toFixed: (v / GiB).toFixed(v < 10 * GiB ? 1 : 0) })
// Канал — в битах в секунду, как его продают хостеры.
export function bits(bytesPerSec: number): string {
  const b = bytesPerSec * 8
  if (b >= 1e9) return t('serverload.gbit_s', { toFixed: (b / 1e9).toFixed(1) })
  if (b >= 1e6) return t('serverload.mbit_s', { toFixed: (b / 1e6).toFixed(b >= 1e8 ? 0 : 1) })
  if (b >= 1e3) return t('serverload.kbit_s', { round: Math.round(b / 1e3) })
  return t('serverload.bit_s', { round: Math.round(b) })
}

// Ровная ось времени периода: где нода молчала, на графике пропуск, а не линия через провал.
export function loadAxis(d: { from: number; to: number; bucket: number }): number[] {
  const times: number[] = []
  for (let ts = d.from; ts < d.to; ts += d.bucket) times.push(ts)
  return times
}

// ServerLoad — вкладка «Серверы»: переключатель «Нагрузка» | «Доступность», как в соседней «Аналитике».
export function ServerLoad() {
  const [mode, setModeState] = useState<Mode>(modeFromHash)
  useEffect(() => {
    const h = () => setModeState(modeFromHash())
    window.addEventListener('hashchange', h)
    return () => window.removeEventListener('hashchange', h)
  }, [])
  const openMode = (next: Mode) => {
    history.replaceState(null, '', next === 'load' ? '#/overview/servers/load' : '#/overview/servers/availability')
    setModeState(next)
  }

  return (
    <>
      <div className="toolbar server-load-toolbar">
        <div className="seg">
          {modes.map(([m, label]) => (
            <button key={m} type="button" className={mode === m ? 'on' : ''} onClick={() => openMode(m)}>
              {label}
            </button>
          ))}
        </div>
      </div>
      {mode === 'load' ? <LoadView /> : <AvailabilityView />}
    </>
  )
}

// ---------- режим «Нагрузка» ----------

function LoadView() {
  const [range, setRangeState] = useState<Range>(() => savedRange('vynel.load.range', '24h'))
  const setRange = (r: Range) => {
    setRangeState(r)
    try { localStorage.setItem('vynel.load.range', r) } catch { /* ignore */ }
  }
  const { data, error, loading } = useLoad(
    () => get<LoadT>(`stats/load?range=${range}`),
    [range],
    5 * 60 * 1000,
    { cacheKey: `stats/load:${range}`, staleTimeMs: 60000 },
  )
  return (
    <>
      <div className="stats-head server-load-period">
        <div className="muted small">
          {data ? (
            <>
              {t('serverload.averages_per')}{' '}
              {bucketWord[data.bucket] || t('serverload.min', { v: data.bucket / 60 })}{' '}
              <Info>{t('serverload.a_node_sends_measurements_every')}</Info>
            </>
          ) : ' '}
        </div>
        <Segmented value={range} options={ranges} onChange={setRange} />
      </div>
      {!data ? (
        <Loading error={error} />
      ) : data.nodes.length === 0 ? (
        <div className="card"><Empty>{t('common.no_nodes_yet')}</Empty></div>
      ) : (
        <div className="cards" style={loading || data.range !== range ? { opacity: 0.72, transition: 'opacity .15s' } : undefined}>
          {data.nodes.length > 1 && <AllNodesCard d={data} />}
          {data.nodes.map((n) => <NodeLoadCard key={n.id} n={n} d={data} />)}
        </div>
      )}
    </>
  )
}

// AllNodesCard — все ноды на одних графиках, каждая своим цветом: видно, какая нагружена сильнее.
function AllNodesCard({ d }: { d: LoadT }) {
  const times = loadAxis(d)
  const nodes = [...d.nodes].sort((a, b) => a.id - b.id)
  const color = (i: number) => SERIES[i % SERIES.length]
  const series = (f: (p: LoadPoint) => number) => nodes.map((n, i) => {
    const at = new Map(n.points.map((p) => [p[0], p]))
    return {
      key: String(n.id),
      label: `${n.flag} ${n.name}`,
      color: color(i),
      values: times.map((ts) => {
        const p = at.get(ts)
        return p ? f(p) : null
      }),
    }
  })
  return (
    <div className="card">
      <div className="card-head">
        <div><h3>{t('serverload.all_nodes')}</h3><div className="card-sub">{t('serverload.overlaid')}</div></div>
        <Legend items={nodes.map((n, i) => ({ label: `${n.flag} ${n.code}`, color: color(i) }))} />
      </div>
      <div className="card-pad small-multiples load-grid">
        <div>
          <div className="sm-title">{t('serverload.processor_average')}</div>
          <TimeChart times={times} bucket={d.bucket} kind="line" max={100} format={pct} height={170} series={series((p) => p[1])} />
        </div>
        <div>
          <div className="sm-title">Steal<Info>{t('serverload.cpu_time_the_hosting_provider')}</Info></div>
          <TimeChart times={times} bucket={d.bucket} kind="line" format={pct1} height={170} series={series((p) => p[3])} />
        </div>
        <div>
          <div className="sm-title">{t('serverload.memory')}</div>
          <TimeChart times={times} bucket={d.bucket} kind="line" unit="bytes" format={gb} height={170} series={series((p) => p[4])} />
        </div>
        <div>
          <div className="sm-title">{t('serverload.bandwidth_incoming_outgoing')}</div>
          <TimeChart times={times} bucket={d.bucket} kind="line" format={bits} height={170} series={series((p) => p[5] + p[6])} />
        </div>
      </div>
    </div>
  )
}

/** 2×2 grid of a single node's CPU, Steal, RAM and Bandwidth charts (used in ServerLoad and NodeInspector). */
export function NodeLoadCharts({
  n,
  d,
  compact = false,
}: {
  n: LoadNodeSeries
  d: { from: number; to: number; bucket: number }
  compact?: boolean
}) {
  const times = loadAxis(d)
  const at = new Map(n.points.map((p) => [p[0], p]))
  const col = (i: number, k = 1) => times.map((ts) => {
    const p = at.get(ts)
    return p ? p[i] * k : null
  })
  const h = compact ? 124 : 160
  return (
    <div className={'card-pad small-multiples load-grid' + (compact ? ' load-grid-compact' : '')}>
      <div>
        <div className="row between">
          <div className="sm-title">{t('serverload.processor')}</div>
          <Legend items={[{ label: t('serverload.average'), color: 'var(--s1)' }, { label: t('serverload.peak'), color: 'var(--s4)' }]} />
        </div>
        <TimeChart
          times={times}
          bucket={d.bucket}
          kind="line"
          max={100}
          format={pct}
          height={h}
          compact={compact}
          series={[
            { key: 'max', label: t('serverload.peak'), color: 'var(--s4)', values: col(2) },
            { key: 'avg', label: t('serverload.average'), color: 'var(--s1)', values: col(1) },
          ]}
        />
      </div>
      <div>
        <div className="sm-title">Steal<Info>{t('serverload.cpu_time_the_hosting_provider_2')}</Info></div>
        <TimeChart
          times={times}
          bucket={d.bucket}
          kind="line"
          format={pct1}
          height={h}
          compact={compact}
          series={[{ key: 'steal', label: 'steal', color: 'var(--s2)', values: col(3) }]}
        />
      </div>
      <div>
        <div className="sm-title">
          {t('serverload.memory')}
          {n.memTotal ? <span className="muted small">{' '}<Trans k="serverload.total" v={{ v: gb(n.memTotal) }} /></span> : null}
        </div>
        <TimeChart
          times={times}
          bucket={d.bucket}
          kind="area"
          unit="bytes"
          max={n.memTotal || undefined}
          format={gb}
          height={h}
          compact={compact}
          series={[{ key: 'mem', label: t('serverload.used'), color: 'var(--s3)', values: col(4) }]}
        />
      </div>
      <div>
        <div className="row between">
          <div className="sm-title">{t('serverload.bandwidth')}</div>
          <Legend items={[{ label: t('serverload.incoming'), color: 'var(--s1)' }, { label: t('serverload.outgoing'), color: 'var(--s2)' }]} />
        </div>
        <TimeChart
          times={times}
          bucket={d.bucket}
          kind="line"
          format={bits}
          height={h}
          compact={compact}
          series={[
            { key: 'rx', label: t('serverload.incoming'), color: 'var(--s1)', values: col(5) },
            { key: 'tx', label: t('serverload.outgoing'), color: 'var(--s2)', values: col(6) },
          ]}
        />
      </div>
    </div>
  )
}

function NodeLoadCard({ n, d }: { n: LoadNodeSeries; d: LoadT }) {
  const last = n.points[n.points.length - 1]
  const empty = n.points.length === 0
  return (
    <div className="card">
      <div className="card-head">
        <div>
          <h3>
            <span style={{ fontSize: 18 }}>{n.flag || <Icon name="globe" size={16} />}</span> {n.name} <span className="muted small">{n.code}</span>
          </h3>
          {last ? (
            <div className="card-sub load-now">
              <span><Trans k="serverload.cpu" v={{ v: pct(last[1]) }} /></span>
              {last[3] >= 0.5 && <span className={last[3] >= 5 ? 'pink-text' : ''}>steal {last[3].toFixed(1)}%</span>}
              <span><Trans k="serverload.ram" v={{ v: gb(last[4]) }} />{n.memTotal ? t('serverload.of', { v: gb(n.memTotal) }) : ''}</span>
              <span>↓ {bits(last[5])} · ↑ {bits(last[6])}</span>
            </div>
          ) : (
            <div className="card-sub">{t('serverload.no_data_for_the_period')}</div>
          )}
        </div>
      </div>
      {!empty && <NodeLoadCharts n={n} d={d} />}
    </div>
  )
}

// ---------- режим «Доступность» ----------

type UptimeStats = Pick<AvailabilitySummary, 'uptimePct' | 'totalOutages' | 'totalDowntimeSec'>

function hasDowntime({ totalOutages, totalDowntimeSec }: UptimeStats): boolean {
  return totalOutages > 0 || totalDowntimeSec > 0
}

function uptimeColor(stats: UptimeStats, hadDowntime = hasDowntime(stats)): 'green' | 'amber' | 'pink' {
  const u = stats.uptimePct
  if (u >= 99.5) return hadDowntime && Number(u.toFixed(2)) >= 100 ? 'amber' : 'green'
  if (u >= 98) return 'amber'
  return 'pink'
}

function fmtUptime(stats: UptimeStats, hadDowntime = hasDowntime(stats)): string {
  const u = stats.uptimePct
  const rounded = u.toFixed(u >= 99 ? 2 : 1)
  // The API rounds to two decimals, so brief outages can still report 100.
  if (Number(rounded) >= 100) return u < 100 || hadDowntime ? '<100%' : '100%'
  return `${rounded}%`
}

function kindBadge(ev: Pick<AvailabilityEvent, 'kind' | 'ongoing'>) {
  if (ev.ongoing || ev.kind === 'unknown') {
    return <Badge color="red" dot>{t('serverload.avail_kind_ongoing')}</Badge>
  }
  if (ev.kind === 'network') {
    return <Badge color="amber" dot>{t('serverload.avail_kind_network')}</Badge>
  }
  return <Badge color="pink" dot>{t('serverload.avail_kind_full')}</Badge>
}

function kindHint(ev: Pick<AvailabilityEvent, 'kind' | 'ongoing'>): string {
  if (ev.ongoing || ev.kind === 'unknown') return t('serverload.avail_kind_ongoing_hint')
  if (ev.kind === 'network') return t('serverload.avail_kind_network_hint')
  return t('serverload.avail_kind_full_hint')
}

function AvailabilityView() {
  const [range, setRangeState] = useState<Range>(() => savedRange('vynel.avail.range', '7d'))
  const [nodeFilter, setNodeFilter] = useState<number>(0)
  const [kindFilter, setKindFilter] = useState<string>('all')

  const setRange = (r: Range) => {
    setRangeState(r)
    try { localStorage.setItem('vynel.avail.range', r) } catch { /* ignore */ }
  }

  const { data, error, loading } = useLoad(
    () => get<AvailabilityReport>(`stats/availability?range=${range}`),
    [range],
    60 * 1000,
    { cacheKey: `stats/availability:${range}`, staleTimeMs: 30000 },
  )

  const filteredEvents = useMemo(() => {
    if (!data) return []
    return data.events.filter((ev) => {
      if (nodeFilter && ev.nodeId !== nodeFilter) return false
      if (kindFilter === 'network' && (ev.ongoing || ev.kind !== 'network')) return false
      if (kindFilter === 'full' && (ev.ongoing || ev.kind !== 'full')) return false
      if (kindFilter === 'ongoing' && !ev.ongoing) return false
      return true
    })
  }, [data, nodeFilter, kindFilter])

  const downtimeRows = useMemo(() => {
    if (!data) return []
    return [...data.nodes]
      .filter((n) => n.totalDowntimeSec > 0 || n.totalOutages > 0)
      .sort((a, b) => b.totalDowntimeSec - a.totalDowntimeSec || b.totalOutages - a.totalOutages)
      .map((n) => ({
        key: n.id,
        label: <>{n.flag || <Icon name="globe" size={14} />} {n.name}</>,
        sub: t('serverload.avail_incidents_unit', { n: n.totalOutages }),
        value: Math.max(1, n.totalDowntimeSec),
        color: n.ongoing ? 'var(--red)' : n.fullDowntimeSec >= n.networkDowntimeSec ? 'var(--s2)' : 'var(--s4)',
      }))
  }, [data])

  const sortedNodes = useMemo(() => {
    if (!data) return []
    return [...data.nodes].sort((a, b) => {
      if (a.ongoing !== b.ongoing) return a.ongoing ? -1 : 1
      if (b.totalDowntimeSec !== a.totalDowntimeSec) return b.totalDowntimeSec - a.totalDowntimeSec
      if (b.totalOutages !== a.totalOutages) return b.totalOutages - a.totalOutages
      return a.id - b.id
    })
  }, [data])

  // The summary counts only watched nodes, and outages are recorded only for them, so disabled nodes are left out.
  const summaryHadDowntime = data ? data.summary.uptimePct < 100 || data.nodes.some((n) => n.enabled && hasDowntime(n)) : false
  const summaryColor = data ? uptimeColor(data.summary, summaryHadDowntime) : 'green'

  return (
    <>
      <div className="stats-head server-load-period">
        <div className="muted small">
          {t('serverload.avail_caption')}{' '}
          <Info>{t('serverload.avail_info')}</Info>
        </div>
        <Segmented value={range} options={ranges} onChange={setRange} />
      </div>

      {!data ? (
        <Loading error={error} />
      ) : data.nodes.length === 0 ? (
        <div className="card"><Empty>{t('common.no_nodes_yet')}</Empty></div>
      ) : (
        <div className="cards" style={loading || data.range !== range ? { opacity: 0.72, transition: 'opacity .15s' } : undefined}>
          {/* 4 KPI summary cards */}
          <div className="stats">
            <div className="card stat kpi">
              <div className="k">{t('serverload.avail_uptime')}</div>
              <div className={summaryColor === 'green' ? 'v num' : `v num ${summaryColor}-text`}>
                {fmtUptime(data.summary, summaryHadDowntime)}
              </div>
              <div className="s">
                {data.summary.ongoingOutages > 0 ? (
                  <span className="pink-text">{t('serverload.avail_now_offline', { n: data.summary.ongoingOutages })}</span>
                ) : (
                  t('serverload.avail_watched_nodes', { n: data.summary.watchedNodes })
                )}
              </div>
            </div>

            <div className="card stat kpi">
              <div className="k">{t('serverload.avail_total_outages')}</div>
              <div className="v num">{data.summary.totalOutages}</div>
              <div className="s num">
                {t('serverload.avail_breakdown', { net: data.summary.networkOutages, full: data.summary.fullOutages })}
                {data.summary.ongoingOutages > 0 ? ` · ${t('serverload.avail_ongoing_plus', { n: data.summary.ongoingOutages })}` : ''}
              </div>
            </div>

            <div className="card stat kpi pink">
              <div className="k">{t('serverload.avail_total_downtime')}</div>
              <div className="v num v-compact">{data.summary.totalDowntimeSec > 0 ? duration(data.summary.totalDowntimeSec) : '0'}</div>
              <div className="s num">
                {t('serverload.avail_breakdown', {
                  net: data.summary.networkDowntimeSec > 0 ? duration(data.summary.networkDowntimeSec) : '0',
                  full: data.summary.fullDowntimeSec > 0 ? duration(data.summary.fullDowntimeSec) : '0',
                })}
              </div>
            </div>

            <div className="card stat kpi">
              <div className="k">{t('serverload.avail_avg_duration')}</div>
              <div className="v num v-compact">{data.summary.avgDurationSec > 0 ? duration(data.summary.avgDurationSec) : '—'}</div>
              <div className="s num">
                {data.summary.totalOutages > 0
                  ? t('serverload.avail_max_and_nodes', { max: duration(data.summary.maxDurationSec), nodes: data.summary.affectedNodes })
                  : t('serverload.avail_no_downtime')}
              </div>
            </div>
          </div>

          {/* Timeline + Per-node downtime ranking */}
          <div className="cols-2">
            <div className="card">
              <div className="card-head">
                <div>
                  <h3>{t('serverload.avail_timeline_title')}</h3>
                  <div className="card-sub">{t('serverload.avail_timeline_sub')}</div>
                </div>
                <Legend
                  items={[
                    { label: t('serverload.avail_kind_network'), color: 'var(--s4)' },
                    { label: t('serverload.avail_kind_full'), color: 'var(--s2)' },
                    ...(data.summary.ongoingOutages > 0 ? [{ label: t('serverload.avail_kind_ongoing'), color: 'var(--red)' }] : []),
                  ]}
                />
              </div>
              <div className="card-pad">
                <TimeChart
                  times={data.timeline.map((b) => b.t)}
                  bucket={data.bucket}
                  kind="bars"
                  stacked
                  height={190}
                  format={(v) => String(Math.round(v))}
                  empty={t('serverload.avail_no_downtime')}
                  series={[
                    { key: 'network', label: t('serverload.avail_kind_network'), color: 'var(--s4)', values: data.timeline.map((b) => b.network) },
                    { key: 'full', label: t('serverload.avail_kind_full'), color: 'var(--s2)', values: data.timeline.map((b) => b.full) },
                    ...(data.summary.ongoingOutages > 0
                      ? [{ key: 'ongoing', label: t('serverload.avail_kind_ongoing'), color: 'var(--red)', values: data.timeline.map((b) => b.ongoing) }]
                      : []),
                  ]}
                />
              </div>
            </div>

            <div className="card">
              <div className="card-head">
                <div>
                  <h3>{t('serverload.avail_by_node_downtime')}</h3>
                  <div className="card-sub">{t('serverload.avail_by_node_sub')}</div>
                </div>
                {nodeFilter > 0 && (
                  <button type="button" className="btn sm ghost" onClick={() => setNodeFilter(0)}>
                    {t('serverload.avail_reset_filter')}
                  </button>
                )}
              </div>
              <div className="card-pad">
                {downtimeRows.length === 0 ? (
                  <Empty>{t('serverload.avail_no_downtime')}</Empty>
                ) : (
                  <BarList
                    rows={downtimeRows}
                    format={(v) => duration(v)}
                    onClick={(k) => setNodeFilter((cur) => (cur === Number(k) ? 0 : Number(k)))}
                  />
                )}
              </div>
            </div>
          </div>

          {/* Per-node reliability summary table */}
          <div className="card">
            <div className="card-head">
              <div>
                <h3>{t('serverload.avail_nodes_table')}</h3>
                <div className="card-sub">{t('serverload.avail_nodes_table_sub')}</div>
              </div>
            </div>
            <div className="table-wrap">
              <table className="table avail-nodes-table">
                <thead>
                  <tr>
                    <th>{t('serverload.avail_col_node')}</th>
                    <th>{t('serverload.avail_col_uptime')}</th>
                    <th style={{ textAlign: 'right' }}>{t('serverload.avail_col_total')}</th>
                    <th style={{ textAlign: 'right' }}>{t('serverload.avail_col_network')}</th>
                    <th style={{ textAlign: 'right' }}>{t('serverload.avail_col_full')}</th>
                    <th style={{ textAlign: 'right' }}>{t('serverload.avail_col_downtime')}</th>
                    <th className="hide-sm" style={{ textAlign: 'right' }}>{t('serverload.avail_col_avg_max')}</th>
                    <th className="hide-sm">{t('serverload.avail_col_last')}</th>
                  </tr>
                </thead>
                <tbody>
                  {sortedNodes.map((n: NodeAvailability) => {
                    const selected = nodeFilter === n.id
                    return (
                      <tr
                        key={n.id}
                        className={'click' + (selected ? ' selected' : '')}
                        onClick={() => setNodeFilter((cur) => (cur === n.id ? 0 : n.id))}
                      >
                        <td className="nowrap">
                          <div className="row" style={{ gap: 8, flexWrap: 'nowrap' }}>
                            <span
                              className={'status-dot' + (n.online ? ' on' : n.enabled ? ' off' : '')}
                              title={n.ongoing ? t('serverload.avail_kind_ongoing') : undefined}
                            />
                            <a
                              href={`#/nodes/${n.id}`}
                              onClick={(e) => e.stopPropagation()}
                              className="row"
                              style={{ gap: 6, flexWrap: 'nowrap' }}
                            >
                              <span>{n.flag || <Icon name="globe" size={14} />}</span>
                              <b>{n.name}</b>
                              <span className="muted small">{n.code}</span>
                            </a>
                            {n.ongoing && <Badge color="red">{t('serverload.avail_still_down')}</Badge>}
                          </div>
                        </td>
                        <td className="nowrap num">
                          <Badge color={uptimeColor(n)} dot>{fmtUptime(n)}</Badge>
                        </td>
                        <td className="num" style={{ textAlign: 'right' }}>
                          <b>{n.totalOutages}</b>
                        </td>
                        <td className="num nowrap" style={{ textAlign: 'right' }}>
                          {n.networkOutages > 0 ? (
                            <>
                              <span className="amber-text">{n.networkOutages}</span>
                              <span className="muted small"> · {duration(n.networkDowntimeSec)}</span>
                            </>
                          ) : (
                            <span className="muted">0</span>
                          )}
                        </td>
                        <td className="num nowrap" style={{ textAlign: 'right' }}>
                          {n.fullOutages > 0 ? (
                            <>
                              <span className="pink-text">{n.fullOutages}</span>
                              <span className="muted small"> · {duration(n.fullDowntimeSec)}</span>
                            </>
                          ) : (
                            <span className="muted">0</span>
                          )}
                        </td>
                        <td className="num nowrap" style={{ textAlign: 'right' }}>
                          {n.totalDowntimeSec > 0 ? duration(n.totalDowntimeSec) : <span className="muted">0</span>}
                        </td>
                        <td className="num nowrap hide-sm muted small" style={{ textAlign: 'right' }}>
                          {n.totalOutages > 0 ? `${duration(n.avgDurationSec)} / ${duration(n.maxDurationSec)}` : '—'}
                        </td>
                        <td className="hide-sm nowrap small">
                          {n.lastOutageAt ? (
                            <span className="muted">{ago(n.lastOutageAt)}</span>
                          ) : (
                            <span className="muted">—</span>
                          )}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          </div>

          {/* Filterable incident log */}
          <div className="card">
            <div className="card-head nowrap avail-events-head">
              <div>
                <h3>{t('serverload.avail_events_title')}</h3>
                <div className="card-sub">{t('serverload.avail_events_sub')}</div>
              </div>
              <div className="avail-filters">
                <Select
                  className="input sm"
                  value={nodeFilter}
                  onChange={(e) => setNodeFilter(Number(e.target.value))}
                >
                  <option value={0}>{t('serverload.avail_filter_all_nodes')}</option>
                  {data.nodes.map((n) => (
                    <option key={n.id} value={n.id}>
                      {n.flag ? `${n.flag} ` : ''}{n.name} ({n.code})
                    </option>
                  ))}
                </Select>
                <Select
                  className="input sm"
                  value={kindFilter}
                  onChange={(e) => setKindFilter(e.target.value)}
                >
                  <option value="all">{t('serverload.avail_filter_all_kinds')}</option>
                  <option value="network">{t('serverload.avail_kind_network')}</option>
                  <option value="full">{t('serverload.avail_kind_full')}</option>
                  <option value="ongoing">{t('serverload.avail_kind_ongoing')}</option>
                </Select>
              </div>
            </div>
            {filteredEvents.length === 0 ? (
              <div className="card-pad">
                <Empty
                  action={
                    nodeFilter !== 0 || kindFilter !== 'all' ? (
                      <button type="button" className="btn sm" onClick={() => { setNodeFilter(0); setKindFilter('all') }}>
                        {t('serverload.avail_reset_filter')}
                      </button>
                    ) : undefined
                  }
                >
                  {nodeFilter !== 0 || kindFilter !== 'all' ? t('serverload.avail_no_events') : t('serverload.avail_no_downtime')}
                </Empty>
              </div>
            ) : (
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('serverload.avail_col_node')}</th>
                      <th>{t('serverload.avail_col_kind')}</th>
                      <th>{t('serverload.avail_col_started')}</th>
                      <th className="hide-sm">{t('serverload.avail_col_ended')}</th>
                      <th style={{ textAlign: 'right' }}>{t('serverload.avail_col_duration')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {filteredEvents.map((ev) => (
                      <tr key={ev.id}>
                        <td className="nowrap">
                          <a href={`#/nodes/${ev.nodeId}`} className="row" style={{ gap: 6, flexWrap: 'nowrap' }}>
                            <span>{ev.nodeFlag || <Icon name="globe" size={14} />}</span>
                            <b>{ev.nodeName}</b>
                            <span className="muted small">{ev.nodeCode}</span>
                          </a>
                        </td>
                        <td>
                          <div className="row" style={{ gap: 8 }}>
                            {kindBadge(ev)}
                            <span className="muted small hide-sm">{kindHint(ev)}</span>
                          </div>
                        </td>
                        <td className="num nowrap small">{dateTime(ev.startedAt)}</td>
                        <td className="num nowrap small hide-sm">
                          {ev.endedAt ? dateTime(ev.endedAt) : <span className="pink-text">{t('serverload.avail_still_down')}</span>}
                        </td>
                        <td className="num nowrap" style={{ textAlign: 'right' }}>
                          <b>{duration(ev.durationSec)}</b>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </div>
      )}
    </>
  )
}
