// Интерактивные утилиты для правил маршрутизации внутри config.json шаблона Xray.
// Все правки применяются строго к JSON конкретного шаблона и не затрагивают глобальную маршрутизацию.

export const RU_BLOCK_DOMAINS = [
  'geosite:category-ru',
  'domain:ru',
  'domain:su',
  'domain:xn--p1ai',
] as const

export const RU_BLOCK_IPS = ['geoip:ru'] as const

const CATCH_ALL_IPS = ['0.0.0.0/0', '::/0'] as const

const RU_DOMAIN_SET = new Set<string>(RU_BLOCK_DOMAINS)
const RU_IP_SET = new Set<string>(RU_BLOCK_IPS)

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

function stripRuBlockRules(rules: any[], blockTags: Set<string>): any[] {
  const next: any[] = []
  for (const raw of rules) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
      next.push(raw)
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

// hasBlockRuTraffic проверяет, включена ли в config.json шаблона блокировка RU-трафика
// (российские домены и geoip:ru направлены в blackhole-outbound).
export function hasBlockRuTraffic(configJson: string): boolean {
  const doc = parseConfigObject(configJson)
  if (!doc || !doc.routing || typeof doc.routing !== 'object' || !Array.isArray(doc.routing.rules)) {
    return false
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
  return hasDomain && hasIp
}

// setBlockRuTraffic включает или отключает правила блокировки RU-трафика непосредственно
// в config.json шаблона, возвращая обновлённый JSON (или null при синтаксической ошибке).
export function setBlockRuTraffic(configJson: string, enabled: boolean): string | null {
  const doc = parseConfigObject(configJson)
  if (!doc) return null

  if (enabled) {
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
        domainStrategy: 'IPIfNonMatch',
        rules: [
          { ip: ['geoip:private'], outboundTag: blockTag },
          { domain: ['geosite:private'], outboundTag: blockTag },
          { protocol: ['bittorrent'], outboundTag: blockTag },
          { ip: [...CATCH_ALL_IPS], outboundTag: directTag },
        ],
      }
    } else {
      if (!doc.routing.domainStrategy || doc.routing.domainStrategy === 'AsIs') {
        doc.routing.domainStrategy = 'IPIfNonMatch'
      }
      if (!Array.isArray(doc.routing.rules)) {
        doc.routing.rules = []
      }
    }

    const cleaned = stripRuBlockRules(doc.routing.rules, blockTags).map((r) =>
      isSimpleNetworkCatchAll(r, directLower) ? { ip: [...CATCH_ALL_IPS], outboundTag: r.outboundTag } : r,
    )

    let insertAt = cleaned.length
    for (let i = 0; i < cleaned.length; i++) {
      const r = cleaned[i]
      if (r && typeof r === 'object' && typeof r.outboundTag === 'string' && r.outboundTag.toLowerCase() === directLower) {
        insertAt = i
        break
      }
    }

    const ruRules = [
      { domain: [...RU_BLOCK_DOMAINS], outboundTag: blockTag },
      { ip: [...RU_BLOCK_IPS], outboundTag: blockTag },
    ]
    cleaned.splice(insertAt, 0, ...ruRules)
    doc.routing.rules = cleaned
    return JSON.stringify(doc, null, 2)
  }

  if (!doc.routing || typeof doc.routing !== 'object' || !Array.isArray(doc.routing.rules)) {
    return JSON.stringify(doc, null, 2)
  }

  const blockTags = findBlockTags(doc)
  const directLower = findDirectTag(doc).toLowerCase()
  const cleaned = stripRuBlockRules(doc.routing.rules, blockTags)

  const hasCustomIpRules = cleaned.some((r) => {
    if (!r || typeof r !== 'object' || Array.isArray(r) || !Array.isArray(r.ip)) return false
    if (isSimpleIpCatchAll(r, directLower)) return false
    if (r.ip.length === 1 && r.ip[0] === 'geoip:private') return false
    return true
  })

  if (doc.routing.domainStrategy === 'IPIfNonMatch' && !hasCustomIpRules) {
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
