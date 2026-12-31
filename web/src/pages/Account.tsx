import { FormEvent, useState } from 'react'
import { BotConfig, del, get, post, put, SessionInfo, WebSessionsResponse } from '../api'
import { ago, fmtVersion } from '../format'
import { Badge, CopyField, Field, Icon, Info, Loading, Switch, useAction, useConfirm, useLoad } from '../ui'
import { t, Trans } from '../i18n'

const methodNames: Record<string, string> = { password: t('account.password'), link: t('account.link_from_the_bot'), telegram: 'Telegram' }

// Браузер и система из User-Agent: «Chrome · Windows».
function browser(ua: string): string {
  const l = ua.toLowerCase()
  const pick = (pairs: [string, string][]) => pairs.find(([k]) => l.includes(k))?.[1] || ''
  const b = pick([['telegram', 'Telegram'], ['edg/', 'Edge'], ['opr/', 'Opera'], ['yabrowser', t('account.yandex')], ['firefox', 'Firefox'], ['chrome', 'Chrome'], ['safari', 'Safari']])
  const o = pick([['android', 'Android'], ['iphone', 'iPhone'], ['ipad', 'iPad'], ['windows', 'Windows'], ['mac os', 'macOS'], ['linux', 'Linux']])
  return [b, o].filter(Boolean).join(' · ') || ua.slice(0, 60) || t('common.unknown')
}

function Sessions({
  data,
  error,
  reload,
  onModeChanged,
}: {
  data: WebSessionsResponse | null
  error: string | null
  reload: () => void
  onModeChanged: () => void
}) {
  const bot = useLoad(() => get<BotConfig>('bot'), [], 30000, 'bot')
  const act = useAction()
  const confirm = useConfirm()
  if (!data) return <div className="card card-pad"><Loading error={error} /></div>
  const others = data.sessions.filter((s) => !s.current).length
  const botPaused = !!(bot.data?.paused || bot.data?.status?.paused)
  const botRunning = !!(bot.data?.hasToken && bot.data.status.running && !botPaused)
  const botAdmins = bot.data?.admins?.length ?? 0
  const miniappReason: 'paused' | 'not_running' | 'no_admins' | null =
    data.hasBot && bot.data
      ? (botPaused ? 'paused' : !botRunning ? 'not_running' : botAdmins === 0 ? 'no_admins' : null)
      : null
  const tgLink = <a href="#/telegram">{t('account.open_telegram_settings')}</a>

  return (
    <>
      <div className="card">
        <div className="card-head">
          <div><h3>{t('account.sessions')}</h3><div className="card-sub">{t('account.where_the_panel_is_signed')}</div></div>
          <button className="btn sm" disabled={others === 0} onClick={async () => {
            if (await confirm(t('account.end_other_sessions_this_browser', { others }), t('account.end'))) act(() => post('sessions/end-others'), t('account.other_sessions_ended')).then(reload)
          }}>{t('account.end_the_others')}</button>
        </div>
        <div className="table-wrap">
          <table className="table">
            <tbody>
              {data.sessions.map((s) => {
                const who = s.actorLabel || s.actor
                return (
                  <tr key={s.id}>
                    <td>
                      <div>{browser(s.userAgent)} {s.current && <Badge color="green">{t('account.this_browser')}</Badge>}</div>
                      <div className="small muted"><Trans k="account.sign_in" v={{ v: methodNames[s.method] || s.method, v2: who ? ` · ${who}` : '' }} /></div>
                    </td>
                    <td className="mono small">{s.ip}</td>
                    <td className="small text-2 nowrap"><Trans k="account.activity" v={{ v: ago(s.lastSeenAt) }} /></td>
                    <td style={{ width: 50 }}>
                      {!s.current && <button className="btn ghost icon sm" title={t('account.end')} onClick={() => act(() => del(`sessions/${s.id}`), t('account.session_ended')).then(reload)}><Icon name="close" /></button>}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      </div>
      <div className="card card-pad">
        <div style={{ marginBottom: 10 }}>{t('account.how_to_sign_in')}
          <Info>
            {data.loginMode === 'password' && t('account.login_and_password_form_links')}
            {data.loginMode === 'link' && <Trans k="account.no_password_a_one_time" />}
            {data.loginMode === 'miniapp' && <Trans k="account.telegram_mini_app_only_the" />}
          </Info>
        </div>
        <div className="seg" style={{ marginBottom: 10, flexWrap: 'wrap' }}>
          {([['password', t('account.login_and_password')], ['link', t('account.link_only')], ['miniapp', t('account.telegram_only')]] as const).map(([m, label]) => (
            <button key={m} className={data.loginMode === m ? 'on' : ''} disabled={m === 'miniapp' && (!data.hasBot || miniappReason !== null)} onClick={async () => {
              if (m === data.loginMode) return
              const text = m === 'miniapp'
                ? t('account.the_panel_will_open_only')
                : m === 'link' ? t('account.the_login_form_disappears_you')
                : t('account.bring_back_sign_in_with')
              if (!(await confirm(text, t('common.change')))) return
              const r = await act(() => put('account/login-mode', { mode: m, sessionPaths: false }), t('account.sign_in_mode_changed'))
              if (r !== undefined) {
                reload()
                onModeChanged()
              }
            }}>{label}</button>
          ))}
        </div>
        {!data.hasBot && <div className="help muted small">{t('account.telegram_only_becomes_available')}</div>}
        {miniappReason && (
          <div className="alert amber small" style={{ marginTop: 8 }}>
            {miniappReason === 'paused' && <Trans k="account.miniapp_bot_paused" v={{ link: tgLink }} />}
            {miniappReason === 'not_running' && <Trans k="account.miniapp_bot_not_running" v={{ link: tgLink }} />}
            {miniappReason === 'no_admins' && <Trans k="account.miniapp_no_admins" v={{ link: tgLink }} />}
          </div>
        )}
        {data.loginMode === 'link' && (
          <div className="row between" style={{ flexWrap: 'nowrap', marginTop: 14 }}>
            <div>
              <div>{t('account.random_address_for_every_session')}{' '}<Info>{t('account.the_panel_has_no_permanent')}</Info></div>
            </div>
            <Switch checked={data.sessionPaths} onChange={(on) => act(() => put('account/login-mode', { mode: 'link', sessionPaths: on }), on ? t('account.random_addresses_are_on') : t('account.random_addresses_are_off')).then(reload)} />
          </div>
        )}
      </div>
    </>
  )
}

export function Account() {
  const session = useLoad(() => get<SessionInfo>('session'), [], 0, 'session')
  const sessions = useLoad(() => get<WebSessionsResponse>('sessions'), [], 30000, 'sessions')
  const [current, setCurrent] = useState('')
  const [login, setLogin] = useState('')
  const [password, setPassword] = useState('')
  const [result, setResult] = useState<{ login: string; password: string } | null>(null)
  const act = useAction()

  if (!session.data) return <Loading error={session.error} />

  const initialLogin = session.data.login
  const loginTrimmed = login.trim()
  const loginChanged = loginTrimmed !== '' && loginTrimmed !== initialLogin
  const loginMode = sessions.data?.loginMode || session.data.loginMode || 'password'
  const passwordLoginOff = loginMode !== 'password'
  const canSave = Boolean(current) && (password.length === 0 || password.length >= 8) && (password.length > 0 || loginChanged)

  const submit = async (generate: boolean) => {
    const loginOnly = !generate && password.length === 0 && loginChanged
    // POST /api/account treats an empty password as "generate a new random password",
    // so when changing only the login we resend the verified current password to keep it intact.
    const nextPassword = generate ? '' : (loginOnly ? current : password)
    const r = await act(
      () => post<{ login: string; password: string }>('account', { current, login: loginTrimmed, password: nextPassword, generate }),
      loginOnly ? t('account.login_changed') : t('account.sign_in_details_changed'),
    )
    if (r) {
      if (loginOnly) {
        setResult(null)
        setLogin('')
      } else {
        setResult(r)
      }
      setCurrent('')
      setPassword('')
      session.reload()
    }
  }

  const credentialsForm = (
    <form onSubmit={(e: FormEvent) => { e.preventDefault(); if (canSave) void submit(false) }}>
      <Field label={t('account.current_password')}><input className="input" type="password" autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} /></Field>
      <Field label={t('account.new_login')} help={t('account.empty_keep_the_current_one')}><input className="input" autoComplete="username" value={login} onChange={(e) => setLogin(e.target.value)} placeholder={initialLogin} /></Field>
      <Field label={t('account.new_password')} help={t('account.at_least_8_characters_or')}><input className="input" type="password" autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} /></Field>
      <div className="row">
        <button className="btn primary" disabled={!canSave}>{t('common.save')}</button>
        <button type="button" className="btn pink" disabled={!current} onClick={() => submit(true)}>{t('account.generate_password')}</button>
      </div>
      {result && (
        <div className="alert green" style={{ marginTop: 14 }}><Trans k="account.done_login_password" v={{ login: result.login }} /><div style={{ marginTop: 8 }}><CopyField value={result.password} /></div>
          <div className="small" style={{ marginTop: 8 }}>{t('account.save_it_it_is_shown')}</div>
        </div>
      )}
      <p className="muted small" style={{ marginBottom: 0 }}><Trans k="account.forgot_the_password_on_the" /></p>
    </form>
  )

  return (
    <div className="settings-grid">
      <div className="settings-col">
        <div className="card card-pad">
          <div className="kv">
            <div className="k">{t('common.login')}</div><div>{session.data.login}</div>
            <div className="k">{t('account.panel_address')}</div><div>{session.data.webUrl ? <CopyField value={session.data.webUrl} /> : <span className="muted">{t('account.no_domain_set')}</span>}</div>
            <div className="k">{t('account.version')}</div><div className="mono">{fmtVersion(session.data.version)}</div>
          </div>
        </div>
        <div className="card">
          <div className="card-head">
            <h3>{t('account.change_login_or_password')}</h3>
            {passwordLoginOff && <Badge color="amber">{t('account.password_login_disabled')}</Badge>}
          </div>
          <div className="card-pad">
            {passwordLoginOff ? (
              <details className="form-section" style={{ borderTop: 0, margin: 0 }}>
                <summary>{t('account.change_credentials_anyway')}</summary>
                <div className="form-section-body" style={{ paddingLeft: 0 }}>
                  {credentialsForm}
                </div>
              </details>
            ) : credentialsForm}
          </div>
        </div>
      </div>
      <div className="settings-col">
        <Sessions data={sessions.data} error={sessions.error} reload={sessions.reload} onModeChanged={session.reload} />
      </div>
    </div>
  )
}
