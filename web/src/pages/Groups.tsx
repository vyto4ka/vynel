import { FormEvent, useState } from 'react'
import { del, get, GrantRow, Group, Node, patch, post, XrayTemplateInfo } from '../api'
import { GroupExtras, useExtras } from '../extras'
import { t, Trans } from '../i18n'
import { Empty, Field, Icon, Loading, Modal, Select, useAction, useConfirm, useLoad } from '../ui'

const kindLabel: Record<string, string> = {
  xray_template: t('groups.template_kind'),
  template_inbound: t('groups.template_inbound_kind'),
  profile: t('groups.profile'),
  node: t('common.node_2'),
  node_exclude: t('groups.node_exclude'),
  node_inbound: t('groups.inbound'),
  all: t('groups.all'),
  all_everything: t('groups.all_everything'),
}

export function Groups() {
  const groups = useLoad(() => get<Group[]>('groups'), [], 0, { cacheKey: 'groups', staleTimeMs: 20000 })
  const nodes = useLoad(() => get<Node[]>('nodes'), [], 0, { cacheKey: 'nodes', staleTimeMs: 10000 })
  const templates = useLoad(() => get<XrayTemplateInfo[]>('xray/templates'), [], 0, { cacheKey: 'xray/templates', staleTimeMs: 30000 })
  const grants = useLoad(() => get<GrantRow[]>('grants'), [], 0, { cacheKey: 'grants', staleTimeMs: 20000 })
  const extras = useExtras()
  const [edit, setEdit] = useState<Group | 'new' | null>(null)
  const act = useAction()
  const confirm = useConfirm()

  const inboundNodeId = new Map<number, number>()
  for (const n of nodes.data || []) {
    for (const i of n.inbounds) inboundNodeId.set(i.id, n.id)
  }
  const cascadeById = new Map(extras.cascades.map((c) => [c.id, c]))
  const cascadeTouchesExcluded = (c: { entryInboundId: number; exitInboundId: number }, excluded: Set<number>) => {
    if (excluded.size === 0) return false
    const entryNid = inboundNodeId.get(c.entryInboundId)
    const exitNid = inboundNodeId.get(c.exitInboundId)
    return (entryNid != null && excluded.has(entryNid)) || (exitNid != null && excluded.has(exitNid))
  }
  const balancerTouchesExcluded = (members: { kind: string; refId: number }[], excluded: Set<number>) => {
    if (excluded.size === 0) return false
    return members.some((m) => {
      if (m.kind === 'node_inbound') {
        const nid = inboundNodeId.get(m.refId)
        return nid != null && excluded.has(nid)
      }
      if (m.kind === 'cascade') {
        const c = cascadeById.get(m.refId)
        return c ? cascadeTouchesExcluded(c, excluded) : false
      }
      return false
    })
  }

  const options: { kind: string; refId: number; refKey?: string; label: string }[] = [
    { kind: 'all_everything', refId: 0, label: t('groups.everything_that_exists') },
    { kind: 'all', refId: 0, label: t('groups.everything_on_the_servers_all') },
    ...(templates.data || [])
      .filter((tpl) => tpl.nodesTotal > 0)
      .map((tpl) => ({
        kind: 'xray_template',
        refId: 0,
        refKey: tpl.id,
        label: t('groups.template_on_all_nodes', { name: tpl.title }),
      })),
    ...(templates.data || [])
      .filter((tpl) => tpl.nodesTotal > 0 && tpl.inbounds.length > 1)
      .flatMap((tpl) =>
        tpl.inbounds.map((inb) => ({
          kind: 'template_inbound',
          refId: 0,
          refKey: `${tpl.id}:${inb.tag}`,
          label: t('groups.template_inbound_on_all_nodes', { tag: inb.tag, name: tpl.title }),
        })),
      ),
    ...(nodes.data || []).map((n) => ({
      kind: 'node',
      refId: n.id,
      label: t('groups.node_all_its_inbounds', { flag: n.flag, name: n.name, code: n.code }),
    })),
    ...(nodes.data || []).flatMap((n) =>
      n.inbounds.map((i) => ({
        kind: 'node_inbound',
        refId: i.id,
        label: `${n.code}/${i.tag}`,
      })),
    ),
  ]

  const confirmRemoveAccess = async (g: Group, label: string) => {
    if (g.users <= 0) return true
    return confirm(
      <Trans k="groups.remove_access_confirm" v={{ rule: label, name: g.name, users: g.users }} />,
      t('common.remove'),
    )
  }

  return (
    <>
      <div className="toolbar">
        <div className="grow" />
        <button className="btn primary" onClick={() => setEdit('new')}><Icon name="plus" />{' '}{t('groups.group')}</button>
      </div>
      {!groups.data ? <Loading error={groups.error} onRetry={groups.reload} /> : groups.data.length === 0 ? <div className="card"><Empty action={
        <button className="btn primary" onClick={() => setEdit('new')}><Icon name="plus" />{' '}{t('groups.group')}</button>
      }>{t('groups.no_groups')}</Empty></div> : (
        <div className="cards cols">
          {groups.data.map((g) => {
            const groupGrants = (grants.data || []).filter((gr) => gr.groupId === g.id)
            const cascadeGrants = groupGrants.filter((gr) => gr.kind === 'cascade')
            const balancerGrants = groupGrants.filter((gr) => gr.kind === 'balancer')
            const externalGrants = groupGrants.filter((gr) => gr.kind === 'external')
            const positiveRules = g.rules.filter((r) => r.kind !== 'node_exclude')
            const excludedNodeIds = new Set(g.rules.filter((r) => r.kind === 'node_exclude').map((r) => r.refId))
            const hasEverything = g.rules.some((r) => r.kind === 'all_everything')
            const hasAll = hasEverything || g.rules.some((r) => r.kind === 'all')
            const hasBroad = hasAll || g.rules.some((r) => r.kind === 'xray_template' || r.kind === 'template_inbound' || r.kind === 'profile')
            const availableRules = options.filter(
              (o) => !g.rules.some((r) => r.kind === o.kind && r.refId === o.refId && (r.refKey || '') === (o.refKey || '')),
            )
            const availableExcludeNodes = hasBroad
              ? (nodes.data || []).filter((n) => !excludedNodeIds.has(n.id))
              : []
            const availableCascades = extras.cascades.filter(
              (c) => (!hasAll || cascadeTouchesExcluded(c, excludedNodeIds)) && !cascadeGrants.some((gr) => gr.refId === c.id),
            )
            const availableBalancers = extras.balancers.filter(
              (b) => (!hasAll || balancerTouchesExcluded(b.members, excludedNodeIds)) && !balancerGrants.some((gr) => gr.refId === b.id),
            )
            const availableExternals = hasEverything
              ? []
              : extras.externals.filter((ext) => !externalGrants.some((gr) => gr.refId === ext.id))
            return (
              <div key={g.id} className="card">
                <div className="card-head">
                  <div>
                    <h3>{g.name}</h3>
                    <div className="card-sub">
                      <a href={`#/users?group=${g.id}`}><Trans k="groups.users" v={{ users: g.users, v: '' }} /></a>
                      {g.description && ` · ${g.description}`}
                    </div>
                  </div>
                  <div className="row" style={{ gap: 4 }}>
                    <button className="btn ghost icon sm" title={t('groups.rename')} onClick={() => setEdit(g)}><Icon name="edit" /></button>
                    <button className="btn ghost icon sm" title={t('common.delete')} onClick={async () => {
                      if (await confirm(<><Trans k="groups.delete_the_group" v={{ name: g.name }} />{' '}{g.users > 0 && t('groups.users_will_lose_the_access', { users: g.users })}</>, t('common.delete')))
                        act(() => del(`groups/${g.id}`), t('groups.group_deleted')).then((r) => { if (r !== undefined) groups.reload() })
                    }}><Icon name="trash" /></button>
                  </div>
                </div>
                <div className="card-pad">
                  <div className="label" style={{ marginBottom: 8 }}>{t('groups.access')}</div>
                  <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                    {positiveRules.length === 0 && groupGrants.length === 0 && (
                      <span className="pink-text small">{t('groups.nothing_members_get_no_servers')}</span>
                    )}
                    {positiveRules.length === 0 && cascadeGrants.length === 0 && balancerGrants.length === 0 && externalGrants.length > 0 && (
                      <span className="muted small">{t('groups.only_external_subs')}</span>
                    )}
                    {hasAll && positiveRules.length > 1 && <span className="muted small">{t('groups.all_already_includes_the_rest')}</span>}
                    {g.rules.map((r) => (
                      <span key={`${r.kind}:${r.refId}:${r.refKey || ''}`} className={'chip' + (r.kind === 'node_exclude' ? ' exclude' : '')}>
                        <span className="muted">{kindLabel[r.kind] || r.kind}</span> {r.label}
                        <button
                          title={t('common.remove')}
                          onClick={async () => {
                            if (!(await confirmRemoveAccess(g, r.label))) return
                            act(
                              () =>
                                del(
                                  `groups/${g.id}/access?kind=${encodeURIComponent(r.kind)}&refId=${r.refId}&refKey=${encodeURIComponent(r.refKey || '')}`,
                                ),
                              t('groups.access_removed'),
                            ).then(() => groups.reload())
                          }}
                        >
                          ×
                        </button>
                      </span>
                    ))}
                    {cascadeGrants.map((gr) => {
                      const label = extras.name('cascade', gr.refId)
                      return (
                        <span key={`cascade:${gr.id}`} className="chip">
                          <span className="muted">{t('common.cascade')}</span> {label}
                          <button
                            title={t('common.remove')}
                            onClick={async () => {
                              if (!(await confirmRemoveAccess(g, label))) return
                              act(() => del(`grants/${gr.id}`), t('groups.access_removed')).then(() => grants.reload())
                            }}
                          >
                            ×
                          </button>
                        </span>
                      )
                    })}
                    {balancerGrants.map((gr) => {
                      const label = extras.name('balancer', gr.refId)
                      return (
                        <span key={`balancer:${gr.id}`} className="chip">
                          <span className="muted">{t('extras.balancer_short')}</span> {label}
                          <button
                            title={t('common.remove')}
                            onClick={async () => {
                              if (!(await confirmRemoveAccess(g, label))) return
                              act(() => del(`grants/${gr.id}`), t('groups.access_removed')).then(() => grants.reload())
                            }}
                          >
                            ×
                          </button>
                        </span>
                      )
                    })}
                  </div>
                  {(availableRules.length > 0 || availableExcludeNodes.length > 0 || availableCascades.length > 0 || availableBalancers.length > 0 || availableExternals.length > 0) && (
                    <Select
                      searchable
                      className="input"
                      style={{ marginTop: 12 }}
                      value=""
                      onChange={(e) => {
                        const val = e.target.value
                        if (!val) return
                        if (val.startsWith('rule:')) {
                          const o = availableRules[Number(val.slice(5))]
                          if (o) {
                            act(
                              () => post(`groups/${g.id}/access`, { kind: o.kind, refId: o.refId, refKey: o.refKey || '' }),
                              t('groups.access_added'),
                            ).then(() => groups.reload())
                          }
                        } else if (val.startsWith('exclude:')) {
                          const nid = Number(val.slice(8))
                          act(
                            () => post(`groups/${g.id}/access`, { kind: 'node_exclude', refId: nid, refKey: '' }),
                            t('groups.access_removed'),
                          ).then(() => groups.reload())
                        } else if (val.startsWith('cascade:')) {
                          const cid = Number(val.slice(8))
                          act(() => post('grants', { groupId: g.id, kind: 'cascade', refId: cid }), t('groups.access_added')).then(() => grants.reload())
                        } else if (val.startsWith('balancer:')) {
                          const bid = Number(val.slice(9))
                          act(() => post('grants', { groupId: g.id, kind: 'balancer', refId: bid }), t('groups.access_added')).then(() => grants.reload())
                        } else if (val.startsWith('external:')) {
                          const eid = Number(val.slice(9))
                          act(() => post('grants', { groupId: g.id, kind: 'external', refId: eid }), t('groups.access_added')).then(() => grants.reload())
                        }
                      }}
                    >
                      <option value="">{t('groups.grant_access')}</option>
                      {availableRules.map((o, i) => (
                        <option key={`r-${i}`} value={`rule:${i}`}>
                          {o.label}
                        </option>
                      ))}
                      {availableExcludeNodes.length > 0 && (
                        <optgroup label={t('groups.exclude_nodes')}>
                          {availableExcludeNodes.map((n) => (
                            <option key={`x-${n.id}`} value={`exclude:${n.id}`}>
                              {t('groups.exclude_node_option', { flag: n.flag, name: n.name, code: n.code })}
                            </option>
                          ))}
                        </optgroup>
                      )}
                      {availableCascades.length > 0 && (
                        <optgroup label={t('profiles.cascades')}>
                          {availableCascades.map((c) => (
                            <option key={`c-${c.id}`} value={`cascade:${c.id}`}>
                              {t('extras.cascade_3', { title: c.title })}
                            </option>
                          ))}
                        </optgroup>
                      )}
                      {availableBalancers.length > 0 && (
                        <optgroup label={t('profiles.balancers')}>
                          {availableBalancers.map((b) => (
                            <option key={`b-${b.id}`} value={`balancer:${b.id}`}>
                              {t('extras.balancer_option', { title: b.title })}
                            </option>
                          ))}
                        </optgroup>
                      )}
                      {availableExternals.length > 0 && (
                        <optgroup label={t('extras.external_subscriptions')}>
                          {availableExternals.map((ext) => (
                            <option key={`e-${ext.id}`} value={`external:${ext.id}`}>
                              {t('extras.subscription_2', { name: ext.name })}
                            </option>
                          ))}
                        </optgroup>
                      )}
                    </Select>
                  )}
                  <GroupExtras group={g} grants={grants.data || []} extras={extras} hasEverything={hasEverything} onChanged={grants.reload} />
                </div>
              </div>
            )
          })}
        </div>
      )}
      {edit && <GroupForm g={edit === 'new' ? null : edit} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); groups.reload() }} />}
    </>
  )
}

function GroupForm({ g, onClose, onSaved }: { g: Group | null; onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState(g?.name || '')
  const [description, setDescription] = useState(g?.description || '')
  const act = useAction()
  const isDirty = name !== (g?.name || '') || description !== (g?.description || '')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const r = await act(() => (g ? patch(`groups/${g.id}`, { name, description }) : post('groups', { name, description })), t('common.saved'))
    if (r !== undefined) onSaved()
  }
  return (
    <Modal title={g ? t('groups.group') : t('groups.new_group')} onClose={onClose} dirty={isDirty}
      footer={<><button className="btn ghost" onClick={onClose}>{t('common.cancel')}</button><button className="btn primary" form="group-form" disabled={!name.trim()}>{t('common.save')}</button></>}>
      <form id="group-form" onSubmit={submit}>
        <Field label={t('common.name')}><input className="input" autoFocus value={name} onChange={(e) => setName(e.target.value)} placeholder={t('groups.e_g_premium')} /></Field>
        <Field label={t('groups.description')}><input className="input" value={description} onChange={(e) => setDescription(e.target.value)} /></Field>
      </form>
    </Modal>
  )
}
