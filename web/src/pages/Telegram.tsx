import { FormEvent, useEffect, useMemo, useState } from 'react'
import { BotConfig, del, get, post, put, SessionInfo } from '../api'
import { dateTime } from '../format'
import { Badge, CopyField, Field, Icon, Info, Loading, Select, Switch, useAction, useConfirm, useLoad } from '../ui'
import { setTelegramFullscreen } from '../telegram'
import { t, Trans } from '../i18n'

const FALLBACK_ZONES = [
  'UTC',
  'Europe/Moscow', 'Europe/Kaliningrad', 'Europe/Samara', 'Europe/Volgograd',
  'Asia/Yekaterinburg', 'Asia/Omsk', 'Asia/Novosibirsk', 'Asia/Barnaul',
  'Asia/Krasnoyarsk', 'Asia/Irkutsk', 'Asia/Yakutsk', 'Asia/Vladivostok', 'Asia/Magadan', 'Asia/Kamchatka',
  'Europe/Minsk', 'Europe/Kyiv', 'Europe/Chisinau', 'Europe/Riga', 'Europe/Tallinn', 'Europe/Vilnius',
  'Europe/Warsaw', 'Europe/Prague', 'Europe/Berlin', 'Europe/Amsterdam', 'Europe/Paris', 'Europe/London',
  'Europe/Helsinki', 'Europe/Stockholm', 'Europe/Istanbul', 'Europe/Belgrade', 'Europe/Vienna', 'Europe/Zurich',
  'Asia/Almaty', 'Asia/Tashkent', 'Asia/Tbilisi', 'Asia/Yerevan', 'Asia/Baku', 'Asia/Dubai',
  'Asia/Bangkok', 'Asia/Singapore', 'Asia/Tokyo', 'Asia/Seoul', 'Asia/Shanghai',
  'America/New_York', 'America/Chicago', 'America/Denver', 'America/Los_Angeles', 'America/Toronto', 'America/Sao_Paulo',
  'Australia/Sydney',
]

function getAllTimeZones(): string[] {
  try {
    const fn = (Intl as unknown as { supportedValuesOf?: (key: string) => string[] }).supportedValuesOf
    const list = fn?.('timeZone')
    if (Array.isArray(list) && list.length > 0) {
      return list.includes('UTC') ? list : ['UTC', ...list]
    }
  } catch { /* older runtime */ }
  return FALLBACK_ZONES
}

function detectBrowserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || ''
  } catch {
    return ''
  }
}

const QUIET_RE = /^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$/

export function Telegram() {
  const info = useLoad(() => get<BotConfig>('bot'), [], 10000, 'bot')
  const session = useLoad(() => get<SessionInfo>('session'), [], 0, 'session')
  const [token, setToken] = useState('')
  const [backupPw, setBackupPw] = useState('')
  const [code, setCode] = useState<{ code: string; minutes: number; link?: string; username?: string } | null>(null)
  const [alertDelayVal, setAlertDelayVal] = useState('')
  const [alertDelayErr, setAlertDelayErr] = useState('')
  const [quietVal, setQuietVal] = useState('')
  const [quietErr, setQuietErr] = useState('')
  const [sendingTest, setSendingTest] = useState(false)
  const act = useAction()
  const confirm = useConfirm()

  const allZones = useMemo(getAllTimeZones, [])
  const browserTz = useMemo(detectBrowserTimeZone, [])

  const serverAlertDelay = info.data?.alertDelay
  useEffect(() => {
    if (serverAlertDelay !== undefined) {
      setAlertDelayVal(serverAlertDelay)
      setAlertDelayErr('')
    }
  }, [serverAlertDelay])

  const serverQuietHours = info.data?.quietHours
  useEffect(() => {
    if (serverQuietHours !== undefined) {
      setQuietVal(serverQuietHours)
      setQuietErr('')
    }
  }, [serverQuietHours])

  if (!info.data) return <Loading error={info.error} />
  const d = info.data
  const save = async (body: Record<string, unknown>, ok = t('common.saved')) => {
    const r = await act(() => put<BotConfig>('bot', body), ok)
    if (r) info.setData(r)
    return r
  }
  const st = d.status
  const paused = !!(d.paused || st.paused)
  const loginMode = session.data?.loginMode || 'password'
  const needsBotForLogin = loginMode === 'miniapp' || loginMode === 'link'
  const zones = allZones.includes(d.timezone) ? allZones : [d.timezone, ...allZones]
  const quietSaved = d.quietHours || ''
  const quietDirty = quietVal.trim() !== quietSaved

  const commitAlertDelay = async () => {
    const v = alertDelayVal.trim()
    if (v === d.alertDelay) {
      setAlertDelayErr('')
      return
    }
    if (!/^\d+$/.test(v) || Number(v) < 0 || Number(v) > 3600) {
      setAlertDelayErr(t('telegram.alert_delay_invalid'))
      return
    }
    setAlertDelayErr('')
    const r = await save({ alertDelay: Number(v) })
    if (r) setAlertDelayVal(r.alertDelay)
  }

  const commitQuietHours = async (raw: string) => {
    const v = raw.trim()
    if (v === quietSaved) {
      setQuietErr('')
      return
    }
    if (v !== '' && !QUIET_RE.test(v)) {
      setQuietErr(t('telegram.quiet_hours_invalid'))
      return
    }
    setQuietErr('')
    const r = await save({ quietHours: v })
    if (r) setQuietVal(r.quietHours || '')
  }

  const sendTest = async () => {
    setSendingTest(true)
    try {
      await act(() => post('bot/test'), t('telegram.test_notification_sent'))
    } finally {
      setSendingTest(false)
    }
  }

  return (
    <div className="settings-grid">
      <div className="settings-col">
      <div className="card">
        <div className="card-head">
          <div>
            <h3>{t('telegram.bot')}{' '}<Info>{t('telegram.user_management_passwordless')}</Info></h3>
          </div>
          {!d.hasToken ? <Badge>{t('telegram.not_set_up')}</Badge> : paused ? <Badge color="amber" dot>{t('telegram.paused')}</Badge> : st.running ? <Badge color="green" dot>@{st.username}</Badge> : st.error ? <Badge color="pink" dot>{t('common.error')}</Badge> : <Badge color="amber" dot>{t('telegram.starting')}</Badge>}
        </div>
        <div className="card-pad">
          {st.error && <div className="alert pink" style={{ marginBottom: 14 }}>{st.error}</div>}
          {d.hasToken && paused && (
            <div className="alert amber" style={{ marginBottom: 14 }}>
              <div>{t('telegram.paused_notice')}</div>
              <div className="row" style={{ marginTop: 10 }}>
                <button type="button" className="btn sm primary" onClick={() => save({ paused: false }, t('telegram.resumed'))}>
                  {t('telegram.resume')}
                </button>
              </div>
            </div>
          )}
          {!d.hasToken && (
            <ol className="list-plain small text-2" style={{ marginTop: 0 }}>
              <li><Trans k="telegram.in_telegram_open_newbot_the" v={{ v: <a href="https://t.me/BotFather" target="_blank" rel="noreferrer">@BotFather</a> }} /></li>
              <li><Trans k="telegram.copy_the_token_that_looks" /></li>
              <li>{t('telegram.then_link_your_account_with')}</li>
            </ol>
          )}
          <form className="input-row" onSubmit={async (e: FormEvent) => {
            e.preventDefault()
            if (await save({ token }, t('telegram.token_saved_the_bot_will'))) setToken('')
          }}>
            <input className="input mono" type="password" autoComplete="off" value={token} onChange={(e) => setToken(e.target.value)}
              placeholder={d.hasToken ? t('telegram.token_is_set_paste_a') : '123456789:AA…'} />
            <button className="btn primary" disabled={!token.trim()}>{t('common.save')}</button>
            {d.hasToken && !paused && (
              <button type="button" className="btn" onClick={async () => {
                if (needsBotForLogin && !(await confirm(t('telegram.pause_login_mode_warn'), t('telegram.pause')))) return
                await save({ paused: true }, t('telegram.paused_toast'))
              }}>{t('telegram.pause')}</button>
            )}
            {d.hasToken && <button type="button" className="btn danger" onClick={async () => {
              const msg = needsBotForLogin ? t('telegram.turn_off_login_mode_warn') : t('telegram.turn_the_bot_off_notifications')
              if (await confirm(msg, t('telegram.turn_off'))) save({ token: '' }, t('telegram.bot_turned_off'))
            }}>{t('telegram.turn_off')}</button>}
          </form>
        </div>
      </div>

      <div className="card">
        <div className="card-head">
          <div>
            <h3>{t('telegram.administrators')}</h3>
            <div className="card-sub">{t('telegram.all_have_full_rights_the')}</div>
          </div>
          <button className="btn sm" disabled={!d.hasToken} onClick={async () => {
            const r = await act(() => post<{ code: string; minutes: number; link?: string; username?: string }>('bot/code'))
            if (r) setCode(r)
          }}><Icon name="plus" />{' '}{t('telegram.link_an_account')}</button>
        </div>
        <div className="card-pad">
          {code && (
            <div className="alert green" style={{ marginBottom: 14 }}>
              {code.link ? <>{t('telegram.press_open_bot_in_the')}</> : <>{t('telegram.send_the_bot_a_message')}</>}
              <div className="row" style={{ marginTop: 10 }}>
                {code.link && <a className="btn primary" href={code.link} target="_blank" rel="noreferrer"><Icon name="telegram" />{' '}{t('telegram.open_bot')}</a>}
                <div className="grow" style={{ minWidth: 'min(200px, 100%)' }}><CopyField value={`/start ${code.code}`} /></div>
              </div>
              <div className="small" style={{ marginTop: 8 }}><Trans k="telegram.the_code_is_single_use" v={{ minutes: code.minutes }} /></div>
            </div>
          )}
          {d.admins.length === 0 ? <div className="muted small">{t('telegram.nobody_yet_a_linked_account')}</div> : (
            <div className="table-wrap">
              <table className="table">
                <tbody>
                  {d.admins.map((a) => (
                    <tr key={a.id}>
                      <td><b>{a.name || a.id}</b> {a.username && <span className="muted">@{a.username}</span>}<div className="small muted mono">id {a.id}</div></td>
                      <td className="small muted nowrap"><Trans k="telegram.since" v={{ v: dateTime(a.boundAt) }} /></td>
                      <td style={{ width: 40 }}>
                        <button className="btn ghost icon sm" title={t('common.unlink')} onClick={async () => {
                          const isLastLocked = needsBotForLogin && d.admins.length <= 1
                          const text = isLastLocked
                            ? <Trans k="telegram.unlink_last_admin_warn" v={{ v: a.name || a.id }} />
                            : <Trans k="telegram.unlink_the_bot_will_stop" v={{ v: a.name || a.id }} />
                          if (await confirm(text, t('common.unlink')))
                            act(() => del(`bot/admins/${a.id}`), t('telegram.unlinked')).then(() => info.reload())
                        }}><Icon name="trash" /></button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {needsBotForLogin && d.admins.length <= 1 && (
            <div className="alert amber small" style={{ marginTop: 12 }}>{t('telegram.last_admin_login_hint')}</div>
          )}
        </div>
      </div>

      <div className="card">
        <div className="card-head">
          <h3>{t('telegram.notifications_card')}</h3>
          <button
            type="button"
            className="btn sm"
            disabled={!st.running || d.admins.length === 0 || sendingTest}
            onClick={sendTest}
          >
            <Icon name="telegram" />{' '}{t('telegram.send_test_notification')}
          </button>
        </div>
        <div className="card-pad">
          <div className="field">
            <div className="row between" style={{ flexWrap: 'nowrap' }}>
              <label style={{ margin: 0 }}>{t('telegram.bot_lang')}</label>
              <div className="seg sm">
                <button type="button" className={(d.botLang || 'ru') === 'ru' ? 'on' : ''} onClick={() => save({ botLang: 'ru' })}>Русский</button>
                <button type="button" className={d.botLang === 'en' ? 'on' : ''} onClick={() => save({ botLang: 'en' })}>English</button>
              </div>
            </div>
          </div>

          <Field label={t('telegram.quiet_hours')} help={quietErr ? <span className="pink-text">{quietErr}</span> : t('telegram.quiet_hours_help')}>
            <div className="input-row">
              <input
                className="input mono"
                value={quietVal}
                placeholder="23:00-08:00"
                onChange={(e) => { setQuietVal(e.target.value); if (quietErr) setQuietErr('') }}
                onBlur={() => commitQuietHours(quietVal)}
                onKeyDown={(e) => e.key === 'Enter' && commitQuietHours(quietVal)}
              />
              {quietDirty && (
                <button type="button" className="btn primary sm" onClick={() => commitQuietHours(quietVal)}>{t('common.save')}</button>
              )}
            </div>
            <div className="row" style={{ gap: 6, marginTop: 6 }}>
              {(['23:00-08:00', '00:00-08:00', ''] as const).map((preset) => {
                const active = quietSaved === preset
                return (
                  <button
                    key={preset || 'off'}
                    type="button"
                    className={'chip-btn' + (active ? ' on' : '')}
                    onClick={() => { setQuietVal(preset); setQuietErr(''); void save({ quietHours: preset }) }}
                  >
                    {preset || t('telegram.quiet_hours_off')}
                  </button>
                )
              })}
            </div>
          </Field>

          <label className="check" style={{ marginBottom: 14 }}>
            <input
              type="checkbox"
              checked={d.quietCritical !== false}
              onChange={(e) => save({ quietCritical: e.target.checked })}
            />
            <span>{t('telegram.quiet_critical')}</span>
          </label>

          <div className="label" style={{ marginBottom: 8 }}>{t('telegram.notify_categories')}</div>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div className="row between" style={{ flexWrap: 'nowrap' }}>
              <span className="small">{t('telegram.notify_apply')}</span>
              <Switch checked={d.notifyApply !== false} onChange={(v) => save({ notifyApply: v })} />
            </div>
            <div className="row between" style={{ flexWrap: 'nowrap' }}>
              <span className="small">{t('telegram.notify_login')}</span>
              <Switch checked={d.notifyLogin !== false} onChange={(v) => save({ notifyLogin: v })} />
            </div>
            <div className="row between" style={{ flexWrap: 'nowrap', paddingLeft: 14, opacity: d.notifyLogin === false ? 0.5 : 1 }}>
              <span className="small text-2">{t('telegram.notify_login_self')}</span>
              <Switch checked={Boolean(d.notifyLoginSelf)} disabled={d.notifyLogin === false} onChange={(v) => save({ notifyLoginSelf: v })} />
            </div>
            <div className="row between" style={{ flexWrap: 'nowrap' }}>
              <span className="small">{t('telegram.notify_ip_limit')}</span>
              <Switch checked={d.notifyIpLimit !== false} onChange={(v) => save({ notifyIpLimit: v })} />
            </div>
            <div className="row between" style={{ flexWrap: 'nowrap' }}>
              <span className="small">{t('telegram.notify_billing')}</span>
              <Switch checked={d.notifyBilling !== false} onChange={(v) => save({ notifyBilling: v })} />
            </div>
            <div className="row between" style={{ flexWrap: 'nowrap' }}>
              <span className="small">{t('telegram.notify_integrations')}</span>
              <Switch checked={d.notifyIntegrations !== false} onChange={(v) => save({ notifyIntegrations: v })} />
            </div>
          </div>
        </div>
      </div>
      </div>

      <div className="settings-col">
      <div className="card">
        <div className="card-head"><div><h3>{t('telegram.backups')}{' '}<Info><Trans k="telegram.an_archive_the_panel_database" /></Info></h3><div className="card-sub"><Trans k="telegram.the_last_7_nightly_ones" /></div></div></div>
        <div className="card-pad">
          <div className="grid2">
            <Field label={t('telegram.every_day_at')} help={t('telegram.empty_do_not_send')}>
              <input className="input" type="time" defaultValue={d.backupTime === 'off' ? '' : d.backupTime}
                onBlur={(e) => { if ((e.target.value || 'off') !== d.backupTime) save({ backupTime: e.target.value }) }} />
            </Field>
            <Field label={t('telegram.time_zone')} info={t('telegram.for_the_schedule_and_the')}>
              <div className="input-row">
                <Select className="input" searchable value={d.timezone} onChange={(e) => save({ timezone: e.target.value })}>
                  {zones.map((z) => <option key={z} value={z}>{z}</option>)}
                </Select>
                {browserTz && (
                  <button
                    type="button"
                    className="btn ghost sm"
                    disabled={browserTz === d.timezone}
                    title={browserTz}
                    onClick={() => save({ timezone: browserTz })}
                  >
                    {t('telegram.use_browser_tz')}
                  </button>
                )}
              </div>
            </Field>
          </div>
          <Field label={t('telegram.encrypt_backups_with_a_password')} help={d.backupEncrypted ? t('telegram.on_a_backup_cannot_be') : t('common.optional')}
            info={t('telegram.with_a_password_backups_telegram')}>
            <div className="row">
              <input className="input" type="password" autoComplete="new-password" placeholder={d.backupEncrypted ? t('telegram.new_password') : t('telegram.at_least_8_characters')}
                value={backupPw} onChange={(e) => setBackupPw(e.target.value)} />
              <button className="btn" disabled={backupPw.length < 8}
                onClick={async () => { if (await save({ backupPassword: backupPw }, t('telegram.backups_are_encrypted'))) setBackupPw('') }}>
                {d.backupEncrypted ? t('common.change') : t('telegram.turn_on')}
              </button>
              {d.backupEncrypted && (
                <button className="btn ghost" onClick={async () => {
                  if (await confirm(t('telegram.disable_backup_encryption_confirm'), t('telegram.turn_off'))) {
                    save({ backupPassword: '' }, t('telegram.backup_encryption_is_off'))
                  }
                }}>{t('telegram.turn_off')}</button>
              )}
            </div>
          </Field>
          <div className="row">
            <button className="btn" disabled={!st.running || d.admins.length === 0} onClick={() => act(() => post('bot/backup'), t('telegram.backup_sent_to_telegram'))}>
              <Icon name="telegram" />{' '}{t('telegram.send_a_backup_now')}</button>
            <a className="btn" href="api/backup" download><Icon name="refresh" />{' '}{t('telegram.download_a_backup')}</a>
          </div>
          <div className="small pink-text" style={{ marginTop: 10 }}>{t('telegram.a_backup_holds_the_keys')}</div>
        </div>
      </div>

      <div className="card">
        <div className="card-head"><h3>{t('telegram.summary_and_sign_in')}</h3></div>
        <div className="card-pad">
          <Field label={t('telegram.daily_summary_at')} help={t('telegram.empty_do_not_send_right')} info={t('telegram.traffic_active_users_whose')}>
            <input className="input" style={{ maxWidth: 160 }} type="time" defaultValue={d.summaryTime === 'off' ? '' : d.summaryTime}
              onBlur={(e) => { if ((e.target.value || 'off') !== d.summaryTime) save({ summaryTime: e.target.value }) }} />
          </Field>
          <div className="field" style={{ marginTop: 14 }}>
            <div className="row between" style={{ flexWrap: 'nowrap' }}>
              <div>
                <div>{t('telegram.miniapp_fullscreen')}</div>
                <div className="help" style={{ padding: 0, marginTop: 2 }}>{t('telegram.miniapp_fullscreen_help')}</div>
              </div>
              <Switch checked={!!d.miniAppFullscreen} onChange={(v) => {
                save({ miniAppFullscreen: v }).then((ok) => { if (ok) setTelegramFullscreen(v) })
              }} />
            </div>
          </div>
          <div className="muted small">{t('telegram.sign_in_messages_and_the')}{' '}<Info>
              <p>{t('telegram.the_bot_writes_about_every')}</p>
              <p>{t('telegram.the_panel_button_next_to')}</p>
            </Info>
          </div>
        </div>
      </div>

      <div className="card">
        <div className="card-head"><h3>{t('telegram.node_notifications')}</h3></div>
        <div className="card-pad">
          <div className="field">
            <div className="row between" style={{ flexWrap: 'nowrap' }}>
              <div>
                <div>{t('telegram.report_when_a_node_is')}{' '}<Info>{t('telegram.one_message_per_outage_it')}</Info></div>
              </div>
              <Switch checked={d.alerts} onChange={(v) => save({ alerts: v })} />
            </div>
          </div>
          <Field
            label={t('telegram.after_how_many_seconds_without')}
            help={alertDelayErr ? <span className="pink-text">{alertDelayErr}</span> : undefined}
            info={t('telegram.short_node_restarts_will_not')}
          >
            <input
              className="input mono"
              style={{ maxWidth: 160 }}
              inputMode="numeric"
              value={alertDelayVal}
              onChange={(e) => {
                const next = e.target.value
                setAlertDelayVal(next)
                const v = next.trim()
                if (v === '') setAlertDelayErr(t('telegram.alert_delay_invalid'))
                else if (!/^\d+$/.test(v) || Number(v) > 3600) setAlertDelayErr(t('telegram.alert_delay_invalid'))
                else setAlertDelayErr('')
              }}
              onBlur={commitAlertDelay}
              onKeyDown={(e) => e.key === 'Enter' && commitAlertDelay()}
            />
          </Field>
        </div>
      </div>
      </div>
    </div>
  )
}
