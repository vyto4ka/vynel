import { FormEvent, useEffect, useRef, useState } from 'react'
import { Balancer, BalancerMember, Cascade, del, ExternalSub, FetchIdentity, get, GrantRow, Group, Node, patch, post, SubConfig, TemplateGrant, UserGrant } from './api'
import { invalidateCache } from './cache'
import { ago, date, fromDateInput } from './format'
import { Badge, DatePicker, Empty, Field, Icon, Info, Loading, Modal, Select, Switch, useAction, useConfirm, useLoad, useToast } from './ui'
import { t, Trans } from './i18n'
import { modelPresets, osPresets, osVersionPresets, PresetGroup, uaPresets } from './identityPresets'

// ================================================================ каскады

export function CascadeList() {
  const cascades = useLoad(() => get<Cascade[]>('cascades'), [], 0, { cacheKey: 'cascades', staleTimeMs: 30000 })
  const nodes = useLoad(() => get<Node[]>('nodes'), [], 0, { cacheKey: 'nodes', staleTimeMs: 10000 })
  const [edit, setEdit] = useState<Cascade | 'new' | null>(null)
  const act = useAction()
  const confirm = useConfirm()
  const reloadAll = () => {
    invalidateCache(['subscription', 'balancers', 'grants'])
    cascades.reload()
  }
  return (
    <>
      <div className="toolbar">
        <div className="grow" />
        <button className="btn primary" onClick={() => setEdit('new')}><Icon name="plus" />{' '}{t('extras.cascade')}</button>
      </div>
      {!cascades.data ? <Loading error={cascades.error} /> : cascades.data.length === 0 ? <div className="card"><Empty>{t('extras.no_cascades')}</Empty></div> : (
        <div className="card">
          <div className="table-wrap">
            <table className="table">
              <thead><tr><th /><th>{t('extras.cascade')}</th><th className="hide-sm">{t('extras.entry')}</th><th className="hide-sm">{t('extras.exit')}</th><th /></tr></thead>
              <tbody>
                {cascades.data.map((c) => (
                  <tr key={c.id}>
                    <td style={{ width: 50 }}>
                      <Switch checked={c.enabled} onChange={(v) => act(() => patch(`cascades/${c.id}`, { ...c, enabled: v }), v ? t('extras.cascade_turned_on') : t('extras.cascade_turned_off')).then((r) => { if (r !== undefined) reloadAll() })} />
                    </td>
                    <td>
                      <div>{c.name}</div><div className="muted small">{c.title}</div>
                      {c.problem && <div className={'small ' + (c.enabled ? 'pink-text' : 'muted')}>⚠ {c.problem}</div>}
                    </td>
                    <td className="small hide-sm">{c.entry}</td>
                    <td className="small hide-sm">{c.exit}</td>
                    <td className="nowrap" style={{ width: 90 }}>
                      <button className="btn ghost icon sm" title={t('common.edit')} onClick={() => setEdit(c)}><Icon name="edit" /></button>
                      <button className="btn ghost icon sm" title={t('common.delete')} onClick={async () => {
                        if (await confirm(<><Trans k="extras.delete_the_cascade_it_disappears" v={{ name: c.name }} /></>, t('common.delete')))
                          act(() => del(`cascades/${c.id}`), t('extras.cascade_deleted')).then((r) => { if (r !== undefined) reloadAll() })
                      }}><Icon name="trash" /></button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
      {edit && <CascadeForm c={edit === 'new' ? null : edit} nodes={nodes.data || []} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); reloadAll() }} />}
    </>
  )
}

function CascadeForm({ c, nodes, onClose, onSaved }: { c: Cascade | null; nodes: Node[]; onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState(c?.name || '')
  const [entry, setEntry] = useState(c?.entryInboundId || 0)
  const [exit, setExit] = useState(c?.exitInboundId || 0)
  const inbounds = nodes.flatMap((n) => n.inbounds.map((i) => ({ id: i.id, nodeId: n.id, label: `${n.flag} ${n.name} · ${i.tag}` })))
  const entryNode = inbounds.find((i) => i.id === entry)?.nodeId
  const exitNode = inbounds.find((i) => i.id === exit)?.nodeId
  const nodeName = (id?: number) => nodes.find((n) => n.id === id)?.name || ''
  const nodeFlag = (id?: number) => nodes.find((n) => n.id === id)?.flag || ''
  // Название по умолчанию — из выбранных нод: «Нидерланды → Германия».
  const auto = entryNode && exitNode ? `${nodeName(entryNode)} → ${nodeName(exitNode)}` : ''
  const autoRemark = entryNode && exitNode
    ? `${[nodeFlag(entryNode), nodeName(entryNode)].filter(Boolean).join(' ')} → ${[nodeFlag(exitNode), nodeName(exitNode)].filter(Boolean).join(' ')}`
    : ''
  const [nameTouched, setNameTouched] = useState(!!c?.name)
  const [remarkTouched, setRemarkTouched] = useState(!!c?.remark)
  const [remark, setRemark] = useState(c ? (c.remark || c.title || autoRemark) : '')
  const act = useAction()

  useEffect(() => {
    if (!nameTouched && auto) {
      setName(auto)
    }
  }, [auto, nameTouched])

  useEffect(() => {
    if (!remarkTouched && (autoRemark || !c?.title)) {
      setRemark(autoRemark)
    }
  }, [autoRemark, remarkTouched, c?.title])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const trimmedRemark = remark.trim()
    const body = {
      name: name.trim() || auto,
      entryInboundId: entry,
      exitInboundId: exit,
      remark: trimmedRemark === autoRemark.trim() ? '' : trimmedRemark,
      enabled: c ? c.enabled : true,
    }
    const r = await act(() => (c ? patch(`cascades/${c.id}`, body) : post('cascades', body)), t('extras.saved_nodes_get_the_changes'))
    if (r !== undefined) onSaved()
  }
  return (
    <Modal title={c ? t('extras.cascade') : t('extras.new_cascade')} onClose={onClose}
      footer={<><button className="btn ghost" onClick={onClose}>{t('common.cancel')}</button><button className="btn primary" form="cascade-form" disabled={!(name.trim() || auto) || !entry || !exit}>{t('common.save')}</button></>}>
      <form id="cascade-form" onSubmit={submit}>
        {/* Визуальная схема маршрута: читается сразу, до чтения селектов. */}
        <div className="routing-chain" style={{ marginBottom: 14 }}>
          <span className={'chain-node' + (entryNode ? '' : ' dim')}>{entryNode ? `${nodeFlag(entryNode)} ${nodeName(entryNode)}` : t('extras.entry')}</span>
          <span className="chain-arrow">→</span>
          <span className={'chain-node' + (exitNode ? '' : ' dim')}>{exitNode ? `${nodeFlag(exitNode)} ${nodeName(exitNode)}` : t('extras.exit')}</span>
        </div>
        <Field label={t('extras.entry_node_1')} info={t('extras.where_the_app_connects_the')}>
          <Select className="input" value={entry} onChange={(e) => setEntry(Number(e.target.value))}>
            <option value={0}>{t('extras.choose_an_inbound')}</option>
            {inbounds.map((i) => <option key={i.id} value={i.id}>{i.label}</option>)}
          </Select>
        </Field>
        <Field label={t('extras.exit_node_2')} info={t('extras.which_inbound_of_another_node')}>
          <Select className="input" value={exit} onChange={(e) => setExit(Number(e.target.value))}>
            <option value={0}>{t('extras.choose_an_inbound')}</option>
            {inbounds.filter((i) => i.nodeId !== entryNode).map((i) => <option key={i.id} value={i.id}>{i.label}</option>)}
          </Select>
        </Field>
        <Field label={t('extras.name_in_the_panel')} help={t('extras.empty_from_the_entry_and')}>
          <input
            className="input"
            value={name}
            onChange={(e) => {
              setNameTouched(true)
              setName(e.target.value)
            }}
            placeholder={auto || t('extras.netherlands_germany')}
          />
        </Field>
        <Field label={t('common.server_name_in_apps')} help={t('extras.empty_entry_flag_exit_flag')}>
          <input
            className="input"
            value={remark}
            onChange={(e) => {
              setRemarkTouched(true)
              setRemark(e.target.value)
            }}
            placeholder={autoRemark || t('extras.netherlands_germany_2')}
          />
        </Field>
      </form>
    </Modal>
  )
}

// ================================================================ балансировщики

const balancerStrategyLabels: Record<Balancer['strategy'], string> = {
  leastPing: t('extras.balancer_mode_least_ping'),
  leastLoad: t('extras.balancer_mode_least_load'),
  roundRobin: t('extras.balancer_mode_round_robin'),
  random: t('extras.balancer_mode_random'),
}

const balancerStrategyHelps: Record<Balancer['strategy'], string> = {
  leastPing: t('extras.balancer_mode_least_ping_help'),
  leastLoad: t('extras.balancer_mode_least_load_help'),
  roundRobin: t('extras.balancer_mode_round_robin_help'),
  random: t('extras.balancer_mode_random_help'),
}

export function BalancerList() {
  const balancers = useLoad(() => get<Balancer[]>('balancers'), [], 0, { cacheKey: 'balancers', staleTimeMs: 30000 })
  const nodes = useLoad(() => get<Node[]>('nodes'), [], 0, { cacheKey: 'nodes', staleTimeMs: 10000 })
  const cascades = useLoad(() => get<Cascade[]>('cascades'), [], 0, { cacheKey: 'cascades', staleTimeMs: 30000 })
  const groups = useLoad(() => get<Group[]>('groups'), [], 0, { cacheKey: 'groups', staleTimeMs: 20000 })
  const grants = useLoad(() => get<GrantRow[]>('grants'), [], 0, { cacheKey: 'grants', staleTimeMs: 20000 })
  const sub = useLoad(() => get<SubConfig>('subscription'), [], 0, { cacheKey: 'subscription', staleTimeMs: 30000 })
  const [edit, setEdit] = useState<Balancer | 'new' | null>(null)
  const act = useAction()
  const confirm = useConfirm()
  const reloadAll = () => {
    invalidateCache(['subscription', 'grants'])
    balancers.reload()
    grants.reload()
  }

  const inboundNodeId = new Map<number, number>()
  for (const n of nodes.data || []) {
    for (const i of n.inbounds) inboundNodeId.set(i.id, n.id)
  }
  const cascadeById = new Map<number, Cascade>((cascades.data || []).map((c) => [c.id, c]))
  const balancerNodeIds = (members: BalancerMember[]): number[] => {
    const ids: number[] = []
    for (const m of members) {
      if (m.kind === 'node_inbound') {
        const nid = inboundNodeId.get(m.refId)
        if (nid != null) ids.push(nid)
      } else if (m.kind === 'cascade') {
        const c = cascadeById.get(m.refId)
        if (c) {
          const entryNid = inboundNodeId.get(c.entryInboundId)
          const exitNid = inboundNodeId.get(c.exitInboundId)
          if (entryNid != null) ids.push(entryNid)
          if (exitNid != null) ids.push(exitNid)
        }
      }
    }
    return ids
  }
  const groupInheritsBalancer = (grp: Group, members: BalancerMember[]): boolean => {
    if (!grp.rules.some((r) => r.kind === 'all' || r.kind === 'all_everything')) return false
    const excluded = new Set(grp.rules.filter((r) => r.kind === 'node_exclude').map((r) => r.refId))
    if (excluded.size === 0) return true
    return !balancerNodeIds(members).some((nid) => excluded.has(nid))
  }

  const xrayUsesBase64 = !!sub.data?.rules?.some(
    (r) => r.enabled && r.format === 'base64' && /keqdroid|happ|v2raytun|incy|v2rayn/i.test(r.pattern),
  )

  return (
    <>
      <div className="toolbar">
        <div className="grow muted small">{t('extras.balancers_intro')}</div>
        <button className="btn primary" onClick={() => setEdit('new')}><Icon name="plus" />{' '}{t('extras.balancer')}</button>
      </div>
      {xrayUsesBase64 && (
        <div className="card card-pad small text-2" style={{ marginBottom: 14 }}>
          {t('extras.balancer_xray_base64_hint')}{' '}
          <a href="#/subscription/rules" className="miku-text">{t('extras.open_sub_clients')}</a>
        </div>
      )}
      {!balancers.data ? <Loading error={balancers.error} /> : balancers.data.length === 0 ? (
        <div className="card">
          <Empty action={<button className="btn primary" onClick={() => setEdit('new')}><Icon name="plus" />{' '}{t('extras.balancer')}</button>}>
            {t('extras.no_balancers')}
          </Empty>
        </div>
      ) : (
        <div className="card">
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th />
                  <th>{t('extras.balancer')}</th>
                  <th className="hide-sm">{t('extras.balancer_mode')}</th>
                  <th className="hide-sm">{t('extras.balancer_members')}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {balancers.data.map((b) => {
                  const explicitGroupIds = new Set(
                    (grants.data || [])
                      .filter((g) => g.kind === 'balancer' && g.refId === b.id && g.groupId != null)
                      .map((g) => g.groupId!),
                  )
                  const assignedGroups = (groups.data || []).filter((grp) => groupInheritsBalancer(grp, b.members) || explicitGroupIds.has(grp.id))
                  return (
                    <tr key={b.id}>
                      <td style={{ width: 50 }}>
                        <Switch
                          checked={b.enabled}
                          onChange={(v) =>
                            act(
                              () => patch(`balancers/${b.id}`, { ...b, enabled: v }),
                              v ? t('extras.balancer_turned_on') : t('extras.balancer_turned_off'),
                            ).then((r) => { if (r !== undefined) reloadAll() })
                          }
                        />
                      </td>
                      <td>
                        <div>{b.name}</div>
                        <div className="muted small">{b.title}</div>
                        {b.problem && <div className={'small ' + (b.enabled ? 'pink-text' : 'muted')}>⚠ {b.problem}</div>}
                        <div className="row" style={{ gap: 6, flexWrap: 'wrap', marginTop: 4 }}>
                          {assignedGroups.length > 0 ? assignedGroups.map((grp) => (
                            <span key={grp.id} className="chip">
                              <span className="muted">{t('groups.group').toLowerCase()}</span> {grp.name}
                              {groupInheritsBalancer(grp, b.members) && <span className="muted"> · {t('groups.all')}</span>}
                            </span>
                          )) : <span className="small muted">{t('extras.balancer_no_groups_assigned')}</span>}
                        </div>
                      </td>
                      <td className="small hide-sm nowrap">
                        <Badge>{balancerStrategyLabels[b.strategy] || b.strategy}</Badge>
                      </td>
                      <td className="small hide-sm">
                        <div className="ellipsis" style={{ maxWidth: 360 }}>
                          {b.members.map((m) => m.label || `#${m.refId}`).join(' · ')}
                        </div>
                        <div className="muted small" style={{ fontVariantNumeric: 'tabular-nums' }}>
                          {t('extras.balancer_members_count', { count: b.members.length })}
                        </div>
                      </td>
                      <td className="nowrap" style={{ width: 90 }}>
                        <button className="btn ghost icon sm" title={t('common.edit')} onClick={() => setEdit(b)}><Icon name="edit" /></button>
                        <button className="btn ghost icon sm" title={t('common.delete')} onClick={async () => {
                          if (await confirm(<><Trans k="extras.delete_the_balancer" v={{ name: b.name }} /></>, t('common.delete')))
                            act(() => del(`balancers/${b.id}`), t('extras.balancer_deleted')).then((r) => { if (r !== undefined) reloadAll() })
                        }}><Icon name="trash" /></button>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}
      {edit && (
        <BalancerForm
          b={edit === 'new' ? null : edit}
          existingNames={(balancers.data || []).map((x) => x.name)}
          nodes={nodes.data || []}
          cascades={cascades.data || []}
          groups={groups}
          grants={grants}
          onClose={() => setEdit(null)}
          onPartialCreate={(created) => { setEdit(created); reloadAll() }}
          onSaved={() => { setEdit(null); reloadAll() }}
        />
      )}
    </>
  )
}

function defaultBalancerNames(existingNames: string[]): { name: string; remark: string } {
  const baseName = t('extras.balancer_name_placeholder')
  const baseRemark = t('extras.balancer_remark_placeholder')
  const used = new Set(existingNames.map((n) => n.trim().toLowerCase()))
  if (!used.has(baseName.trim().toLowerCase())) {
    return { name: baseName, remark: baseRemark }
  }
  for (let i = 2; i < 1000; i++) {
    const candidate = `${baseName} ${i}`
    if (!used.has(candidate.trim().toLowerCase())) {
      return { name: candidate, remark: `${baseRemark} ${i}` }
    }
  }
  return { name: baseName, remark: baseRemark }
}

type GroupGrantSources = {
  groups: ReturnType<typeof useLoad<Group[]>>
  grants: ReturnType<typeof useLoad<GrantRow[]>>
}

function useGroupGrantEditor(
  kind: 'balancer' | 'external',
  refId: number | undefined,
  { groups, grants }: GroupGrantSources,
  memberNodeIds?: number[],
) {
  const [changes, setChanges] = useState(new Map<number, boolean>())
  const granted = new Set(
    (grants.data || []).filter((g) => g.kind === kind && g.refId === refId).map((g) => g.groupId),
  )
  const inherited = (group: Group) => {
    const hasBroad = group.rules.some((r) => r.kind === 'all_everything' || (kind === 'balancer' && r.kind === 'all'))
    if (!hasBroad) return false
    if (kind !== 'balancer' || !memberNodeIds?.length) return true
    const excluded = new Set(group.rules.filter((r) => r.kind === 'node_exclude').map((r) => r.refId))
    return !memberNodeIds.some((nid) => excluded.has(nid))
  }
  const ready = !!groups.data && !!grants.data && !groups.error && !grants.error

  const save = async (id: number) => {
    const changedGroups = (groups.data || []).filter((group) => changes.has(group.id) && !inherited(group))
    if (!changedGroups.length) return
    try {
      // Reconcile explicit edits with the server, including any grants already applied by a failed save.
      const current = (await get<GrantRow[]>('grants')).filter((g) => g.kind === kind && g.refId === id)
      for (const { id: groupId } of changedGroups) {
        const existing = current.find((g) => g.groupId === groupId)
        if (changes.get(groupId)) {
          if (!existing) await post('grants', { groupId, kind, refId: id })
        } else if (existing) {
          await del(`grants/${existing.id}`)
        }
      }
    } catch (error) {
      invalidateCache(['subscription', 'grants'])
      void grants.reload()
      throw error
    }
  }

  const fields = (disabled: boolean) => (
    !ready ? (
      <Field label={t('common.groups')}>
        {!groups.data || groups.error
          ? <Loading error={groups.error} onRetry={groups.reload} />
          : <Loading error={grants.error} onRetry={grants.reload} />}
      </Field>
    ) : groups.data?.length ? (
      <Field label={t('common.groups')} help={t(kind === 'balancer' ? 'extras.balancer_groups_access_help' : 'extras.groups_access_help')}>
        <div className="check-list">
          {groups.data.map((group) => {
            const viaRule = inherited(group)
            return (
              <label key={group.id} className={'check' + (viaRule ? ' muted' : '')}>
                <input
                  type="checkbox"
                  checked={viaRule || (changes.get(group.id) ?? granted.has(group.id))}
                  disabled={disabled || viaRule}
                  onChange={(e) => {
                    const checked = e.target.checked
                    setChanges((prev) => new Map(prev).set(group.id, checked))
                  }}
                />
                {' '}{group.name}
                {viaRule && <span className="muted small"> ({t(kind === 'balancer' ? 'extras.via_all_rule' : 'extras.via_everything_rule')})</span>}
              </label>
            )
          })}
        </div>
      </Field>
    ) : null
  )
  return { ready, save, fields }
}

function BalancerForm({
  b,
  existingNames,
  nodes,
  cascades,
  groups,
  grants,
  onClose,
  onPartialCreate,
  onSaved,
}: {
  b: Balancer | null
  existingNames: string[]
  nodes: Node[]
  cascades: Cascade[]
  onClose: () => void
  onPartialCreate: (created: Balancer) => void
  onSaved: () => void
} & GroupGrantSources) {
  const [defaults] = useState(() => (b ? { name: b.name, remark: b.remark || b.name } : defaultBalancerNames(existingNames)))
  const [name, setName] = useState(defaults.name)
  const [remark, setRemark] = useState(defaults.remark)
  const [remarkTouched, setRemarkTouched] = useState(!!b?.remark && b.remark !== b.name)
  const [strategy, setStrategy] = useState<Balancer['strategy']>(b?.strategy || 'leastPing')
  const [expected, setExpected] = useState(b?.expected || 1)
  const [probeUrl, setProbeUrl] = useState(b?.probeUrl || '')
  const [probeInterval, setProbeInterval] = useState(b?.probeInterval || '')
  const [probeSampling, setProbeSampling] = useState(b?.probeSampling ? String(b.probeSampling) : '')
  const [members, setMembers] = useState<BalancerMember[]>(() => b?.members?.map((m) => ({ ...m })) || [])
  const inboundNodeId = new Map<number, number>()
  for (const n of nodes) {
    for (const i of n.inbounds) inboundNodeId.set(i.id, n.id)
  }
  const cascadeById = new Map(cascades.map((c) => [c.id, c]))
  const memberNodeIds: number[] = []
  for (const m of members) {
    if (m.kind === 'node_inbound') {
      const nid = inboundNodeId.get(m.refId)
      if (nid != null) memberNodeIds.push(nid)
    } else if (m.kind === 'cascade') {
      const c = cascadeById.get(m.refId)
      if (c) {
        const entryNid = inboundNodeId.get(c.entryInboundId)
        const exitNid = inboundNodeId.get(c.exitInboundId)
        if (entryNid != null) memberNodeIds.push(entryNid)
        if (exitNid != null) memberNodeIds.push(exitNid)
      }
    }
  }
  const groupEditor = useGroupGrantEditor('balancer', b?.id, { groups, grants }, memberNodeIds)
  const [saving, setSaving] = useState(false)
  const submitting = useRef(false)
  const act = useAction()

  const inboundChoices = nodes.flatMap((n) =>
    n.inbounds.map((i) => ({
      kind: 'node_inbound' as const,
      refId: i.id,
      label: `${n.flag} ${n.name} · ${i.tag}`,
      disabled: !n.enabled || !i.enabled,
    })),
  )
  const cascadeChoices = cascades.map((c) => ({
    kind: 'cascade' as const,
    refId: c.id,
    label: c.title || c.name,
    disabled: !c.enabled,
  }))
  const labelOf = (kind: 'node_inbound' | 'cascade', refId: number) =>
    (kind === 'node_inbound' ? inboundChoices : cascadeChoices).find((x) => x.refId === refId)?.label || `#${refId}`

  const hasMember = (kind: 'node_inbound' | 'cascade', refId: number) =>
    members.some((m) => m.kind === kind && m.refId === refId)

  const toggleMember = (kind: 'node_inbound' | 'cascade', refId: number) => {
    if (hasMember(kind, refId)) {
      setMembers(members.filter((m) => !(m.kind === kind && m.refId === refId)))
    } else {
      setMembers([...members, { kind, refId, label: labelOf(kind, refId), weight: 1 }])
    }
  }

  const moveMember = (idx: number, dir: -1 | 1) => {
    const nextIdx = idx + dir
    if (nextIdx < 0 || nextIdx >= members.length) return
    const copy = [...members]
    ;[copy[idx], copy[nextIdx]] = [copy[nextIdx], copy[idx]]
    setMembers(copy)
  }

  const setWeight = (idx: number, raw: string) => {
    const val = Number(raw)
    setMembers(members.map((m, i) => (i === idx ? { ...m, weight: Number.isFinite(val) && val > 0 ? val : 1 } : m)))
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (submitting.current || !groupEditor.ready || !name.trim() || members.length < 2) return
    submitting.current = true
    setSaving(true)
    let createdBal: Balancer | null = null
    try {
      const trimmedName = name.trim()
      const finalRemark = remark.trim() || trimmedName
      const body = {
        name: trimmedName,
        remark: finalRemark,
        strategy,
        expected: Number(expected) || 1,
        probeUrl: probeUrl.trim(),
        probeInterval: probeInterval.trim(),
        probeSampling: probeSampling.trim() ? Number(probeSampling) || 0 : 0,
        enabled: b ? b.enabled : true,
        members: members.map((m) => ({ kind: m.kind, refId: m.refId, weight: m.weight || 1 })),
      }
      const r = await act(async () => {
        const saved = b
          ? await patch<{ id: number }>(`balancers/${b.id}`, body)
          : await post<{ id: number }>('balancers', body)
        const savedId = saved?.id ?? b?.id
        if (!b && savedId) {
          createdBal = {
            id: savedId,
            name: body.name,
            remark: body.remark,
            title: body.remark || body.name,
            strategy: body.strategy,
            expected: body.expected,
            probeUrl: body.probeUrl,
            probeInterval: body.probeInterval,
            probeSampling: body.probeSampling,
            enabled: body.enabled,
            members,
          }
        }
        if (savedId) await groupEditor.save(savedId)
        return saved
      }, t('extras.saved_nodes_get_the_changes'))
      if (r !== undefined) {
        onSaved()
      } else if (createdBal) {
        onPartialCreate(createdBal)
      }
    } finally {
      submitting.current = false
      setSaving(false)
    }
  }

  const showAdvanced = !!(b?.probeUrl || b?.probeInterval || b?.probeSampling || (b?.strategy === 'leastLoad' && b?.expected > 1))

  return (
    <Modal
      title={b ? t('extras.balancer') : t('extras.new_balancer')}
      onClose={onClose}
      footer={
        <>
          <button className="btn ghost" onClick={onClose}>{t('common.cancel')}</button>
          <button className="btn primary" form="balancer-form" disabled={saving || !groupEditor.ready || !name.trim() || members.length < 2}>
            {t('common.save')}
          </button>
        </>
      }
    >
      <form id="balancer-form" onSubmit={submit}>
        <div className="grid2">
          <Field label={t('extras.name_in_the_panel')}>
            <input
              className="input"
              autoFocus
              value={name}
              onChange={(e) => {
                const v = e.target.value
                setName(v)
                if (!remarkTouched) setRemark(v)
              }}
              placeholder={t('extras.balancer_name_placeholder')}
            />
          </Field>
          <Field label={t('common.server_name_in_apps')} help={t('extras.balancer_remark_help')}>
            <input
              className="input"
              value={remark}
              onChange={(e) => {
                setRemarkTouched(true)
                setRemark(e.target.value)
              }}
              placeholder={name.trim() || t('extras.balancer_remark_placeholder')}
            />
          </Field>
        </div>

        <Field label={t('extras.balancer_mode')} help={balancerStrategyHelps[strategy]}>
          <Select className="input" value={strategy} onChange={(e) => setStrategy(e.target.value as Balancer['strategy'])}>
            <option value="leastPing">{balancerStrategyLabels.leastPing}</option>
            <option value="leastLoad">{balancerStrategyLabels.leastLoad}</option>
            <option value="roundRobin">{balancerStrategyLabels.roundRobin}</option>
            <option value="random">{balancerStrategyLabels.random}</option>
          </Select>
        </Field>

        <Field label={t('extras.balancer_selected_members', { count: members.length })} help={t('extras.balancer_members_help')}>
          {members.length === 0 ? (
            <div className="muted small" style={{ marginBottom: 8 }}>{t('extras.balancer_pick_two')}</div>
          ) : (
            <div className="bal-member-list">
              {members.map((m, idx) => (
                <div key={`${m.kind}:${m.refId}`} className="bal-member-row">
                  <span className="muted small mono" style={{ width: 20, textAlign: 'right' }}>{idx + 1}.</span>
                  <span className="grow ellipsis small">
                    {m.kind === 'cascade' && <span className="muted">{t('common.cascade')} · </span>}
                    {m.label || labelOf(m.kind, m.refId)}
                  </span>
                  {idx === 0 && <Badge color="green">{t('extras.balancer_fallback')}</Badge>}
                  {strategy === 'leastLoad' && (
                    <input
                      className="input sm mono"
                      style={{ width: 64 }}
                      type="number"
                      step="0.1"
                      min="0.1"
                      max="100"
                      title={t('extras.balancer_weight_help')}
                      value={m.weight}
                      onChange={(e) => setWeight(idx, e.target.value)}
                    />
                  )}
                  <button type="button" className="btn ghost icon sm" disabled={idx === 0} onClick={() => moveMember(idx, -1)} title={t('subscription.up')}>
                    <Icon name="arrow-up" />
                  </button>
                  <button type="button" className="btn ghost icon sm" disabled={idx === members.length - 1} onClick={() => moveMember(idx, 1)} title={t('subscription.down')}>
                    <Icon name="arrow-down" />
                  </button>
                  <button type="button" className="btn ghost icon sm" onClick={() => toggleMember(m.kind, m.refId)} title={t('common.remove')}>
                    <Icon name="close" />
                  </button>
                </div>
              ))}
            </div>
          )}

          <div className="bal-picker">
            {inboundChoices.length > 0 && (
              <div>
                <div className="muted small" style={{ marginBottom: 6 }}>{t('extras.balancer_node_inbounds')}</div>
                <div className="check-list">
                  {inboundChoices.map((ch) => (
                    <label key={`ni-${ch.refId}`} className={'check' + (ch.disabled ? ' muted' : '')}>
                      <input type="checkbox" checked={hasMember('node_inbound', ch.refId)} onChange={() => toggleMember('node_inbound', ch.refId)} />
                      {' '}{ch.label}
                      {ch.disabled && <span className="muted small"> ({t('extras.off')})</span>}
                    </label>
                  ))}
                </div>
              </div>
            )}
            {cascadeChoices.length > 0 && (
              <div style={{ marginTop: 8 }}>
                <div className="muted small" style={{ marginBottom: 6 }}>{t('profiles.cascades')}</div>
                <div className="check-list">
                  {cascadeChoices.map((ch) => (
                    <label key={`c-${ch.refId}`} className={'check' + (ch.disabled ? ' muted' : '')}>
                      <input type="checkbox" checked={hasMember('cascade', ch.refId)} onChange={() => toggleMember('cascade', ch.refId)} />
                      {' '}{ch.label}
                      {ch.disabled && <span className="muted small"> ({t('extras.off')})</span>}
                    </label>
                  ))}
                </div>
              </div>
            )}
          </div>
        </Field>

        {groupEditor.fields(saving)}

        <details className="form-section" open={showAdvanced}>
          <summary>{t('extras.balancer_advanced')}<span className="muted small">{t('extras.balancer_advanced_hint')}</span></summary>
          <div className="form-section-body">
            {strategy === 'leastLoad' && (
              <Field label={t('extras.balancer_expected')} help={t('extras.balancer_expected_help')}>
                <input className="input mono" type="number" min={1} max={32} value={expected} onChange={(e) => setExpected(Number(e.target.value) || 1)} />
              </Field>
            )}
            <Field label={t('extras.balancer_probe_url')} help={t('extras.balancer_probe_url_help')}>
              <input className="input mono" value={probeUrl} onChange={(e) => setProbeUrl(e.target.value)} placeholder="https://connectivitycheck.gstatic.com/generate_204" />
            </Field>
            <div className="grid2">
              <Field label={t('extras.balancer_probe_interval')} help={t('extras.balancer_probe_interval_help')}>
                <input className="input mono" value={probeInterval} onChange={(e) => setProbeInterval(e.target.value)} placeholder="20s" />
              </Field>
              <Field label={t('extras.balancer_probe_sampling')} help={t('extras.balancer_probe_sampling_help')}>
                <input className="input mono" type="number" min={0} max={20} value={probeSampling} onChange={(e) => setProbeSampling(e.target.value)} placeholder="3" />
              </Field>
            </div>
          </div>
        </details>
      </form>
    </Modal>
  )
}

// ================================================================ внешние подписки

export function ExternalList({ onChanged }: { onChanged?: () => void } = {}) {
  const subs = useLoad(() => get<ExternalSub[]>('externals'), [], 0, { cacheKey: 'externals', staleTimeMs: 30000 })
  const groups = useLoad(() => get<Group[]>('groups'), [], 0, { cacheKey: 'groups', staleTimeMs: 20000 })
  const grants = useLoad(() => get<GrantRow[]>('grants'), [], 0, { cacheKey: 'grants', staleTimeMs: 20000 })
  const [edit, setEdit] = useState<ExternalSub | 'new' | null>(null)
  const act = useAction()
  const toast = useToast()
  const confirm = useConfirm()
  const reloadSubs = () => {
    invalidateCache(['subscription', 'grants'])
    subs.reload()
    onChanged?.()
  }
  const reloadAll = () => {
    invalidateCache(['subscription', 'grants'])
    subs.reload()
    grants.reload()
    onChanged?.()
  }
  const everythingGroupSet = new Set(
    (groups.data || [])
      .filter((grp) => grp.rules.some((r) => r.kind === 'all_everything'))
      .map((grp) => grp.id),
  )
  return (
    <>
      <div className="card">
        <div className="card-head">
          <h3>{t('extras.external_subscriptions')}{' '}<Info>
            <p>{t('extras.someone_else_s_subscription')}</p>
            <p>{t('extras.when_an_app_refreshes_the')}</p>
          </Info></h3>
          <button className="btn sm" onClick={() => setEdit('new')}><Icon name="plus" />{' '}{t('common.subscription')}</button>
        </div>
        {!subs.data ? <Loading error={subs.error} /> : subs.data.length === 0 ? <Empty action={
          <button className="btn primary" onClick={() => setEdit('new')}><Icon name="plus" />{' '}{t('common.subscription')}</button>
        }>{t('extras.none_yet')}</Empty> : (
          <div className="table-wrap">
            <table className="table">
              <tbody>
                {subs.data.map((x) => {
                  const explicitGroupIds = new Set(
                    (grants.data || [])
                      .filter((g) => g.kind === 'external' && g.refId === x.id && g.groupId != null)
                      .map((g) => g.groupId!),
                  )
                  const assignedGroups = (groups.data || []).filter((grp) => everythingGroupSet.has(grp.id) || explicitGroupIds.has(grp.id))
                  return (
                    <tr key={x.id}>
                      <td style={{ width: 50 }}>
                        <Switch checked={x.enabled} onChange={(v) => act(() => patch(`externals/${x.id}`, { ...x, enabled: v }), v ? t('extras.on') : t('extras.off')).then((r) => { if (r !== undefined) reloadSubs() })} />
                      </td>
                      <td>
                        <div>{x.name} <Badge color={x.error ? 'pink' : 'green'}><Trans k="extras.servers" v={{ length: x.servers.length }} /></Badge></div>
                        <div className="muted small ellipsis mono" style={{ maxWidth: 420 }}>{[x.url, x.userAgent, x.deviceModel, x.osVersion, x.deviceOs, x.hwid].filter(Boolean).join(' · ')}</div>
                        {x.error && <div className="small pink-text">{x.error}</div>}
                        {x.servers.length > 0 && <div className="small text-2 ellipsis" style={{ maxWidth: 520 }}>{x.servers.join(' · ')}</div>}
                        <div className="row" style={{ gap: 6, flexWrap: 'wrap', marginTop: 4 }}>
                          {assignedGroups.length > 0 ? assignedGroups.map((grp) => (
                            <span key={grp.id} className="chip">
                              <span className="muted">{t('groups.group').toLowerCase()}</span> {grp.name}
                              {everythingGroupSet.has(grp.id) && <span className="muted"> · {t('groups.all_everything')}</span>}
                            </span>
                          )) : <span className="small muted">{t('extras.no_groups_assigned')}</span>}
                        </div>
                      </td>
                      <td className="small muted nowrap">{x.fetchedAt ? t('extras.updated', { v: ago(x.fetchedAt) }) : t('extras.not_downloaded_yet')}</td>
                      <td className="nowrap" style={{ width: 120 }}>
                        <button className="btn ghost icon sm" title={t('extras.download_now')} onClick={async () => {
                          const result = await act(() => post<ExternalSub>(`externals/${x.id}/refresh`))
                          if (result && !result.error) toast(t('common.updated'))
                          reloadSubs()
                        }}><Icon name="refresh" /></button>
                        <button className="btn ghost icon sm" title={t('common.edit')} onClick={() => setEdit(x)}><Icon name="edit" /></button>
                        <button className="btn ghost icon sm" title={t('common.delete')} onClick={async () => {
                          if (await confirm(<><Trans k="extras.delete_the_subscription_its" v={{ name: x.name }} /></>, t('common.delete')))
                            act(() => del(`externals/${x.id}`), t('extras.deleted')).then((r) => { if (r !== undefined) reloadAll() })
                        }}><Icon name="trash" /></button>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
      {edit && (
        <ExternalForm
          x={edit === 'new' ? null : edit}
          groups={groups}
          grants={grants}
          onClose={() => setEdit(null)}
          onPartialCreate={(created) => { setEdit(created); reloadAll() }}
          onSaved={() => { setEdit(null); reloadAll() }}
        />
      )}
    </>
  )
}

function ExternalForm({
  x,
  groups,
  grants,
  onClose,
  onPartialCreate,
  onSaved,
}: {
  x: ExternalSub | null
  onClose: () => void
  onPartialCreate: (created: ExternalSub) => void
  onSaved: () => void
} & GroupGrantSources) {
  const [name, setName] = useState(x?.name || '')
  const [url, setURL] = useState(x?.url || '')
  const [who, setWho] = useState<FetchIdentity>({
    userAgent: x?.userAgent || '', hwid: x?.hwid || '', deviceOs: x?.deviceOs || '', osVersion: x?.osVersion || '', deviceModel: x?.deviceModel || '',
  })
  const groupEditor = useGroupGrantEditor('external', x?.id, { groups, grants })
  const [saving, setSaving] = useState(false)
  const submitting = useRef(false)
  const set = (k: keyof FetchIdentity) => (v: string) => setWho((w) => ({ ...w, [k]: v }))
  const act = useAction()
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (submitting.current || !groupEditor.ready || !url.trim()) return
    submitting.current = true
    setSaving(true)
    let createdSub: ExternalSub | null = null
    try {
      const body = { name, url, ...who, enabled: x ? x.enabled : true }
      const r = await act(async () => {
        const saved = x ? await patch<ExternalSub>(`externals/${x.id}`, body) : await post<ExternalSub>('externals', body)
        if (!x) createdSub = saved
        await groupEditor.save(saved.id)
        return saved
      }, t('common.saved'))
      if (r !== undefined) {
        onSaved()
      } else if (createdSub) {
        onPartialCreate(createdSub)
      }
    } finally {
      submitting.current = false
      setSaving(false)
    }
  }
  return (
    <Modal title={x ? t('extras.external_subscription') : t('extras.new_external_subscription')} onClose={onClose}
      footer={<><button className="btn ghost" onClick={onClose}>{t('common.cancel')}</button><button className="btn primary" form="external-form" disabled={saving || !groupEditor.ready || !url.trim()}>{t('common.save')}</button></>}>
      <form id="external-form" onSubmit={submit}>
        <Field label={t('extras.link')} help={sourceHelp}>
          <textarea className="input mono" rows={3} autoFocus value={url} onChange={(e) => setURL(e.target.value)} placeholder={sourcePlaceholder} />
        </Field>
        {/^https?:\/\//.test(url.trim()) && <>
          <Field label={t('extras.pose_as_app')} help={t('extras.pose_as_app_help')}>
            <PresetSelect value={who.userAgent} onChange={set('userAgent')} groups={uaPresets} empty={t('extras.by_default', { v: 'v2rayNG/1.10.0' })} placeholder="Happ/4.1.0" />
          </Field>
          <details className="form-section" open={!!(x?.hwid || x?.deviceOs || x?.osVersion || x?.deviceModel)}>
            <summary>{t('extras.device')}<span className="muted small">{t('extras.device_hint')}</span></summary>
            <div className="form-section-body">
              <Field label="HWID" help={t('extras.hwid_help')}>
                <input className="input mono" value={who.hwid} onChange={(e) => set('hwid')(e.target.value)} placeholder="a1b2c3d4e5f60718" />
              </Field>
              <div className="grid2">
                <Field label={t('extras.device_os')}>
                  <PresetSelect value={who.deviceOs} onChange={set('deviceOs')} groups={osPresets} empty={t('extras.by_default', { v: 'Linux' })} placeholder="Android" />
                </Field>
                <Field label={t('extras.os_version')}>
                  <PresetSelect value={who.osVersion} onChange={set('osVersion')} groups={osVersionPresets} empty={t('extras.not_sent')} placeholder="16" />
                </Field>
              </div>
              <Field label={t('extras.device_model')}>
                <PresetSelect value={who.deviceModel} onChange={set('deviceModel')} groups={modelPresets} empty={t('extras.by_default', { v: 'vynel' })} placeholder="Google Pixel 10" />
              </Field>
            </div>
          </details>
        </>}
        <Field label={t('common.name')} help={t('extras.empty_by_address_or_by')}><input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={t('extras.pete_s_subscription')} /></Field>
        {groupEditor.fields(saving)}
      </form>
    </Modal>
  )
}

// PresetSelect — значение из списка, своё или пустое (тогда панель шлёт своё по умолчанию).
function PresetSelect({ value, onChange, groups, empty, placeholder }: { value: string; onChange: (v: string) => void; groups: PresetGroup[]; empty: string; placeholder: string }) {
  const [own, setOwn] = useState(!!value && !groups.some((g) => g.items.includes(value)))
  return (
    <>
      <Select className="input" value={own ? 'own' : value} onChange={(e) => {
        const v = e.target.value
        setOwn(v === 'own')
        if (v !== 'own') onChange(v)
      }}>
        <option value="">{empty}</option>
        {groups.map((g) => <optgroup key={g.title} label={g.title}>{g.items.map((v) => <option key={v} value={v}>{v}</option>)}</optgroup>)}
        <option value="own">{t('extras.own_value')}</option>
      </Select>
      {own && <input className="input mono" style={{ marginTop: 8 }} value={value} onChange={(e) => onChange(e.target.value)} placeholder={placeholder} />}
    </>
  )
}

const sourceHelp = t('extras.a_subscription_link_https_the')
const sourcePlaceholder = t('extras.https_sub_example_com_s')

// PasteExternal — вставить чужую подписку или ссылки серверов прямо на месте: она создаётся
// в общем списке «Внешних» и сразу отдаётся тому, кто вызвал (группе, пользователю или шаблону).
export function PasteExternal({ withDate, onAdded }: { withDate?: boolean; onAdded: (id: number, until: number | null) => Promise<unknown> }) {
  const [url, setURL] = useState('')
  const [until, setUntil] = useState('')
  const [open, setOpen] = useState(false)
  const act = useAction()
  if (!open) return <button className="btn sm ghost" type="button" onClick={() => setOpen(true)}><Icon name="plus" />{' '}{t('extras.paste_a_subscription_or_links')}</button>
  const add = async () => {
    const x = await act(() => post<ExternalSub>('externals', { name: '', url, enabled: true }))
    if (!x) return
    await onAdded(x.id, fromDateInput(until))
    setURL(''); setUntil(''); setOpen(false)
  }
  return (
    <div className="paste-external">
      <textarea className="input mono" rows={3} autoFocus value={url} onChange={(e) => setURL(e.target.value)} placeholder={sourcePlaceholder} />
      <div className="help"><Trans k="extras.the_servers_go_into_the" v={{ sourceHelp: sourceHelp }} /></div>
      <div className="row" style={{ marginTop: 8 }}>
        {withDate && <DatePicker className="input sm" style={{ flex: 1, minWidth: 150 }} value={until} onChange={(e) => setUntil(e.target.value)} title={t('extras.until_empty_as_long_as')} />}
        <button className="btn sm ghost" type="button" onClick={() => setOpen(false)}>{t('common.cancel')}</button>
        <button className="btn sm primary" type="button" disabled={!url.trim()} onClick={add}>{t('common.add')}</button>
      </div>
    </div>
  )
}

// TemplateExtras — каскады и подписки, которые шаблон выдаёт каждому новому пользователю.
export function TemplateExtras({ value, onChange }: { value: TemplateGrant[]; onChange: (v: TemplateGrant[]) => void }) {
  const { name, options, reload } = useExtras()
  const has = (k: string, id: number) => value.some((g) => g.kind === k && g.refId === id)
  return (
    <div>
      <div className="row" style={{ gap: 6, flexWrap: 'wrap', marginBottom: value.length ? 8 : 0 }}>
        {value.map((g) => (
          <span key={g.kind + g.refId} className="chip">
            <span className="muted">{kindText[g.kind]}</span> {name(g.kind, g.refId)}
            <button type="button" title={t('common.remove')} onClick={() => onChange(value.filter((x) => !(x.kind === g.kind && x.refId === g.refId)))}>×</button>
          </span>
        ))}
      </div>
      {options.some((o) => !has(o.kind, o.refId)) && (
        <Select className="input" value="" onChange={(e) => {
          const o = options[Number(e.target.value)]
          if (o) onChange([...value, { kind: o.kind, refId: o.refId }])
        }}>
          <option value="">{t('extras.cascade_or_subscription')}</option>
          {options.map((o, i) => has(o.kind, o.refId) ? null : <option key={i} value={i}>{o.label}</option>)}
        </Select>
      )}
      <div style={{ marginTop: 8 }}>
        <PasteExternal onAdded={async (id) => { await reload(); onChange([...value, { kind: 'external', refId: id }]) }} />
      </div>
    </div>
  )
}

// ================================================================ кому выдано

export type ExtrasInfo = {
  cascades: Cascade[]
  balancers: Balancer[]
  externals: ExternalSub[]
  name: (kind: string, id: number) => string
  options: { kind: 'cascade' | 'balancer' | 'external'; refId: number; label: string }[]
  reload: () => Promise<void>
}

export function useExtras(): ExtrasInfo {
  const cascades = useLoad(() => get<Cascade[]>('cascades'), [], 0, { cacheKey: 'cascades', staleTimeMs: 30000 })
  const balancers = useLoad(() => get<Balancer[]>('balancers'), [], 0, { cacheKey: 'balancers', staleTimeMs: 30000 })
  const externals = useLoad(() => get<ExternalSub[]>('externals'), [], 0, { cacheKey: 'externals', staleTimeMs: 30000 })
  const name = (kind: string, id: number) =>
    kind === 'cascade'
      ? cascades.data?.find((c) => c.id === id)?.title || t('extras.cascade_2', { id })
      : kind === 'balancer'
        ? balancers.data?.find((b) => b.id === id)?.title || t('extras.balancer_id', { id })
        : externals.data?.find((x) => x.id === id)?.name || t('extras.subscription', { id })
  const options = [
    ...(cascades.data || []).map((c) => ({ kind: 'cascade' as const, refId: c.id, label: t('extras.cascade_3', { title: c.title }) })),
    ...(balancers.data || []).map((b) => ({ kind: 'balancer' as const, refId: b.id, label: t('extras.balancer_option', { title: b.title }) })),
    ...(externals.data || []).map((x) => ({ kind: 'external' as const, refId: x.id, label: t('extras.subscription_2', { name: x.name }) })),
  ]
  const reload = async () => { await Promise.all([cascades.reload(), balancers.reload(), externals.reload()]) }
  return { cascades: cascades.data || [], balancers: balancers.data || [], externals: externals.data || [], name, options, reload }
}

const kindText: Record<string, string> = {
  cascade: t('common.cascade'),
  balancer: t('extras.balancer_short'),
  external: t('extras.subscription_3'),
}

// GroupExtras — внешние подписки в карточке группы: все внешние подписки панели видны списком,
// тумблер в один клик выдаёт или забирает доступ для группы.
export function GroupExtras({
  group,
  grants,
  extras,
  hasEverything,
  onChanged,
}: {
  group: Group
  grants: GrantRow[]
  extras: ExtrasInfo
  hasEverything?: boolean
  onChanged: () => unknown
}) {
  const { externals, reload } = extras
  const act = useAction()
  const toast = useToast()
  const [busyId, setBusyId] = useState<number | null>(null)
  const externalGrants = grants.filter((g) => g.groupId === group.id && g.kind === 'external')
  return (
    <>
      <div className="row between" style={{ marginTop: 16, marginBottom: 8 }}>
        <div className="label" style={{ margin: 0 }}>{t('extras.external_subscriptions')}</div>
        {externals.length > 0 && (
          <span className="muted small" style={{ fontVariantNumeric: 'tabular-nums' }}>
            {hasEverything ? externals.length : externalGrants.length} / {externals.length}
          </span>
        )}
      </div>
      {hasEverything && (
        <div className="muted small" style={{ marginBottom: 8 }}>
          {t('extras.externals_included_via_everything')}
        </div>
      )}
      {externals.length > 0 && (
        <div className="group-ext-list">
          {externals.map((ext) => {
            const gr = externalGrants.find((g) => g.refId === ext.id)
            const active = !!hasEverything || !!gr
            return (
              <div key={ext.id} className={'group-ext-row' + (active ? ' on' : '')}>
                <div className="group-ext-main">
                  <Switch
                    checked={active}
                    disabled={!!hasEverything || busyId === ext.id}
                    onChange={async (on) => {
                      if (hasEverything) return
                      setBusyId(ext.id)
                      try {
                        if (on) {
                          const r = await act(() => post('grants', { groupId: group.id, kind: 'external', refId: ext.id }), t('groups.access_added'))
                          if (r !== undefined) await onChanged()
                        } else if (gr) {
                          const r = await act(() => del(`grants/${gr.id}`), t('groups.access_removed'))
                          if (r !== undefined) await onChanged()
                        }
                      } finally {
                        setBusyId(null)
                      }
                    }}
                  />
                  <span className={'group-ext-title' + (!ext.enabled ? ' muted' : '')} title={ext.name}>{ext.name}</span>
                </div>
                <div className="group-ext-meta">
                  {hasEverything && <Badge>{t('extras.via_everything_badge')}</Badge>}
                  {!ext.enabled && <Badge>{t('extras.off')}</Badge>}
                  <Badge color={ext.error ? 'pink' : active ? 'green' : undefined}>
                    <Trans k="extras.servers" v={{ length: ext.servers.length }} />
                  </Badge>
                </div>
              </div>
            )
          })}
        </div>
      )}
      <div style={{ marginTop: externals.length > 0 ? 8 : 0 }}>
        <PasteExternal
          onAdded={async (id) => {
            if (hasEverything) {
              toast(t('extras.subscription_added'))
            } else {
              await act(() => post('grants', { groupId: group.id, kind: 'external', refId: id }), t('extras.subscription_added'))
            }
            await reload()
            onChanged()
          }}
        />
      </div>
    </>
  )
}

// UserExtras — каскады, балансировщики и внешние подписки пользователя: свои (со своим сроком) и через группы.
export function UserExtras({ userId, grants, groups, onChanged }: { userId: number; grants: UserGrant[]; groups: Group[]; onChanged: () => void }) {
  const { name, options, reload } = useExtras()
  const [adding, setAdding] = useState<number | ''>('')
  const [until, setUntil] = useState('')
  const act = useAction()
  const extraGrants = grants.filter((g) => g.kind === 'cascade' || g.kind === 'balancer' || g.kind === 'external')
  const add = async () => {
    const o = options[Number(adding)]
    if (!o) return
    const r = await act(() => post('grants', { userId, kind: o.kind, refId: o.refId, expireAt: fromDateInput(until) }), t('extras.granted'))
    if (r !== undefined) { setAdding(''); setUntil(''); onChanged() }
  }
  return (
    <div className="card">
      <div className="card-head">
        <div><h3>{t('common.cascades_and_subscriptions')}</h3><div className="card-sub">{t('extras.own_ones_have_their_own')}</div></div>
      </div>
      <div className="card-pad">
        {extraGrants.length === 0 ? <div className="muted small">{t('extras.none')}</div> : extraGrants.map((g) => (
          <div key={g.kind + g.refId} className="row between" style={{ marginBottom: 8 }}>
            <div>
              <span className="muted small">{kindText[g.kind]}</span> {name(g.kind, g.refId)}{' '}
              {g.problem && <div className="pink-text small">⚠ {g.problem}</div>}
              {!g.active ? <Badge color="pink"><Trans k="extras.ended" v={{ v: date(g.expireAt) }} /></Badge> : g.expireAt ? <Badge><Trans k="extras.until" v={{ v: date(g.expireAt) }} /></Badge> : null}
              {g.groups.length > 0 && <span className="muted small">{' '}<Trans k="extras.via" v={{ join: g.groups.map((id) => groups.find((x) => x.id === id)?.name || id).join(', ') }} /></span>}
            </div>
            {g.grantId > 0 && (
              <button className="btn ghost icon sm" title={t('extras.take_back_their_own_grant')} onClick={() => act(() => del(`grants/${g.grantId}`), t('extras.removed')).then(onChanged)}><Icon name="trash" /></button>
            )}
          </div>
        ))}
        {options.length > 0 && (
          <div className="row" style={{ marginTop: 10 }}>
            <Select className="input" style={{ flex: 2, minWidth: 180 }} value={adding} onChange={(e) => setAdding(e.target.value === '' ? '' : Number(e.target.value))}>
              <option value="">{t('extras.grant_a_cascade_or_subscription')}</option>
              {options.map((o, i) => <option key={i} value={i}>{o.label}</option>)}
            </Select>
            <DatePicker className="input" style={{ flex: 1, minWidth: 150 }} value={until} onChange={(e) => setUntil(e.target.value)} title={t('extras.until_empty_as_long_as')} />
            <button className="btn sm primary" disabled={adding === ''} onClick={add}>{t('extras.grant')}</button>
          </div>
        )}
        <div style={{ marginTop: 10 }}>
          <PasteExternal withDate onAdded={async (id, until) => {
            const r = await act(() => post('grants', { userId, kind: 'external', refId: id, expireAt: until }), t('extras.subscription_added'))
            reload()
            if (r !== undefined) onChanged()
          }} />
        </div>
      </div>
    </div>
  )
}
