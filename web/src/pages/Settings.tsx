import { useCallback, useEffect, useRef, useState } from 'react'
import { BackupInfo, del, get, MigrationStatus, MigrationTokenResponse, Network, NetRole, post, put, Setting, UpdateInfo } from '../api'
import { getCacheEntry, invalidateCache, setCacheEntry } from '../cache'
import { dateTime, fmtVersion } from '../format'
import { useDemo, useEngineer } from '../mode'
import { PortCheckStatus, PortSettingKey, usePortCheck } from '../portcheck'
import { useUnsavedChanges } from '../unsaved'
import { LogTarget, UpdateChip, UpdateLog, useCheckUpdates, useRunUpdate, useUpdates } from '../updates'
import { Badge, CopyField, Field, Icon, Info, Loading, Modal, Select, Switch, useAction, useConfirm, useLoad, useToast } from '../ui'
import { t, Trans } from '../i18n'
import { applyTheme, loadTheme, themes } from '../theme'

const REPO_URL = 'https://github.com/vyto4ka/vynel'
const DEFAULT_INSTALL_CMD = 'bash <(curl -fsSL https://github.com/vyto4ka/vynel/releases/latest/download/install.sh)'

export function Settings() {
  const settings = useLoad(() => get<Setting[]>('settings'), [], 0, { cacheKey: 'settings', staleTimeMs: 30000 })
  const network = useLoad(() => get<Network>('network'), [], 0, { cacheKey: 'network', staleTimeMs: 5 * 60 * 1000 })
  const backupInfo = useLoad(() => get<BackupInfo>('backup/info'), [], 0, { cacheKey: 'backup:info', staleTimeMs: 30000 })
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const [portBlocked, setPortBlocked] = useState<Record<string, boolean>>({})
  const [savingAll, setSavingAll] = useState(false)
  const act = useAction()
  const confirm = useConfirm()
  const toast = useToast()

  const setDraft = useCallback((key: string, val: string, initial: string) => {
    setDrafts((prev) => {
      if (val === initial) {
        if (!(key in prev)) return prev
        const next = { ...prev }
        delete next[key]
        return next
      }
      return { ...prev, [key]: val }
    })
  }, [])

  const clearDraft = useCallback((key: string) => {
    setDrafts((prev) => {
      if (!(key in prev)) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
  }, [])

  const setRowPortBlocked = useCallback((key: string, blocked: boolean) => {
    setPortBlocked((prev) => (prev[key] === blocked ? prev : { ...prev, [key]: blocked }))
  }, [])

  const data = settings.data || []
  const dirtySettings = data.filter((s) => s.key in drafts && drafts[s.key] !== (s.value ?? ''))
  const dirtyCount = dirtySettings.length
  const anyPortBlocked = dirtySettings.some((s) => portBlocked[s.key])
  useUnsavedChanges(dirtyCount > 0)

  if (!settings.data) return <Loading error={settings.error} />

  const saveAll = async () => {
    if (savingAll || dirtyCount === 0 || anyPortBlocked) return
    if (dirtySettings.some((s) => s.movesPanel) && !(await confirm(t('settings.the_panel_will_move_to_2'), t('common.change'), false))) return
    setSavingAll(true)
    const ordered = [...dirtySettings].sort((a, b) => Number(Boolean(a.movesPanel)) - Number(Boolean(b.movesPanel)))
    const savedKeys: string[] = []
    let touchedPort = false
    let redirectUrl = ''
    try {
      for (const s of ordered) {
        const r = await act(() => put<{ webUrl: string }>('settings', { key: s.key, value: drafts[s.key] }))
        if (r === undefined) break
        savedKeys.push(s.key)
        if (s.key === 'sub.port' || s.key === 'web.port') touchedPort = true
        if (s.movesPanel && r.webUrl) redirectUrl = r.webUrl
      }
      if (savedKeys.length > 0) {
        setDrafts((prev) => {
          const next = { ...prev }
          savedKeys.forEach((k) => { delete next[k] })
          return next
        })
        if (touchedPort) invalidateCache(['subscription', 'settings', 'network'])
        toast(t('settings.saved_all', { n: savedKeys.length }))
        if (redirectUrl && redirectUrl !== location.origin + location.pathname) {
          location.href = redirectUrl + '#/settings'
          return
        }
        settings.reload()
      }
    } finally {
      setSavingAll(false)
    }
  }

  const sections = [...new Set(data.map((s) => s.section))]
  const leftSections = sections.filter((_, i) => i % 2 === 0)
  const rightSections = sections.filter((_, i) => i % 2 === 1)
  const hasLocalNode = !!network.data?.nodes?.some((n) => n.local)
  const renderSection = (sec: string) => (
    <div key={sec} className="card">
      <div className="card-head"><h3>{sec}</h3></div>
      <div className="card-pad">
        {data.filter((s) => s.section === sec).map((s) => (
          <SettingRow
            key={s.key}
            s={s}
            draftValue={s.key in drafts ? drafts[s.key] : undefined}
            onDraftChange={setDraft}
            onPortBlockedChange={setRowPortBlocked}
            hasLocalNode={hasLocalNode}
            onSaved={() => { clearDraft(s.key); settings.reload() }}
          />
        ))}
      </div>
    </div>
  )
  return (
    <div className="settings-grid">
      <div className="settings-col">
        <ThemeCard />
        <Stealth settings={data} />
        {leftSections.map(renderSection)}
      </div>
      <div className="settings-col">
        <BackupCard info={backupInfo.data} settings={data} onReload={backupInfo.reload} />
        <NetworkCard data={network.data} error={network.error} reload={network.reload} />
        {rightSections.map(renderSection)}
      </div>
      <div className="settings-full">
        <AboutCard />
      </div>
      {dirtyCount >= 2 && (
        <div
          className="settings-full"
          style={{
            position: 'sticky',
            bottom: 16,
            zIndex: 22,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 12,
            flexWrap: 'wrap',
            padding: '10px 16px',
            borderRadius: 'var(--shape-md)',
            background: 'var(--container-highest)',
            border: '1px solid color-mix(in srgb, var(--warning) 45%, var(--outline-variant))',
            boxShadow: 'var(--elev-3)',
          }}
        >
          <span className="amber-text" style={{ fontWeight: 500 }}>
            {t('settings.unsaved_changes_count', { n: dirtyCount })}
          </span>
          <div className="row" style={{ gap: 8 }}>
            <button type="button" className="btn ghost sm" disabled={savingAll} onClick={() => setDrafts({})}>
              {t('common.revert')}
            </button>
            <button type="button" className="btn primary sm" disabled={savingAll || anyPortBlocked} onClick={saveAll}>
              {savingAll ? <span className="spinner" /> : null}
              {t('settings.save_all')}
            </button>
          </div>
        </div>
      )}
    </div>
  )
}

const value = (all: Setting[], key: string) => {
  const s = all.find((x) => x.key === key)
  return s ? (s.set ? s.value ?? '' : s.default ?? '') : ''
}

// ThemeCard — the panel palette. Меняется сразу и без перезагрузки; сохраняется в браузере,
// как режим интерфейса и язык. Catppuccin — https://github.com/catppuccin/catppuccin (MIT).
function ThemeCard() {
  const [theme, setTheme] = useState(loadTheme)
  return (
    <div className="card">
      <div className="card-head">
        <div><h3>{t('settings.theme')}</h3><div className="card-sub">{t('settings.theme_sub')}</div></div>
      </div>
      <div className="card-pad">
        <div className="seg" role="group" aria-label={t('settings.theme')}>
          {themes.map((x) => (
            <button key={x.id} className={theme === x.id ? 'on' : ''} onClick={() => { setTheme(x.id); applyTheme(x.id) }}>{x.name}</button>
          ))}
        </div>
      </div>
    </div>
  )
}

// Сводка скрытия (docs/STEALTH.md §1) и быстрый переезд панели на случайный порт и путь.
function Stealth({ settings }: { settings: Setting[] }) {
  const act = useAction()
  const confirm = useConfirm()
  const webPort = value(settings, 'web.port')
  const subPort = value(settings, 'sub.port') || '443'
  const ownPort = webPort !== '' && webPort !== subPort
  const pageOn = value(settings, 'sub.page_enabled') !== 'false'
  const pwOn = value(settings, 'web.password_login') !== 'false'
  const items: [boolean, string, string][] = [
    [true, t('settings.secret_path'), t('settings.everything_outside_the_path')],
    [ownPort, t('settings.own_panel_port'), ownPort ? `:${webPort}` : t('settings.on_the_shared', { subPort })],
    [!pageOn, t('settings.subscription_page_hidden'), pageOn ? t('settings.a_browser_sees_the_subscription') : t('settings.a_browser_sees_the_decoy')],
    [!pwOn, t('settings.sign_in_only_through_telegram'), pwOn ? t('settings.login_form_is_on') : t('settings.login_form_is_off')],
  ]
  const run = async () => {
    if (!(await confirm(t('settings.the_panel_will_move_to'), t('settings.move'), false))) return
    const r = await act(() => post<{ webUrl: string }>('settings/stealth', { port: true, path: true }), t('settings.the_panel_has_moved'))
    if (r?.webUrl) location.href = r.webUrl + '#/settings'
  }
  return (
    <div className="card">
      <div className="card-head">
        <div><h3>{t('settings.hiding')}</h3><div className="card-sub">{t('settings.what_a_stranger_who_found')}</div></div>
        <button className="btn sm" onClick={run}>{t('settings.random_port_and_new_path')}</button>
      </div>
      <div className="card-pad stealth-grid">
        {items.map(([on, title, sub]) => (
          <div key={title} className={'stealth-item' + (on ? ' on' : '')}>
            <span className="dot" />
            <div><div>{title}</div><div className="muted small">{sub}</div></div>
          </div>
        ))}
      </div>
    </div>
  )
}

function safeBackupHost(s: string): string {
  return s.replace(/[^A-Za-z0-9._-]/g, '').slice(0, 128).replace(/^[._-]+|[._-]+$/g, '')
}

function shellQuote(s: string): string {
  return "'" + s.replace(/'/g, "'\\''") + "'"
}

function fmtShortTime(unixSec?: number): string {
  if (!unixSec) return ''
  return new Date(unixSec * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
}

function BackupCard({ info, settings, onReload }: { info: BackupInfo | null; settings: Setting[]; onReload: () => void }) {
  const act = useAction()
  const [tab, setTab] = useState<'pull' | 'file'>('pull')
  const [migration, setMigration] = useState(true)
  const [keepNodes, setKeepNodes] = useState(true)
  const [includeCerts, setIncludeCerts] = useState(true)
  const [changeDomains, setChangeDomains] = useState(false)
  const [newDomain, setNewDomain] = useState('')
  const [newSubDomain, setNewSubDomain] = useState('')
  const [newWebDomain, setNewWebDomain] = useState('')
  const [sourceUrl, setSourceUrl] = useState('')
  const [issuedToken, setIssuedToken] = useState<string>('')
  const [migState, setMigState] = useState<MigrationStatus | null>(null)

  const liveStatus = migState ?? info?.migration ?? null
  const isAIO = info?.mode === 'aio'
  const remoteNodes = info?.remoteNodes || 0
  const hasCerts = info?.hasCerts !== false
  const rawDomain = info?.domain || value(settings, 'sub.domain') || value(settings, 'web.domain')
  const dom = safeBackupHost(rawDomain)
  const prefix = migration ? 'vynel-migration' : 'vynel-backup'
  const ext = info?.backupEncrypted ? '.tar.gz.age' : '.tar.gz'
  const pattern = `${prefix}${dom ? '-' + dom : ''}-*${ext}`
  const installCmd = (info?.installCommand || DEFAULT_INSTALL_CMD).trim()

  const domainFlags: string[] = []
  if (changeDomains) {
    if (newDomain.trim()) domainFlags.push(`--domain ${shellQuote(newDomain.trim())}`)
    if (newSubDomain.trim()) domainFlags.push(`--sub-domain ${shellQuote(newSubDomain.trim())}`)
    if (newWebDomain.trim()) domainFlags.push(`--web-domain ${shellQuote(newWebDomain.trim())}`)
  }
  const extraFlags = domainFlags.length > 0 ? ' ' + domainFlags.join(' ') : ''
  const restoreCmd = `${installCmd} --restore /root/${pattern}${extraFlags}`
  const pullCmd = issuedToken ? `${installCmd} --migrate-from ${shellQuote(issuedToken)}${extraFlags}` : ''

  const downloadParams = new URLSearchParams()
  if (migration) downloadParams.set('migration', '1')
  if (migration && keepNodes) downloadParams.set('keepNodes', '1')
  if (includeCerts && hasCerts) downloadParams.set('certs', '1')
  const downloadHref = 'api/backup' + (downloadParams.toString() ? `?${downloadParams.toString()}` : '')

  const issueToken = async () => {
    const r = await act(() => post<MigrationTokenResponse>('migrate/token', {
      keepRemoteNodes: keepNodes,
      includeCerts: includeCerts && hasCerts,
      url: sourceUrl.trim(),
    }), t('settings.backup_pull_issued'))
    if (r) {
      setIssuedToken(r.token)
      setMigState(r.status)
      onReload()
    }
  }

  const revokeToken = async () => {
    const r = await act(() => del('migrate/token'), t('settings.backup_pull_revoked'))
    if (r) {
      setIssuedToken('')
      setMigState({ active: false })
      onReload()
    }
  }

  const renderDomainOverrides = () => (
    <div className="field" style={{ marginTop: 12 }}>
      <div className="row between" style={{ flexWrap: 'nowrap', gap: 12 }}>
        <div style={{ minWidth: 0 }}>
          <div>{t('settings.backup_change_domains')}</div>
          <div className="help muted small" style={{ marginTop: 4 }}>{t('settings.backup_change_domains_hint')}</div>
        </div>
        <Switch checked={changeDomains} onChange={setChangeDomains} />
      </div>
      {changeDomains && (
        <div style={{ display: 'grid', gap: 8, marginTop: 10 }}>
          <Field label={isAIO ? t('settings.backup_new_node_domain') : t('settings.backup_new_panel_domain')}>
            <input className="input mono" value={newDomain} onChange={(e) => setNewDomain(e.target.value)}
              placeholder={info?.localDomain || info?.webDomain || info?.domain || 'new.example.com'} />
          </Field>
          <Field label={t('settings.backup_new_sub_domain')}>
            <input className="input mono" value={newSubDomain} onChange={(e) => setNewSubDomain(e.target.value)}
              placeholder={info?.subDomain || info?.domain || 'sub.example.com'} />
          </Field>
          {isAIO && (
            <Field label={t('settings.backup_new_web_domain')}>
              <input className="input mono" value={newWebDomain} onChange={(e) => setNewWebDomain(e.target.value)}
                placeholder={info?.webDomain || ''} />
            </Field>
          )}
          {tab === 'pull' && (
            <Field label={t('settings.backup_source_url')}>
              <input className="input mono" value={sourceUrl} onChange={(e) => setSourceUrl(e.target.value)}
                placeholder={info?.webUrl || 'https://panel.example.com/secret/'} />
            </Field>
          )}
        </div>
      )}
    </div>
  )

  return (
    <div className="card">
      <div className="card-head">
        <div>
          <h3>{t('settings.backup_title')}</h3>
          <div className="card-sub">{t('settings.backup_sub')}</div>
        </div>
        {tab === 'file' && info?.backupEncrypted && <Badge color="green">{t('settings.backup_encrypted_badge')}</Badge>}
        {tab === 'pull' && liveStatus?.active && <Badge color="green" dot>{fmtShortTime(liveStatus.expiresAt)}</Badge>}
      </div>
      <div className="card-pad">
        <div className="seg" role="tablist" style={{ marginBottom: 14 }}>
          <button type="button" className={tab === 'pull' ? 'on' : ''} onClick={() => setTab('pull')}>{t('settings.backup_tab_pull')}</button>
          <button type="button" className={tab === 'file' ? 'on' : ''} onClick={() => setTab('file')}>{t('settings.backup_tab_file')}</button>
        </div>

        {tab === 'file' && (
          <div className="field">
            <div className="row between" style={{ flexWrap: 'nowrap', gap: 12 }}>
              <div style={{ minWidth: 0 }}>
                <div>{t('settings.backup_migration_mode')}</div>
                <div className="help muted small" style={{ marginTop: 4 }}>
                  {migration ? t('settings.backup_migration_hint') : t('settings.backup_full_hint')}
                </div>
              </div>
              <Switch checked={migration} onChange={setMigration} />
            </div>
          </div>
        )}

        {(tab === 'pull' || migration) && (
          <div className="field" style={{ marginTop: tab === 'file' ? 12 : 0 }}>
            <div className="row between" style={{ flexWrap: 'nowrap', gap: 12 }}>
              <div style={{ minWidth: 0 }}>
                <div>{t('settings.backup_keep_nodes')}</div>
                <div className="help muted small" style={{ marginTop: 4 }}>
                  {keepNodes ? t('settings.backup_keep_nodes_hint') : t('settings.backup_drop_nodes_hint')}
                </div>
              </div>
              <Switch checked={keepNodes} onChange={setKeepNodes} />
            </div>
          </div>
        )}

        <div className="field" style={{ marginTop: 12 }}>
          <div className="row between" style={{ flexWrap: 'nowrap', gap: 12 }}>
            <div style={{ minWidth: 0 }}>
              <div>{t('settings.backup_include_certs')}</div>
              <div className="help muted small" style={{ marginTop: 4 }}>
                {hasCerts ? t('settings.backup_include_certs_hint') : t('settings.backup_no_certs_hint')}
              </div>
            </div>
            <Switch checked={includeCerts && hasCerts} onChange={setIncludeCerts} disabled={!hasCerts} />
          </div>
        </div>

        {renderDomainOverrides()}

        {tab === 'pull' ? (
          <>
            <div className="row" style={{ marginTop: 14, gap: 10 }}>
              <button type="button" className="btn primary" onClick={issueToken}>
                <Icon name="refresh" />{' '}{issuedToken || liveStatus?.active ? t('settings.backup_pull_regenerate') : t('settings.backup_pull_generate')}
              </button>
              {liveStatus?.active && (
                <button type="button" className="btn ghost" onClick={revokeToken}>{t('settings.backup_pull_revoke')}</button>
              )}
              {remoteNodes > 0 && (
                <span className="muted small" style={{ fontVariantNumeric: 'tabular-nums' }}>
                  {keepNodes ? t('settings.backup_remote_nodes_kept', { n: remoteNodes }) : t('settings.backup_remote_nodes_skipped', { n: remoteNodes })}
                </span>
              )}
            </div>

            {liveStatus?.committedAt ? (
              <div className="alert green small" style={{ marginTop: 12 }}>
                {liveStatus.newIp
                  ? t('settings.backup_pull_status_committed', { time: dateTime(liveStatus.committedAt), ip: liveStatus.newIp })
                  : t('settings.backup_pull_status_committed_noip', { time: dateTime(liveStatus.committedAt) })}
              </div>
            ) : liveStatus?.active ? (
              <div className="muted small" style={{ marginTop: 10, fontVariantNumeric: 'tabular-nums' }}>
                {liveStatus.pulledAt
                  ? t('settings.backup_pull_status_pulled', { time: fmtShortTime(liveStatus.pulledAt) })
                  : t('settings.backup_pull_status_active', { time: fmtShortTime(liveStatus.expiresAt) })}
              </div>
            ) : null}

            {pullCmd && (
              <div style={{ marginTop: 14 }}>
                <Field label={t('settings.backup_pull_cmd_label')} help={t('settings.backup_pull_cmd_help')}>
                  <CopyField value={pullCmd} wrap />
                </Field>
              </div>
            )}
          </>
        ) : (
          <>
            <div className="row" style={{ marginTop: 14, gap: 12 }}>
              <a className="btn primary" href={downloadHref} download>
                <Icon name="download" />{' '}{migration ? t('settings.download_migration_backup') : t('settings.download_full_backup')}
              </a>
              {migration && remoteNodes > 0 && (
                <span className="muted small" style={{ fontVariantNumeric: 'tabular-nums' }}>
                  {keepNodes ? t('settings.backup_remote_nodes_kept', { n: remoteNodes }) : t('settings.backup_remote_nodes_skipped', { n: remoteNodes })}
                </span>
              )}
            </div>
            <div style={{ marginTop: 14 }}>
              <Field
                label={t('settings.backup_restore_cmd_label')}
                help={migration ? t('settings.backup_restore_cmd_migration_help') : t('settings.backup_restore_cmd_full_help')}
              >
                <CopyField value={restoreCmd} wrap />
              </Field>
            </div>
          </>
        )}
      </div>
    </div>
  )
}

const roleNames: Record<NetRole['kind'], string> = { panel: t('common.panel'), sub: t('settings.subscriptions'), gateway: t('settings.node_gateway'), inbound: t('settings.inbound'), egress: t('settings.outbound') }
const roleColors: Record<NetRole['kind'], string> = { panel: 'pink', sub: 'pink', gateway: 'amber', inbound: 'green', egress: '' }
const purposeNames = { sub: t('settings.subscriptions'), panel: t('common.panel'), node: t('common.node_2') }

function RoleChips({ roles }: { roles: NetRole[] }) {
  if (roles.length === 0) return <span className="muted small">{t('common.not_used')}</span>
  return <span className="badges">{roles.map((r, i) => <Badge key={i} color={roleColors[r.kind]}>{roleNames[r.kind]}{r.tag ? ` ${r.tag}` : ''}</Badge>)}</span>
}

function NetworkCard({ data, error, reload }: { data: Network | null; error: string | null; reload: () => void }) {
  const { demo } = useDemo()
  return (
    <div className="card">
      <div className="card-head">
        <div><h3>{t('settings.addresses_and_roles')}</h3><div className="card-sub">{t('settings.which_ip_serves_what_and')}</div></div>
        <button className="btn ghost sm" onClick={reload}>{t('settings.check_dns_again')}</button>
      </div>
      {!data ? <div className="card-pad net-skeleton"><Loading error={error} /></div> : (
        <div className="card-pad">
          {data.domains.length > 0 && (
            <div className="dns-list">
              {data.domains.map((d) => (
                <div key={d.name} className="dns-row">
                  <Badge color={d.ok ? 'green' : 'red'} dot>{d.ok ? t('settings.dns_is_fine') : d.error || t('common.error')}</Badge>
                  <span className="mono">{demo ? '•••' : d.name}</span>
                  <span className="muted small">{purposeNames[d.purpose]}{d.purpose === 'node' ? ` ${d.node}` : ''}</span>
                  <span className="small text-2" style={{ flex: '1 1 auto', textAlign: 'right' }}>
                    {d.resolved.length > 0 ? <>→{'\u00a0'}<span className="mono">{demo ? '•••' : d.resolved.join(', ')}</span></> : null}
                    {!d.ok && d.expected.length > 0 && <>{' '}<Trans k="settings.needs" v={{ join: demo ? '•••' : d.expected.join(t('settings.or')) }} /></>}
                  </span>
                </div>
              ))}
              <div className="muted small" style={{ marginTop: 6 }}>{t('settings.domain_behind_a_cdn')}{' '}<Info>{t('settings.a_domain_behind_a_cdn')}</Info></div>
            </div>
          )}
          {data.nodes.map((n) => (
            <div key={n.id} className="net-node">
              <div className="net-node-head">
                <a href={`#/nodes/${n.id}`}><b>{n.name}</b></a>{' '}
                <span className="muted mono small">{n.code}</span>{' '}
                {n.local && <Badge>{t('settings.panel_server')}</Badge>}
              </div>
              {n.allRoles.length > 0 && <div className="small text-2" style={{ margin: '4px 0 8px' }}>{t('settings.on_all_addresses')}{' '}<RoleChips roles={n.allRoles} /></div>}
              {n.addresses.length === 0 ? <div className="muted small">{t('settings.the_node_has_not_reported')}</div> : (
                <div className="table-wrap">
                  <table className="table compact">
                    <tbody>
                      {n.addresses.map((a) => (
                        <tr key={a.id}>
                          <td className="mono nowrap" style={{ width: 170 }}>{demo ? '•••' : a.ip}{a.primary && <span className="muted">{' '}{t('settings.primary')}</span>}</td>
                          <td className="small muted nowrap" style={{ width: 90 }}>{a.interface || '—'}{!a.onInterface && <div className="pink-text">{t('settings.not_on_the_interface')}</div>}</td>
                          <td><div className="row" style={{ gap: 4 }}><RoleChips roles={a.roles} /></div></td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          ))}
          <div className="muted small">{t('settings.where_addresses_are_chosen')}{' '}<Info>{t('settings.the_panel_and_subscriptions')}</Info></div>
        </div>
      )}
    </div>
  )
}

function SettingRow({
  s,
  draftValue,
  onDraftChange,
  onPortBlockedChange,
  hasLocalNode,
  onSaved,
}: {
  s: Setting
  draftValue: string | undefined
  onDraftChange: (key: string, val: string, initial: string) => void
  onPortBlockedChange: (key: string, blocked: boolean) => void
  hasLocalNode: boolean
  onSaved: () => void
}) {
  const initial = s.value ?? ''
  const val = draftValue ?? initial
  const [checkedPort, setCheckedPort] = useState(false)
  const eng = useEngineer()
  const act = useAction()
  const confirm = useConfirm()
  const dirty = val !== initial
  const effective = s.set ? initial : s.default ?? ''
  const ip = s.key === 'web.address' || s.key === 'sub.address'
  const decoyLink = s.key === 'web.decoy' || s.key === 'sub.decoy'
  const portKey: PortSettingKey | null = s.key === 'sub.port' || s.key === 'web.port' ? s.key : null
  const portCheck = usePortCheck(portKey ?? 'sub.port', val, !!portKey && (dirty || checkedPort))
  const portBlocked = !!portKey && dirty && (portCheck.checking || !!portCheck.error || !portCheck.result?.available)

  useEffect(() => {
    if (portKey) onPortBlockedChange(s.key, portBlocked)
  }, [portKey, s.key, portBlocked, onPortBlockedChange])

  const setValue = (next: string) => onDraftChange(s.key, next, initial)

  const save = async (v: string) => {
    if (portKey && portBlocked) return
    if (s.movesPanel && !(await confirm(t('settings.the_panel_will_move_to_2'), t('common.change'), false))) return
    const r = await act(() => put<{ webUrl: string }>('settings', { key: s.key, value: v }), t('common.saved'))
    if (r === undefined) return
    if (portKey) invalidateCache(['subscription', 'settings', 'network'])
    if (s.movesPanel && r.webUrl && r.webUrl !== location.origin + location.pathname) {
      location.href = r.webUrl + '#/settings'
      return
    }
    onSaved()
  }

  if (s.type === 'bool') {
    const on = effective === 'true'
    return (
      <div className="field">
        <div className="row between" style={{ flexWrap: 'nowrap' }}>
          <div style={{ minWidth: 0 }}>
            <div title={eng ? undefined : s.key}>
              {s.title}
              {eng && s.title !== s.key && <span className="muted mono small" style={{ marginLeft: 6, fontWeight: 400 }}>{s.key}</span>}
              {s.help && <Info>{s.help}</Info>}
            </div>
            {s.hint && <div className="help muted small">{s.hint}</div>}
          </div>
          <Switch checked={on} onChange={(v) => save(v ? 'true' : 'false')} />
        </div>
      </div>
    )
  }
  const defaultLabel = ip ? (s.key === 'web.address' ? t('settings.same_as_subscriptions') : t('common.all_addresses')) : t('common.default_2', { v: s.default ? ` (${s.default})` : '' })
  const label = s.title === s.key
    ? <span className="mono">{s.key}</span>
    : eng
      ? <><span>{s.title}</span><span className="muted mono" style={{ fontWeight: 400 }}>{s.key}</span></>
      : <span title={s.key}>{s.title}</span>
  const help = decoyLink ? (
    <>
      {s.hint ? <>{s.hint}{' '}</> : null}
      <Trans
        k={hasLocalNode ? 'settings.custom_decoy_in_panel_node' : 'settings.custom_decoy_in_nodes'}
        v={{ link: <a href={hasLocalNode ? '#/nodes/edit-local' : '#/nodes'}>{t(hasLocalNode ? 'settings.panel_node_settings' : 'common.nodes')}</a> }}
      />
    </>
  ) : s.hint
  return (
    <Field label={label} help={help} info={s.help}>
      <div className="input-row">
        {s.type === 'select' ? (
          <Select className="input" value={val} onChange={(e) => setValue(e.target.value)}>
            <option value="">{defaultLabel}</option>
            {s.options?.map((o) => <option key={o} value={o}>{o}</option>)}
          </Select>
        ) : (
          <input className={'input' + (portKey ? ' mono' : '')} value={val} inputMode={s.type === 'int' ? 'numeric' : undefined}
            style={portKey ? { fontVariantNumeric: 'tabular-nums' } : undefined}
            onChange={(e) => setValue(portKey ? e.target.value.replace(/[^\d]/g, '') : e.target.value)}
            placeholder={s.default ? t('common.default_3', { default: s.default }) : ''}
            onKeyDown={(e) => e.key === 'Enter' && dirty && !portBlocked && save(val)} />
        )}
        {portKey && (
          <button type="button" className="btn ghost" disabled={portCheck.checking}
            onClick={() => { setCheckedPort(true); portCheck.recheck() }}>
            {t('settings.port_check_btn')}
          </button>
        )}
        {dirty && <button className="btn primary" disabled={portBlocked} onClick={() => save(val)}>{t('common.save')}</button>}
        {dirty && <button className="btn ghost" onClick={() => { setValue(initial); setCheckedPort(false) }}>{t('common.cancel')}</button>}
      </div>
      {portKey && <PortCheckStatus state={portCheck} />}
    </Field>
  )
}

function cleanBranchRef(raw: string): string {
  let s = raw.trim()
  for (const prefix of ['https://github.com/', 'http://github.com/']) {
    if (s.startsWith(prefix)) {
      const idx = s.indexOf('/tree/')
      if (idx !== -1) s = s.slice(idx + 6).split('?')[0].split('#')[0]
      break
    }
  }
  if (s.startsWith('refs/heads/')) s = s.slice(11)
  return s.replace(/^\/+|\/+$/g, '').trim()
}

// Сведения о сборке панели, ссылки на исходный код и переключение канала обновлений (stable / dev).
function AboutCard() {
  const updates = useUpdates(60000)
  const checkUpd = useCheckUpdates()
  const [logTargets, setLogTargets] = useState<LogTarget[] | null>(null)
  const upd = useRunUpdate(updates.data, updates.reload, (targets) => setLogTargets(targets))
  const act = useAction()
  const confirm = useConfirm()
  const toast = useToast()

  const sess = getCacheEntry<{ version?: string; commit?: string }>('session')?.data
  const info = updates.data
  const version = info?.panel.version || sess?.version || ''
  const commit = info?.commit || sess?.commit || ''
  const curChannel: 'stable' | 'dev' = info?.channel || (info?.release?.startsWith('edge-') ? 'dev' : 'stable')
  const curRef = info?.ref || (info?.release?.startsWith('edge-') ? info.release.slice(5) : 'main')
  const isCustomBranch = curChannel === 'dev' && curRef !== 'main'

  const [customMode, setCustomMode] = useState(isCustomBranch)
  const [branch, setBranch] = useState(isCustomBranch ? curRef : '')
  const [switching, setSwitching] = useState(false)
  const [modalOpen, setModalOpen] = useState(false)
  const branchInputRef = useRef<HTMLInputElement | null>(null)
  const taps = useRef(0)
  const tapTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)

  useEffect(() => {
    if (curChannel === 'dev' && curRef !== 'main') {
      setCustomMode(true)
      setBranch(curRef)
    } else if (curChannel === 'stable' || curRef === 'main') {
      setCustomMode(false)
    }
  }, [curChannel, curRef])

  useEffect(() => () => {
    if (tapTimer.current) clearTimeout(tapTimer.current)
  }, [])

  const onVersionClick = () => {
    if (tapTimer.current) clearTimeout(tapTimer.current)
    taps.current += 1
    if (taps.current >= 5) {
      taps.current = 0
      setModalOpen(true)
      return
    }
    tapTimer.current = setTimeout(() => { taps.current = 0 }, 2000)
  }

  const switchChannel = async (channel: 'stable' | 'dev', ref: string): Promise<boolean> => {
    if (switching) return false
    const cleanRef = channel === 'dev' ? cleanBranchRef(ref) : ''
    if (channel === curChannel && (channel === 'stable' || cleanRef === curRef)) {
      if (channel === 'stable' || cleanRef === 'main') setCustomMode(false)
      else setBranch(cleanRef)
      return true
    }
    setSwitching(true)
    try {
      const next = await act(() => post<UpdateInfo>('updates/channel', { channel, ref: cleanRef }))
      if (!next) return false
      setCacheEntry('updates', next)
      if (channel === 'dev' && next.ref && next.ref !== 'main') setBranch(next.ref)
      toast(channel === 'stable'
        ? t('settings.channel_switched_stable')
        : t('settings.channel_switched_dev', { ref: next.ref || cleanRef }))
      if (next.checkError) toast(next.checkError, true)
      return true
    } finally {
      setSwitching(false)
    }
  }

  const runUpdateAll = async () => {
    if (!info) return
    const nodes = info.nodes.filter((n) => n.available)
    const what = [info.panel.available && t('common.panel'), nodes.length > 0 && t('common.nodes_count', { n: nodes.length })].filter(Boolean).join(t('updates.and'))
    if (await confirm(<><Trans k="updates.update_now_everything_updates" v={{ what }} /></>, t('updates.update_all'), false)) {
      upd.run('all')
    }
  }

  const updateFromBranch = async (targetRef: string) => {
    const cleanRef = cleanBranchRef(targetRef)
    if (!cleanRef || switching || upd.waiting) return
    const onlineNodes = (info?.nodes || []).filter((n) => n.online && !n.updating)
    const what = [t('common.panel'), onlineNodes.length > 0 && t('common.nodes_count', { n: onlineNodes.length })].filter(Boolean).join(t('updates.and'))
    if (!(await confirm(<><Trans k="settings.update_from_branch_confirm" v={{ ref: cleanRef, what }} /></>, t('settings.update_from_branch'), false))) {
      return
    }
    if (curChannel !== 'dev' || curRef !== cleanRef) {
      const ok = await switchChannel('dev', cleanRef)
      if (!ok) return
    }
    await upd.run('all', undefined, true)
  }

  const panelUpd = info?.panel
  const branchClean = cleanBranchRef(branch)
  const branchDirty = customMode && branchClean.length > 0 && (curChannel !== 'dev' || branchClean !== curRef)

  return (
    <>
      <div className="card">
        <div className="card-head">
          <div>
            <h3>{t('settings.about_title')}</h3>
            <div className="card-sub">{t('settings.about_sub')}</div>
          </div>
          <div className="row" style={{ gap: 8 }}>
            <button type="button" className="btn ghost sm" disabled={checkUpd.checking || switching} onClick={checkUpd.check}>
              {checkUpd.checking ? <span className="spinner" /> : <Icon name="refresh" size={15} />} {t('settings.check_updates')}
            </button>
            {(info?.count || 0) > 0 && !upd.waiting && (
              <button type="button" className="btn primary sm" onClick={runUpdateAll}>
                {t('updates.update_all')}
              </button>
            )}
          </div>
        </div>
        <div className="card-pad about-split">
          <div className="about-meta">
            <div className="selfhost-kv">
              <span className="k">{t('settings.about_version')}</span>
              <span className="mono" style={{ userSelect: 'none' }} onClick={onVersionClick}>{fmtVersion(version)}</span>
              {panelUpd?.state ? (
                <UpdateChip n={panelUpd} latest={info?.latest || ''} onLog={() => setLogTargets([{ id: 0, name: panelUpd.name || t('common.panel'), initial: panelUpd }])} />
              ) : panelUpd?.available && info?.latest ? (
                <Badge color="amber" dot>{t('settings.about_update_available', { latest: fmtVersion(info.latest) })}</Badge>
              ) : info?.latest ? (
                <Badge color="green" dot>{t('settings.about_up_to_date')}</Badge>
              ) : null}
            </div>
            {commit && (
              <div className="selfhost-kv">
                <span className="k">{t('settings.about_commit')}</span>
                <a className="about-link mono" href={`${REPO_URL}/commit/${encodeURIComponent(commit)}`} target="_blank" rel="noreferrer">
                  {commit.slice(0, 7)} <Icon name="external" size={13} />
                </a>
              </div>
            )}
            <div className="selfhost-kv">
              <span className="k">{t('settings.about_repo')}</span>
              <a className="about-link mono" href={REPO_URL} target="_blank" rel="noreferrer">
                vyto4ka/vynel <Icon name="external" size={13} />
              </a>
            </div>
          </div>

          <div className="about-channel">
            <div className="about-branch-row">
              <span className="muted small">{t('settings.update_channel')}</span>
              <div className="seg sm" role="group" aria-label={t('settings.update_channel')}>
                <button
                  type="button"
                  disabled={switching}
                  className={!customMode && curChannel === 'stable' ? 'on' : ''}
                  onClick={() => { setCustomMode(false); void switchChannel('stable', '') }}
                >
                  {t('settings.channel_stable')}
                </button>
                <button
                  type="button"
                  disabled={switching}
                  className={!customMode && curChannel === 'dev' && curRef === 'main' ? 'on' : ''}
                  onClick={() => { setCustomMode(false); void switchChannel('dev', 'main') }}
                >
                  {t('settings.channel_main')}
                </button>
                <button
                  type="button"
                  disabled={switching}
                  className={customMode ? 'on' : ''}
                  onClick={() => {
                    setCustomMode(true)
                    if (!branch && isCustomBranch) setBranch(curRef)
                    requestAnimationFrame(() => branchInputRef.current?.focus())
                  }}
                >
                  {isCustomBranch && !customMode ? curRef : t('settings.channel_branch')}
                </button>
              </div>
              {customMode && (
                <>
                  <input
                    ref={branchInputRef}
                    className="input mono"
                    value={branch}
                    placeholder={t('settings.branch_placeholder')}
                    onChange={(e) => setBranch(e.target.value)}
                    onKeyDown={(e) => e.key === 'Enter' && branchDirty && void switchChannel('dev', branchClean)}
                  />
                  {branchDirty && (
                    <button type="button" className="btn ghost sm" disabled={switching} onClick={() => void switchChannel('dev', branchClean)}>
                      {t('common.save')}
                    </button>
                  )}
                  {branchClean.length > 0 && !upd.waiting && (
                    <button
                      type="button"
                      className={branchDirty || (info?.count || 0) > 0 ? 'btn primary sm' : 'btn sm'}
                      disabled={switching}
                      onClick={() => void updateFromBranch(branchClean)}
                    >
                      {t('settings.update_from_branch')}
                    </button>
                  )}
                </>
              )}
            </div>
            <div className="muted small">
              {curChannel === 'stable'
                ? t('settings.channel_stable_hint')
                : t('settings.channel_dev_hint', { ref: curRef })}
            </div>
          </div>
        </div>
      </div>
      {logTargets && logTargets.length > 0 && (
        <UpdateLog id={logTargets[0].id} name={logTargets[0].name} targets={logTargets} onClose={() => { setLogTargets(null); updates.reload() }} />
      )}
      {modalOpen && (
        <Modal title="Чикенбурбе" onClose={() => setModalOpen(false)}>
          <img src="Чикенбурбе.png" alt="Чикенбурбе" style={{ width: '100%', display: 'block', borderRadius: 10 }} />
        </Modal>
      )}
    </>
  )
}

