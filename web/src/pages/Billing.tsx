import { FormEvent, ReactNode, useRef, useState } from 'react'
import { Billing as BillingT, BillingExpense, BillingNode, CostPeriod, del, get, patch, post, Provider, put } from '../api'
import { addMonths, bytes, date, fromDateInput, GiB, toDateInput, toGiBInput } from '../format'
import { scrubDemoText, useDemo } from '../mode'
import { Bar, DatePicker, Empty, Field, Icon, Info, Loading, Menu, Modal, Select, TrafficLimitInput, useAction, useConfirm, useLoad } from '../ui'
import { t, Trans } from '../i18n'

// Биллинг — где арендованы серверы и сопутствующая инфраструктура, сколько стоят, до когда оплачены
// и сколько трафика можно нодам. За 5 дней до оплаты бот присылает напоминание; ноду, которая
// вот-вот выйдет за лимит трафика провайдера, панель выключает до нового периода.

const PRESET_CURRENCIES = ['₽', '€', '$'] as const

const PERIOD_PRESETS: { key: string; every: number; period: CostPeriod; label: () => string }[] = [
  { key: '1:day', every: 1, period: 'day', label: () => t('billing.day') },
  { key: '1:week', every: 1, period: 'week', label: () => t('billing.week') },
  { key: '1:month', every: 1, period: 'month', label: () => t('billing.month') },
  { key: '3:month', every: 3, period: 'month', label: () => t('billing.quarter') },
  { key: '6:month', every: 6, period: 'month', label: () => t('billing.half_year') },
  { key: '1:year', every: 1, period: 'year', label: () => t('billing.year') },
]

function presetKeyOf(every: number, period: CostPeriod): string | null {
  const k = `${Math.max(1, every || 1)}:${period || 'month'}`
  return PERIOD_PRESETS.some((p) => p.key === k) ? k : null
}

export function fmtPeriodShort(every: number, period: CostPeriod): string {
  const n = Math.max(1, every || 1)
  if (n === 1) {
    if (period === 'day') return t('billing.d_short')
    if (period === 'week') return t('billing.wk')
    if (period === 'year') return t('billing.year')
    return t('billing.mo')
  }
  if (period === 'day') return t('billing.every_n_days', { n })
  if (period === 'week') return t('billing.every_n_weeks', { n })
  if (period === 'year') return t('billing.every_n_years', { n })
  return t('billing.every_n_months', { n })
}

function extendBtnLabel(every: number, period: CostPeriod): string {
  const n = Math.max(1, every || 1)
  return n === 1 ? `+1 ${fmtPeriodShort(1, period)}` : `+${fmtPeriodShort(n, period)}`
}

function extendPaidDate(paid: string, every: number, period: CostPeriod): string {
  const n = Math.max(1, every || 1)
  const base = paid ? new Date(paid + 'T12:00:00') : new Date()
  let next: Date
  if (period === 'year') next = addMonths(base, n * 12)
  else if (period === 'month') next = addMonths(base, n)
  else {
    next = new Date(base)
    next.setDate(next.getDate() + (period === 'week' ? n * 7 : n))
  }
  return toDateInput(Math.floor(next.getTime() / 1000))
}

export const money = (v: number) => (Number.isInteger(v) ? String(v) : v.toFixed(2)).replace(/\B(?=(\d{3})+(?!\d))/g, ' ')

// Сколько дней до даты (отрицательное — уже прошла).
const daysTo = (ts: number) => Math.ceil((ts * 1000 - Date.now()) / 86400000)

function safeHttpUrl(raw?: string | null): URL | null {
  if (!raw) return null
  try {
    const u = new URL(raw)
    return u.protocol === 'http:' || u.protocol === 'https:' ? u : null
  } catch {
    return null
  }
}

export function ProviderIcon({ p, size = 18 }: { p: Provider | null | undefined; size?: number }) {
  if (!p) return null
  return p.icon
    ? <img className="provider-icon" src={p.icon} width={size} height={size} alt="" />
    : <span className="provider-icon letter" style={{ width: size, height: size, fontSize: size * 0.6 }}>{(p.name || '?').slice(0, 1).toUpperCase()}</span>
}

export function Billing() {
  const { demo } = useDemo()
  const { data, error, reload } = useLoad(() => get<BillingT>('billing'), [], 60000, { cacheKey: 'billing', staleTimeMs: 20000 })
  const [editProvider, setEditProvider] = useState<Provider | 'new' | null>(null)
  const [editNode, setEditNode] = useState<BillingNode | null>(null)
  const [editExpense, setEditExpense] = useState<BillingExpense | 'new' | null>(null)
  const act = useAction()
  const confirm = useConfirm()
  if (!data) return <Loading error={error} onRetry={reload} />
  const providers = Array.isArray(data.providers) ? data.providers : []
  const nodes = Array.isArray(data.nodes) ? data.nodes : []
  const expenses = Array.isArray(data.expenses) ? data.expenses : []
  const byId = new Map(providers.map((p) => [p.id, p]))

  // Итоги: в месяц по валютам (ноды + свои расходы), ближайшая оплата.
  const monthly = new Map<string, number>()
  for (const n of nodes) {
    if (n.monthlyCost > 0) monthly.set(n.currency, (monthly.get(n.currency) || 0) + n.monthlyCost)
  }
  for (const e of expenses) {
    if (e.monthlyCost > 0) monthly.set(e.currency, (monthly.get(e.currency) || 0) + e.monthlyCost)
  }

  const dueItems: { paidUntil: number; label: ReactNode }[] = []
  for (const n of nodes) {
    if (n.paidUntil) dueItems.push({ paidUntil: n.paidUntil, label: <>{n.flag} {n.name}</> })
  }
  for (const e of expenses) {
    if (e.paidUntil) dueItems.push({ paidUntil: e.paidUntil, label: <>{demo ? scrubDemoText(e.name) : e.name}</> })
  }
  dueItems.sort((a, b) => a.paidUntil - b.paidUntil)
  const due = dueItems[0]

  const limited = nodes.filter((n) => n.trafficLimit > 0)
  const fullest = [...limited].sort((a, b) => b.used / b.trafficLimit - a.used / a.trafficLimit)[0]
  const pricedNodes = nodes.filter((n) => n.cost > 0).length

  const removeExpense = async (e: BillingExpense) => {
    const title = demo ? scrubDemoText(e.name) : e.name
    if (await confirm(<><Trans k="billing.delete_expense_confirm" v={{ name: title }} /></>, t('common.delete'))) {
      const r = await act(() => del(`billing/expenses/${e.id}`), t('billing.expense_deleted'))
      if (r !== undefined) {
        if (editExpense && editExpense !== 'new' && editExpense.id === e.id) setEditExpense(null)
        reload()
      }
    }
  }

  return (
    <>
      <div className="toolbar">
        {!demo ? (
          <div className="grow muted small" style={{ alignSelf: 'center' }}>{t('billing.providers_are_where_the_servers')}</div>
        ) : (
          <div className="grow" />
        )}
        <button className={demo ? 'btn primary' : 'btn'} onClick={() => setEditExpense('new')}>
          <Icon name="plus" />{' '}{t('billing.add_expense')}
        </button>
        {!demo && (
          <button className="btn primary" onClick={() => setEditProvider('new')}>
            <Icon name="plus" />{' '}{t('common.provider')}
          </button>
        )}
      </div>

      <div className="stats">
        <div className="card stat kpi">
          <div className="k">{t('billing.per_month')}</div>
          <div className="v num">{monthly.size === 0 ? '—' : [...monthly].map(([c, v]) => `${money(Math.round(v * 100) / 100)} ${c}`).join(' + ')}</div>
          <div className="s">
            {expenses.length > 0 ? (
              <Trans k="billing.of_nodes_and_expenses" v={{ length: pricedNodes, length2: nodes.length, expenses: expenses.length }} />
            ) : (
              <Trans k="billing.of_nodes_have_a_price" v={{ length: pricedNodes, length2: nodes.length }} />
            )}
          </div>
        </div>
        <div className="card stat kpi pink">
          <div className="k">{t('billing.next_payment')}</div>
          <div className="v num">{due ? date(due.paidUntil) : '—'}</div>
          <div className="s">{due ? <>{due.label} · <PaidLeft ts={due.paidUntil} /></> : t('billing.no_payment_dates_set')}</div>
        </div>
        <div className="card stat kpi">
          <div className="k">{t('billing.provider_traffic')}</div>
          <div className="v num">{fullest ? `${Math.min(100, Math.round((100 * fullest.used) / fullest.trafficLimit))}%` : '—'}</div>
          <div className="s">{fullest ? t('billing.most', { flag: fullest.flag, name: fullest.name }) : t('billing.no_limits_set')}</div>
        </div>
      </div>

      {!demo && (
        <div className="card section-gap">
          <div className="card-head"><div><h3>{t('billing.providers')}</h3><div className="card-sub">{t('billing.icon_and_name_come_from')}</div></div></div>
          {providers.length === 0 ? (
            <Empty icon="wallet">{t('billing.no_providers_yet_press_provider')}</Empty>
          ) : (
            <div className="provider-grid card-pad">
              {providers.map((p) => {
                const provNodes = nodes.filter((n) => n.providerId === p.id)
                const siteUrl = safeHttpUrl(p.url)
                const loginUrl = safeHttpUrl(p.loginUrl)
                return (
                  <div key={p.id} className="provider-tile">
                    <div className="row" style={{ gap: 10, flexWrap: 'nowrap' }}>
                      <ProviderIcon p={p} size={28} />
                      <div className="grow" style={{ minWidth: 0 }}>
                        <div className="ellipsis"><b>{p.name}</b></div>
                        <div className="muted small ellipsis">{siteUrl ? siteUrl.hostname.replace(/^www\./, '') : t('billing.no_site')} · {t('common.nodes_count', { n: provNodes.length })}</div>
                      </div>
                      <Menu title={t('common.actions')} items={[
                        { label: t('common.edit'), icon: 'edit', onClick: () => setEditProvider(p) },
                        { label: t('billing.refresh_the_icon_and_name'), icon: 'refresh', disabled: !p.url && !p.loginUrl,
                          onClick: () => act(() => put(`providers/${p.id}`, { name: '', url: p.url, loginUrl: p.loginUrl, refresh: true }), t('common.updated')).then(reload) },
                        'divider',
                        { label: t('common.delete'), icon: 'trash', danger: true, onClick: async () => {
                          if (await confirm(<><Trans k="billing.delete_the_provider_nodes_keep" v={{ name: p.name }} /></>, t('common.delete')))
                            act(() => del(`providers/${p.id}`), t('billing.provider_deleted')).then(reload)
                        } },
                      ]} />
                    </div>
                    <div className="row" style={{ gap: 6, marginTop: 10 }}>
                      {siteUrl && <a className="btn sm" href={siteUrl.href} target="_blank" rel="noreferrer"><Icon name="external" size={16} />{' '}{t('billing.site')}</a>}
                      {loginUrl && <a className="btn sm primary" href={loginUrl.href} target="_blank" rel="noreferrer"><Icon name="key" size={16} />{' '}{t('common.sign_in')}</a>}
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}

      <div className="card section-gap">
        <div className="card-head"><div><h3>{t('common.nodes')}</h3><div className="card-sub">{t('billing.click_a_row_to_set')}</div></div></div>
        {nodes.length === 0 ? <Empty>{t('common.no_nodes_yet')}</Empty> : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t('common.node')}</th>
                  {!demo && <th className="hide-sm">{t('common.provider')}</th>}
                  <th>{t('billing.price')}</th>
                  <th>{t('billing.paid_until')}</th>
                  <th className="hide-sm">{t('billing.provider_traffic')}</th>
                </tr>
              </thead>
              <tbody>
                {nodes.map((n) => {
                  const p = n.providerId ? byId.get(n.providerId) : null
                  const every = n.costEvery || 1
                  const showMonthly = n.cost > 0 && (n.costPeriod !== 'month' || every !== 1)
                  return (
                    <tr key={n.id} className="click" onClick={() => setEditNode(n)}>
                      <td className="nowrap"><span style={{ fontSize: 16 }}>{n.flag}</span> <b>{n.name}</b> <span className="muted small">{n.code}</span>
                        {n.offByLimit && <div className="small pink-text">{t('billing.switched_off_by_the_limit')}</div>}</td>
                      {!demo && (
                        <td className="nowrap hide-sm">{p ? <span className="row" style={{ gap: 6, flexWrap: 'nowrap' }}><ProviderIcon p={p} />{p.name}</span> : <span className="muted">—</span>}</td>
                      )}
                      <td className="nowrap num">
                        {n.cost > 0 ? (
                          <>
                            <div>{money(n.cost)} {n.currency}<span className="muted small"> / {fmtPeriodShort(every, n.costPeriod)}</span></div>
                            {showMonthly && <div className="muted small">≈ {money(n.monthlyCost)} {n.currency} / {t('billing.mo')}</div>}
                          </>
                        ) : <span className="muted">—</span>}
                      </td>
                      <td className="nowrap num">{n.paidUntil ? <><div>{date(n.paidUntil)}</div><div className="small"><PaidLeft ts={n.paidUntil} /></div></> : <span className="muted">—</span>}</td>
                      <td className="hide-sm" style={{ minWidth: 190 }}>
                        {n.trafficLimit > 0 ? <>
                          <div className="small text-2 num"><Trans k="billing.of" v={{ v: bytes(n.used), v2: bytes(n.trafficLimit) }} /></div>
                          <Bar value={n.used} max={n.trafficLimit} />
                          <div className="muted small"><Trans k="billing.reset" v={{ v: date(n.periodTo) }} /></div>
                        </> : <span className="muted small"><Trans k="billing.since_no_limit" v={{ v: bytes(n.used), v2: date(n.periodFrom) }} /></span>}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card section-gap">
        <div className="card-head">
          <div>
            <h3>{t('billing.custom_expenses')}</h3>
            <div className="card-sub">{t('billing.custom_expenses_sub')}</div>
          </div>
          <button type="button" className="btn sm" onClick={() => setEditExpense('new')}>
            <Icon name="plus" />{' '}{t('billing.add_expense')}
          </button>
        </div>
        {expenses.length === 0 ? (
          <Empty
            icon="wallet"
            action={
              <button type="button" className="btn sm" onClick={() => setEditExpense('new')}>
                <Icon name="plus" />{' '}{t('billing.add_expense')}
              </button>
            }
          >
            {t('billing.no_expenses_yet')}
          </Empty>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t('billing.expense')}</th>
                  {!demo && <th className="hide-sm">{t('common.provider')}</th>}
                  <th>{t('billing.price')}</th>
                  <th>{t('billing.paid_until')}</th>
                  <th style={{ width: 44 }} />
                </tr>
              </thead>
              <tbody>
                {expenses.map((e) => {
                  const p = e.providerId ? byId.get(e.providerId) : null
                  const every = e.costEvery || 1
                  const showMonthly = e.cost > 0 && (e.costPeriod !== 'month' || every !== 1)
                  const dispName = demo ? scrubDemoText(e.name) : e.name
                  const dispNote = demo ? scrubDemoText(e.note) : e.note
                  return (
                    <tr key={e.id} className="click" onClick={() => setEditExpense(e)}>
                      <td>
                        <div><b>{dispName}</b></div>
                        {dispNote && <div className="muted small">{dispNote}</div>}
                      </td>
                      {!demo && (
                        <td className="nowrap hide-sm">
                          {p ? <span className="row" style={{ gap: 6, flexWrap: 'nowrap' }}><ProviderIcon p={p} />{p.name}</span> : <span className="muted">—</span>}
                        </td>
                      )}
                      <td className="nowrap num">
                        {e.cost > 0 ? (
                          <>
                            <div>{money(e.cost)} {e.currency}<span className="muted small"> / {fmtPeriodShort(every, e.costPeriod)}</span></div>
                            {showMonthly && <div className="muted small">≈ {money(e.monthlyCost)} {e.currency} / {t('billing.mo')}</div>}
                          </>
                        ) : <span className="muted">—</span>}
                      </td>
                      <td className="nowrap num">
                        {e.paidUntil ? <><div>{date(e.paidUntil)}</div><div className="small"><PaidLeft ts={e.paidUntil} /></div></> : <span className="muted">—</span>}
                      </td>
                      <td onClick={(ev) => ev.stopPropagation()}>
                        <Menu
                          title={t('common.actions')}
                          items={[
                            { label: t('common.edit'), icon: 'edit', onClick: () => setEditExpense(e) },
                            'divider',
                            { label: t('common.delete'), icon: 'trash', danger: true, onClick: () => removeExpense(e) },
                          ]}
                        />
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {editProvider && <ProviderForm p={editProvider === 'new' ? null : editProvider} onClose={() => setEditProvider(null)} onSaved={() => { setEditProvider(null); reload() }} />}
      {editNode && (
        <NodeBillingForm
          n={editNode}
          providers={providers}
          margin={data.margin}
          remindDays={data.remindDays}
          onClose={() => setEditNode(null)}
          onSaved={() => { setEditNode(null); reload() }}
          onNewProvider={() => { setEditNode(null); setEditProvider('new') }}
        />
      )}
      {editExpense && (
        <ExpenseForm
          item={editExpense === 'new' ? null : editExpense}
          providers={providers}
          remindDays={data.remindDays}
          onClose={() => setEditExpense(null)}
          onSaved={() => { setEditExpense(null); reload() }}
          onDelete={editExpense === 'new' ? undefined : () => removeExpense(editExpense)}
          onNewProvider={() => { setEditExpense(null); setEditProvider('new') }}
        />
      )}
    </>
  )
}

export function PaidLeft({ ts }: { ts: number }) {
  const d = daysTo(ts)
  if (d < 0) return <span className="pink-text"><Trans k="billing.overdue_by_d" v={{ v: -d }} /></span>
  if (d === 0) return <span className="pink-text">{t('billing.today')}</span>
  return <span className={d <= 5 ? 'pink-text' : 'muted'}><Trans k="billing.d_left" v={{ d: d }} /></span>
}

export function PriceCurrencyPeriodFields({
  cost,
  setCost,
  currency,
  setCurrency,
  customCurrency,
  setCustomCurrency,
  period,
  setPeriod,
  every,
  setEvery,
  customPeriod,
  setCustomPeriod,
}: {
  cost: string
  setCost: (v: string) => void
  currency: string
  setCurrency: (v: string) => void
  customCurrency: boolean
  setCustomCurrency: (v: boolean) => void
  period: CostPeriod
  setPeriod: (v: CostPeriod) => void
  every: string
  setEvery: (v: string) => void
  customPeriod: boolean
  setCustomPeriod: (v: boolean) => void
}) {
  const currentPreset = customPeriod ? '__custom' : (presetKeyOf(Number(every) || 1, period) ?? '__custom')

  return (
    <div className="grid3">
      <Field label={t('billing.price')}>
        <input className="input num" inputMode="decimal" value={cost} onChange={(e) => setCost(e.target.value)} placeholder="0" />
      </Field>
      <Field label={t('billing.currency')}>
        <Select
          className="input"
          value={customCurrency ? '__custom' : currency}
          onChange={(e) => {
            const v = e.target.value
            if (v === '__custom') {
              setCustomCurrency(true)
              if (PRESET_CURRENCIES.includes(currency as (typeof PRESET_CURRENCIES)[number])) setCurrency('')
            } else {
              setCustomCurrency(false)
              setCurrency(v)
            }
          }}
        >
          <option value="₽">₽ · {t('billing.currency_rub')}</option>
          <option value="€">€ · {t('billing.currency_eur')}</option>
          <option value="$">$ · {t('billing.currency_usd')}</option>
          <option value="__custom">{t('billing.currency_custom')}</option>
        </Select>
        {customCurrency && (
          <input
            className="input"
            style={{ marginTop: 6 }}
            value={currency}
            maxLength={8}
            autoFocus
            placeholder="USDT"
            onChange={(e) => setCurrency(e.target.value)}
          />
        )}
      </Field>
      <Field label={t('billing.per')}>
        <Select
          className="input"
          value={currentPreset}
          onChange={(e) => {
            const v = e.target.value
            if (v === '__custom') {
              setCustomPeriod(true)
            } else {
              const found = PERIOD_PRESETS.find((p) => p.key === v)
              if (found) {
                setCustomPeriod(false)
                setEvery(String(found.every))
                setPeriod(found.period)
              }
            }
          }}
        >
          {PERIOD_PRESETS.map((p) => (
            <option key={p.key} value={p.key}>{p.label()}</option>
          ))}
          <option value="__custom">{t('billing.period_custom')}</option>
        </Select>
        {currentPreset === '__custom' && (
          <div className="input-row" style={{ marginTop: 6 }}>
            <input
              className="input num"
              inputMode="numeric"
              style={{ width: 72, flex: 'none' }}
              value={every}
              placeholder="1"
              onChange={(e) => setEvery(e.target.value.replace(/\D/g, ''))}
            />
            <Select className="input" value={period} onChange={(e) => setPeriod(e.target.value as CostPeriod)}>
              <option value="day">{t('billing.unit_days')}</option>
              <option value="week">{t('billing.unit_weeks')}</option>
              <option value="month">{t('billing.unit_months')}</option>
              <option value="year">{t('billing.unit_years')}</option>
            </Select>
          </div>
        )}
      </Field>
    </div>
  )
}

export function ProviderForm({ p, onClose, onSaved }: { p: Provider | null; onClose: () => void; onSaved: (created?: Provider) => void }) {
  const [url, setUrl] = useState(p?.url || '')
  const [loginUrl, setLoginUrl] = useState(p?.loginUrl || '')
  const [name, setName] = useState(p?.name || '')
  const [busy, setBusy] = useState(false)
  const act = useAction()
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    const body = { name, url, loginUrl }
    const r = await act(() => (p ? put<Provider>(`providers/${p.id}`, body) : post<Provider>('providers', body)), p ? t('common.saved') : t('billing.provider_added'))
    setBusy(false)
    if (r !== undefined) onSaved(r)
  }
  return (
    <Modal title={p ? p.name : t('billing.new_provider')} onClose={onClose}
      footer={<><button className="btn ghost" onClick={onClose}>{t('common.cancel')}</button>
        <button className="btn primary" form="provider-form" disabled={busy || (!url.trim() && !loginUrl.trim() && !name.trim())}>{busy ? t('billing.loading_the_site') : t('common.save')}</button></>}>
      <form id="provider-form" onSubmit={submit}>
        <Field label={t('billing.site')} info={t('billing.a_link_to_the_provider')}>
          <input className="input" autoFocus value={url} onChange={(e) => setUrl(e.target.value)} inputMode="url" />
        </Field>
        <Field label={t('billing.account_login')} help={t('common.optional')}>
          <input className="input" value={loginUrl} onChange={(e) => setLoginUrl(e.target.value)} inputMode="url" />
        </Field>
        <Field label={t('common.name')} help={t('billing.empty_taken_from_the_site')}>
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
      </form>
    </Modal>
  )
}

export function NodeBillingEditor({
  n,
  providers,
  margin,
  remindDays,
  formId = 'node-billing',
  inlineSubmit = false,
  onSaved,
  onNewProvider,
  onProviderCreated,
}: {
  n: BillingNode
  providers: Provider[]
  margin: number
  remindDays: number
  formId?: string
  inlineSubmit?: boolean
  onSaved: () => void
  onNewProvider?: () => void
  onProviderCreated?: (provider: Provider) => void
}) {
  const { demo } = useDemo()
  const initialCurrency = n.currency || '₽'
  const initEvery = Math.max(1, n.costEvery || 1)
  const initPeriod: CostPeriod = n.costPeriod || 'month'
  const [providerId, setProviderId] = useState(n.providerId || 0)
  const [providerOpen, setProviderOpen] = useState(false)
  const addProviderButton = useRef<HTMLButtonElement>(null)
  const [cost, setCost] = useState(n.cost ? String(n.cost) : '')
  const [currency, setCurrency] = useState(initialCurrency)
  const [customCurrency, setCustomCurrency] = useState(() => !PRESET_CURRENCIES.includes(initialCurrency as (typeof PRESET_CURRENCIES)[number]))
  const [period, setPeriod] = useState<CostPeriod>(initPeriod)
  const [every, setEvery] = useState(String(initEvery))
  const [customPeriod, setCustomPeriod] = useState(() => presetKeyOf(initEvery, initPeriod) === null)
  const [paid, setPaid] = useState(toDateInput(n.paidUntil))
  const [limit, setLimit] = useState(toGiBInput(n.trafficLimit))
  const [resetDay, setResetDay] = useState(String(n.resetDay || 1))
  const [count, setCount] = useState<BillingNode['trafficCount']>(n.trafficCount || 'both')
  const [saving, setSaving] = useState(false)
  const act = useAction()
  const countLabels: Record<BillingNode['trafficCount'], string> = {
    both: t('billing.incoming_outgoing'),
    out: t('billing.outgoing_only'),
    in: t('billing.incoming_only'),
  }
  const everyNum = Math.min(3650, Math.max(1, Number(every) || 1))
  const closeProvider = () => {
    setProviderOpen(false)
    requestAnimationFrame(() => addProviderButton.current?.focus())
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setSaving(true)
    const body = {
      providerId,
      cost: Number(cost.replace(',', '.')) || 0,
      currency: currency.trim() || '₽',
      costPeriod: period,
      costEvery: everyNum,
      paidUntil: fromDateInput(paid, n.paidUntil) || 0,
      trafficLimit: Math.round(Number(limit) * GiB),
      resetDay: Math.min(31, Math.max(1, Number(resetDay) || 1)),
      trafficCount: count,
    }
    const r = await act(() => patch(`nodes/${n.id}/billing`, body), t('common.saved'))
    setSaving(false)
    if (r !== undefined) onSaved()
  }

  const editor = (
    <form id={formId} onSubmit={submit} inert={providerOpen}>
      {!demo && (
        <Field label={t('common.provider')}>
          <div className="input-row">
            <Select className="input" value={providerId} onChange={(e) => setProviderId(Number(e.target.value))}>
              <option value={0}>{t('common.not_set')}</option>
              {providers.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
            </Select>
            <button type="button" ref={addProviderButton} className="btn ghost nowrap" onClick={onNewProvider ?? (() => setProviderOpen(true))}><Icon name="plus" /> {t('billing.new')}</button>
          </div>
        </Field>
      )}
      <PriceCurrencyPeriodFields
        cost={cost}
        setCost={setCost}
        currency={currency}
        setCurrency={setCurrency}
        customCurrency={customCurrency}
        setCustomCurrency={setCustomCurrency}
        period={period}
        setPeriod={setPeriod}
        every={every}
        setEvery={setEvery}
        customPeriod={customPeriod}
        setCustomPeriod={setCustomPeriod}
      />
      <Field label={t('billing.paid_until')} help={t('billing.the_bot_reminds_you_days', { remindDays })}>
        <div className="input-row">
          <DatePicker className="input" value={paid} onChange={(e) => setPaid(e.target.value)} />
          <button type="button" className="btn ghost nowrap" onClick={() => setPaid(extendPaidDate(paid, everyNum, period))}>
            {extendBtnLabel(everyNum, period)}
          </button>
        </div>
      </Field>
      <div className="label" style={{ margin: '6px 0 8px' }}>
        {t('billing.provider_traffic')}
        <Info><Trans k="billing.counted_on_the_server_s" v={{ v: bytes(margin) }} /></Info>
      </div>
      <div className="billing-traffic-grid">
        <Field label={t('billing.limit_gb')} help={t('common.empty_no_limit')}>
          <TrafficLimitInput className="input num" value={limit} onChange={setLimit} />
        </Field>
        <Field label={t('billing.reset_day')} help={t('billing.every_month')}>
          <input className="input num" inputMode="numeric" value={resetDay} onChange={(e) => setResetDay(e.target.value.replace(/\D/g, ''))} />
        </Field>
        <Field label={t('billing.count')}>
          <Select className="input" value={count} onChange={(e) => setCount(e.target.value as BillingNode['trafficCount'])}>
            {Object.entries(countLabels).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
          </Select>
        </Field>
      </div>
      {n.trafficLimit > 0 && (
        <div style={{ marginBottom: 8 }}>
          <Bar value={n.used} max={n.trafficLimit} />
        </div>
      )}
      <div className="small text-2">
        <Trans k="billing.now_since" v={{ v: bytes(n.used), v2: date(n.periodFrom) }} />
        {n.trafficLimit > 0 && <>{' '}<Trans k="billing.of_2" v={{ v: bytes(n.trafficLimit) }} /></>}
        {n.offByLimit && <span className="pink-text">{' '}{t('billing.switched_off_by_the_limit_2')}</span>}
        {n.overridden && <span>{' '}{t('billing.switched_on_manually_until')}</span>}
      </div>
      {inlineSubmit && (
        <div className="row" style={{ justifyContent: 'flex-end', paddingTop: 14 }}>
          <button type="submit" className="btn primary" disabled={saving}>
            <Icon name="check" /> {t('common.save')}
          </button>
        </div>
      )}
    </form>
  )

  return (
    <>
      {editor}
      {providerOpen && (
        <ProviderForm p={null} onClose={closeProvider} onSaved={(created) => {
          if (created) {
            onProviderCreated?.(created)
            setProviderId(created.id)
          }
          closeProvider()
        }} />
      )}
    </>
  )
}

function NodeBillingForm({ n, providers, margin, remindDays, onClose, onSaved, onNewProvider }: {
  n: BillingNode; providers: Provider[]; margin: number; remindDays: number; onClose: () => void; onSaved: () => void; onNewProvider: () => void
}) {
  return (
    <Modal
      title={<>{n.flag} {n.name} <span className="muted small">{n.code}</span></>}
      onClose={onClose}
      footer={<><button className="btn ghost" onClick={onClose}>{t('common.cancel')}</button><button className="btn primary" form="node-billing">{t('common.save')}</button></>}
    >
      <NodeBillingEditor
        n={n}
        providers={providers}
        margin={margin}
        remindDays={remindDays}
        formId="node-billing"
        onSaved={onSaved}
        onNewProvider={onNewProvider}
      />
    </Modal>
  )
}

function ExpenseForm({
  item,
  providers,
  remindDays,
  onClose,
  onSaved,
  onDelete,
  onNewProvider,
}: {
  item: BillingExpense | null
  providers: Provider[]
  remindDays: number
  onClose: () => void
  onSaved: () => void
  onDelete?: () => void
  onNewProvider: () => void
}) {
  const { demo } = useDemo()
  const initialCurrency = item?.currency || '₽'
  const initEvery = Math.max(1, item?.costEvery || 1)
  const initPeriod: CostPeriod = item?.costPeriod || 'month'
  const [name, setName] = useState(item?.name || '')
  const [providerId, setProviderId] = useState(item?.providerId || 0)
  const [cost, setCost] = useState(item?.cost ? String(item.cost) : '')
  const [currency, setCurrency] = useState(initialCurrency)
  const [customCurrency, setCustomCurrency] = useState(() => !PRESET_CURRENCIES.includes(initialCurrency as (typeof PRESET_CURRENCIES)[number]))
  const [period, setPeriod] = useState<CostPeriod>(initPeriod)
  const [every, setEvery] = useState(String(initEvery))
  const [customPeriod, setCustomPeriod] = useState(() => presetKeyOf(initEvery, initPeriod) === null)
  const [paid, setPaid] = useState(toDateInput(item?.paidUntil ?? null))
  const [note, setNote] = useState(item?.note || '')
  const [busy, setBusy] = useState(false)
  const act = useAction()
  const everyNum = Math.min(3650, Math.max(1, Number(every) || 1))

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!name.trim()) return
    setBusy(true)
    const body = {
      name: name.trim(),
      providerId,
      cost: Number(cost.replace(',', '.')) || 0,
      currency: currency.trim() || '₽',
      costPeriod: period,
      costEvery: everyNum,
      paidUntil: fromDateInput(paid, item?.paidUntil) || 0,
      note: note.trim(),
    }
    const r = await act(
      () => (item ? put(`billing/expenses/${item.id}`, body) : post('billing/expenses', body)),
      item ? t('common.saved') : t('billing.expense_added'),
    )
    setBusy(false)
    if (r !== undefined) onSaved()
  }

  const title = item ? (demo ? scrubDemoText(item.name) : item.name) : t('billing.new_expense')

  return (
    <Modal
      title={title}
      onClose={onClose}
      footer={
        <>
          {onDelete && (
            <button type="button" className="btn danger" onClick={onDelete}>
              <Icon name="trash" /> {t('common.delete')}
            </button>
          )}
          {onDelete && <div className="grow" />}
          <button type="button" className="btn ghost" onClick={onClose}>{t('common.cancel')}</button>
          <button type="submit" className="btn primary" form="expense-form" disabled={busy || !name.trim()}>
            {t('common.save')}
          </button>
        </>
      }
    >
      <form id="expense-form" onSubmit={submit}>
        <Field label={t('common.name')}>
          <input
            className="input"
            autoFocus={!item}
            value={name}
            maxLength={120}
            placeholder={t('billing.expense_name_placeholder')}
            onChange={(e) => setName(e.target.value)}
          />
        </Field>
        {!demo && (
          <Field label={t('common.provider')} help={t('common.optional')}>
            <div className="input-row">
              <Select className="input" value={providerId} onChange={(e) => setProviderId(Number(e.target.value))}>
                <option value={0}>{t('common.not_set')}</option>
                {providers.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
              </Select>
              <button type="button" className="btn ghost" onClick={onNewProvider}><Icon name="plus" /> {t('billing.new')}</button>
            </div>
          </Field>
        )}
        <PriceCurrencyPeriodFields
          cost={cost}
          setCost={setCost}
          currency={currency}
          setCurrency={setCurrency}
          customCurrency={customCurrency}
          setCustomCurrency={setCustomCurrency}
          period={period}
          setPeriod={setPeriod}
          every={every}
          setEvery={setEvery}
          customPeriod={customPeriod}
          setCustomPeriod={setCustomPeriod}
        />
        <Field label={t('billing.paid_until')} help={t('billing.the_bot_reminds_you_days', { remindDays })}>
          <div className="input-row">
            <DatePicker className="input" value={paid} onChange={(e) => setPaid(e.target.value)} />
            <button type="button" className="btn ghost nowrap" onClick={() => setPaid(extendPaidDate(paid, everyNum, period))}>
              {extendBtnLabel(everyNum, period)}
            </button>
          </div>
        </Field>
        <Field label={t('billing.note')} help={t('common.optional')}>
          <input className="input" value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} />
        </Field>
      </form>
    </Modal>
  )
}
