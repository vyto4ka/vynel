import { fmtDate, t } from './i18n'

export function bytes(b: number | null | undefined): string {
  if (b == null) return '∞'
  const u = [t('format.b'), t('format.kb'), t('format.mb'), t('format.gb'), t('format.tb')]
  let i = 0
  let v = b
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024
    i++
  }
  return (i === 0 ? v.toFixed(0) : v.toFixed(v >= 100 ? 0 : v >= 10 ? 1 : 2)) + ' ' + u[i]
}

// Компактная подпись делений оси Y: без лишнего ".0" для целых значений (30 ГБ вместо 30.0 ГБ).
export function fmtAxisBytes(b: number): string {
  if (b <= 0) return '0'
  const u = [t('format.b'), t('format.kb'), t('format.mb'), t('format.gb'), t('format.tb')]
  let i = 0
  let v = b
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024
    i++
  }
  const num = i === 0 ? v.toFixed(0) : v >= 100 ? v.toFixed(0) : Number(v.toFixed(v >= 10 ? 1 : 2)).toString()
  return `${num} ${u[i]}`
}

// Нормализация версии сборки: не дублирует префикс "v" (v0.3.1 → v0.3.1, 0.3.1 → v0.3.1, dev → dev).
export function fmtVersion(v?: string | null): string {
  if (!v) return '—'
  return v === 'dev' || v.startsWith('v') ? v : 'v' + v
}

export function bps(b: number): string {
  return bytes(b) + t('format.per_second')
}

export const GiB = 1024 ** 3

// Ten decimal places distinguish individual bytes even for sub-MiB limits.
const inputGiB = new Intl.NumberFormat('en-US', { useGrouping: false, maximumFractionDigits: 10 })
export function toGiBInput(limit?: number | null): string {
  return limit ? inputGiB.format(limit / GiB) : ''
}

export function date(ts: number | null | undefined): string {
  if (!ts) return '—'
  return fmtDate(new Date(ts * 1000), { day: '2-digit', month: '2-digit', year: 'numeric' })
}

export function dateTime(ts: number | null | undefined): string {
  if (!ts) return '—'
  return fmtDate(new Date(ts * 1000), { day: '2-digit', month: '2-digit', year: '2-digit', hour: '2-digit', minute: '2-digit' })
}

export function ago(ts: number | null | undefined): string {
  if (!ts) return t('format.never')
  const s = Math.floor(Date.now() / 1000 - ts)
  if (s < 60) return t('format.just_now')
  const m = Math.floor(s / 60)
  if (m < 60) return t('format.minutes_ago', { n: m })
  const h = Math.floor(m / 60)
  if (h < 24) return t('format.hours_ago', { n: h })
  return t('format.days_ago', { n: Math.floor(h / 24) })
}

export function left(ts: number | null | undefined): string {
  if (!ts) return t('format.unlimited')
  const s = ts - Date.now() / 1000
  if (s <= 0) return t('format.expired')
  const d = Math.floor(s / 86400)
  if (d >= 1) return t('format.days_left', { n: d })
  const h = Math.floor(s / 3600)
  return h >= 1 ? t('format.hours_left', { n: h }) : t('format.less_than_an_hour')
}

export function isOnline(ts: number | null | undefined): boolean {
  return !!ts && Date.now() / 1000 - ts < 180
}

export function uptime(s: number): string {
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  if (d > 0) return t('format.uptime_days', { d, h })
  const m = Math.floor((s % 3600) / 60)
  return t('format.uptime_hours', { h, m })
}

export function duration(sec: number): string {
  const s = Math.max(0, Math.round(sec))
  if (s < 60) return t('format.dur_sec', { s })
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  const remS = s % 60
  if (d > 0) return t('format.uptime_days', { d, h })
  if (h > 0) return t('format.uptime_hours', { h, m })
  return remS > 0 && m < 10 ? t('format.dur_min_sec', { m, s: remS }) : t('format.dur_min', { m })
}

// Labels are looked up when used, so they follow the interface language.
export const statusInfo: Record<string, { label: string; color: string }> = {
  active: { get label() { return t('format.status_active') }, color: 'green' },
  limited: { get label() { return t('format.status_limited') }, color: 'pink' },
  expired: { get label() { return t('format.status_expired') }, color: 'amber' },
  disabled: { get label() { return t('format.status_disabled') }, color: '' },
}

export const nodeStateInfo: Record<string, { label: string; color: string }> = {
  'in sync': { get label() { return t('format.node_in_sync') }, color: 'green' },
  syncing: { get label() { return t('format.node_syncing') }, color: 'amber' },
  offline: { get label() { return t('format.node_offline') }, color: 'pink' },
  pending: { get label() { return t('format.node_pending') }, color: 'amber' },
  disabled: { get label() { return t('format.node_disabled') }, color: '' },
}

export const resetLabels: Record<string, string> = {
  get no() { return t('format.reset_no') },
  get day() { return t('format.reset_day') },
  get week() { return t('format.reset_week') },
  get month() { return t('format.reset_month') },
}

export const clientTypes: Record<string, string> = {
  get auto() { return t('format.client_auto') },
  get base64() { return t('format.client_base64') },
  happ: 'Happ JSON',
  mihomo: 'Clash / Mihomo',
  singbox: 'sing-box',
  karing: 'Karing',
  xray: 'Xray JSON',
}

export function toDateInput(ts: number | null): string {
  if (!ts) return ''
  const d = new Date(ts * 1000)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

export function fromDateInput(v: string, original?: number | null): number | null {
  if (!v) return null
  if (original != null && v === toDateInput(original)) return original
  const [y, m, d] = v.split('-').map(Number)
  return Math.floor(new Date(y, m - 1, d, 23, 59, 0).getTime() / 1000)
}

// addMonths moves a date by whole months and clamps to the end of a shorter month:
// 31 Jan + 1 → 28/29 Feb, where Date.setMonth would roll over to 2/3 Mar.
export function addMonths(d: Date, months: number): Date {
  const r = new Date(d)
  const day = r.getDate()
  r.setDate(1)
  r.setMonth(r.getMonth() + months)
  r.setDate(Math.min(day, new Date(r.getFullYear(), r.getMonth() + 1, 0).getDate()))
  return r
}
