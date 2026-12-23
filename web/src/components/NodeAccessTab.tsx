import { useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { del, get, NodeAccessGroup, NodeAccessRuleRef, NodeAccessView, post, put, User } from '../api'
import { invalidateCache, setCacheEntry } from '../cache'
import { date, fromDateInput, isOnline, statusInfo } from '../format'
import { t, Trans } from '../i18n'
import { Badge, DatePicker, Empty, Icon, Loading, Switch, useAction, useLoad } from '../ui'

interface UsersResp {
  users: User[]
  total: number
}

function ruleRefLabel(r: NodeAccessRuleRef): string {
  switch (r.kind) {
    case 'xray_template':
      return t('nodes.access_via_template', { v: r.label })
    case 'template_inbound':
      return t('nodes.access_via_inbound', { v: r.label })
    case 'profile':
      return t('nodes.access_via_profile', { v: r.label })
    case 'balancer':
      return t('extras.balancer_option', { title: r.label })
    case 'cascade':
      return t('extras.cascade_3', { title: r.label })
    default:
      return t('nodes.access_via_inbound', { v: r.label })
  }
}

export function NodeAccessTab({
  nodeId,
  onCountChange,
}: {
  nodeId: number
  onCountChange?: (n: number) => void
}) {
  const [search, setSearch] = useState('')
  const [debounced, setDebounced] = useState('')
  const [limit, setLimit] = useState(50)
  const [busyGroupId, setBusyGroupId] = useState<number | null>(null)
  const [pickedUser, setPickedUser] = useState<User | null>(null)
  const [until, setUntil] = useState('')
  const [grantBusy, setGrantBusy] = useState(false)
  const act = useAction()

  useEffect(() => {
    const id = setTimeout(() => setDebounced(search.trim()), 200)
    return () => clearTimeout(id)
  }, [search])

  useEffect(() => {
    setLimit(50)
  }, [nodeId, debounced])

  const accessCacheKey = `node-access:${nodeId}`
  const cacheKey = !debounced && limit === 50 ? accessCacheKey : undefined
  const activeCacheKey = useRef(cacheKey)
  activeCacheKey.current = cacheKey
  const access = useLoad<NodeAccessView>(
    (signal) =>
      get<NodeAccessView>(
        `nodes/${nodeId}/access?q=${encodeURIComponent(debounced)}&limit=${limit}&offset=0`,
        signal,
      ),
    [nodeId, debounced, limit],
    0,
    { cacheKey, staleTimeMs: 15000 },
  )
  const reloadAccess = (relatedCache: 'groups' | 'grants') => {
    setCacheEntry(relatedCache, null)
    setCacheEntry('subscription', null)
    if (activeCacheKey.current === accessCacheKey) invalidateCache(accessCacheKey)
    else setCacheEntry(accessCacheKey, null)
    return access.reload()
  }

  useEffect(() => {
    if (access.data && onCountChange) onCountChange(access.data.totalUsers)
  }, [access.data, onCountChange])

  const groupNameById = useMemo(() => {
    const m = new Map<number, string>()
    for (const g of access.data?.groups || []) m.set(g.id, g.name)
    return m
  }, [access.data])

  const toggleGroup = async (g: NodeAccessGroup, on: boolean) => {
    setBusyGroupId(g.id)
    try {
      const r = await act(
        () => put(`nodes/${nodeId}/access/groups/${g.id}`, { enabled: on }),
        on ? t('groups.access_added') : t('groups.access_removed'),
      )
      if (r !== undefined) await reloadAccess('groups')
    } finally {
      setBusyGroupId(null)
    }
  }

  const grantDirectUser = async () => {
    if (!pickedUser) return
    setGrantBusy(true)
    try {
      const r = await act(
        () =>
          post('grants', {
            userId: pickedUser.id,
            kind: 'node',
            refId: nodeId,
            expireAt: fromDateInput(until),
          }),
        t('nodes.access_grant_added'),
      )
      if (r !== undefined) {
        setPickedUser(null)
        setUntil('')
        await reloadAccess('grants')
      }
    } finally {
      setGrantBusy(false)
    }
  }

  const revokeDirectGrant = async (grantId: number) => {
    const r = await act(() => del(`grants/${grantId}`), t('nodes.access_grant_removed'))
    if (r !== undefined) await reloadAccess('grants')
  }

  if (!access.data) {
    return <div className="card card-pad"><Loading error={access.error} onRetry={access.reload} /></div>
  }

  const d = access.data

  return (
    <div className="cards">
      <div className="cols-2">
        {/* Group access toggles */}
        <div className="card">
          <div className="card-head">
            <div>
              <h3>{t('nodes.access_groups_title')}</h3>
              <div className="card-sub">{t('nodes.access_groups_sub')}</div>
            </div>
          </div>
          <div className="card-pad">
            {d.groups.length === 0 ? (
              <div className="muted small">{t('nodes.access_groups_empty')}</div>
            ) : (
              <div className="node-access-list">
                {d.groups.map((g) => {
                  const inherited = g.inherited || []
                  const ruleInherited = inherited.filter((r) => r.kind !== 'cascade' && r.kind !== 'balancer')
                  const extraInherited = inherited.filter((r) => r.kind === 'cascade' || r.kind === 'balancer')
                  const nodeEnabled = !g.excluded && (g.direct || g.viaAll || ruleInherited.length > 0)
                  return (
                    <div key={g.id} className={'node-access-row' + (g.hasAccess ? ' on' : '')}>
                      <div className="node-access-main">
                        <Switch
                          checked={nodeEnabled}
                          disabled={busyGroupId === g.id}
                          onChange={(on) => toggleGroup(g, on)}
                        />
                        <div className="row" style={{ gap: '4px 8px', flex: 1, minWidth: 0 }}>
                          <b className="ellipsis">{g.name}</b>
                          <span className="muted small num nowrap">{t('nodes.access_users_count', { n: g.usersCount })}</span>
                          {g.excluded ? (
                            <Badge color="pink">{t('nodes.access_excluded')}</Badge>
                          ) : (
                            <>
                              {g.viaAll && <Badge>{t('nodes.access_via_all')}</Badge>}
                              {ruleInherited.map((r, i) => (
                                <Badge key={`${r.kind}:${r.label}:${i}`}>{ruleRefLabel(r)}</Badge>
                              ))}
                            </>
                          )}
                          {extraInherited.map((r, i) => (
                            <Badge key={`${r.kind}:${r.label}:${i}`}>{ruleRefLabel(r)}</Badge>
                          ))}
                        </div>
                      </div>
                      <Badge color={g.hasAccess ? 'green' : undefined}>
                        {g.hasAccess ? t('nodes.access_has_access') : t('nodes.access_no_access')}
                      </Badge>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </div>

        {/* Direct per-user node grants */}
        <div className="card">
          <div className="card-head">
            <div>
              <h3>{t('nodes.access_direct_title')}</h3>
              <div className="card-sub">{t('nodes.access_direct_sub')}</div>
            </div>
          </div>
          <div className="card-pad">
            <div className="node-grant-form">
              <UserPicker value={pickedUser} onChange={setPickedUser} />
              <div className="row" style={{ gap: 8 }}>
                <DatePicker
                  className="input"
                  style={{ flex: 1, minWidth: 150 }}
                  value={until}
                  onChange={(e) => setUntil(e.target.value)}
                  title={t('extras.until_empty_as_long_as')}
                />
                <button
                  type="button"
                  className="btn primary nowrap"
                  disabled={!pickedUser || grantBusy}
                  onClick={grantDirectUser}
                >
                  <Icon name="plus" /> {t('nodes.access_grant_btn')}
                </button>
              </div>
            </div>

            {d.directUsers.length === 0 ? (
              <div className="muted small" style={{ marginTop: 14 }}>{t('nodes.access_direct_empty')}</div>
            ) : (
              <div className="node-access-list" style={{ marginTop: 14 }}>
                {d.directUsers.map((u) => {
                  const st = statusInfo[u.status] || { label: u.status, color: '' }
                  return (
                    <div key={u.grantId} className={'node-access-row' + (u.active ? ' on' : '')}>
                      <div style={{ minWidth: 0 }}>
                        <div className="row" style={{ gap: 6 }}>
                          <a href={`#/users/${u.userId}`} className="ellipsis"><b>{u.username}</b></a>
                          <Badge color={st.color}>{st.label}</Badge>
                          {!u.active ? (
                            <Badge color="pink"><Trans k="extras.ended" v={{ v: date(u.expireAt) }} /></Badge>
                          ) : u.expireAt ? (
                            <Badge><Trans k="extras.until" v={{ v: date(u.expireAt) }} /></Badge>
                          ) : (
                            <span className="muted small">{t('nodes.access_permanent')}</span>
                          )}
                        </div>
                      </div>
                      <button
                        type="button"
                        className="btn ghost icon sm"
                        title={t('extras.take_back_their_own_grant')}
                        onClick={() => revokeDirectGrant(u.grantId)}
                      >
                        <Icon name="trash" />
                      </button>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </div>
      </div>

      {/* Effective users table */}
      <div className="card">
        <div className="card-head nowrap">
          <div>
            <h3>{t('nodes.access_effective_title')}</h3>
            <div className="card-sub num">
              {t('nodes.access_effective_sub', { total: d.totalUsers, active: d.activeUsers })}
            </div>
          </div>
          <div className="search-box" style={{ width: 280, maxWidth: '100%' }}>
            <input
              className="input sm"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={t('nodes.access_search_users')}
            />
            <span className="muted search-icon"><Icon name="search" size={16} /></span>
          </div>
        </div>

        {d.users.length === 0 ? (
          <div className="card-pad">
            <Empty>{debounced ? t('nodes.access_search_empty') : t('nodes.access_effective_empty')}</Empty>
          </div>
        ) : (
          <>
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('nodes.access_col_user')}</th>
                    <th>{t('nodes.access_col_status')}</th>
                    <th>{t('nodes.access_col_source')}</th>
                    <th style={{ width: 44 }} />
                  </tr>
                </thead>
                <tbody>
                  {d.users.map((u) => {
                    const st = statusInfo[u.status] || { label: u.status, color: '' }
                    const online = isOnline(u.onlineAt)
                    return (
                      <tr key={u.id}>
                        <td className="nowrap">
                          <div className="row" style={{ gap: 8, flexWrap: 'nowrap' }}>
                            <span className={'status-dot' + (online ? ' on' : '')} />
                            <a href={`#/users/${u.id}`}><b>{u.username}</b></a>
                          </div>
                        </td>
                        <td className="nowrap">
                          <Badge color={st.color} dot>{st.label}</Badge>
                        </td>
                        <td>
                          <div className="row" style={{ gap: 5 }}>
                            {u.groups.map((gid) => (
                              <Badge key={gid}>{groupNameById.get(gid) || `#${gid}`}</Badge>
                            ))}
                            {u.via?.map((r, i) => (
                              <Badge key={`${r.kind}:${r.label}:${i}`}>{ruleRefLabel(r)}</Badge>
                            ))}
                            {u.directActive && (
                              <Badge color="green">
                                {t('nodes.access_source_direct')}
                                {u.directExpireAt ? ` · ${date(u.directExpireAt)}` : ''}
                              </Badge>
                            )}
                          </div>
                        </td>
                        <td style={{ textAlign: 'right' }}>
                          {u.directGrantId > 0 && (
                            <button
                              type="button"
                              className="btn ghost icon sm"
                              title={t('extras.take_back_their_own_grant')}
                              onClick={() => revokeDirectGrant(u.directGrantId)}
                            >
                              <Icon name="trash" />
                            </button>
                          )}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
            {d.filteredUsers > d.users.length && (
              <div className="card-pad" style={{ paddingTop: 10, display: 'flex', justifyContent: 'center' }}>
                <button type="button" className="btn sm" onClick={() => setLimit((l) => Math.min(200, l + 50))}>
                  {t('nodes.access_show_more', { n: d.filteredUsers - d.users.length })}
                </button>
              </div>
            )}
          </>
        )}
      </div>
    </div>
  )
}

/** Searchable user dropdown styled with the exact same .select-pop / .select-opt tokens as Select. */
function UserPicker({ value, onChange }: { value: User | null; onChange: (u: User | null) => void }) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [debounced, setDebounced] = useState('')
  const [items, setItems] = useState<User[]>([])
  const [loading, setLoading] = useState(false)
  const wrapRef = useRef<HTMLDivElement>(null)
  const popRef = useRef<HTMLDivElement>(null)
  const [pos, setPos] = useState<{ left: number; top: number; width: number }>({ left: 0, top: 0, width: 240 })

  useEffect(() => {
    const id = setTimeout(() => setDebounced(query.trim()), 150)
    return () => clearTimeout(id)
  }, [query])

  useEffect(() => {
    if (!open) return
    let active = true
    setLoading(true)
    get<UsersResp>(`users?search=${encodeURIComponent(debounced)}&limit=25&offset=0`)
      .then((res) => {
        if (active) setItems(res.users || [])
      })
      .catch(() => {
        if (active) setItems([])
      })
      .finally(() => {
        if (active) setLoading(false)
      })
    return () => { active = false }
  }, [open, debounced])

  useEffect(() => {
    if (!open) return
    const place = () => {
      const r = wrapRef.current?.getBoundingClientRect()
      if (!r) return
      const spaceBelow = window.innerHeight - r.bottom
      const h = 240
      const top = spaceBelow < h && r.top > h ? Math.max(8, r.top - h - 4) : r.bottom + 4
      setPos({ left: r.left, top, width: r.width })
    }
    place()
    const onDown = (e: MouseEvent) => {
      if (wrapRef.current?.contains(e.target as Node) || popRef.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false)
    }
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open])

  return (
    <div ref={wrapRef} className={'combo-wrap user-picker' + (open ? ' open' : '')}>
      <input
        className="input combo-input"
        value={open ? query : value ? value.username : query}
        placeholder={t('nodes.access_pick_user')}
        onFocus={() => {
          setQuery(value ? value.username : '')
          setOpen(true)
        }}
        onChange={(e) => {
          setQuery(e.target.value)
          if (value) onChange(null)
          if (!open) setOpen(true)
        }}
      />
      {value ? (
        <button
          type="button"
          tabIndex={-1}
          className="combo-toggle"
          title={t('common.cancel')}
          onClick={() => {
            onChange(null)
            setQuery('')
          }}
        >
          <Icon name="close" size={14} />
        </button>
      ) : (
        <button
          type="button"
          tabIndex={-1}
          className={'combo-toggle' + (open ? ' up' : '')}
          aria-label={t('nodes.access_pick_user')}
          onClick={() => setOpen((o) => !o)}
        >
          <Icon name="chevron" size={15} />
        </button>
      )}
      {open && createPortal(
        <div
          ref={popRef}
          className="select-pop"
          role="listbox"
          style={{
            position: 'fixed',
            left: pos.left,
            top: pos.top,
            width: pos.width,
            maxWidth: 'calc(100vw - 16px)',
            maxHeight: 240,
            zIndex: 120,
          }}
        >
          {loading ? (
            <div className="muted small" style={{ padding: '8px 10px' }}>{t('common.loading')}</div>
          ) : items.length === 0 ? (
            <div className="muted small" style={{ padding: '8px 10px' }}>{t('nodes.access_user_search_empty')}</div>
          ) : (
            items.map((u) => {
              const st = statusInfo[u.status] || { label: u.status, color: '' }
              const isSelected = value?.id === u.id
              return (
                <button
                  key={u.id}
                  type="button"
                  role="option"
                  aria-selected={isSelected}
                  className={'select-opt' + (isSelected ? ' on' : '')}
                  onMouseDown={(e) => {
                    e.preventDefault()
                    onChange(u)
                    setQuery(u.username)
                    setOpen(false)
                  }}
                >
                  <span className="select-opt-text">{u.username}</span>
                  <span className="muted small">{st.label}</span>
                  {isSelected && <Icon name="check" size={15} />}
                </button>
              )
            })
          )}
        </div>,
        document.body,
      )}
    </div>
  )
}
