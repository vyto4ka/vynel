import type { AvailabilitySummary, NodeAvailability } from './api'

type UptimeStats = Pick<NodeAvailability, 'uptimePct' | 'totalDowntimeSec' | 'ongoing'>
  | Pick<AvailabilitySummary, 'uptimePct' | 'watchedDowntimeSec' | 'watchedOngoingOutages'>

function hasDowntime(stats: UptimeStats): boolean {
  if ('ongoing' in stats) return stats.totalDowntimeSec > 0 || stats.ongoing
  return stats.watchedDowntimeSec > 0 || stats.watchedOngoingOutages > 0
}

export function fmtUptime(stats: UptimeStats): string {
  const u = stats.uptimePct
  const rounded = u.toFixed(u >= 99 ? 2 : 1)
  // The API rounds to two decimals, so brief outages can still report 100.
  if (Number(rounded) >= 100) return hasDowntime(stats) ? '<100%' : '100%'
  return `${rounded}%`
}

export function uptimeColor(uptimePct: number): 'green' | 'amber' | 'pink' {
  if (uptimePct >= 99.5) return 'green'
  if (uptimePct >= 98) return 'amber'
  return 'pink'
}
