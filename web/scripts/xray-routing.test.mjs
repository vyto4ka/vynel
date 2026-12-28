import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'

const source = readFileSync(new URL('../src/xrayRouting.ts', import.meta.url), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
})
const mod = { exports: {} }
new Function('exports', 'module', outputText)(mod.exports, mod)

const {
  RU_ALLOW_DOMAIN_RULE_TAG,
  RU_ALLOW_IP_RULE_TAG,
  formatRuExceptionEntry,
  getBlockRuExceptions,
  hasBlockRuIp,
  hasBlockRuTraffic,
  parseRuExceptionEntries,
  setBlockRuExceptions,
  setBlockRuIp,
  setBlockRuTraffic,
} = mod.exports

const BASE_CONFIG = JSON.stringify({
  inbounds: [{ tag: 'vless-reality', port: 443, protocol: 'vless' }],
  outbounds: [
    { tag: 'DIRECT', protocol: 'freedom', settings: { domainStrategy: 'UseIPv4' } },
    { tag: 'BLOCK', protocol: 'blackhole' },
  ],
  routing: {
    rules: [
      { ip: ['geoip:private'], outboundTag: 'BLOCK' },
      { domain: ['geosite:private'], outboundTag: 'BLOCK' },
      { protocol: ['bittorrent'], outboundTag: 'BLOCK' },
      { network: 'tcp,udp', outboundTag: 'DIRECT' },
    ],
  },
}, null, 2)

test('enabling RU block defaults to domains only without geoip:ru or IPIfNonMatch', () => {
  assert.equal(hasBlockRuTraffic(BASE_CONFIG), false)
  assert.equal(hasBlockRuIp(BASE_CONFIG), false)

  const enabled = setBlockRuTraffic(BASE_CONFIG, true)
  assert.ok(enabled)
  assert.equal(hasBlockRuTraffic(enabled), true)
  assert.equal(hasBlockRuIp(enabled), false)

  const doc = JSON.parse(enabled)
  assert.equal(doc.routing.domainStrategy, undefined)
  assert.equal(doc.routing.rules.some((r) => Array.isArray(r.ip) && r.ip.includes('geoip:ru')), false)
  const ruIdx = doc.routing.rules.findIndex((r) => Array.isArray(r.domain) && r.domain.includes('geosite:category-ru'))
  const directIdx = doc.routing.rules.findIndex((r) => r.outboundTag === 'DIRECT')
  assert.ok(ruIdx >= 0 && directIdx > ruIdx)
  assert.equal(doc.routing.rules[directIdx].network, 'tcp,udp')
})

test('toggling geoip:ru adds and cleanly reverts IPIfNonMatch and IP catch-all', () => {
  const domainOnly = setBlockRuTraffic(BASE_CONFIG, true)
  const withIp = setBlockRuIp(domainOnly, true)
  assert.equal(hasBlockRuTraffic(withIp), true)
  assert.equal(hasBlockRuIp(withIp), true)

  const doc = JSON.parse(withIp)
  assert.equal(doc.routing.domainStrategy, 'IPIfNonMatch')
  const ipBlockIdx = doc.routing.rules.findIndex((r) => Array.isArray(r.ip) && r.ip.includes('geoip:ru') && r.outboundTag === 'BLOCK')
  const catchAllIdx = doc.routing.rules.findIndex((r) => Array.isArray(r.ip) && r.ip.includes('0.0.0.0/0') && r.outboundTag === 'DIRECT')
  assert.ok(ipBlockIdx >= 0 && catchAllIdx > ipBlockIdx)

  // Turning off geoip:ru preserves domain RU block and restores network catch-all.
  const withoutIp = setBlockRuIp(withIp, false)
  assert.equal(hasBlockRuTraffic(withoutIp), true)
  assert.equal(hasBlockRuIp(withoutIp), false)
  const doc2 = JSON.parse(withoutIp)
  assert.equal(doc2.routing.domainStrategy, undefined)
  assert.equal(doc2.routing.rules[doc2.routing.rules.length - 1].network, 'tcp,udp')
})

test('allowlist splits domains and IPs into separate DIRECT rules ahead of RU block', () => {
  const withIp = setBlockRuIp(setBlockRuTraffic(BASE_CONFIG, true), true)
  const withAllow = setBlockRuExceptions(
    withIp,
    'habr.com, aeza.net\n1cent.host\n193.233.15.91\next:xtls-geoip.dat:blacklist-ru\next:refilter-geosite.dat:refilter',
  )
  const doc = JSON.parse(withAllow)

  const allowDomIdx = doc.routing.rules.findIndex((r) => r.ruleTag === RU_ALLOW_DOMAIN_RULE_TAG)
  const allowIpIdx = doc.routing.rules.findIndex((r) => r.ruleTag === RU_ALLOW_IP_RULE_TAG)
  const ruDomIdx = doc.routing.rules.findIndex((r) => Array.isArray(r.domain) && r.domain.includes('geosite:category-ru'))
  const ruIpIdx = doc.routing.rules.findIndex((r) => Array.isArray(r.ip) && r.ip.includes('geoip:ru'))

  assert.ok(allowDomIdx >= 0 && allowIpIdx > allowDomIdx && ruDomIdx > allowIpIdx && ruIpIdx > ruDomIdx)
  assert.deepEqual(doc.routing.rules[allowDomIdx].domain, [
    'domain:habr.com',
    'domain:aeza.net',
    'domain:1cent.host',
    'ext:refilter-geosite.dat:refilter',
  ])
  assert.deepEqual(doc.routing.rules[allowIpIdx].ip, [
    '193.233.15.91',
    'ext:xtls-geoip.dat:blacklist-ru',
  ])
  assert.equal(doc.routing.rules[allowDomIdx].ip, undefined)
  assert.equal(doc.routing.rules[allowIpIdx].domain, undefined)

  assert.deepEqual(getBlockRuExceptions(withAllow).map(formatRuExceptionEntry), [
    'habr.com',
    'aeza.net',
    '1cent.host',
    'ext:refilter-geosite.dat:refilter',
    '193.233.15.91',
    'ext:xtls-geoip.dat:blacklist-ru',
  ])

  // Turning off RU block removes allowlist rules too.
  const disabled = setBlockRuTraffic(withAllow, false)
  assert.equal(hasBlockRuTraffic(disabled), false)
  assert.equal(hasBlockRuIp(disabled), false)
  assert.deepEqual(getBlockRuExceptions(disabled), [])
  const docOff = JSON.parse(disabled)
  assert.equal(docOff.routing.domainStrategy, undefined)
  assert.equal(docOff.routing.rules[docOff.routing.rules.length - 1].network, 'tcp,udp')
})

test('parseRuExceptionEntries handles comments, duplicates and regexp lines', () => {
  const parsed = parseRuExceptionEntries('# comment\nhabr.com, HABR.COM\nfull:aeza.ru\nregexp:^foo,bar$\ngeoip:blacklist-ru\n2001:db8::/32')
  assert.deepEqual(parsed.domains, ['domain:habr.com', 'full:aeza.ru', 'regexp:^foo,bar$'])
  assert.deepEqual(parsed.ips, ['geoip:blacklist-ru', '2001:db8::/32'])
})
