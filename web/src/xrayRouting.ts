// Интерактивные утилиты для правил маршрутизации внутри config.json шаблона Xray.
// Все правки применяются строго к JSON конкретного шаблона и не затрагивают глобальную маршрутизацию.

export const RU_BLOCK_DOMAINS = [
  'geosite:category-ru',
  'domain:ru',
  'domain:su',
  'domain:xn--p1ai',
] as const

export const RU_BLOCK_IPS = ['geoip:ru'] as const

export const RU_ALLOW_DOMAIN_RULE_TAG = 'vynel-ru-allow-domain'
export const RU_ALLOW_IP_RULE_TAG = 'vynel-ru-allow-ip'

const CATCH_ALL_IPS = ['0.0.0.0/0', '::/0'] as const

const RU_DOMAIN_SET = new Set<string>(RU_BLOCK_DOMAINS)
const RU_IP_SET = new Set<string>(RU_BLOCK_IPS)
const RU_ALLOW_TAGS = new Set<string>([RU_ALLOW_DOMAIN_RULE_TAG, RU_ALLOW_IP_RULE_TAG])

const IPV4_OR_CIDR_RE = /^(\d{1,3}\.){3}\d{1,3}(\/\d{1,2})?$/
const IPV6_OR_CIDR_RE = /^[0-9a-fA-F:]+:[0-9a-fA-F:]*(\/\d{1,3})?$/
const DOMAIN_PREFIX_RE = /^(domain|full|keyword|regexp|geosite):/i

function parseConfigObject(raw: string): Record<string, any> | null {
  try {
    const v = JSON.parse(raw)
    return v && typeof v === 'object' && !Array.isArray(v) ? v : null
  } catch {
    return null
  }
}

function findBlockTags(doc: Record<string, any>): Set<string> {
  const tags = new Set<string>()
  if (Array.isArray(doc.outbounds)) {
    for (const o of doc.outbounds) {
      if (!o || typeof o !== 'object') continue
      if (o.protocol === 'blackhole' && typeof o.tag === 'string' && o.tag && o.tag !== 'VYNEL_BLOCK') {
        tags.add(o.tag.toLowerCase())
      }
    }
  }
  if (tags.size === 0) tags.add('block')
  return tags
}

function findPrimaryBlockTag(doc: Record<string, any>): string {
  if (Array.isArray(doc.outbounds)) {
    for (const o of doc.outbounds) {
      if (!o || typeof o !== 'object') continue
      if (o.protocol === 'blackhole' && typeof o.tag === 'string' && o.tag && o.tag !== 'VYNEL_BLOCK') {
        return o.tag
      }
    }
  }
  return 'BLOCK'
}

function findDirectTag(doc: Record<string, any>): string {
  if (Array.isArray(doc.outbounds)) {
    for (const o of doc.outbounds) {
      if (!o || typeof o !== 'object') continue
      if (typeof o.tag === 'string' && o.tag.toLowerCase() === 'direct') return o.tag
    }
    for (const o of doc.outbounds) {
      if (!o || typeof o !== 'object') continue
      if (o.protocol === 'freedom' && typeof o.tag === 'string' && o.tag) return o.tag
    }
  }
  return 'DIRECT'
}

function hasOnlyKeys(obj: Record<string, any>, allowed: Set<string>): boolean {
  for (const k of Object.keys(obj)) {
    if (!allowed.has(k)) return false
  }
  return true
}

const DOMAIN_RULE_KEYS = new Set(['type', 'outboundTag', 'ruleTag', 'domain'])
const IP_RULE_KEYS = new Set(['type', 'outboundTag', 'ruleTag', 'ip'])
const NETWORK_RULE_KEYS = new Set(['type', 'outboundTag', 'ruleTag', 'network'])

function isSimpleNetworkCatchAll(rule: any, directTagLower: string): boolean {
  if (!rule || typeof rule !== 'object' || Array.isArray(rule)) return false
  if (typeof rule.outboundTag !== 'string' || rule.outboundTag.toLowerCase() !== directTagLower) return false
  if (!hasOnlyKeys(rule, NETWORK_RULE_KEYS)) return false
  if (typeof rule.network !== 'string') return false
  const parts = rule.network.split(',').map((s: string) => s.trim().toLowerCase()).filter(Boolean).sort()
  return parts.length === 2 && parts[0] === 'tcp' && parts[1] === 'udp'
}

function isSimpleIpCatchAll(rule: any, directTagLower: string): boolean {
  if (!rule || typeof rule !== 'object' || Array.isArray(rule)) return false
  if (typeof rule.outboundTag !== 'string' || rule.outboundTag.toLowerCase() !== directTagLower) return false
  if (!hasOnlyKeys(rule, IP_RULE_KEYS)) return false
  if (!Array.isArray(rule.ip) || rule.ip.length !== 2) return false
  const set = new Set(rule.ip.map((x: unknown) => String(x)))
  return set.has('0.0.0.0/0') && set.has('::/0')
}

function isIpLikeEntry(raw: string): boolean {
  const low = raw.toLowerCase()
  if (low.startsWith('geoip:')) return true
  if (low.startsWith('ext:')) {
    const rest = low.slice(4)
    const sep = rest.indexOf(':')
    const file = sep >= 0 ? rest.slice(0, sep) : rest
    return file.includes('geoip')
  }
  return IPV4_OR_CIDR_RE.test(raw) || IPV6_OR_CIDR_RE.test(raw)
}

// parseRuExceptionEntries разбирает текстовый ввод исключений (по строкам или через запятую)
// и делит их на домены и IP/CIDR/geoip, потому что в Xray domain и ip в одном правиле
// соединяются через логическое И.
export function parseRuExceptionEntries(text: string): { domains: string[]; ips: string[] } {
  const domains: string[] = []
  const ips: string[] = []
  const seenDomains = new Set<string>()
  const seenIps = new Set<string>()

  const pushEntry = (token: string) => {
    const s = token.trim()
    if (!s) return
    if (isIpLikeEntry(s)) {
      const key = s.toLowerCase()
      if (!seenIps.has(key)) {
        seenIps.add(key)
        ips.push(s)
      }
      return
    }
    const isRegexp = s.toLowerCase().startsWith('regexp:')
    const normalized = DOMAIN_PREFIX_RE.test(s) || s.toLowerCase().startsWith('ext:') ? s : `domain:${s}`
    const key = isRegexp ? normalized : normalized.toLowerCase()
    if (!seenDomains.has(key)) {
      seenDomains.add(key)
      domains.push(normalized)
    }
  }

  for (const rawLine of text.split(/[\r\n]+/)) {
    const line = rawLine.trim()
    if (!line || line.startsWith('#')) continue
    if (line.toLowerCase().startsWith('regexp:')) {
      pushEntry(line)
      continue
    }
    for (const part of line.split(/[\s,]+/)) {
      pushEntry(part)
    }
  }
  return { domains, ips }
}

// formatRuExceptionEntry убирает префикс domain: для короткого показа в поле ввода,
// сохраняя все явные префиксы (full:, geosite:, geoip:, ext:, regexp:, keyword:).
export function formatRuExceptionEntry(entry: string): string {
  return entry.startsWith('domain:') ? entry.slice('domain:'.length) : entry
}

function stripRuManagedRules(rules: any[], blockTags: Set<string>): any[] {
  const next: any[] = []
  for (const raw of rules) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
      next.push(raw)
      continue
    }
    if (typeof raw.ruleTag === 'string' && RU_ALLOW_TAGS.has(raw.ruleTag)) {
      continue
    }
    const tag = typeof raw.outboundTag === 'string' ? raw.outboundTag.toLowerCase() : ''
    if (!blockTags.has(tag)) {
      next.push(raw)
      continue
    }
    if (Array.isArray(raw.domain) && hasOnlyKeys(raw, DOMAIN_RULE_KEYS)) {
      const rest = raw.domain.filter((d: unknown) => !RU_DOMAIN_SET.has(String(d)))
      if (rest.length === 0) continue
      if (rest.length !== raw.domain.length) {
        next.push({ ...raw, domain: rest })
        continue
      }
    }
    if (Array.isArray(raw.ip) && hasOnlyKeys(raw, IP_RULE_KEYS)) {
      const rest = raw.ip.filter((ip: unknown) => !RU_IP_SET.has(String(ip)))
      if (rest.length === 0) continue
      if (rest.length !== raw.ip.length) {
        next.push({ ...raw, ip: rest })
        continue
      }
    }
    next.push(raw)
  }
  return next
}

function inspectRuState(doc: Record<string, any>): { hasDomain: boolean; hasIp: boolean } {
  if (!doc.routing || typeof doc.routing !== 'object' || !Array.isArray(doc.routing.rules)) {
    return { hasDomain: false, hasIp: false }
  }
  const blockTags = findBlockTags(doc)
  let hasDomain = false
  let hasIp = false
  for (const raw of doc.routing.rules) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) continue
    const tag = typeof raw.outboundTag === 'string' ? raw.outboundTag.toLowerCase() : ''
    if (!blockTags.has(tag)) continue
    if (Array.isArray(raw.domain) && hasOnlyKeys(raw, DOMAIN_RULE_KEYS)) {
      if (raw.domain.some((d: unknown) => d === 'geosite:category-ru' || d === 'domain:ru')) {
        hasDomain = true
      }
    }
    if (Array.isArray(raw.ip) && hasOnlyKeys(raw, IP_RULE_KEYS)) {
      if (raw.ip.some((ip: unknown) => ip === 'geoip:ru')) {
        hasIp = true
      }
    }
  }
  return { hasDomain, hasIp }
}

function extractRuExceptions(doc: Record<string, any>): { domains: string[]; ips: string[] } {
  const domains: string[] = []
  const ips: string[] = []
  if (!doc.routing || typeof doc.routing !== 'object' || !Array.isArray(doc.routing.rules)) {
    return { domains, ips }
  }
  for (const raw of doc.routing.rules) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) continue
    if (raw.ruleTag === RU_ALLOW_DOMAIN_RULE_TAG && Array.isArray(raw.domain)) {
      for (const d of raw.domain) {
        if (typeof d === 'string' && d.trim()) domains.push(d.trim())
      }
    }
    if (raw.ruleTag === RU_ALLOW_IP_RULE_TAG && Array.isArray(raw.ip)) {
      for (const ip of raw.ip) {
        if (typeof ip === 'string' && ip.trim()) ips.push(ip.trim())
      }
    }
  }
  return { domains, ips }
}

function hasNonTrivialIpRules(rules: any[], directTagLower: string): boolean {
  return rules.some((r) => {
    if (!r || typeof r !== 'object' || Array.isArray(r) || !Array.isArray(r.ip)) return false
    if (isSimpleIpCatchAll(r, directTagLower)) return false
    if (r.ip.length === 1 && r.ip[0] === 'geoip:private') return false
    return true
  })
}

function applyRuBlockState(
  doc: Record<string, any>,
  opts: { domainEnabled: boolean; ipEnabled: boolean; allowDomains: string[]; allowIps: string[] },
): string {
  const anyEnabled = opts.domainEnabled || opts.ipEnabled

  if (anyEnabled) {
    if (!Array.isArray(doc.outbounds)) {
      doc.outbounds = [
        { tag: 'DIRECT', protocol: 'freedom', settings: { domainStrategy: 'UseIPv4' } },
        { tag: 'BLOCK', protocol: 'blackhole' },
      ]
    } else {
      const hasBlackhole = doc.outbounds.some(
        (o: any) => o && typeof o === 'object' && o.protocol === 'blackhole' && o.tag !== 'VYNEL_BLOCK',
      )
      if (!hasBlackhole) {
        doc.outbounds.push({ tag: 'BLOCK', protocol: 'blackhole' })
      }
    }

    const blockTag = findPrimaryBlockTag(doc)
    const blockTags = findBlockTags(doc)
    const directTag = findDirectTag(doc)
    const directLower = directTag.toLowerCase()

    if (!doc.routing || typeof doc.routing !== 'object' || Array.isArray(doc.routing)) {
      doc.routing = {
        rules: [
          { ip: ['geoip:private'], outboundTag: blockTag },
          { domain: ['geosite:private'], outboundTag: blockTag },
          { protocol: ['bittorrent'], outboundTag: blockTag },
          { network: 'tcp,udp', outboundTag: directTag },
        ],
      }
    } else if (!Array.isArray(doc.routing.rules)) {
      doc.routing.rules = []
    }

    const cleaned = stripRuManagedRules(doc.routing.rules, blockTags)
    const inserted: any[] = []
    if (opts.allowDomains.length > 0) {
      inserted.push({ ruleTag: RU_ALLOW_DOMAIN_RULE_TAG, domain: [...opts.allowDomains], outboundTag: directTag })
    }
    if (opts.allowIps.length > 0) {
      inserted.push({ ruleTag: RU_ALLOW_IP_RULE_TAG, ip: [...opts.allowIps], outboundTag: directTag })
    }
    if (opts.domainEnabled) {
      inserted.push({ domain: [...RU_BLOCK_DOMAINS], outboundTag: blockTag })
    }
    if (opts.ipEnabled) {
      inserted.push({ ip: [...RU_BLOCK_IPS], outboundTag: blockTag })
    }

    let insertAt = cleaned.length
    for (let i = 0; i < cleaned.length; i++) {
      const r = cleaned[i]
      if (r && typeof r === 'object' && typeof r.outboundTag === 'string' && r.outboundTag.toLowerCase() === directLower) {
        insertAt = i
        break
      }
    }

    const combined = [...cleaned]
    combined.splice(insertAt, 0, ...inserted)

    if (hasNonTrivialIpRules(combined, directLower)) {
      if (!doc.routing.domainStrategy || doc.routing.domainStrategy === 'AsIs') {
        doc.routing.domainStrategy = 'IPIfNonMatch'
      }
      doc.routing.rules = combined.map((r) =>
        isSimpleNetworkCatchAll(r, directLower) ? { ip: [...CATCH_ALL_IPS], outboundTag: r.outboundTag } : r,
      )
    } else if (doc.routing.domainStrategy === 'IPIfNonMatch') {
      let restoredCatchAll = false
      doc.routing.rules = combined.map((r) => {
        if (isSimpleIpCatchAll(r, directLower)) {
          restoredCatchAll = true
          return { network: 'tcp,udp', outboundTag: r.outboundTag }
        }
        return r
      })
      if (restoredCatchAll) {
        delete doc.routing.domainStrategy
      }
    } else {
      doc.routing.rules = combined
    }

    return JSON.stringify(doc, null, 2)
  }

  if (!doc.routing || typeof doc.routing !== 'object' || !Array.isArray(doc.routing.rules)) {
    return JSON.stringify(doc, null, 2)
  }

  const blockTags = findBlockTags(doc)
  const directLower = findDirectTag(doc).toLowerCase()
  const cleaned = stripRuManagedRules(doc.routing.rules, blockTags)

  if (doc.routing.domainStrategy === 'IPIfNonMatch' && !hasNonTrivialIpRules(cleaned, directLower)) {
    let restoredCatchAll = false
    doc.routing.rules = cleaned.map((r) => {
      if (isSimpleIpCatchAll(r, directLower)) {
        restoredCatchAll = true
        return { network: 'tcp,udp', outboundTag: r.outboundTag }
      }
      return r
    })
    if (restoredCatchAll) {
      delete doc.routing.domainStrategy
    }
  } else {
    doc.routing.rules = cleaned
  }

  return JSON.stringify(doc, null, 2)
}

// hasBlockRuTraffic проверяет, включена ли в config.json шаблона блокировка RU-трафика
// (по доменам и/или по geoip:ru).
export function hasBlockRuTraffic(configJson: string): boolean {
  const doc = parseConfigObject(configJson)
  if (!doc) return false
  const st = inspectRuState(doc)
  return st.hasDomain || st.hasIp
}

// hasBlockRuIp проверяет, включена ли в config.json шаблона дополнительная блокировка по geoip:ru.
export function hasBlockRuIp(configJson: string): boolean {
  const doc = parseConfigObject(configJson)
  if (!doc) return false
  return inspectRuState(doc).hasIp
}

// getBlockRuExceptions возвращает список исключений (домены и IP) из правил vynel-ru-allow-*.
export function getBlockRuExceptions(configJson: string): string[] {
  const doc = parseConfigObject(configJson)
  if (!doc) return []
  const { domains, ips } = extractRuExceptions(doc)
  return [...domains, ...ips]
}

// setBlockRuTraffic включает или отключает блокировку RU-трафика в config.json шаблона.
// По умолчанию включается только доменная блокировка (без geoip:ru и IPIfNonMatch),
// чтобы не ломать не-RU сайты за Qrator/EdgeCenter/DDoS-защитами и списки re-filter.
export function setBlockRuTraffic(configJson: string, enabled: boolean): string | null {
  const doc = parseConfigObject(configJson)
  if (!doc) return null
  if (!enabled) {
    return applyRuBlockState(doc, { domainEnabled: false, ipEnabled: false, allowDomains: [], allowIps: [] })
  }
  const st = inspectRuState(doc)
  const ex = extractRuExceptions(doc)
  return applyRuBlockState(doc, {
    domainEnabled: true,
    ipEnabled: st.hasIp,
    allowDomains: ex.domains,
    allowIps: ex.ips,
  })
}

// setBlockRuIp включает или отключает дополнительное правило geoip:ru -> BLOCK
// (с автоматическим управлением domainStrategy: IPIfNonMatch и IP catch-all).
export function setBlockRuIp(configJson: string, enabled: boolean): string | null {
  const doc = parseConfigObject(configJson)
  if (!doc) return null
  const st = inspectRuState(doc)
  const ex = extractRuExceptions(doc)
  return applyRuBlockState(doc, {
    domainEnabled: enabled ? true : st.hasDomain,
    ipEnabled: enabled,
    allowDomains: ex.domains,
    allowIps: ex.ips,
  })
}

// setBlockRuExceptions обновляет правила-исключения (DIRECT выше RU-блока) в config.json шаблона.
export function setBlockRuExceptions(configJson: string, text: string): string | null {
  const doc = parseConfigObject(configJson)
  if (!doc) return null
  const st = inspectRuState(doc)
  if (!st.hasDomain && !st.hasIp) return JSON.stringify(doc, null, 2)
  const { domains, ips } = parseRuExceptionEntries(text)
  return applyRuBlockState(doc, {
    domainEnabled: st.hasDomain,
    ipEnabled: st.hasIp,
    allowDomains: domains,
    allowIps: ips,
  })
}
