import { Fragment, useEffect, useMemo, useState } from 'react'
import { AuditEntry, AuditPage, get } from '../api'
import { dateTime } from '../format'
import { Empty, Icon, Loading, Select, useAction, useLoad } from '../ui'
import { Key, t } from '../i18n'

const PAGE_SIZE = 50

const actors: Record<string, string> = {
  admin: t('audit.web'),
  web: t('audit.web'),
  cli: t('audit.terminal'),
  system: t('audit.system'),
  bot: t('audit.bot'),
  api: 'API',
}

const actorFilterOptions: [string, string][] = [
  ['admin', t('audit.web')],
  ['bot', t('audit.bot')],
  ['cli', t('audit.terminal')],
  ['api', 'API'],
  ['system', t('audit.system')],
]

const entityLabels: Record<string, Key> = {
  user: 'audit.entity_user',
  node: 'audit.entity_node',
  group: 'audit.entity_group',
  setting: 'audit.entity_setting',
  webhook: 'audit.entity_webhook',
  api_token: 'audit.entity_api_token',
  user_template: 'audit.entity_user_template',
  xray_template: 'audit.entity_xray_template',
  profile: 'audit.entity_profile',
  node_inbound: 'audit.entity_node_inbound',
  balancer: 'audit.entity_balancer',
  cascade: 'audit.entity_cascade',
  external: 'audit.entity_external',
  geo_file: 'audit.entity_geo_file',
  web: 'audit.entity_web',
  bot: 'audit.entity_bot',
}

function hasMeaningfulDiff(diff: string): boolean {
  const s = (diff || '').trim()
  return Boolean(s && s !== '{}' && s !== 'null')
}

function prettyDiff(diff: string): string {
  try {
    return JSON.stringify(JSON.parse(diff), null, 2)
  } catch {
    return diff
  }
}

function csvCell(v: unknown): string {
  const s = String(v ?? '')
  if (/[",\r\n]/.test(s)) return '"' + s.replace(/"/g, '""') + '"'
  return s
}

function downloadFile(filename: string, content: string, mime: string) {
  const blob = new Blob([content], { type: mime })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function Audit() {
  const [q, setQ] = useState('')
  const [dq, setDq] = useState('')
  const [actor, setActor] = useState('')
  const [entity, setEntity] = useState('')
  const [action, setAction] = useState('')
  const [daction, setDaction] = useState('')
  const [extraItems, setExtraItems] = useState<AuditEntry[]>([])
  const [extraHasMore, setExtraHasMore] = useState<boolean | null>(null)
  const [loadingMore, setLoadingMore] = useState(false)
  const [expandedId, setExpandedId] = useState<number | null>(null)
  const act = useAction()

  useEffect(() => {
    const timer = setTimeout(() => setDq(q.trim()), 220)
    return () => clearTimeout(timer)
  }, [q])

  useEffect(() => {
    const timer = setTimeout(() => setDaction(action.trim()), 220)
    return () => clearTimeout(timer)
  }, [action])

  const buildPath = (offset: number) => {
    const params = new URLSearchParams({ paged: '1', limit: String(PAGE_SIZE), offset: String(offset) })
    if (dq) params.set('q', dq)
    if (actor) params.set('actor', actor)
    if (entity) params.set('entity', entity)
    if (daction) params.set('action', daction)
    return `audit?${params.toString()}`
  }

  const filterKey = `${dq}|${actor}|${entity}|${daction}`
  const page = useLoad(
    (signal) => get<AuditPage>(buildPath(0), signal),
    [filterKey],
    0,
    { keepPreviousData: true },
  )

  useEffect(() => {
    setExtraItems([])
    setExtraHasMore(null)
    setExpandedId(null)
  }, [filterKey])

  const items = useMemo(() => {
    const first = page.data?.items || []
    if (extraItems.length === 0) return first
    const seen = new Set(first.map((x) => x.id))
    return [...first, ...extraItems.filter((x) => !seen.has(x.id))]
  }, [page.data, extraItems])

  const total = page.data?.total ?? 0
  const hasMore = extraHasMore !== null ? extraHasMore : Boolean(page.data?.hasMore)
  const hasFilters = Boolean(q.trim() || actor || entity || action.trim())

  const loadMore = async () => {
    if (loadingMore || !hasMore) return
    setLoadingMore(true)
    try {
      const next = await act(() => get<AuditPage>(buildPath(items.length)))
      if (next) {
        setExtraItems((prev) => [...prev, ...next.items])
        setExtraHasMore(next.hasMore)
      }
    } finally {
      setLoadingMore(false)
    }
  }

  const clearFilters = () => {
    setQ('')
    setDq('')
    setActor('')
    setEntity('')
    setAction('')
    setDaction('')
  }

  const exportJson = () => {
    const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-')
    downloadFile(`vynel-audit-${stamp}.json`, JSON.stringify(items, null, 2), 'application/json;charset=utf-8')
  }

  const exportCsv = () => {
    const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-')
    const header = ['id', 'time', 'actor', 'actorLabel', 'actorId', 'action', 'entity', 'entityId', 'diff']
    const rows = items.map((e) => [
      e.id,
      new Date(e.ts * 1000).toISOString(),
      e.actor,
      e.actorLabel || '',
      e.actorId || '',
      e.action,
      e.entity,
      e.entityId || '',
      hasMeaningfulDiff(e.diff) ? e.diff : '',
    ].map(csvCell).join(','))
    downloadFile(`vynel-audit-${stamp}.csv`, '\uFEFF' + [header.join(','), ...rows].join('\n'), 'text/csv;charset=utf-8')
  }

  if (!page.data && page.loading) return <Loading error={page.error} onRetry={page.reload} />
  if (!page.data) return <Loading error={page.error} onRetry={page.reload} />

  return (
    <div className="card">
      <div className="card-head" style={{ gap: 10 }}>
        <div className="row" style={{ gap: 8, flex: '1 1 320px' }}>
          <div className="search-box" style={{ flex: '1 1 200px', maxWidth: 300 }}>
            <span className="search-icon"><Icon name="search" size={15} /></span>
            <input
              className="input sm"
              value={q}
              onChange={(e) => setQ(e.target.value)}
              placeholder={t('audit.search_placeholder')}
            />
          </div>
          <Select className="input sm" style={{ width: 150 }} value={actor} onChange={(e) => setActor(e.target.value)}>
            <option value="">{t('audit.filter_actor_all')}</option>
            {actorFilterOptions.map(([k, label]) => <option key={k} value={k}>{label}</option>)}
          </Select>
          <Select className="input sm" style={{ width: 175 }} searchable value={entity} onChange={(e) => setEntity(e.target.value)}>
            <option value="">{t('audit.filter_entity_all')}</option>
            {Object.entries(entityLabels).map(([k, labelKey]) => <option key={k} value={k}>{t(labelKey)}</option>)}
          </Select>
          <input
            className="input sm mono"
            style={{ width: 175 }}
            value={action}
            onChange={(e) => setAction(e.target.value)}
            placeholder={t('audit.filter_action_placeholder')}
          />
          {hasFilters && (
            <button type="button" className="btn ghost sm" onClick={clearFilters}>
              {t('audit.clear_filters')}
            </button>
          )}
        </div>
        <div className="row" style={{ gap: 6 }}>
          <span className="small muted num">{t('audit.shown_of', { shown: items.length, total })}</span>
          <button type="button" className="btn ghost sm" disabled={items.length === 0} onClick={exportJson}>
            <Icon name="download" size={14} />{' '}{t('audit.export_json')}
          </button>
          <button type="button" className="btn ghost sm" disabled={items.length === 0} onClick={exportCsv}>
            <Icon name="download" size={14} />{' '}{t('audit.export_csv')}
          </button>
        </div>
      </div>

      {page.error && (
        <div className="card-pad" style={{ paddingTop: 0 }}>
          <div className="alert pink alert-row">
            <span className="grow">{page.error}</span>
            <button type="button" className="btn sm" onClick={page.reload}>{t('ui.retry')}</button>
          </div>
        </div>
      )}

      {items.length === 0 ? (
        <Empty>{hasFilters ? t('audit.no_matches') : t('audit.no_changes_yet')}</Empty>
      ) : (
        <>
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t('audit.when')}</th>
                  <th>{t('audit.who')}</th>
                  <th>{t('audit.what')}</th>
                  <th>{t('audit.object')}</th>
                  <th>{t('audit.details')}</th>
                </tr>
              </thead>
              <tbody>
                {items.map((e) => {
                  const hasDiff = hasMeaningfulDiff(e.diff)
                  const isOpen = expandedId === e.id
                  const actorKindLabel = actors[e.actor] || e.actor
                  const resolvedLabel = e.actorLabel || e.actorId
                  const showLabel = Boolean(resolvedLabel && resolvedLabel !== e.actor && resolvedLabel !== actorKindLabel)
                  const entName = entityLabels[e.entity] ? t(entityLabels[e.entity]) : e.entity
                  return (
                    <Fragment key={e.id}>
                      <tr
                        className={hasDiff ? 'click' : undefined}
                        onClick={hasDiff ? () => setExpandedId(isOpen ? null : e.id) : undefined}
                      >
                        <td className="nowrap small text-2 num">{dateTime(e.ts)}</td>
                        <td className="nowrap small" title={e.actorId && e.actorLabel && e.actorLabel !== e.actorId ? e.actorId : undefined}>
                          {actorKindLabel}
                          {showLabel && <span className="muted"> {resolvedLabel}</span>}
                        </td>
                        <td className="nowrap mono small miku-text">{e.action}</td>
                        <td className="nowrap small text-2">
                          {entName}{e.entityId ? ` #${e.entityId}` : ''}
                        </td>
                        <td className="mono small muted ellipsis" style={{ maxWidth: 380 }} title={hasDiff ? e.diff : undefined}>
                          {hasDiff ? e.diff : ''}
                        </td>
                      </tr>
                      {isOpen && hasDiff && (
                        <tr>
                          <td colSpan={5} style={{ paddingTop: 0, background: 'var(--container-low)' }}>
                            <pre className="snippet" style={{ marginTop: 0 }}>{prettyDiff(e.diff)}</pre>
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  )
                })}
              </tbody>
            </table>
          </div>
          {hasMore && (
            <div className="card-pad" style={{ display: 'flex', justifyContent: 'center', paddingTop: 12 }}>
              <button type="button" className="btn" disabled={loadingMore} onClick={loadMore}>
                {loadingMore ? <span className="spinner" /> : null}
                {t('audit.load_more')}
              </button>
            </div>
          )}
        </>
      )}
    </div>
  )
}
