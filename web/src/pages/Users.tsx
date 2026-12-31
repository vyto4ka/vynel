import { FormEvent, useEffect, useMemo, useRef, useState } from 'react'
import { del, get, Group, patch, post, SubConfig, Template, User, UserDetails } from '../api'
import { fetchCached, getCacheEntry, invalidateCache, prefetch } from '../cache'
import { UserExtras } from '../extras'
import { addMonths, ago, bytes, clientTypes, date, dateTime, fromDateInput, GiB, isOnline, left, resetLabels, statusInfo, toDateInput, toGiBInput } from '../format'
import { Badge, Bar, ChartLegend, CopyField, copyText, DatePicker, Drawer, Empty, Field, Icon, Info, isEditable, Loading, Menu, Modal, Select, SplitButton, Switch, Tabs, TrafficChart, TrafficLimitInput, useAction, useConfirm, useEscape, useLoad, useRangeSelection, useToast } from '../ui'
import { t as tr, Trans } from '../i18n'
import { scrubDemoText, useDemo, useEngineer } from '../mode'
import { markSetupLinkCopied } from '../setup'

const pageSize = 200

// Колонки, по которым сортирует сервер (список идёт страницами).
type SortKey = 'username' | 'status' | 'traffic' | 'expire' | 'groups' | 'online' | 'created'
const columns: [SortKey, string, string][] = [
  ['username', tr('users.name'), ''], ['status', tr('users.status'), ''], ['traffic', tr('common.traffic'), 'hide-sm'], ['expire', tr('users.expires'), ''],
  ['groups', tr('common.groups'), 'hide-sm'], ['online', tr('users.last_online'), 'hide-sm'], ['created', tr('users.created'), 'hide-lg'],
]

function savedSort(): { key: SortKey | ''; desc: boolean } {
  try {
    const v = JSON.parse(localStorage.getItem('vynel.users.sort') || '')
    if (v && typeof v.key === 'string') return v
  } catch { /* по умолчанию */ }
  return { key: '', desc: false }
}

function openId(): number | null {
  const m = location.hash.match(/^#\/users\/(\d+)/)
  return m ? Number(m[1]) : null
}

// Deep-links: #/users/new открывает форму создания, #/users/transfer — перенос.
function hashAction(): 'new' | 'transfer' | null {
  if (/^#\/users\/new($|\?)/.test(location.hash)) return 'new'
  if (/^#\/users\/transfer($|\?)/.test(location.hash)) return 'transfer'
  return null
}

type UsersFilters = {
  q: string
  status: string
  group: number
  online: boolean
  expiring: number
}

function isUsersListHash(hash: string): boolean {
  if (!hash || !hash.startsWith('#/users')) return false
  const path = hash.split('?')[0]
  return path === '#/users' || /^#\/users\/\d+$/.test(path)
}

function parseUsersQuery(): UsersFilters {
  const raw = location.hash.replace(/^#\/?/, '')
  const qIdx = raw.indexOf('?')
  const params = new URLSearchParams(qIdx >= 0 ? raw.slice(qIdx + 1) : '')
  const q = params.get('q') ?? params.get('search') ?? ''
  const status = params.get('status') ?? ''
  const g = Number(params.get('group'))
  const group = Number.isFinite(g) && g > 0 ? Math.floor(g) : 0
  const onVal = params.get('online')
  const online = onVal === '1' || onVal === 'true'
  const exp = Number(params.get('expiring'))
  const expiring = Number.isFinite(exp) && exp > 0 ? Math.floor(exp) : 0
  return { q, status, group, online, expiring }
}

function buildUsersQuery(f: UsersFilters): string {
  const qs = new URLSearchParams()
  if (f.q.trim()) qs.set('q', f.q.trim())
  if (f.status) qs.set('status', f.status)
  if (f.group > 0) qs.set('group', String(f.group))
  if (f.online) qs.set('online', '1')
  if (f.expiring > 0) qs.set('expiring', String(f.expiring))
  return qs.toString()
}

export function Users() {
  const initFilters = useRef<UsersFilters | null>(null)
  if (!initFilters.current) initFilters.current = parseUsersQuery()
  const [sort, setSort] = useState(savedSort)
  const [search, setSearch] = useState(initFilters.current.q)
  const [debouncedSearch, setDebouncedSearch] = useState(initFilters.current.q)
  const [statusFilter, setStatusFilter] = useState(initFilters.current.status)
  const [groupFilter, setGroupFilter] = useState(initFilters.current.group)
  const [onlineFilter, setOnlineFilter] = useState(initFilters.current.online)
  const [expiringFilter, setExpiringFilter] = useState(initFilters.current.expiring)
  const [selected, setSelected] = useState<number[]>([])
  const [creating, setCreating] = useState(hashAction() === 'new')
  const [transfer, setTransfer] = useState(hashAction() === 'transfer')
  const [open, setOpen] = useState<number | null>(openId)
  const [page, setPage] = useState(0)
  const [hoveredRow, setHoveredRow] = useState<number | null>(null)
  const [focusedRow, setFocusedRow] = useState<number | null>(null)
  const searchRef = useRef<HTMLInputElement>(null)
  const selectAllRef = useRef<HTMLInputElement>(null)
  const act = useAction()
  const confirm = useConfirm()
  const toast = useToast()
  const { demo } = useDemo()
  const standard = true

  useEffect(() => {
    const timer = setTimeout(() => setDebouncedSearch(search), 220)
    return () => clearTimeout(timer)
  }, [search])
  useEffect(() => { setPage(0); setSelected([]) }, [sort, debouncedSearch, statusFilter, groupFilter, onlineFilter, expiringFilter])
  useEffect(() => {
    try { localStorage.setItem('vynel.users.sort', JSON.stringify(sort)) } catch { /* приватное окно */ }
  }, [sort])

  const currentQuery = useMemo(
    () => buildUsersQuery({ q: debouncedSearch, status: statusFilter, group: groupFilter, online: onlineFilter, expiring: expiringFilter }),
    [debouncedSearch, statusFilter, groupFilter, onlineFilter, expiringFilter],
  )

  useEffect(() => {
    if (!isUsersListHash(location.hash)) return
    const base = open ? `#/users/${open}` : '#/users'
    const next = currentQuery ? `${base}?${currentQuery}` : base
    if (location.hash !== next) {
      history.replaceState(history.state, '', next)
    }
  }, [currentQuery, open])

  // Страницами: с десятками тысяч пользователей весь список разом тормозил и панель, и браузер.
  const usersPath = `users?search=${encodeURIComponent(debouncedSearch)}&status=${encodeURIComponent(statusFilter)}${groupFilter ? `&group=${groupFilter}` : ''}${onlineFilter ? '&online=1' : ''}${expiringFilter ? `&expiring=${expiringFilter}` : ''}&sort=${sort.key}&dir=${sort.desc ? 'desc' : 'asc'}&limit=${pageSize}&offset=${page * pageSize}`
  const list = useLoad(() => get<{ users: User[]; total: number }>(usersPath), [sort, debouncedSearch, statusFilter, groupFilter, onlineFilter, expiringFilter, page], 20000, { cacheKey: usersPath, staleTimeMs: 8000 })
  const users = { ...list, data: list.data?.users }
  const total = list.data?.total ?? 0
  useEffect(() => {
    if (list.data && page > 0 && page * pageSize >= total) {
      setPage(Math.max(0, Math.ceil(total / pageSize) - 1))
    }
  }, [page, total, list.data])
  const groups = useLoad(() => get<Group[]>('groups'), [], 0, { cacheKey: 'groups', staleTimeMs: 20000 })
  const templates = useLoad(() => get<Template[]>('templates'), [], 0, { cacheKey: 'templates', staleTimeMs: 30000 })
  const groupName = useMemo(() => new Map((groups.data || []).map((g) => [g.id, g.name])), [groups.data])

  useEffect(() => {
    const h = () => {
      setOpen(openId())
      const a = hashAction()
      if (a === 'new') setCreating(true)
      if (a === 'transfer') setTransfer(true)
      if (isUsersListHash(location.hash)) {
        const f = parseUsersQuery()
        setSearch(f.q)
        setDebouncedSearch(f.q)
        setStatusFilter(f.status)
        setGroupFilter(f.group)
        setOnlineFilter(f.online)
        setExpiringFilter(f.expiring)
      }
    }
    window.addEventListener('hashchange', h)
    return () => window.removeEventListener('hashchange', h)
  }, [])

  const show = (id: number | null) => {
    const base = id ? `#/users/${id}` : '#/users'
    const next = currentQuery ? `${base}?${currentQuery}` : base
    history.replaceState(history.state, '', next)
    setOpen(id)
  }

  const closeModalToList = () => {
    if (hashAction()) {
      const next = currentQuery ? `#/users?${currentQuery}` : '#/users'
      history.replaceState(history.state, '', next)
    }
  }

  const hasFilters = Boolean(search || statusFilter || groupFilter || onlineFilter || expiringFilter)
  const resetFilters = () => {
    setSearch('')
    setDebouncedSearch('')
    setStatusFilter('')
    setGroupFilter(0)
    setOnlineFilter(false)
    setExpiringFilter(0)
  }

  // Первое нажатие — по возрастанию, второе — по убыванию, третье — сброс.
  const toggle = (k: SortKey) => setSort(sort.key !== k ? { key: k, desc: false } : !sort.desc ? { key: k, desc: true } : { key: '', desc: false })

  const pageIds = useMemo(() => (users.data || []).map((u) => u.id), [users.data])
  const allPageSelected = pageIds.length > 0 && pageIds.every((id) => selected.includes(id))
  const somePageSelected = pageIds.some((id) => selected.includes(id))
  useEffect(() => {
    if (selectAllRef.current) selectAllRef.current.indeterminate = somePageSelected && !allPageSelected
  }, [somePageSelected, allPageSelected])

  const { toggleItem, resetAnchor } = useRangeSelection(pageIds, selected, setSelected)
  useEffect(() => { resetAnchor() }, [page, sort, debouncedSearch, statusFilter, groupFilter, onlineFilter, expiringFilter, resetAnchor])

  // В лёгком режиме — короткая таблица без массовых операций.
  const visibleColumns = standard ? columns : columns.filter(([k]) => ['username', 'status', 'expire', 'online'].includes(k))
  const toggleSelectAll = () => {
    resetAnchor()
    if (allPageSelected) setSelected(selected.filter((id) => !pageIds.includes(id)))
    else setSelected(Array.from(new Set([...selected, ...pageIds])))
  }

  const runBulk = async (body: Record<string, unknown>, confirmText?: string, confirmOk = tr('common.delete'), danger = true) => {
    if (selected.length === 0) return
    if (confirmText && !(await confirm(confirmText, confirmOk, danger))) return
    const r = await act(() => post<{ done: number; failed: number }>('users/bulk', { ids: selected, ...body }))
    if (r) {
      toast(r.failed ? tr('users.bulk_failed', r) : tr('users.bulk_done', r), r.failed > 0)
      selected.forEach((id) => invalidateCache(`user:${id}`))
      setSelected([])
      users.reload()
      groups.reload()
    }
  }

  const quickCopySubLink = async (u: User) => {
    const cached = getCacheEntry<UserDetails>(`user:${u.id}`)?.data
    const details = cached || (await act(() => fetchCached<UserDetails>(`user:${u.id}`, () => get<UserDetails>(`users/${u.id}`))))
    if (!details) return
    if (!details.subUrl) {
      toast(details.subError || tr('users.no_link_short'), true)
      return
    }
    await copyText(details.subUrl)
    markSetupLinkCopied()
    toast(tr('ui.copied'))
  }

  const quickExtendMonth = async (u: User) => {
    const r = await act(() => post(`users/${u.id}/extend`, { months: 1 }), tr('users.extended_by_mo', { m: 1 }))
    if (r !== undefined) {
      invalidateCache(`user:${u.id}`)
      users.reload()
    }
  }

  const quickToggleEnabled = async (u: User) => {
    const next = !u.enabled
    const r = await act(() => patch(`users/${u.id}`, { enabled: next }), next ? tr('users.enabled') : tr('users.disabled'))
    if (r !== undefined) {
      invalidateCache(`user:${u.id}`)
      users.reload()
    }
  }

  const overlayOpen = creating || transfer || open !== null
  useEscape(selected.length > 0 && !overlayOpen, () => setSelected([]))

  useEffect(() => {
    if (overlayOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (isEditable(e.target)) return
      if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey) {
        e.preventDefault()
        searchRef.current?.focus()
        searchRef.current?.select()
        return
      }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'a' && pageIds.length > 0) {
        e.preventDefault()
        if (allPageSelected) setSelected((prev) => prev.filter((id) => !pageIds.includes(id)))
        else setSelected((prev) => Array.from(new Set([...prev, ...pageIds])))
        return
      }
      if ((e.key === 'Delete' || e.key === 'Backspace') && selected.length > 0 && !e.ctrlKey && !e.metaKey && !e.altKey) {
        e.preventDefault()
        void runBulk({ action: 'delete' }, tr('users.bulk_delete_confirm', { n: selected.length }))
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [overlayOpen, pageIds, allPageSelected, selected])

  return (
    <>
      <div className="toolbar">
        <div className="grow search-box" style={{ minWidth: 210 }}>
          <input
            ref={searchRef}
            className="input"
            style={!search ? { paddingRight: 32 } : undefined}
            placeholder={tr('users.search_by_name_or_note')}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
          <span className="muted search-icon"><Icon name="search" size={18} /></span>
          {!search && (
            <kbd
              className="cmdk-kbd hide-sm"
              aria-hidden
              style={{ position: 'absolute', right: 9, top: '50%', transform: 'translateY(-50%)', pointerEvents: 'none' }}
            >
              /
            </kbd>
          )}
        </div>
        {standard && (
          <>
            <Select className="input" style={{ width: 'auto' }} value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)}>
              <option value="">{tr('users.filter_all_statuses')}</option>
              {Object.entries(statusInfo).map(([k, v]) => <option key={k} value={k}>{v.label}</option>)}
            </Select>
            {(groups.data?.length ?? 0) > 0 && (
              <Select className="input" style={{ width: 'auto', maxWidth: '100%' }} value={groupFilter} onChange={(e) => setGroupFilter(Number(e.target.value))}>
                <option value={0}>{tr('users.filter_all_groups')}</option>
                {groups.data!.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
              </Select>
            )}
            <button
              type="button"
              className={'chip-btn' + (onlineFilter ? ' on' : '')}
              aria-pressed={onlineFilter}
              onClick={() => setOnlineFilter((v) => !v)}
            >
              <span className="online-dot" />
              {tr('common.online')}
            </button>
            <button
              type="button"
              className={'chip-btn' + (expiringFilter > 0 ? ' on' : '')}
              aria-pressed={expiringFilter > 0}
              onClick={() => setExpiringFilter((v) => (v > 0 ? 0 : 7))}
            >
              {tr('users.filter_expiring')}
            </button>
            {hasFilters && (
              <button type="button" className="btn ghost sm" onClick={resetFilters}>
                <Icon name="close" size={14} />{' '}{tr('users.reset_filters')}
              </button>
            )}
          </>
        )}
        {standard && (
          <>
            <button type="button" className="btn ghost hide-sm nowrap" title={tr('users.export_info')} onClick={() => doExport(search, statusFilter, groupFilter, act)}>
              <Icon name="download" /> <span>{tr('users.export')}</span>
            </button>
            <button type="button" className="btn hide-sm nowrap" onClick={() => setTransfer(true)}>
              <Icon name="move" /> <span>{tr('users.transfer')}</span>
            </button>
            <span className="show-sm">
              <Menu
                title={tr('common.more_actions')}
                items={[
                  { label: tr('users.export'), icon: 'download', onClick: () => doExport(search, statusFilter, groupFilter, act) },
                  { label: tr('users.transfer'), icon: 'move', onClick: () => setTransfer(true) },
                ]}
              />
            </span>
          </>
        )}
        <button type="button" className="btn primary nowrap" onClick={() => setCreating(true)}>
          <Icon name="plus" /> <span>{tr('common.user')}</span>
        </button>
      </div>

      {standard && selected.length > 0 && (
        <div className="card card-pad row between" style={{ marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
          <div className="row" style={{ gap: 8 }}>
            <b>{tr('users.bulk_selected', { n: selected.length })}</b>
            <button type="button" className="btn sm ghost" onClick={() => setSelected([])}>{tr('users.bulk_clear')}</button>
          </div>
          <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
            <SplitButton
              label={tr('users.bulk_extend_month')}
              onClick={() => runBulk({ action: 'extend', months: 1, days: 0 })}
              items={[
                { label: tr('users.bulk_extend_days', { d: 7 }), onClick: () => runBulk({ action: 'extend', months: 0, days: 7 }) },
                { label: <Trans k="users.mo_2" v={{ m: 3 }} />, onClick: () => runBulk({ action: 'extend', months: 3, days: 0 }) },
                { label: <Trans k="users.mo_2" v={{ m: 6 }} />, onClick: () => runBulk({ action: 'extend', months: 6, days: 0 }) },
                { label: <Trans k="users.mo_2" v={{ m: 12 }} />, onClick: () => runBulk({ action: 'extend', months: 12, days: 0 }) },
              ]}
            />
            <button type="button" className="btn sm" onClick={() => runBulk({ action: 'reset' })}>{tr('users.bulk_reset_traffic')}</button>
            <button type="button" className="btn sm" onClick={() => runBulk({ action: 'enable' })}>{tr('users.bulk_enable')}</button>
            <button type="button" className="btn sm" onClick={() => runBulk({ action: 'disable' })}>{tr('users.bulk_disable')}</button>
            {(groups.data?.length ?? 0) > 0 && (
              <>
                <Select className="input sm" style={{ width: 'auto', maxWidth: '100%' }} value="" onChange={(e) => {
                  const gid = Number(e.target.value)
                  if (gid > 0) runBulk({ action: 'addGroup', groupId: gid })
                }}>
                  <option value="">{tr('users.bulk_add_group')}</option>
                  {groups.data!.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
                </Select>
                <Select className="input sm" style={{ width: 'auto', maxWidth: '100%' }} value="" onChange={(e) => {
                  const gid = Number(e.target.value)
                  if (gid > 0) runBulk({ action: 'removeGroup', groupId: gid })
                }}>
                  <option value="">{tr('users.bulk_remove_group')}</option>
                  {groups.data!.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
                </Select>
              </>
            )}
            {(templates.data?.length ?? 0) > 0 && (
              <Select className="input sm" style={{ width: 'auto', maxWidth: '100%' }} value="" onChange={(e) => {
                const tid = Number(e.target.value)
                const tpl = templates.data?.find((t) => t.id === tid)
                if (tpl) {
                  runBulk(
                    { action: 'applyTemplate', templateId: tid, applyExpiry: false },
                    tr('users.bulk_apply_template_confirm', { name: tpl.name, n: selected.length }),
                    tr('users.bulk_apply_template_ok'),
                    false,
                  )
                }
              }}>
                <option value="">{tr('users.bulk_apply_template')}</option>
                {templates.data!.map((tpl) => <option key={tpl.id} value={tpl.id}>{tpl.name}</option>)}
              </Select>
            )}
            <button type="button" className="btn sm danger" onClick={() => runBulk({ action: 'delete' }, tr('users.bulk_delete_confirm', { n: selected.length }))}>{tr('users.bulk_delete')}</button>
          </div>
        </div>
      )}

      <div className="card">
        {!users.data ? <Loading error={users.error} onRetry={users.reload} /> : users.data.length === 0 ? (
          <Empty
            icon="users"
            action={hasFilters ? (
              <button type="button" className="btn sm" onClick={resetFilters}>
                <Icon name="close" size={14} />{' '}{tr('users.reset_filters')}
              </button>
            ) : (
              <button type="button" className="btn primary" onClick={() => setCreating(true)}><Icon name="plus" />{' '}{tr('common.user')}</button>
            )}
          >
            {hasFilters ? tr('users.nobody_found') : <>{tr('users.no_users_yet')}<br />{tr('users.press_user_a_name_is')}</>}
          </Empty>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  {standard && (
                    <th style={{ width: 32 }} onClick={(e) => e.stopPropagation()}>
                      <input ref={selectAllRef} type="checkbox" checked={allPageSelected} onChange={toggleSelectAll} />
                    </th>
                  )}
                  {visibleColumns.map(([k, label, cls]) => (
                    <th key={k} className={'sortable ' + cls + (sort.key === k ? ' sorted' : '')} onClick={() => toggle(k)} aria-sort={sort.key === k ? (sort.desc ? 'descending' : 'ascending') : 'none'}>
                      {label}<span className="sort-mark">{sort.key === k ? (sort.desc ? ' ↓' : ' ↑') : ' ↕'}</span>
                    </th>
                  ))}
                  {standard && <th className="hide-sm" style={{ width: 1 }} />}
                </tr>
              </thead>
              <tbody>
                {users.data.map((u) => {
                  const st = statusInfo[u.status]
                  const isSel = selected.includes(u.id)
                  const groupsText = u.groupIds.map((g) => groupName.get(g)).filter(Boolean).join(', ')
                  const rowActive = hoveredRow === u.id || focusedRow === u.id
                  return (
                    <tr
                      key={u.id}
                      className={'click' + (open === u.id || isSel ? ' selected' : '')}
                      onMouseEnter={() => {
                        setHoveredRow(u.id)
                        prefetch(`user:${u.id}`, () => get<UserDetails>(`users/${u.id}`), 15000)
                      }}
                      onMouseLeave={() => setHoveredRow((cur) => (cur === u.id ? null : cur))}
                      onMouseDown={(e) => { if (e.shiftKey) e.preventDefault() }}
                      onClick={(e) => {
                        if (e.shiftKey || e.ctrlKey || e.metaKey) {
                          e.preventDefault()
                          toggleItem(u.id, e.shiftKey)
                          return
                        }
                        show(u.id)
                      }}
                    >
                      {standard && (
                        <td
                          onMouseDown={(e) => { if (e.shiftKey) e.preventDefault() }}
                          onClick={(e) => { e.stopPropagation(); toggleItem(u.id, e.shiftKey) }}
                        >
                          <input type="checkbox" checked={isSel} onChange={() => {}} />
                        </td>
                      )}
                      <td>
                        <div className="row" style={{ gap: 8, flexWrap: 'nowrap' }}>
                          {isOnline(u.onlineAt) && <span className="online-dot" title={tr('common.online_2')} />}
                          <b>{u.username}</b>
                        </div>
                        {u.note && <div className="muted small ellipsis" style={{ maxWidth: 220 }}>{demo ? scrubDemoText(u.note) : u.note}</div>}
                        {standard && (
                          <span className="show-sm muted small">
                            <br />
                            {bytes(u.trafficUsed)} / {bytes(u.trafficLimit)}
                            {groupsText ? ` · ${groupsText}` : ''}
                          </span>
                        )}
                      </td>
                      <td><Badge color={st.color} dot>{st.label}</Badge></td>
                      {standard && (
                        <td className="hide-sm" style={{ minWidth: 115 }}>
                          <div className="small text-2">{bytes(u.trafficUsed)} / {bytes(u.trafficLimit)}</div>
                          {u.trafficLimit != null && <Bar value={u.trafficUsed} max={u.trafficLimit} />}
                        </td>
                      )}
                      <td className="nowrap">
                        <div>{u.expireAt ? date(u.expireAt) : '∞'}</div>
                        <div className={'small ' + (u.expireAt && u.expireAt - Date.now() / 1000 < 7 * 86400 ? 'pink-text' : 'muted')}>{left(u.expireAt)}</div>
                      </td>
                      {standard && <td className="small text-2 hide-sm">{groupsText || '—'}</td>}
                      <td className="small muted nowrap hide-sm">{isOnline(u.onlineAt) ? <span className="miku-text">{tr('common.now')}</span> : ago(u.onlineAt)}</td>
                      {standard && <td className="small muted nowrap hide-lg">{date(u.createdAt)}</td>}
                      {standard && (
                        <td
                          className="hide-sm nowrap"
                          style={{ textAlign: 'right' }}
                          onClick={(e) => e.stopPropagation()}
                          onFocus={() => setFocusedRow(u.id)}
                          onBlur={() => setFocusedRow((cur) => (cur === u.id ? null : cur))}
                        >
                          <div className="row" style={{ gap: 2, flexWrap: 'nowrap', justifyContent: 'flex-end', opacity: rowActive ? 1 : 0.35, transition: 'opacity .14s' }}>
                            <button
                              type="button"
                              className="btn ghost icon sm"
                              title={tr('users.quick_copy_link')}
                              aria-label={tr('users.quick_copy_link')}
                              onClick={() => void quickCopySubLink(u)}
                            >
                              <Icon name="copy" size={15} />
                            </button>
                            <button
                              type="button"
                              className="btn ghost sm"
                              title={tr('users.quick_extend_month')}
                              style={{ padding: '0 6px', height: 28 }}
                              onClick={() => void quickExtendMonth(u)}
                            >
                              {tr('users.bulk_extend_month')}
                            </button>
                            <button
                              type="button"
                              className={'btn ghost icon sm' + (u.enabled ? '' : ' miku-text')}
                              title={u.enabled ? tr('users.disable') : tr('users.enable')}
                              aria-label={u.enabled ? tr('users.disable') : tr('users.enable')}
                              onClick={() => void quickToggleEnabled(u)}
                            >
                              <Icon name="power" size={15} />
                            </button>
                          </div>
                        </td>
                      )}
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
        {total > pageSize && (
          <div className="row between card-pad small text-2">
            <span><Trans k="common.of" v={{ v: page * pageSize + 1, min: Math.min(total, (page + 1) * pageSize), total: total }} /></span>
            <div className="row" style={{ gap: 6 }}>
              <button type="button" className="btn sm ghost" disabled={page === 0} onClick={() => setPage(page - 1)}>{tr('common.back')}</button>
              <button type="button" className="btn sm ghost" disabled={(page + 1) * pageSize >= total} onClick={() => setPage(page + 1)}>{tr('common.next')}</button>
            </div>
          </div>
        )}
      </div>

      {creating && (
        <CreateUser
          groups={groups.data || []}
          onClose={() => { setCreating(false); closeModalToList() }}
          onCreated={(u) => { setCreating(false); users.reload(); show(u.id) }}
        />
      )}
      {transfer && (
        <TransferUsers
          onClose={() => { setTransfer(false); closeModalToList() }}
          onImported={() => { users.reload(); groups.reload() }}
        />
      )}
      {open && <UserDrawer key={open} id={open} groups={groups.data || []} onClose={() => show(null)} onChanged={users.reload} />}
    </>
  )
}

// Число из поля: пусто — «как в шаблоне» (null).
const num = (v: string): number | null => (v.trim() === '' ? null : Math.max(0, Number(v.replace(',', '.')) || 0))

type TransferReport = {
  total: number
  created: number
  updated: number
  skipped: number
  renamed: number
  failed: number
  problems: string[]
  missingGroups: string[]
  createdGroups?: string[]
  dryRun?: boolean
}

// Экспорт пользователей в JSON-файл — отдельное действие тулбара (не часть модала переноса).
async function doExport(search: string, status: string, group: number, act: ReturnType<typeof useAction>) {
  const qs = new URLSearchParams()
  if (search) qs.set('search', search)
  if (status) qs.set('status', status)
  if (group) qs.set('group', String(group))
  const qstr = qs.toString()
  const f = await act(() => get<any>(`users/export${qstr ? `?${qstr}` : ''}`), tr('users.exported'))
  if (!f) return
  const name = f.meta?.source === 'remnawave' || f.meta?.source === '3x-ui' ? `users-${f.meta.source}.json` : 'users-export.json'
  const blob = new Blob([JSON.stringify(f, null, 2)], { type: 'application/json' })
  const a = document.createElement('a')
  a.href = URL.createObjectURL(blob)
  a.download = name
  a.click()
  URL.revokeObjectURL(a.href)
}

// Перенос пользователей: импорт из файла или напрямую из Remnawave по API.
// UUID и ссылки подписок (shortUuid) сохраняются — клиенты продолжают работать на новой панели.
function TransferUsers({ onClose, onImported }: { onClose: () => void; onImported: () => void }) {
  const act = useAction()
  const [tab, setTab] = useState<'file' | 'remnawave'>('file')
  const [mode, setMode] = useState<'skip' | 'upsert' | 'rename'>('skip')
  const [reissue, setReissue] = useState(false)
  const [createGroups, setCreateGroups] = useState(true)
  const [withTraffic, setWithTraffic] = useState(true)
  const [file, setFile] = useState<File | null>(null)
  const [remnaUrl, setRemnaUrl] = useState('')
  const [remnaToken, setRemnaToken] = useState('')
  const [report, setReport] = useState<TransferReport | null>(null)

  const doImport = async (dryRun: boolean) => {
    if (tab === 'file') {
      if (!file) return
      const text = (await file.text()).replace(/^\uFEFF/, '')
      let filePayload: unknown = text
      try {
        filePayload = JSON.parse(text)
      } catch {
        // Invalid JSON still goes to the backend so the server reports a uniform 400 error.
      }
      const r = await act(() => post<TransferReport>('users/import', {
        file: filePayload,
        mode,
        reissueTokens: reissue,
        createGroups,
        withTraffic,
        dryRun,
      }), dryRun ? undefined : tr('users.imported'))
      if (r) {
        setReport(r)
        if (!dryRun) onImported()
      }
    } else {
      if (!remnaUrl.trim() || !remnaToken.trim()) return
      const r = await act(() => post<TransferReport>('users/import-remnawave', {
        url: remnaUrl.trim(),
        token: remnaToken.trim(),
        mode,
        reissueTokens: reissue,
        createGroups,
        withTraffic,
        dryRun,
      }), dryRun ? undefined : tr('users.imported'))
      if (r) {
        setReport(r)
        if (!dryRun) onImported()
      }
    }
  }

  const canImport = tab === 'file' ? !!file : (!!remnaUrl.trim() && !!remnaToken.trim())

  return (
    <Modal
      title={tr('users.transfer_users')}
      onClose={onClose}
      wide
      footer={
        <>
          <button type="button" className="btn ghost" onClick={onClose}>{tr('common.cancel')}</button>
          <button type="button" className="btn" disabled={!canImport} onClick={() => doImport(true)}>{tr('users.import_dry_run_btn')}</button>
          <button type="submit" form="transfer-users-form" className="btn primary" disabled={!canImport}>
            <Icon name="upload" />{' '}{tr('users.import_2')}
          </button>
        </>
      }
    >
      <Tabs
        value={tab}
        onChange={(v) => { setTab(v as 'file' | 'remnawave'); setReport(null) }}
        items={[
          { id: 'file', label: tr('users.import_tab_file') },
          { id: 'remnawave', label: tr('users.import_tab_remnawave') },
        ]}
      />
      <form id="transfer-users-form" onSubmit={(e) => { e.preventDefault(); if (canImport) doImport(false) }}>
        {tab === 'file' ? (
          <Field label={tr('users.file')} help={tr('users.file_help')}>
            <input className="input" type="file" accept=".json,application/json" onChange={(e) => { setFile(e.target.files?.[0] || null); setReport(null) }} />
          </Field>
        ) : (
          <>
            <div className="small muted" style={{ marginBottom: 12 }}>{tr('users.remnawave_api_hint')}</div>
            <Field label={tr('users.remnawave_url')}>
              <input className="input mono" value={remnaUrl} onChange={(e) => { setRemnaUrl(e.target.value); setReport(null) }} placeholder="https://panel.example.com" />
            </Field>
            <Field label={tr('users.remnawave_token')}>
              <input className="input mono" type="password" value={remnaToken} onChange={(e) => { setRemnaToken(e.target.value); setReport(null) }} placeholder="eyJhbGciOi..." />
            </Field>
          </>
        )}
        <Field label={tr('users.mode')}>
          <Select className="input" value={mode} onChange={(e) => setMode(e.target.value as 'skip' | 'upsert' | 'rename')}>
            <option value="skip">{tr('users.mode_skip')}</option>
            <option value="upsert">{tr('users.mode_upsert')}</option>
            <option value="rename">{tr('users.mode_rename')}</option>
          </Select>
        </Field>
        <div className="check-list">
          <label className="check">
            <input type="checkbox" checked={createGroups} onChange={(e) => setCreateGroups(e.target.checked)} />{' '}{tr('users.import_create_groups')}
          </label>
          <label className="check">
            <input type="checkbox" checked={withTraffic} onChange={(e) => setWithTraffic(e.target.checked)} />{' '}{tr('users.import_with_traffic')}
          </label>
          <label className="check">
            <input type="checkbox" checked={reissue} onChange={(e) => setReissue(e.target.checked)} />{' '}{tr('users.reissue_on_import')}
          </label>
        </div>
        {report && (
          <div className={'alert ' + (report.dryRun ? 'green' : 'amber')} style={{ marginTop: 14 }}>
            <Trans k={report.dryRun ? 'users.import_dry_run_report' : 'users.import_report'} v={{ total: report.total, created: report.created, updated: report.updated, skipped: report.skipped, failed: report.failed }} />
            {(report.createdGroups?.length ?? 0) > 0 && <div style={{ marginTop: 6 }} className="small"><Trans k="users.import_created_groups" v={{ v: report.createdGroups!.join(', ') }} /></div>}
            {report.problems?.length > 0 && <div style={{ marginTop: 6 }} className="small">{report.problems.map((p, i) => <div key={i}>{p}</div>)}</div>}
            {report.missingGroups?.length > 0 && <div style={{ marginTop: 6 }} className="small"><Trans k="users.import_missing_groups" v={{ v: report.missingGroups.join(', ') }} /></div>}
          </div>
        )}
      </form>
    </Modal>
  )
}

function formatInviteMessage(u: User, subUrl: string, customTemplate?: string): string {
  const expires = u.expireAt ? date(u.expireAt) : tr('users.no_expiry')
  const traffic = u.trafficLimit != null ? bytes(u.trafficLimit) : tr('users.no_limit')
  const tpl = customTemplate?.trim()
  if (tpl) {
    const vars: Record<string, string> = {
      url: subUrl,
      link: subUrl,
      subUrl,
      username: u.username,
      user: u.username,
      expires,
      expire: expires,
      traffic,
    }
    return tpl.replace(/\{\{?\s*([a-zA-Z0-9_]+)\s*\}?\}/g, (m, k) => (k in vars ? vars[k] : m))
  }
  return tr('users.invite_default', { username: u.username, url: subUrl, expires })
}

function sameIds(a: number[], b: number[]): boolean {
  if (a.length !== b.length) return false
  const sa = [...a].sort((x, y) => x - y)
  const sb = [...b].sort((x, y) => x - y)
  return sa.every((v, i) => v === sb[i])
}

function CreateUser({ groups, onClose, onCreated }: { groups: Group[]; onClose: () => void; onCreated: (u: User) => void }) {
  const templates = useLoad(() => get<Template[]>('templates'))
  const standard = true
  const [username, setUsername] = useState('')
  const [templateId, setTemplateId] = useState(0)
  const [note, setNote] = useState('')
  const [telegramId, setTelegramId] = useState('')
  const [ownGroups, setOwnGroups] = useState<number[] | null>(null)
  const [subToken, setSubToken] = useState('')
  // Пустые поля берутся из шаблона: он показан в них серым.
  const [months, setMonths] = useState('')
  const [days, setDays] = useState('')
  const [never, setNever] = useState(false)
  const [traffic, setTraffic] = useState('')
  const [reset, setReset] = useState('')
  const [hwid, setHwid] = useState('')
  const [ip, setIp] = useState('')
  const session = useLoad(() => get<{ subBase: string; ipDefault: number; hwidDefault: number }>('session'))
  const act = useAction()
  const [busy, setBusy] = useState(false)
  const tpl = templates.data?.find((t) => (templateId ? t.id === templateId : t.isDefault))
  const overrideMonths = num(months)
  const overrideDays = num(days)
  const needsTemplate = !never && (overrideMonths === null) !== (overrideDays === null)
  const waitingForTemplate = needsTemplate && (!templates.data || !!templates.error)
  const isDirty = Boolean(
    username.trim() ||
    templateId !== 0 ||
    note.trim() ||
    telegramId.trim() ||
    ownGroups !== null ||
    subToken.trim() ||
    months !== '' ||
    days !== '' ||
    never ||
    traffic !== '' ||
    reset !== '' ||
    hwid !== '' ||
    ip !== '',
  )

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || waitingForTemplate) return
    const body: Record<string, unknown> = { username, templateId, note, groupIds: ownGroups ?? undefined, subToken: subToken.trim() }
    if (never) body.neverExpires = true
    else if (overrideMonths != null || overrideDays != null) {
      const d = addMonths(new Date(), overrideMonths ?? tpl?.expireMonths ?? 0)
      d.setDate(d.getDate() + (overrideDays ?? tpl?.expireDays ?? 0))
      body.expireAt = Math.floor(d.getTime() / 1000)
    }
    if (num(traffic) != null) body.trafficLimit = Math.round(num(traffic)! * GiB)
    if (reset) body.resetStrategy = reset
    if (num(hwid) != null) body.hwidLimit = num(hwid)
    if (num(ip) != null) body.ipLimit = num(ip)
    if (telegramId.trim()) body.telegramId = Number(telegramId)
    setBusy(true)
    try {
      const u = await act(() => post<User>('users', body), tr('users.user_created', { username }))
      if (u) onCreated(u)
    } finally {
      setBusy(false)
    }
  }
  const tplExpiry = tpl && (tpl.expireMonths || tpl.expireDays)
  const fromTpl = <span className="from-tpl">{tr('users.from_the_template')}</span>

  // Лёгкий режим: только имя — все параметры из шаблона по умолчанию.
  if (!standard) {
    return (
      <Modal title={tr('users.new_user')} onClose={onClose} dirty={isDirty}
        footer={<><button className="btn ghost" onClick={onClose}>{tr('common.cancel')}</button><button className="btn primary" form="create-user" disabled={busy || !username.trim()}>{tr('common.create')}</button></>}>
        <form id="create-user" onSubmit={submit}>
          <Field label={tr('users.name')} help={tr('users.latin_letters_digits_and_e')}>
            <input className="input" autoFocus value={username} onChange={(e) => setUsername(e.target.value)} placeholder="vasya" />
          </Field>
          <p className="muted small">{tr('users.light_form_hint')}</p>
        </form>
      </Modal>
    )
  }

  return (
    <Modal title={tr('users.new_user')} onClose={onClose} dirty={isDirty}
      footer={<><button className="btn ghost" onClick={onClose}>{tr('common.cancel')}</button><button className="btn primary" form="create-user" disabled={busy || waitingForTemplate || !username.trim()}>{tr('common.create')}</button></>}>
      <form id="create-user" onSubmit={submit}>
        <Field label={tr('users.name')} help={tr('users.latin_letters_digits_and_e')}>
          <input className="input" autoFocus value={username} onChange={(e) => setUsername(e.target.value)} placeholder="vasya" />
        </Field>
        <Field label={tr('common.template')} help={tpl ? templateSummary(tpl, groups) : tr('users.grey_template_values')} info={tr('users.leave_a_field_alone_and')}>
          <Select className="input" value={templateId} onChange={(e) => setTemplateId(Number(e.target.value))}>
            <option value={0}><Trans k="common.default_2" v={{ v: templates.data?.find((t) => t.isDefault) ? ` (${templates.data.find((t) => t.isDefault)!.name})` : '' }} /></option>
            {templates.data?.filter((t) => !t.isDefault).map((t) => <option key={t.id} value={t.id}>{t.name}</option>)}
          </Select>
        </Field>
        {waitingForTemplate && <Loading error={templates.error} onRetry={templates.reload} />}
        <div className="grid2 keep2">
          <Field label={<><Trans k="users.term_months" v={{ v: months === '' && !never && fromTpl }} /></>}>
            <input className="input" inputMode="numeric" disabled={never} value={months} onChange={(e) => setMonths(e.target.value.replace(/\D/g, ''))}
              placeholder={tplExpiry ? String(tpl!.expireMonths) : '—'} />
          </Field>
          <Field label={<><Trans k="users.and_days" v={{ v: days === '' && !never && fromTpl }} /></>}>
            <input className="input" inputMode="numeric" disabled={never} value={days} onChange={(e) => setDays(e.target.value.replace(/\D/g, ''))}
              placeholder={tplExpiry ? String(tpl!.expireDays) : tr('users.no_expiry')} />
          </Field>
        </div>
        <label className="check" style={{ marginTop: -6, marginBottom: 12 }}>
          <input type="checkbox" checked={never} onChange={(e) => setNever(e.target.checked)} />{' '}{tr('users.no_expiry')}</label>

        <details className="form-section">
          <summary>{tr('users.section_limits')}<span className="muted small">{tr('users.section_from_template')}</span></summary>
          <div className="form-section-body">
            <div className="grid2 keep2">
              <Field label={<><Trans k="users.traffic_gb" v={{ v: traffic === '' && fromTpl }} /></>} help={tr('users.n0_no_limit')}>
                <TrafficLimitInput value={traffic} onChange={setTraffic} placeholder={toGiBInput(tpl?.trafficLimit) || tr('users.no_limit')} />
              </Field>
              <Field label={<><Trans k="users.traffic_reset" v={{ v: reset === '' && fromTpl }} /></>}>
                <Select className={'input' + (reset === '' ? ' placeholder' : '')} value={reset} onChange={(e) => setReset(e.target.value)}>
                  <option value="">{resetLabels[tpl?.resetStrategy || 'no']}</option>
                  {Object.entries(resetLabels).map(([k, l]) => <option key={k} value={k}>{l}</option>)}
                </Select>
              </Field>
              <Field label={<><Trans k="users.devices" v={{ v: hwid === '' && fromTpl }} /></>} help={tr('users.n0_no_limit')}>
                <input className="input" inputMode="numeric" value={hwid} onChange={(e) => setHwid(e.target.value.replace(/\D/g, ''))}
                  placeholder={tpl?.hwidLimit != null ? String(tpl.hwidLimit || '∞') : tr('users.shared', { v: session.data?.hwidDefault || '∞' })} />
              </Field>
              <Field label={<>{tr('users.ip_limit_at_once')}{' '}{ip === '' && <span className="from-tpl">{tr('users.shared_limit')}</span>}</>} help={tr('users.n0_no_limit')}>
                <input className="input" inputMode="numeric" value={ip} onChange={(e) => setIp(e.target.value.replace(/\D/g, ''))}
                  placeholder={String(session.data?.ipDefault || '∞')} />
              </Field>
            </div>
          </div>
        </details>

        <details className="form-section">
          <summary>{tr('users.section_access')}</summary>
          <div className="form-section-body">
            <Field label={<><Trans k="users.groups" v={{ v: ownGroups === null && fromTpl }} /></>}>
              <div className="row">
                {groups.map((g) => {
                  const on = (ownGroups ?? tpl?.groupIds ?? []).includes(g.id)
                  return (
                    <label key={g.id} className={'check' + (ownGroups === null ? ' muted' : '')}>
                      <input type="checkbox" checked={on} onChange={() => {
                        const cur = ownGroups ?? tpl?.groupIds ?? []
                        setOwnGroups(on ? cur.filter((x) => x !== g.id) : [...cur, g.id])
                      }} />
                      {g.name}
                    </label>
                  )
                })}
              </div>
            </Field>
            <Field label={tr('users.note')}>
              <input className="input" value={note} onChange={(e) => setNote(e.target.value)} placeholder={tpl?.note || tr('users.e_g_telegram_vasya')} />
            </Field>
            <Field label="Telegram ID" help={tr('users.telegram_id_help')}>
              <input className="input mono" inputMode="numeric" value={telegramId} onChange={(e) => setTelegramId(e.target.value.replace(/\D/g, ''))} placeholder="123456789" />
            </Field>
            <Field label={tr('users.subscription_link')} help={tr('users.link_help')} info={tr('users.link_info')}>
              <div className="link-input">
                <span className="mono muted">{session.data?.subBase || '…/s/'}</span>
                <input className="input mono" value={subToken} onChange={(e) => setSubToken(e.target.value.replace(/[^A-Za-z0-9_-]/g, ''))} placeholder={tr('users.random')} maxLength={64} />
              </div>
            </Field>
          </div>
        </details>
      </form>
    </Modal>
  )
}

export function templateSummary(t: Template, groups: Group[]): string {
  const parts: string[] = []
  if (t.expireMonths || t.expireDays) parts.push(tr('users.term_of', { v: [t.expireMonths && tr('users.mo', { expireMonths: t.expireMonths }), t.expireDays && tr('users.d', { expireDays: t.expireDays })].filter(Boolean).join(' ') }))
  else parts.push(tr('users.no_expiry'))
  parts.push(t.trafficLimit ? tr('users.reset', { v: bytes(t.trafficLimit), v2: resetLabels[t.resetStrategy] || t.resetStrategy || '' }) : tr('users.unlimited_traffic'))
  if (t.hwidLimit != null) parts.push(tr('users.devices_2', { v: t.hwidLimit || '∞' }))
  const g = (t.groupIds || []).map((id) => groups.find((x) => x.id === id)?.name).filter(Boolean)
  if (g.length) parts.push(tr('users.groups_of', { v: g.join(', ') }))
  if (t.grants?.length) parts.push(tr('users.cascades_and_subscriptions', { length: t.grants.length }))
  return parts.join(' · ')
}

function UserDrawer({ id, groups, onClose, onChanged }: { id: number; groups: Group[]; onClose: () => void; onChanged: () => void }) {
  const eng = useEngineer()
  const { demo } = useDemo()
  const { data, error, reload } = useLoad(() => get<UserDetails>(`users/${id}`), [id], 20000, { cacheKey: `user:${id}`, staleTimeMs: 8000 })
  const subCfg = useLoad(() => get<SubConfig>('subscription'), [], 0, { cacheKey: 'subscription', staleTimeMs: 30000 })
  const act = useAction()
  const confirm = useConfirm()
  const toast = useToast()
  const [editing, setEditing] = useState(false)
  const [showQR, setShowQR] = useState(false)
  const [linkEdit, setLinkEdit] = useState<string | null>(null)
  const [tab, setTab] = useState<'access' | 'activity'>('access')
  const [editingNote, setEditingNote] = useState(false)
  const [noteDraft, setNoteDraft] = useState('')
  const [savingNote, setSavingNote] = useState(false)

  const run = async (fn: () => Promise<unknown>, ok: string) => {
    const r = await act(fn, ok)
    if (r !== undefined) {
      reload()
      onChanged()
    }
  }

  if (!data) return <Drawer title="…" onClose={onClose}><Loading error={error} onRetry={reload} /></Drawer>
  const u = data.user
  const st = statusInfo[u.status]
  const displaySubUrl = data.subUrl ? (demo ? scrubDemoText(data.subUrl) : data.subUrl) : ''

  const extend = (m: number) => run(() => post(`users/${id}/extend`, { months: m }), tr('users.extended_by_mo', { m }))

  const doDelete = async () => {
    if (await confirm(<><Trans k="users.delete_the_user_this_cannot" v={{ username: u.username }} /></>, tr('common.delete'))) {
      const r = await act(() => del(`users/${id}`), tr('users.user_deleted'))
      if (r !== undefined) {
        invalidateCache(`user:${id}`)
        onChanged()
        onClose()
      }
    }
  }

  const saveInlineNote = async (e: FormEvent) => {
    e.preventDefault()
    if (savingNote) return
    setSavingNote(true)
    try {
      const next = noteDraft.trim()
      if (next !== u.note) {
        await run(() => patch(`users/${id}`, { note: next }), tr('common.saved'))
      }
      setEditingNote(false)
    } finally {
      setSavingNote(false)
    }
  }

  return (
    <Drawer title={<>{u.username} <Badge color={st.color} dot>{st.label}</Badge></>} onClose={onClose}
      actions={<>
        <button className="btn ghost icon sm" title={tr('common.edit')} onClick={() => setEditing(true)}><Icon name="edit" /></button>
        <Menu title={tr('common.more_actions')} items={[
          u.enabled
            ? { label: tr('users.disable'), icon: 'power', onClick: () => run(() => patch(`users/${id}`, { enabled: false }), tr('users.disabled')) }
            : { label: tr('users.enable'), icon: 'power', onClick: () => run(() => patch(`users/${id}`, { enabled: true }), tr('users.enabled')) },
          { label: tr('users.reset_traffic'), icon: 'refresh', onClick: () => run(() => post(`users/${id}/reset`), tr('users.traffic_reset_2')) },
          ...(data.subUrl ? [{ label: tr('users.custom_link'), icon: 'edit', onClick: () => setLinkEdit(data.subUrl!.split('/').pop() || '') }] : []),
          { label: tr('users.new_link'), icon: 'link', onClick: async () => {
              if (await confirm(tr('users.the_old_subscription_link_will'), tr('users.issue_a_new_one')))
                run(() => post(`users/${id}/reissue`, { token: true }), tr('users.new_link_issued'))
            } },
          { label: tr('users.change_uuid'), icon: 'key', onClick: async () => {
              if (await confirm(tr('users.change_the_uuid_all_devices'), tr('common.change')))
                run(() => post(`users/${id}/reissue`, { uuid: true }), tr('users.uuid_changed'))
            } },
          'divider',
          { label: tr('common.delete'), icon: 'trash', danger: true, onClick: doDelete },
        ]} />
      </>}>

      {/* Компактная строка подписки со встроенными иконками [Копировать · QR · Открыть] */}
      <div>
        <div className="label" style={{ marginBottom: 8 }}>{tr('users.subscription_link_send_it_to')}<Info>{tr('users.on_a_phone_the_link')}</Info></div>
        {data.subUrl ? (
          <>
            <div className="url-bar">
              <code title={displaySubUrl}>{displaySubUrl}</code>
              <button className="btn ghost icon sm" title={tr('ui.copy')}
                onClick={() => copyText(data.subUrl!).then(() => { markSetupLinkCopied(); toast(tr('ui.copied')) })}>
                <Icon name="copy" />
              </button>
              <button className={'btn ghost icon sm' + (showQR ? ' on' : '')} title={showQR ? tr('users.hide_qr') : tr('users.show_qr')}
                onClick={() => setShowQR(!showQR)}>
                <Icon name="qr" />
              </button>
              <a className="btn ghost icon sm" title={tr('users.open_the_page')} href={data.subUrl} target="_blank" rel="noreferrer">
                <Icon name="external" />
              </a>
            </div>
            <div className="row between" style={{ marginTop: 8, gap: 8, flexWrap: 'wrap' }}>
              <button
                type="button"
                className="btn sm"
                onClick={() => {
                  const msg = formatInviteMessage(u, data.subUrl!, subCfg.data?.page?.inviteTemplate)
                  copyText(msg).then(() => {
                    markSetupLinkCopied()
                    toast(tr('users.invite_copied'))
                  })
                }}
              >
                <Icon name="copy" size={14} />{' '}{tr('users.copy_invite')}
              </button>
              <a className="small" href="#/subscription/test" onClick={onClose}>
                {tr('users.check_delivery')}
              </a>
            </div>
            {linkEdit !== null && (
              <div className="link-input" style={{ marginTop: 10 }}>
                <span className="mono muted">{demo ? 'https://•••/s/' : data.subUrl.slice(0, data.subUrl.length - (data.subUrl.split('/').pop() || '').length)}</span>
                <input className="input mono" autoFocus value={linkEdit} maxLength={64}
                  onChange={(e) => setLinkEdit(e.target.value.replace(/[^A-Za-z0-9_-]/g, ''))} />
                <button className="btn sm primary" disabled={linkEdit.length < 8} onClick={async () => {
                  if (!(await confirm(tr('users.the_old_link_will_stop'), tr('common.change')))) return
                  await run(() => post(`users/${u.id}/link`, { token: linkEdit }), tr('users.link_changed'))
                  setLinkEdit(null)
                }}>{tr('common.save')}</button>
                <button className="btn sm ghost" onClick={() => setLinkEdit(null)}>{tr('common.cancel')}</button>
              </div>
            )}
            {showQR && <img className="qr" style={{ marginTop: 12 }} src={`api/qr?text=${encodeURIComponent(data.subUrl)}`} alt="QR" />}
          </>
        ) : (
          <>
            <div className="alert amber"><Trans k="users.no_link_check_subscription" v={{ subError: data.subError }} /></div>
            <div style={{ marginTop: 8 }}>
              <a className="small" href="#/subscription/test" onClick={onClose}>{tr('users.check_delivery')}</a>
            </div>
          </>
        )}
      </div>

      {/* Две воздушные карточки состояния + единая сплит-кнопка продления */}
      <div className="drawer-kpis">
        <div className="drawer-kpi">
          <div className="k">{tr('users.expires')}</div>
          <div className="v">{u.expireAt ? left(u.expireAt) : tr('users.no_expiry')}</div>
          {u.expireAt && <div className="muted small">{date(u.expireAt)}</div>}
          <div style={{ marginTop: 10 }}>
            <SplitButton
              primary
              label={<>{tr('users.extend')} <Trans k="users.mo_2" v={{ m: 1 }} /></>}
              onClick={() => extend(1)}
              items={[3, 6, 12].map((m) => ({
                label: <>{tr('users.extend')} <Trans k="users.mo_2" v={{ m }} /></>,
                onClick: () => extend(m),
              }))}
            />
          </div>
        </div>
        <div className="drawer-kpi">
          <div className="k">{tr('common.traffic')}</div>
          <div className="v">{bytes(u.trafficUsed)} <span className="muted small" style={{ fontWeight: 400 }}>/ {bytes(u.trafficLimit)}</span></div>
          {u.trafficLimit != null && <div style={{ marginTop: 8 }}><Bar value={u.trafficUsed} max={u.trafficLimit} /></div>}
          <div className="muted small" style={{ marginTop: 4 }}>{resetLabels[u.resetStrategy] || u.resetStrategy}</div>
        </div>
      </div>

      <Tabs
        value={tab}
        onChange={(v) => setTab(v as 'access' | 'activity')}
        items={[
          { id: 'access', label: tr('users.servers_in_the_subscription'), count: data.links.length },
          { id: 'activity', label: tr('common.devices'), count: data.devices.length },
        ]}
      />

      {tab === 'access' ? (
        <>
          <div className="card card-pad">
            <div className="kv">
              <div className="k">{tr('common.groups')}</div><div>{u.groupIds.map((g) => groups.find((x) => x.id === g)?.name).filter(Boolean).join(', ') || <span className="pink-text">{tr('users.none_the_subscription_will')}</span>}</div>
              <div className="k">{tr('common.online')}</div><div>{isOnline(u.onlineAt) ? <span className="miku-text">{tr('common.now')}</span> : ago(u.onlineAt)}</div>
              <div className="k">{tr('users.subscription_refreshed')}</div><div>{ago(u.subLastAt)} {u.subLastUA && <span className="muted small">· {u.subLastUA}</span>}</div>
              <div className="k">{tr('users.format')}</div><div>{clientTypes[u.clientType] || u.clientType}</div>
              {u.telegramId != null && (
                <>
                  <div className="k">Telegram ID</div>
                  <div className="mono">{demo ? '••••••' : u.telegramId}</div>
                </>
              )}
              <div className="k">{tr('users.note')}</div>
              <div>
                {editingNote ? (
                  <form className="row" style={{ gap: 6, flexWrap: 'nowrap' }} onSubmit={saveInlineNote}>
                    <input
                      className="input sm grow"
                      autoFocus
                      value={noteDraft}
                      onChange={(e) => setNoteDraft(e.target.value)}
                      placeholder={tr('users.e_g_telegram_vasya')}
                      onKeyDown={(e) => {
                        if (e.key === 'Escape') {
                          e.stopPropagation()
                          setEditingNote(false)
                        }
                      }}
                    />
                    <button type="submit" className="btn primary icon sm" disabled={savingNote} title={tr('common.save')}>
                      <Icon name="check" size={14} />
                    </button>
                    <button type="button" className="btn ghost icon sm" disabled={savingNote} title={tr('common.cancel')} onClick={() => setEditingNote(false)}>
                      <Icon name="close" size={14} />
                    </button>
                  </form>
                ) : (
                  <div className="row" style={{ gap: 6, alignItems: 'center' }}>
                    {u.note ? (
                      <>
                        <span
                          style={{ cursor: 'pointer' }}
                          title={tr('common.edit')}
                          onClick={() => { setNoteDraft(u.note); setEditingNote(true) }}
                        >
                          {demo ? scrubDemoText(u.note) : u.note}
                        </span>
                        <button
                          type="button"
                          className="btn ghost icon sm"
                          title={tr('common.edit')}
                          style={{ width: 22, height: 22 }}
                          onClick={() => { setNoteDraft(u.note); setEditingNote(true) }}
                        >
                          <Icon name="edit" size={13} />
                        </button>
                      </>
                    ) : (
                      <button
                        type="button"
                        className="btn ghost sm"
                        style={{ padding: '0 6px', height: 24, color: 'var(--muted)' }}
                        onClick={() => { setNoteDraft(''); setEditingNote(true) }}
                      >
                        {tr('users.add_note')}
                      </button>
                    )}
                  </div>
                )}
              </div>
              <div className="k">{tr('users.created')}</div><div>{dateTime(u.createdAt)}</div>
              <div className="k">{tr('users.total_over_all_time')}</div><div>{bytes(u.lifetimeUsed)}</div>
            </div>
          </div>

          <UserExtras userId={id} grants={data.grants} groups={groups} onChanged={reload} />

          <div className="card">
            <div className="card-head"><h3>{tr('users.servers_in_the_subscription')}</h3><span className="card-sub">{tr('users.separate_links_for_manual_import')}</span></div>
            <div className="card-pad">
              {data.links.length === 0 ? <div className="muted">{tr('users.no_servers_available_check')}</div> :
                data.links.map((l, i) => (
                  <div key={i} style={{ marginBottom: 12 }}>
                    <div className="small text-2" style={{ marginBottom: 5 }}>{l.remark} <span className="muted">· {l.tag}{l.hidden ? tr('users.hidden') : ''}</span></div>
                    <CopyField value={demo ? scrubDemoText(l.link) : l.link} />
                  </div>
                ))}
            </div>
          </div>
        </>
      ) : (
        <>
          <div className="card">
            <div className="card-head">
              <div>
                <h3>{tr('users.devices_hwid')}</h3>
                <div className="card-sub">{u.hwidOff ? tr('users.the_check_is_off_for') : tr('users.of', { length: data.devices.length, v: (u.hwidLimit ?? data.hwidDefault) || '∞' })}</div>
              </div>
              <div className="row" style={{ gap: 10, flexWrap: 'wrap' }}>
                {data.devices.length > 1 && (
                  <button
                    type="button"
                    className="btn ghost sm pink-text"
                    onClick={async () => {
                      if (await confirm(tr('users.unlink_all_confirm', { n: data.devices.length }), tr('users.unlink_all'))) {
                        run(() => del(`users/${id}/devices`), tr('users.all_devices_unlinked'))
                      }
                    }}
                  >
                    {tr('users.unlink_all')}
                  </button>
                )}
                <label className="row small text-2" style={{ gap: 8, flexWrap: 'nowrap' }}>
                  <span>{tr('users.check_hwid')}<Info>{tr('users.turn_it_off_for_apps')}</Info></span>
                  <Switch checked={!u.hwidOff} onChange={(v) => run(() => patch(`users/${id}`, { hwidOff: !v }), v ? tr('users.hwid_check_is_on') : tr('users.hwid_is_off_for_this'))} />
                </label>
              </div>
            </div>
            {data.devices.length === 0 ? <Empty>{tr('users.devices_appear_after_the_first')}</Empty> : (
              <div className="table-wrap">
                <table className="table">
                  <tbody>
                    {data.devices.map((d) => (
                      <tr key={d.id}>
                        <td>
                          <div>{d.model || tr('users.device')} <span className="muted small">{d.platform} {d.osVersion}</span></div>
                          <div className="muted small ellipsis" style={{ maxWidth: 280 }}>{d.userAgent}</div>
                        </td>
                        <td className="small muted nowrap">{ago(d.lastSeen)}<br />{d.lastIp ? (demo ? '•••' : d.lastIp) : ''}</td>
                        <td style={{ width: 36 }}>
                          <button className="btn ghost icon sm" title={tr('common.unlink')} onClick={async () => {
                            if (await confirm(tr('users.unlink_the_device_the_slot'), tr('common.unlink')))
                              run(() => del(`users/${id}/devices/${d.id}`), tr('users.device_unlinked'))
                          }}><Icon name="trash" /></button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          <div className="card card-pad">
            <div className="kv">
              <div className="k">{tr('users.addresses_at_once_2')}</div>
              <div>
                <Trans k="users.of" v={{ length: data.ips.length, v: (u.ipLimit ?? data.ipDefault) || '∞' }} />{' '}
                {u.ipLimit == null && <span className="muted">{tr('users.default')}</span>}
                {data.ips.length > 0 && <div className="row small" style={{ marginTop: 6, gap: 6 }}>
                  {data.ips.map((a) => (
                    <span key={a.addr} className={'chip static' + (a.blocked ? ' pink-text' : '')}
                      title={a.blocked ? tr('users.over_the_limit_blocked_on') : a.admitted ? tr('users.connected_from', { v: dateTime(a.since) }) : tr('users.being_checked_short_connections')}>
                      {a.blocked ? '⛔ ' : a.admitted ? '' : '… '}<span className="mono">{demo ? '•••' : a.addr}</span>
                    </span>
                  ))}
                </div>}
              </div>
            </div>
          </div>

          <div className="card">
            <div className="card-head"><h3>{tr('users.traffic_in_30_days')}</h3><ChartLegend /></div>
            <div className="card-pad">
              <TrafficChart days={data.daily} />
              {data.trafficByNode.length > 0 && (
                <div className="row small text-2" style={{ marginTop: 8 }}>
                  {data.trafficByNode.map((t) => <span key={t.code} className="chip static">{t.code}: {bytes(t.bytes)}</span>)}
                </div>
              )}
              {eng && <a className="small" href={`#/insights/traffic/${id}`} style={{ display: 'inline-block', marginTop: 8 }}>{tr('users.traffic_by_profile')}</a>}
            </div>
          </div>
        </>
      )}

      {editing && <EditUser u={u} hwidDefault={data.hwidDefault} ipDefault={data.ipDefault} groups={groups} onClose={() => setEditing(false)}
        onSaved={() => { setEditing(false); reload(); onChanged() }} />}
    </Drawer>
  )
}

function EditUser({ u, hwidDefault, ipDefault, groups, onClose, onSaved }: { u: User; hwidDefault: number; ipDefault: number; groups: Group[]; onClose: () => void; onSaved: () => void }) {
  const original = useRef(u).current
  const templates = useLoad(() => get<Template[]>('templates'), [], 0, { cacheKey: 'templates', staleTimeMs: 30000 })
  const originalExpire = toDateInput(original.expireAt)
  const [expire, setExpire] = useState(originalExpire)
  const originalLimit = toGiBInput(original.trafficLimit)
  const [limitGB, setLimitGB] = useState(originalLimit)
  const originalHwid = original.hwidLimit == null ? '' : String(original.hwidLimit)
  const [hwid, setHwid] = useState(originalHwid)
  const originalIp = original.ipLimit == null ? '' : String(original.ipLimit)
  const [ipLimit, setIPLimit] = useState(originalIp)
  const [reset, setReset] = useState(u.resetStrategy)
  const [clientType, setClientType] = useState(u.clientType)
  const [note, setNote] = useState(u.note)
  const originalTg = original.telegramId == null ? '' : String(original.telegramId)
  const [telegramId, setTelegramId] = useState(originalTg)
  const [groupIds, setGroupIds] = useState(u.groupIds)
  const act = useAction()
  const toast = useToast()

  const isDirty =
    expire !== originalExpire ||
    limitGB !== originalLimit ||
    hwid !== originalHwid ||
    ipLimit !== originalIp ||
    reset !== original.resetStrategy ||
    clientType !== original.clientType ||
    note !== original.note ||
    telegramId !== originalTg ||
    !sameIds(groupIds, original.groupIds)

  const applyTariff = (tid: number) => {
    const tpl = templates.data?.find((t) => t.id === tid)
    if (!tpl) return
    setLimitGB(toGiBInput(tpl.trafficLimit))
    setReset(tpl.resetStrategy || 'no')
    setHwid(tpl.hwidLimit == null ? '' : String(tpl.hwidLimit))
    setGroupIds([...(tpl.groupIds || [])])
    if (tpl.clientType) setClientType(tpl.clientType)
    toast(tr('users.tariff_applied_to_form', { name: tpl.name }))
  }

  const bumpExpire = (months: number) => {
    const now = new Date()
    let base = now
    if (expire) {
      const ts = fromDateInput(expire)
      if (ts && ts * 1000 > now.getTime()) base = new Date(ts * 1000)
    }
    const next = addMonths(base, months)
    setExpire(toDateInput(Math.floor(next.getTime() / 1000)))
  }

  const save = async (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = {}
    if (note !== original.note) body.note = note
    if (telegramId !== originalTg) body.telegramId = telegramId.trim() === '' ? null : Number(telegramId)
    if (clientType !== original.clientType) body.clientType = clientType
    if (reset !== original.resetStrategy) body.resetStrategy = reset
    if (!sameIds(groupIds, original.groupIds)) body.groupIds = groupIds
    if (hwid !== originalHwid) body.hwidLimit = hwid === '' ? -1 : Number(hwid)
    if (ipLimit !== originalIp) body.ipLimit = ipLimit === '' ? -1 : Number(ipLimit)
    if (limitGB !== originalLimit) {
      body.setTrafficLimit = true
      body.trafficLimit = Math.round(Number(limitGB) * GiB)
    }
    if (expire !== originalExpire) {
      if (expire) body.expireAt = fromDateInput(expire)
      else body.neverExpires = true
    }
    const r = await act(() => patch(`users/${u.id}`, body), tr('common.saved'))
    if (r !== undefined) onSaved()
  }

  return (
    <Modal title={tr('users.edit', { username: u.username })} onClose={onClose} dirty={isDirty}
      footer={<><button className="btn ghost" onClick={onClose}>{tr('common.cancel')}</button><button className="btn primary" form="edit-user">{tr('common.save')}</button></>}>
      <form id="edit-user" onSubmit={save}>
        {(templates.data?.length ?? 0) > 0 && (
          <Field label={tr('users.apply_tariff')} help={tr('users.apply_tariff_help')}>
            <Select className="input" value="" onChange={(e) => {
              const tid = Number(e.target.value)
              if (tid > 0) applyTariff(tid)
            }}>
              <option value="">{tr('users.apply_tariff_placeholder')}</option>
              {templates.data!.map((tpl) => <option key={tpl.id} value={tpl.id}>{tpl.name}</option>)}
            </Select>
          </Field>
        )}
        <div className="grid2 keep2">
          <Field label={tr('users.valid_until')} help={tr('users.empty_no_expiry')}>
            <DatePicker className="input" value={expire} onChange={(e) => setExpire(e.target.value)} />
            <div className="row" style={{ gap: 4, marginTop: 6 }}>
              {[1, 3, 12].map((m) => (
                <button key={m} type="button" className="btn sm ghost" style={{ padding: '0 8px', height: 26 }} onClick={() => bumpExpire(m)}>
                  <Trans k="users.mo_2" v={{ m }} />
                </button>
              ))}
            </div>
          </Field>
          <Field label={tr('common.traffic_limit_gb')} help={tr('common.empty_no_limit')}>
            <TrafficLimitInput value={limitGB} onChange={setLimitGB} />
          </Field>
          <Field label={tr('common.traffic_reset')}>
            <Select className="input" value={reset} onChange={(e) => setReset(e.target.value)}>
              {Object.entries(resetLabels).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
            </Select>
          </Field>
          <Field label={tr('common.device_limit')} help={tr('users.empty_default_0_no_limit', { v: hwidDefault || '∞' })}>
            <input className="input" inputMode="numeric" value={hwid} onChange={(e) => setHwid(e.target.value.replace(/\D/g, ''))} placeholder={String(hwidDefault)} />
          </Field>
          <Field label={tr('users.ip_limit_at_once')} help={tr('users.empty_default_0_no_limit', { v: ipDefault || '∞' })}>
            <input className="input" inputMode="numeric" value={ipLimit} onChange={(e) => setIPLimit(e.target.value.replace(/\D/g, ''))} placeholder={String(ipDefault)} />
          </Field>
        </div>
        <Field label={tr('common.subscription_format')} help={tr('users.usually_no_need_to_change')} info={tr('users.auto_picks_the_format_by')}>
          <Select className="input" value={clientType} onChange={(e) => setClientType(e.target.value)}>
            {Object.entries(clientTypes).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
          </Select>
        </Field>
        <Field label={tr('common.groups')}>
          <div className="row">
            {groups.map((g) => (
              <label key={g.id} className="check">
                <input type="checkbox" checked={groupIds.includes(g.id)}
                  onChange={(e) => setGroupIds(e.target.checked ? [...groupIds, g.id] : groupIds.filter((x) => x !== g.id))} />
                {g.name}
              </label>
            ))}
          </div>
        </Field>
        <Field label="Telegram ID" help={tr('users.telegram_id_help')}>
          <input className="input mono" inputMode="numeric" value={telegramId} onChange={(e) => setTelegramId(e.target.value.replace(/\D/g, ''))} placeholder="123456789" />
        </Field>
        <Field label={tr('users.note')}>
          <input className="input" value={note} onChange={(e) => setNote(e.target.value)} />
        </Field>
      </form>
    </Modal>
  )
}
