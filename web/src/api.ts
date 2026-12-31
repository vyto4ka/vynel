// Клиент API. Адреса относительные: панель открывается по секретному пути (/xxxx/),
// и "api/..." указывает на /xxxx/api/...

import { lang, t } from './i18n'

export class ApiError extends Error {
  constructor(public status: number, message: string, public nonJson = false) {
    super(message)
  }
}

let onUnauthorized: (message: string) => void = () => {}
export function setUnauthorizedHandler(fn: (message: string) => void) {
  onUnauthorized = fn
}

const GET_TIMEOUT_MS = 25000

export async function api<T = any>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  let ac: AbortController | null = null
  let timer: ReturnType<typeof setTimeout> | undefined
  let timedOut = false
  let onOuterAbort: (() => void) | undefined
  let fetchSignal = signal

  if (method === 'GET') {
    ac = new AbortController()
    fetchSignal = ac.signal
    if (signal) {
      if (signal.aborted) {
        ac.abort(signal.reason)
      } else {
        onOuterAbort = () => ac?.abort(signal.reason)
        signal.addEventListener('abort', onOuterAbort, { once: true })
      }
    }
    timer = setTimeout(() => {
      timedOut = true
      ac?.abort()
    }, GET_TIMEOUT_MS)
  }

  let res: Response
  let text: string
  try {
    res = await fetch('api/' + path, {
      method,
      credentials: 'same-origin',
      headers: { 'X-Vynel': '1', 'X-Lang': lang(), ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}) },
      body: body !== undefined ? JSON.stringify(body) : undefined,
      signal: fetchSignal,
    })
    text = await res.text()
  } catch (e) {
    if (timedOut && !signal?.aborted) {
      throw new ApiError(0, t('api.timeout'))
    }
    throw e
  } finally {
    if (timer !== undefined) clearTimeout(timer)
    if (signal && onOuterAbort) signal.removeEventListener('abort', onOuterAbort)
  }
  let data: any = null
  let parsedJson = !text
  if (text) {
    try {
      data = JSON.parse(text)
      parsedJson = true
    } catch {
      data = text
    }
  }
  if (!res.ok) {
    const jsonErr = parsedJson && data && typeof data === 'object' ? data.error : ''
    if (res.status === 401 && path !== 'login') onUnauthorized(jsonErr || '')
    throw new ApiError(res.status, jsonErr || plainError(res), !parsedJson)
  }
  if (!parsedJson) {
    throw new ApiError(res.status, plainError(res), true)
  }
  return data as T
}

// plainError explains an answer that did not come from the panel's API (no JSON error).
function plainError(res: Response): string {
  const code = `HTTP ${res.status}${res.statusText ? ' ' + res.statusText : ''}`
  if (res.status === 404) return t('api.no_answer', { code })
  if (res.status >= 502 && res.status <= 504) return t('api.unavailable', { code })
  return t('api.server_error', { code })
}

export const get = <T = any>(p: string, signal?: AbortSignal) => api<T>('GET', p, undefined, signal)
export const post = <T = any>(p: string, b: unknown = {}, signal?: AbortSignal) => api<T>('POST', p, b, signal)
export const put = <T = any>(p: string, b: unknown = {}, signal?: AbortSignal) => api<T>('PUT', p, b, signal)
export const patch = <T = any>(p: string, b: unknown = {}, signal?: AbortSignal) => api<T>('PATCH', p, b, signal)
export const del = <T = any>(p: string, signal?: AbortSignal) => api<T>('DELETE', p, undefined, signal)

// ---- типы ----

export interface SessionInfo {
  login: string
  version: string
  commit?: string
  method?: string
  loginMode?: 'password' | 'link' | 'miniapp'
  webUrl?: string
  passwordLogin?: boolean
  subBase?: string
  ipDefault?: number
  hwidDefault?: number
  miniAppFullscreen?: boolean
  showWelcome?: boolean
}

export interface User {
  id: number
  username: string
  status: 'active' | 'disabled' | 'limited' | 'expired'
  enabled: boolean
  expireAt: number | null
  trafficLimit: number | null
  trafficUsed: number
  lifetimeUsed: number
  resetStrategy: string
  hwidLimit: number | null
  hwidOff: boolean
  ipLimit: number | null
  clientType: string
  note: string
  telegramId?: number | null
  onlineAt: number | null
  createdAt: number
  subLastAt: number | null
  subLastUA: string
  groupIds: number[]
  templateId: number | null
}

export type UsersBulkAction =
  | 'extend'
  | 'reset'
  | 'enable'
  | 'disable'
  | 'addGroup'
  | 'removeGroup'
  | 'setGroups'
  | 'applyTemplate'
  | 'delete'

export interface UsersBulkRequest {
  ids: number[]
  action: UsersBulkAction
  months?: number
  days?: number
  groupId?: number
  groupIds?: number[]
  templateId?: number
  applyExpiry?: boolean
}

export interface UsersBulkResult {
  done: number
  failed: number
}

export interface DeleteDevicesResult {
  ok: true
  deleted: number
}

export interface Device {
  id: number
  hwid: string
  platform: string
  osVersion: string
  model: string
  userAgent: string
  firstSeen: number
  lastSeen: number
  lastIp: string
}

// Адрес пользователя в онлайне (лимит IP): занял слот, ждёт или заблокирован.
export interface OnlineAddr {
  addr: string
  since: number
  seen: number
  admitted: boolean
  blocked: boolean
}

export interface Day {
  day: number
  up: number
  down: number
}

export interface UserDetails {
  user: User
  uuid: string
  subUrl?: string
  subError?: string
  devices: Device[]
  hwidDefault: number
  ipDefault: number
  ips: OnlineAddr[]
  trafficByNode: { code: string; bytes: number }[]
  daily: Day[]
  links: { tag: string; node: string; remark: string; hidden: boolean; link: string }[]
  grants: UserGrant[]
}

export interface Group {
  id: number
  name: string
  description: string
  users: number
  rules: { kind: string; refId: number; refKey?: string; label: string }[]
}

export interface Template {
  id: number
  name: string
  isDefault: boolean
  expireMonths: number
  expireDays: number
  trafficLimit: number | null
  resetStrategy: string
  hwidLimit: number | null
  clientType: string
  groupIds: number[]
  note: string
  grants: TemplateGrant[] // каскады и подписки, которые получает новый пользователь
}

export interface TemplateGrant {
  kind: 'cascade' | 'balancer' | 'external'
  refId: number
}

export interface Host {
  remark: string
  address: string
  port: number
  network: string
  security: string
  sni: string
  fingerprint: string
  publicKey: string
  shortId: string
  hidden: boolean
}

export interface Inbound {
  id: number
  nodeId: number
  profileId: number
  profileName: string
  templateId?: string
  templateTag?: string
  tag: string
  listen: string
  port: number
  enabled: boolean
  values: Record<string, any>
  host: Host | null
  hostOverride: Record<string, any>
  error?: string
}

export interface Node {
  id: number
  code: string
  name: string
  country: string
  flag: string
  domain: string
  primaryIp?: string
  decoyPath: string
  local: boolean
  manual: boolean
  enabled: boolean
  state: string
  // Step in the setup wizard: 0 = finished, 2 = profiles, 3 = node variables, 4 = requirements, -1 = unknown.
  setupStep: number
  hasConfig?: boolean
  templateId?: string
  templateTitle?: string
  templateIds?: string[]
  templateTitles?: string[]
  templateOutdated?: boolean
  configModified?: boolean
  lastSeenAt: number | null
  xrayVersion: string
  agentVersion: string
  caddyVersion: string
  nginxVersion: string
  problems: string[]
  todayBytes: number
  metrics: {
    ts: number
    cpu: number
    memUsed: number
    memTotal: number
    load1: number
    rxBps: number
    txBps: number
    uptime: number
    online: number
  } | null
  inbounds: Inbound[]
  addresses: { id: number; ip: string; interface: string; onInterface: boolean; primary: boolean }[]
  provider: Provider | null // где арендован сервер
  certs?: CertInfo[]
  certsSupported?: boolean
  warp?: NodeWarpSummary
}

export interface NodeOSInfo {
  distro: string
  id?: string
  versionId?: string
  kernel: string
  arch: string
  hostname?: string
  virtualization?: string
  installedAt?: number
  installedSource?: string
  bootedAt?: number
  uptime: number
  timezone?: string
  ntpSync?: boolean
  congestionControl?: string
  qdisc?: string
  tcpFastopen?: string
}

export interface NodeHardwareInfo {
  cpuModel: string
  cpuCores: number
  cpuPhysical?: number
  cpuMhz?: number
  cpuCache?: string
  aesHardware: boolean
  vendor?: string
  product?: string
  memTotal: number
  memUsed: number
  memAvailable: number
  swapTotal: number
  swapUsed: number
  load1: number
  load5: number
  load15: number
}

export interface NodeDiskInfo {
  mount: string
  device?: string
  fsType?: string
  kind?: string
  totalBytes: number
  usedBytes: number
  freeBytes: number
}

export interface NodeNetInterface {
  name: string
  kind: 'physical' | 'virtual' | 'loopback'
  up: boolean
  operState?: string
  mac?: string
  mtu: number
  speedMbps?: number
  primary: boolean
  defaultGateway?: string
  addresses: string[]
  rxBytes: number
  txBytes: number
  rxPackets: number
  txPackets: number
  rxErrors: number
  txErrors: number
  rxDrops: number
  txDrops: number
}

export interface NodeInventorySnapshot {
  collectedAt: number
  os: NodeOSInfo
  hardware: NodeHardwareInfo
  disks: NodeDiskInfo[]
  interfaces: NodeNetInterface[]
}

export interface NodeInventoryView {
  nodeId: number
  supported: boolean
  live: boolean
  connected: boolean
  snapshot?: NodeInventorySnapshot
}

export type WarpTransport = 'masque-h3' | 'masque-h2' | 'wireguard'

export interface NodeWarpSummary {
  enabled: boolean
  transport: WarpTransport
  ruleMode: string
  rulesCount: number
  accountType: string
  lastCheckOk: boolean
  lastCheckAt: number
  colo?: string
}

export interface NodeWarpView {
  nodeId: number
  enabled: boolean
  transport: WarpTransport
  ruleMode: 'rules' | 'all'
  credMode: 'auto' | 'manual'
  hasCredentials: boolean
  accountType: string
  hasLicenseKey: boolean
  publicKey: string
  peerPublicKey: string
  addrV4: string
  addrV6: string
  reserved: number[]
  endpoint: string
  mtu: number
  keepalive: number
  domainStrategy: string
  rules: string[]
  lastCheckAt: number
  lastCheckOk: boolean
  lastCheckIp: string
  lastCheckColo: string
  lastCheckMs: number
  lastCheckErr: string
  canWarp: boolean
  canGeo: boolean
  connected: boolean
}

export interface WarpCheckResult {
  ok: boolean
  transport?: WarpTransport
  ip?: string
  colo?: string
  warpMode?: string
  rttMs?: number
  error?: string
}

export interface GeoFileView {
  id: number
  name: string
  title: string
  kind: 'geosite' | 'geoip'
  isSystem: boolean
  isSystemOverride: boolean
  sourceUrl: string
  autoUpdate: boolean
  sha256: string
  sizeBytes: number
  categoriesCount: number
  entriesCount: number
  fetchedAt: number
  lastError: string
  enabled: boolean
  available: boolean
  usedByNodes: string[]
}

export interface GeoSearchHit {
  file: string
  kind: 'geosite' | 'geoip'
  code: string
  count: number
  attributes?: string[]
  rule: string
  isSystem: boolean
}

export interface GeoDomainItem {
  type: 'domain' | 'full' | 'keyword' | 'regexp'
  value: string
  attrs?: string[]
  rule: string
}

export interface GeoIPItem {
  cidr: string
  family: 4 | 6
}

export interface GeoCategoryDetails {
  file: string
  kind: 'geosite' | 'geoip'
  code: string
  total: number
  filtered: number
  offset: number
  limit: number
  attributes?: Record<string, number>
  typeCounts?: Record<string, number>
  domains?: GeoDomainItem[]
  ips?: GeoIPItem[]
  familyCount?: Record<string, number>
}

export interface CertInfo {
  domain: string
  issuer: string
  notAfter: number
  daysLeft: number
  placeholder: boolean
  ok: boolean
  lastError?: string
  retryAt?: number
  roles?: string[]
}

// Хостинг-провайдер: сайт, вход в личный кабинет, иконка с сайта.
export interface Provider {
  id: number
  name: string
  url: string
  loginUrl: string
  icon: string // data: URI, '' — нет
}

// Панель-хост: сервер, где работает сама панель (карточка над списком нод).
export interface SelfHost {
  domains: string[]
  version: string
  uptime: number
  withNode: boolean
  renewSupported?: boolean
  certs: CertInfo[]
}

export type CostPeriod = 'day' | 'week' | 'month' | 'year'

// Нода в «Биллинге»: стоимость, оплата и лимит трафика у провайдера.
export interface BillingNode {
  id: number
  code: string
  name: string
  flag: string
  enabled: boolean
  providerId: number | null
  cost: number
  currency: string
  costPeriod: CostPeriod
  costEvery: number
  monthlyCost: number
  paidUntil: number | null
  trafficLimit: number // байты, 0 — без лимита
  resetDay: number
  trafficCount: 'both' | 'out' | 'in'
  used: number
  periodFrom: number
  periodTo: number
  offByLimit: boolean
  overridden: boolean
}

// Произвольная статья расходов инфраструктуры (домен, хранилище, доп. IP и т.д.).
export interface BillingExpense {
  id: number
  name: string
  providerId: number | null
  cost: number
  currency: string
  costPeriod: CostPeriod
  costEvery: number
  monthlyCost: number
  paidUntil: number | null
  note: string
}

export interface Billing {
  providers: Provider[]
  nodes: BillingNode[]
  expenses: BillingExpense[]
  margin: number
  remindDays: number
}

export interface Variable {
  name: string
  scope: 'profile' | 'node'
  source: string
  generator?: string
  options?: string[]
  default?: any
  default_from?: string
  from?: string
  secret?: boolean
  validate?: string
  optional?: boolean
  description?: string
}

export interface ProfileTemplate {
  id: string
  title: string
  summary: string
  version: number
  tag_pattern: string
  remark_pattern: string
  variables: Variable[]
  custom: boolean
  source: string
  profiles: string[]
  broken?: string
}

export interface ProfileDetails {
  id: number
  name: string
  templateId: string
  templateVersion: number
  values: Record<string, any>
  override: Record<string, any>
  tagPattern: string
  remarkPattern: string
  inboundSource?: Record<string, any>
  hostSource?: Record<string, any>
  ownInbound?: boolean
  ownHost?: boolean
  client: ProfileClient
  subRouting?: ClientRouting
  template?: {
    id: string; title: string; summary: string; version: number; variables: Variable[]; custom: boolean; tagPattern: string; remarkPattern: string
    inboundSource: Record<string, any>; hostSource: Record<string, any>
  }
}

export interface InboundDetails {
  id: number
  tag: string
  nodeId: number
  enabled: boolean
  port: number
  listenAddressId: number | null
  egressAddressId: number | null
  values: Record<string, any>
  override: Record<string, any>
  profile: { id: number; name: string }
  addresses: { id: number; ip: string; interface: string; onInterface: boolean; primary: boolean }[]
  variables?: Variable[]
  inboundSource?: Record<string, any> // the profile's inbound with ${VARIABLES} in place
  hostSource?: Record<string, any>
  rendered?: Record<string, any>
  error?: string
  // Inheritance of each key of the final render: 'template' | 'profile' | 'node' (docs/INBOUNDS.md §1.4).
  sources?: SourceMap
  levels?: { template?: Record<string, any>; profile?: Record<string, any>; node?: Record<string, any> }
}

// SourceMap labels each key: a level name, or a subtree when the value is an object.
export type SourceMap = { [key: string]: string | SourceMap }

export interface Profile {
  id: number
  name: string
  templateId: string
  templateTitle: string
  values: Record<string, any>
  override: Record<string, any>
  tagPattern: string
  remarkPattern: string
  inbounds: string[]
  clientCustom?: boolean
}

export interface Setting {
  key: string
  section: string
  title: string
  hint?: string // short note under the field
  help?: string // what the setting is, in a popover
  type: 'string' | 'int' | 'bool' | 'select'
  options?: string[]
  default?: string
  value?: string
  set: boolean
  movesPanel?: boolean
}

export interface PortCheckResult {
  key: string
  port: number
  bind?: string
  available: boolean
  current?: boolean
  shared?: boolean
  autoRelocate?: boolean
  owner?: string
  reason?: string
}

export interface NetRole { kind: 'panel' | 'sub' | 'gateway' | 'inbound' | 'egress'; tag?: string; all?: boolean }

export interface Network {
  nodes: {
    id: number; code: string; name: string; country: string; domain: string; local: boolean
    addresses: { id: number; ip: string; interface: string; onInterface: boolean; primary: boolean; roles: NetRole[] }[]
    allRoles: NetRole[]
  }[]
  domains: { name: string; purpose: 'sub' | 'panel' | 'node'; node: string; resolved: string[]; expected: string[]; ok: boolean; error?: string }[]
}

export interface Overview {
  users: { total: number; active: number; limited: number; expired: number; disabled: number }
  onlineNow: number
  todayBytes: number
  monthBytes: number
  topUsers: { id: number; username: string; bytes: number }[]
  daily: Day[]
  nodes: Node[]
  webUrl: string
  version: string
  showWelcome?: boolean
}

export interface AuditEntry {
  id: number
  ts: number
  actor: string
  actorId: string
  actorLabel?: string
  action: string
  entity: string
  entityId: number
  diff: string
}

export interface AuditPage {
  items: AuditEntry[]
  total: number
  hasMore: boolean
}

export interface BotAdmin {
  id: number
  name: string
  username?: string
  boundAt: number
}

export interface BotConfig {
  hasToken: boolean
  paused?: boolean
  status: { running: boolean; paused?: boolean; username?: string; error?: string }
  admins: BotAdmin[]
  backupTime: string
  summaryTime: string
  timezone: string
  alerts: boolean
  alertDelay: string
  miniAppFullscreen: boolean
  backupEncrypted: boolean
  quietHours?: string
  quietCritical?: boolean
  notifyApply?: boolean
  notifyLogin?: boolean
  notifyLoginSelf?: boolean
  notifyIpLimit?: boolean
  notifyBilling?: boolean
  notifyIntegrations?: boolean
  botLang?: 'ru' | 'en'
}

export interface WebSession {
  id: string
  method: string
  actor: string
  actorLabel?: string
  ip: string
  userAgent: string
  createdAt: number
  lastSeenAt: number
  expiresAt?: number
  current: boolean
}

export interface WebSessionsResponse {
  sessions: WebSession[]
  passwordLogin: boolean
  loginMode: 'password' | 'link' | 'miniapp' | string
  sessionPaths: boolean
  hasBot: boolean
}

export interface JoinInfo {
  code: string
  id: number
  token?: string
  command?: string
  ttl: string
  error?: string
  warnings?: string[] | null
}

// Requirement check in the node setup wizard.
export interface WizardCheck {
  key: string
  title: string
  state: 'ok' | 'wait' | 'fail' | 'skip'
  detail?: string
}

// Answer of GET nodes/{id}/wizard.
export interface NodeWizard {
  step: number
  steps: WizardCheck[]
}

// ---- подписка ----

export interface SubHeader {
  name: string
  value: string
  base64: boolean
  clients: string
  enabled: boolean
  note?: string
}

export interface SubHeaderPreset extends SubHeader {
  apps: string
  description: string
}

export interface SubApp {
  id: string
  name: string
  link: string
  download: string
  downloads?: Record<string, string>
  platforms: string[]
  enabled: boolean
  note?: string
}

export interface SubPage {
  heading: string
  description: string
  instructions: string
  footer: string
  theme: 'auto' | 'dark' | 'light'
  accent: string
  showQr: boolean
  showTraffic: boolean
  showChart?: boolean
  showDevices?: boolean
  showInstructions?: boolean
  showLocations?: boolean
  logoUrl?: string
  inviteTemplate?: string
  apps: SubApp[]
}

export interface SubBasics {
  karingDns?: string[]
  title: string
  updateHours: number
  supportUrl: string
  announce: string
  announceUrl: string
  pageUrl: string
  firstConfigUsername?: boolean
}

export interface SubEndpoint {
  domain: string
  port: string
  effectivePort: number
  prefix: string
  address: string
  webPort: string
  webDomain: string
  panelShared: boolean
}

export interface SubServerItem {
  key: string
  kind: 'node_inbound' | 'balancer' | 'cascade' | 'external'
  refId: number
  label: string
  defaultRemark: string
  remark: string
  hidden: boolean
  enabled: boolean
  protocol?: string
  network?: string
  count?: number
}

export interface SubConfig {
  basics: SubBasics
  endpoint?: SubEndpoint
  headers: SubHeader[]
  page: SubPage
  servers: SubServerItem[]
  headerCatalog: SubHeaderPreset[]
  appCatalog: SubApp[]
  defaultHeaders: SubHeader[]
  defaultPage: SubPage
  variables: { name: string; description: string; example: string }[]
  rules: SubRule[]
  defaultRules: SubRule[]
  formats: string[]
  routing: ClientRouting
  defaultRouting: ClientRouting
}

// Маршрутизация, которую подписка отдаёт приложениям (Xray JSON, Mihomo, sing-box).
export interface ClientRouting {
  ruDirect: boolean
  ruDirectIp?: boolean
  dnsDirect: string[]
  dnsProxy: string[]
  torrent: 'proxy' | 'direct' | 'block'
  blockAds: boolean
  direct: string[]
  proxy: string[]
  block: string[]
  fragment?: ClientFragment
}

// Фрагментация ClientHello (finalmask «fragment» в Xray JSON).
export interface ClientFragment {
  enabled: boolean
  packets: string
  length: string
  delay: string
}

// Свой клиентский конфиг профиля (галочка «Кастомный профиль клиента»).
export interface ProfileClient {
  custom: boolean
  mode: 'routing' | 'json' | ''
  routing?: ClientRouting
  config?: string
}

export interface SubRule {
  pattern: string
  format: string
  enabled: boolean
  note?: string
  template?: string // свой конфиг клиента (Mihomo YAML, sing-box или Xray JSON), как в Remnawave
}

export interface TemplateInfo {
  summary: string[]
  routing: ClientRouting | null
  skipped: string[]
}

// ---- обновления ----

export interface UpdateNode {
  id: number
  code: string
  name: string
  flag: string
  local: boolean
  online: boolean
  version: string
  available: boolean
  updating: boolean
  // sent → running → restarting → done | failed; '' — ничего не происходит
  state: '' | 'sent' | 'running' | 'restarting' | 'done' | 'failed'
  startedAt?: number
  finishedAt?: number
  log?: string
}

export interface UpdateInfo {
  release: string
  channel?: 'stable' | 'dev'
  ref?: string
  commit?: string
  latest: string
  checkError?: string
  checkedAt: number
  panel: UpdateNode
  nodes: UpdateNode[]
  count: number
}

// Каскад: вход на одной ноде, выход через другую.
export interface Cascade {
  id: number
  name: string
  entryInboundId: number
  exitInboundId: number
  entry: string
  exit: string
  remark: string
  title: string
  enabled: boolean
  problem?: string // почему его нет в подписках (или есть не везде)
}

export interface BalancerMember {
  kind: 'node_inbound' | 'cascade'
  refId: number
  label?: string
  weight: number
}

// Клиентский балансировщик: объединяет несколько инбаундов и/или каскадов на стороне ядра приложения.
export interface Balancer {
  id: number
  name: string
  remark: string
  title: string
  strategy: 'leastPing' | 'leastLoad' | 'roundRobin' | 'random'
  expected: number
  probeUrl: string
  probeInterval: string
  probeSampling: number
  enabled: boolean
  members: BalancerMember[]
  problem?: string
}

// Кем панель представляется, скачивая внешнюю подписку ('' — значение панели по умолчанию).
export interface FetchIdentity {
  userAgent: string
  hwid: string
  deviceOs: string
  osVersion: string
  deviceModel: string
}

// Чужая подписка, чьи серверы добавляются в наши.
export interface ExternalSub extends FetchIdentity {
  id: number
  name: string
  url: string
  enabled: boolean
  fetchedAt: number | null
  error: string
  servers: string[]
}

export interface GrantRow {
  id: number
  userId: number | null
  groupId: number | null
  kind: 'cascade' | 'balancer' | 'external' | 'node'
  refId: number
  expireAt: number | null
}

// Что есть у пользователя: своя выдача и/или через группы; одно и то же — один раз.
export interface UserGrant {
  kind: 'cascade' | 'balancer' | 'external' | 'node'
  refId: number
  expireAt: number | null
  grantId: number
  groups: number[]
  active: boolean
  problem?: string
}

// ---- доступность нод (падения по сети / полные падения) ----

export interface AvailabilitySummary {
  uptimePct: number
  totalOutages: number
  networkOutages: number
  fullOutages: number
  ongoingOutages: number
  totalDowntimeSec: number
  networkDowntimeSec: number
  fullDowntimeSec: number
  ongoingDowntimeSec: number
  avgDurationSec: number
  maxDurationSec: number
  affectedNodes: number
  watchedNodes: number
  watchedDowntimeSec: number
  watchedOngoingOutages: number
}

export interface AvailabilityBucket {
  t: number
  network: number
  full: number
  ongoing: number
  downtimeSec: number
}

export interface NodeAvailability {
  id: number
  code: string
  name: string
  flag: string
  enabled: boolean
  online: boolean
  uptimePct: number
  totalOutages: number
  networkOutages: number
  fullOutages: number
  ongoing: boolean
  ongoingSince?: number
  totalDowntimeSec: number
  networkDowntimeSec: number
  fullDowntimeSec: number
  avgDurationSec: number
  maxDurationSec: number
  lastOutageAt?: number
  lastOutageKind?: string
}

export interface AvailabilityEvent {
  id: number
  nodeId: number
  nodeCode: string
  nodeName: string
  nodeFlag: string
  startedAt: number
  endedAt: number | null
  durationSec: number
  kind: 'network' | 'full' | 'unknown'
  ongoing: boolean
  agentLostAt?: number
  agentUptime?: number
}

export interface AvailabilityReport {
  range: string
  bucket: number
  from: number
  to: number
  summary: AvailabilitySummary
  timeline: AvailabilityBucket[]
  nodes: NodeAvailability[]
  events: AvailabilityEvent[]
}

// ---- доступы конкретной ноды ----

interface NodeAccessExtraRef {
  kind: 'balancer' | 'cascade'
  label: string
}

export interface NodeAccessRuleRef {
  kind: 'xray_template' | 'template_inbound' | 'profile' | 'node_inbound' | NodeAccessExtraRef['kind']
  label: string
}

export interface NodeAccessGroup {
  id: number
  name: string
  usersCount: number
  direct: boolean
  viaAll: boolean
  excluded?: boolean
  inherited?: NodeAccessRuleRef[]
  hasAccess: boolean
}

export interface NodeDirectUser {
  grantId: number
  userId: number
  username: string
  status: 'active' | 'disabled' | 'limited' | 'expired'
  expireAt: number | null
  active: boolean
}

export interface NodeAccessUser {
  id: number
  username: string
  status: 'active' | 'disabled' | 'limited' | 'expired'
  onlineAt: number | null
  groups: number[]
  directGrantId: number
  directExpireAt: number | null
  directActive: boolean
  via?: NodeAccessExtraRef[]
}

export interface NodeAccessView {
  nodeId: number
  groups: NodeAccessGroup[]
  directUsers: NodeDirectUser[]
  users: NodeAccessUser[]
  totalUsers: number
  filteredUsers: number
  activeUsers: number
}

// ---- интеграции: API-токены и вебхуки ----

export interface ApiToken {
  id: number
  name: string
  prefix: string
  scopes: string[]
  cidrs: string[]
  rateLimit: number
  expiresAt: number | null
  createdBy: string
  createdAt: number
  lastUsedAt: number | null
  lastUsedIp: string
  uses: number
  revokedAt: number | null
  state: 'active' | 'expired' | 'revoked'
}

export interface Webhook {
  id: number
  name: string
  url: string
  events: string[]
  enabled: boolean
  allowPrivate: boolean
  fails: number
  offReason: string
  createdAt: number
  lastAt: number | null
  lastStatus: number
  secretHint: string
  secret?: string // только сразу после создания и смены
}

export interface Delivery {
  id: number
  eventId: number
  type: string
  state: 'pending' | 'ok' | 'failed'
  attempts: number
  nextAt: number
  createdAt: number
  status: number
  error: string
  tookMs: number
  body: string
}

export interface Integrations {
  baseUrl: string
  specUrl: string
  scopes: string[]
  events: string[]
  defaultRate: number
  tokens: ApiToken[]
  webhooks: Webhook[]
  headers: { signature: string; timestamp: string; event: string; delivery: string }
}

export type APIToken = ApiToken

export interface RotateTokenResult {
  token: ApiToken
  secret: string
}

export interface RetryFailedDeliveriesResult {
  ok: true
  requeued: number
}

// ---- шаблоны Xray (config.json + правила портов) и конфиги нод ----

export type PortRuleKind = 'direct' | 'nginx_tls' | 'reality_fallback' | 'cert' | 'open_port'

export interface PortRule {
  kind: PortRuleKind
  inboundTag?: string
  port?: number
  proto?: 'tcp' | 'udp' | 'both' | ''
  domain?: string
  serverNames?: string[]
  path?: string
  decoy?: string
  nginxLocation?: string
  nginxServer?: string
  note?: string
}

export interface PortNeed {
  port: number
  proto: string
  reason: string
  auto: boolean
}

export interface NodeNeeds {
  needsDomain: boolean
  domains?: string[]
  ports?: PortNeed[]
  sysctl?: string[]
}

export interface RuleProblem {
  index: number
  field?: string
  message: string
}

export interface TemplateInboundSummary {
  tag: string
  protocol: string
  network: string
  security: string
  port: number
  listen: string
  inboundJson: string
  ports: PortRule[]
}

export interface TemplateNodeStatus {
  nodeId: number
  nodeCode: string
  nodeName: string
  flag: string
  appliedVersion: number
  latestVersion: number
  outdated: boolean
  modified: boolean
  combined?: boolean
}

export interface XrayTemplateInfo {
  id: string
  title: string
  summary: string
  configJson: string
  ports: PortRule[]
  client: ProfileClient
  needs: NodeNeeds
  tokens: string[]
  inbounds: TemplateInboundSummary[]
  version: number
  builtin: boolean
  overridden: boolean
  nodesTotal: number
  nodesOutdated: number
  nodesModified: number
  nodes: TemplateNodeStatus[]
  warnings?: string[]
  updatedAt: number
}

export interface XrayTemplateCheckResult {
  ok: boolean
  error?: string
  tested?: boolean
  needs?: NodeNeeds
  tokens?: string[]
  inbounds?: TemplateInboundSummary[]
  sampleXray?: string
  sampleNginx?: string
  warnings?: string[]
  ruleProblems?: RuleProblem[]
}

export interface ExtractedClient {
  id: string
  email?: string
  flow?: string
  inboundTag?: string
}

export interface AnalyzedConfig {
  configJson: string
  ports: PortRule[]
  needs: NodeNeeds
  clients?: ExtractedClient[]
  notes?: string[]
  warnings?: string[]
}

export interface PreviewInboundEndpoint {
  nodeInboundId?: number
  tag: string
  protocol: string
  network: string
  security: string
  address: string
  port: number
  sni?: string
  path?: string
  remark: string
  enabled: boolean
  hidden: boolean
  sampleLink?: string
  hostOverrides?: Record<string, any>
  listenAddressId?: number
  egressAddressId?: number
  portOverride?: number
  hasRealityKey?: boolean
}

export interface RemovedInboundWarning {
  id: number
  tag: string
  cascades?: string[]
  balancers?: string[]
}

export interface NodeConfigPreviewResult {
  templateId?: string
  templateTitle?: string
  templateVersion?: number
  nodeDomain: string
  configJson: string
  previousConfig?: string
  ports: PortRule[]
  needs: NodeNeeds
  checklist: WizardCheck[]
  compiledXray: string
  compiledNginx: string
  inbounds: PreviewInboundEndpoint[]
  internalInbounds?: string[]
  addedTags?: string[]
  keptTags?: string[]
  removedInbounds?: RemovedInboundWarning[]
  extractedClients?: ExtractedClient[]
  notes?: string[]
  ruleProblems?: RuleProblem[]
  problems?: string[]
}

export interface NodeXrayConfigDetail {
  nodeId: number
  hasConfig: boolean
  nodeDomain: string
  configJson: string
  ports: PortRule[]
  client: ProfileClient
  templateId?: string
  templateTitle?: string
  templateIds?: string[]
  templateTitles?: string[]
  templateVersion?: number
  latestTemplateVersion?: number
  templateOutdated: boolean
  modified: boolean
  needs: NodeNeeds
  tokens: string[]
  checklist: WizardCheck[]
  inbounds: PreviewInboundEndpoint[]
  internalInbounds?: string[]
  compiledXray: string
  compiledNginx: string
  problems?: string[]
  revision: string
  appliedRevision: string
  lastError: string
}

export interface FleetUpdateNodeDiff {
  nodeId: number
  nodeCode: string
  nodeName: string
  flag: string
  appliedVersion: number
  latestVersion: number
  outdated: boolean
  modified: boolean
  oldConfigJson: string
  newConfigJson: string
  oldPorts: PortRule[]
  newPorts: PortRule[]
}

export interface FleetUpdatePreview {
  templateId: string
  templateTitle: string
  latestVersion: number
  nodes: FleetUpdateNodeDiff[]
}

export interface FleetUpdateResult {
  updated: string[]
  skipped: string[]
}

export interface MigrationStatus {
  active: boolean
  expiresAt?: number
  keepRemoteNodes?: boolean
  includeCerts?: boolean
  pulledAt?: number
  committedAt?: number
  newIp?: string
}

export interface MigrationTokenResponse {
  token: string
  status: MigrationStatus
  url: string
  ip?: string
}

export interface BackupInfo {
  installCommand: string
  backupEncrypted: boolean
  remoteNodes: number
  mode?: 'aio' | 'panel'
  domain: string
  localDomain?: string
  subDomain?: string
  webDomain?: string
  webUrl?: string
  hasCerts?: boolean
  migration?: MigrationStatus
}

export type VycheckMode = 'min' | 'med' | 'full'
export type VycheckFamily = 'both' | 'v4' | 'v6'
export type VycheckState = '' | 'queued' | 'downloading' | 'running' | 'done' | 'error' | 'canceled' | 'offline' | 'unsupported'

export interface VycheckFinding {
  id: string
  severity: 'info' | 'warn' | 'alert' | string
  title: string
  detail: string
  hint?: string
}

export interface VycheckIdentity {
  ip: string
  masked_ip?: string
  ptr?: string
  asn?: number
  as_name?: string
  as_country?: string
  bgp_prefix?: string
  nat_detected: boolean
  local_ip?: string
}

export interface VycheckGoogleSignal {
  id: string
  name: string
  country?: string
  detail?: string
  error?: string
}

export interface VycheckGoogleGeo {
  primary_country?: string
  sub_region?: string
  ggc_iata?: string
  ggc_country?: string
  ggc_city?: string
  ggc_prefix?: string
  drift_detected: boolean
  drift_from?: string
  drift_to?: string
  drift_note?: string
  signals?: VycheckGoogleSignal[]
}

export interface VycheckGeoEntry {
  id: string
  name: string
  group: string
  country?: string
  detail?: string
}

export interface VycheckGeoConsensus {
  country?: string
  total_answered: number
  agree_count: number
  agreement_pct: number
  matches_expected?: boolean
  outliers?: VycheckGeoEntry[]
  entries?: VycheckGeoEntry[]
}

export interface VycheckRiskSource {
  name: string
  score: number
  type?: string
  detail?: string
}

export interface VycheckDNSBL {
  checked: number
  clean: number
  listed: number
  listed_zones?: string[]
}

export interface VycheckReputation {
  space_type: string
  double_isp: boolean
  asn_type?: string
  company_type?: string
  risk_score: number
  risk_level: string
  flags?: string[]
  operator?: string
  sources?: VycheckRiskSource[]
  dnsbl?: VycheckDNSBL
}

export interface VycheckServiceResult {
  id: string
  name: string
  category: string
  state: 'available' | 'restricted' | 'blocked' | 'challenged' | 'error' | string
  region?: string
  detail?: string
}

export interface VycheckCheburcheck {
  reachable: boolean
  blocked: boolean
  rkn_listed: boolean
  blocked_subnets?: string[]
  cdn_restricted?: string[]
  whitelisted: boolean
  complaints_30d: number
  scanner_verdicts?: string[]
}

export interface VycheckRUProbe {
  source: string
  role: string
  city?: string
  network: string
  asn?: number
  state: string
  rtt_ms?: number
}

export interface VycheckRUAccess {
  ssh_port: number
  ssh_port_source: string
  local_ssh_open: boolean
  ssh_banner?: string
  verdict: string
  summary: string
  eu_control_ok: boolean
  ru_total: number
  ru_open: number
  cheburcheck: VycheckCheburcheck
  subnet_status?: string
  probes?: VycheckRUProbe[]
}

export interface VycheckMTRHop {
  ttl: number
  address?: string
  asn?: number
  as_name?: string
  as_country?: string
  best_ms?: number
  avg_ms?: number
  jitter_ms?: number
  loss_pct: number
  responded: boolean
}

export interface VycheckMTRTarget {
  id: string
  name: string
  group: string
  host: string
  resolved_ip?: string
  method: string
  verdict: string
  score: number
  rtt_ms: number
  excess_ms: number
  jitter_ms: number
  loss_pct: number
  hop_count: number
  transits?: string[]
  note?: string
  hops?: VycheckMTRHop[]
}

export interface VycheckMTRSummary {
  method: string
  path_visible: boolean
  capability_hint?: string
  score: number
  floor_ms: number
  median_rtt_ms: number
  direct_count: number
  peered_count: number
  transit_count: number
  detour_count: number
  unreachable_count: number
  targets?: VycheckMTRTarget[]
}

export interface VycheckStackReport {
  family: string
  online: boolean
  identity: VycheckIdentity
  google_geo: VycheckGoogleGeo
  geo: VycheckGeoConsensus
  reputation?: VycheckReputation
  ru_access?: VycheckRUAccess
  services?: VycheckServiceResult[]
  mtr?: VycheckMTRSummary
}

export interface VycheckDNSResult {
  id: string
  name: string
  family: string
  address: string
  udp_ms_min: number
  udp_ms_avg: number
  jitter_ms: number
  loss_pct: number
  tcp_dot_ms?: number
  reachable: boolean
}

export interface VycheckKernelAudit {
  congestion_control: string
  available_congestion_controls?: string[]
  default_qdisc: string
  bbr_enabled: boolean
  fq_enabled: boolean
  rmem_max: number
  wmem_max: number
  udp_buffers_optimal: boolean
  ipv4_forwarding: boolean
  ipv6_forwarding: boolean
  primary_iface?: string
  mtu?: number
  port25_outbound?: string
  bbr_command_hint?: string
  udp_buf_command_hint?: string
}

export interface VycheckSpeedNode {
  id: string
  name: string
  region_group: string
  location: string
  protocol: string
  server_used: string
  download_mbps: number
  upload_mbps: number
  rtt_ms: number
  retransmits: number
  status: string
  error?: string
}

export interface VycheckSpeedReport {
  nodes?: VycheckSpeedNode[]
  diagnostic?: string
}

export interface VycheckSysInfo {
  cpu_model: string
  cpu_cores: number
  cpu_mhz?: number
  cpu_cache?: string
  aes_hardware: boolean
  avx2: boolean
  pmull: boolean
  crypto_flags?: string[]
  virtualization: string
  os: string
  kernel: string
  arch: string
  uptime_sec: number
  load_avg?: string
  ram_total_bytes: number
  ram_avail_bytes: number
  swap_total_bytes: number
  swap_used_bytes: number
  disk_total_bytes: number
  disk_free_bytes: number
}

export interface VycheckDiskBlock {
  block_size: string
  mode: string
  read_mbps: number
  write_mbps: number
  total_mbps: number
  read_iops: number
  write_iops: number
  total_iops: number
  avg_lat_ms: number
}

export interface VycheckHWBench {
  cpu_single_events_sec: number
  cpu_multi_events_sec: number
  cpu_scaling_ratio: number
  cpu_steal_pct: number
  cgroup_quota_pct?: number
  estimated_core_pct: number
  cpu_allocation_grade: string
  reference_baseline: string
  aes128_gcm_single_gbps: number
  aes128_gcm_multi_gbps: number
  chacha20_single_gbps: number
  chacha20_multi_gbps: number
  ram_read_mbps: number
  ram_write_mbps: number
  disk_mechanism: string
  disk_blocks?: VycheckDiskBlock[]
  disk_skipped_reason?: string
}

export interface VycheckReport {
  schema_version: string
  version: string
  mode: VycheckMode | string
  lang: string
  started_at: string
  duration_ms: number
  expected_country?: string
  interface?: string
  findings?: VycheckFinding[]
  kernel_net?: VycheckKernelAudit
  ipv4?: VycheckStackReport
  ipv6?: VycheckStackReport
  dns_ping?: VycheckDNSResult[]
  speedtest?: VycheckSpeedReport
  sysinfo?: VycheckSysInfo
  hwbench?: VycheckHWBench
}

export interface VycheckNodeRow {
  nodeId: number
  code: string
  name: string
  flag: string
  country: string
  primaryIp?: string
  local: boolean
  manual: boolean
  enabled: boolean
  online: boolean
  supported: boolean
  included: boolean
  state?: VycheckState
  stage?: string
  startedAt?: number
  finishedAt?: number
  vycheckVersion?: string
  error?: string
  report?: VycheckReport
}

export interface VycheckBatchView {
  runId: string
  mode: VycheckMode | string
  family: VycheckFamily | string
  lang: string
  running: boolean
  startedAt?: number
  finishedAt?: number
  timeoutSec: number
  nodes: VycheckNodeRow[]
}



