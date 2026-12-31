import { FormEvent, isValidElement, ReactNode, useEffect, useState } from 'react'
import { get, post } from '../api'
import { copyText, Icon, Logo, useToast } from '../ui'
import { lang, languages, setLang, t, Trans } from '../i18n'

function nodeText(n: ReactNode): string {
  if (n == null || typeof n === 'boolean') return ''
  if (typeof n === 'string' || typeof n === 'number') return String(n)
  if (Array.isArray(n)) return n.map(nodeText).join('')
  if (isValidElement<{ children?: ReactNode }>(n)) return nodeText(n.props.children)
  return ''
}

function CopyCode({ children }: { children: ReactNode }) {
  const toast = useToast()
  const [copied, setCopied] = useState(false)
  const text = nodeText(children)
  const copy = () => {
    if (!text) return
    copyText(text).then(() => {
      setCopied(true)
      toast(t('ui.copied'))
      setTimeout(() => setCopied(false), 1600)
    })
  }
  return (
    <button
      type="button"
      title={t('ui.copy')}
      onClick={copy}
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        gap: 4,
        padding: '1px 5px',
        margin: '0 1px',
        border: '1px solid color-mix(in srgb, var(--outline-variant) 85%, transparent)',
        borderRadius: 5,
        background: 'var(--container-high)',
        color: 'var(--primary)',
        font: 'inherit',
        cursor: 'pointer',
        verticalAlign: 'baseline',
      }}
    >
      <code style={{ background: 'none', padding: 0, color: 'inherit' }}>{children}</code>
      <Icon name={copied ? 'check' : 'copy'} size={12} />
    </button>
  )
}

export function Login({ onLogin, error: initialError }: { onLogin: () => void; error?: string }) {
  const [login, setLogin] = useState('')
  const [password, setPassword] = useState('')
  const [showPwd, setShowPwd] = useState(false)
  const [error, setError] = useState(initialError || '')
  const [busy, setBusy] = useState(false)
  const [opts, setOpts] = useState<{ password: boolean; bot: string; mode?: string } | null>(null)
  const [optsError, setOptsError] = useState(false)
  const [optsRetry, setOptsRetry] = useState(0)
  const [, setLangTick] = useState(0)

  useEffect(() => {
    if (initialError) setError(initialError)
  }, [initialError])

  useEffect(() => {
    const ac = new AbortController()
    setOptsError(false)
    get<{ password: boolean; bot: string; mode?: string }>('login/options', ac.signal).then(
      (res) => { if (!ac.signal.aborted) { setOpts(res); setOptsError(false) } },
      () => { if (!ac.signal.aborted) { setOptsError(true); setOpts({ password: true, bot: '' }) } },
    )
    return () => ac.abort()
  }, [optsRetry])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await post('login', { login, password })
      onLogin()
    } catch (err: any) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  const cliTags = { code: (c: ReactNode) => <CopyCode>{c}</CopyCode> }

  return (
    <div className="login-wrap">
      <div className="card login">
        <div className="login-head">
          <div className="brand">
            <Logo size={32} />
            <div className="brand-name">vyn<span>el</span></div>
          </div>
          <div className="side-lang" title={t('main.language')}>
            {languages.map((l) => (
              <button key={l.code} type="button" className={lang() === l.code ? 'on' : ''} title={l.name}
                onClick={() => { if (lang() !== l.code) setLang(l.code).then(() => setLangTick((n) => n + 1)) }}>{l.short}</button>
            ))}
          </div>
        </div>
        <h2 className="login-title">{t('login.sign_in_to_the_panel')}</h2>
        {optsError && (
          <div className="alert amber alert-row" style={{ marginBottom: 14 }}>
            <span className="grow small">{t('login.options_load_error')}</span>
            <button type="button" className="btn sm" onClick={() => setOptsRetry((n) => n + 1)}>
              <Icon name="refresh" size={13} />{' '}{t('ui.retry')}
            </button>
          </div>
        )}
        {!opts ? (
          <div className="login-loading muted small">{t('common.loading')}</div>
        ) : !opts.password ? (
          <div className="login-body">
            {error && <div className="alert pink" style={{ marginBottom: 14 }}>{error}</div>}
            {opts.mode === 'miniapp' ? (
              <p className="text-2" style={{ marginTop: 0 }}>
                <Trans k="login.the_panel_opens_only_from" v={{ v: opts.bot && <> <a href={`https://t.me/${opts.bot}`} target="_blank" rel="noreferrer">@{opts.bot}</a></> }} />
              </p>
            ) : (
              <p className="text-2" style={{ marginTop: 0 }}>
                <Trans k="login.sign_in_by_one_time" v={{ v: opts.bot && <> <a href={`https://t.me/${opts.bot}`} target="_blank" rel="noreferrer">@{opts.bot}</a></> }} />
              </p>
            )}
            <div className="login-foot muted small">
              {opts.mode === 'miniapp'
                ? <Trans k="login.no_access_to_the_bot" tags={cliTags} />
                : <Trans k="login.without_the_bot_on_the" tags={cliTags} />}
            </div>
          </div>
        ) : (
          <form className="login-body" onSubmit={submit}>
            <div className="field">
              <label htmlFor="login">{t('common.login')}</label>
              <input id="login" className="input" autoComplete="username" autoFocus value={login} onChange={(e) => setLogin(e.target.value)} />
            </div>
            <div className="field">
              <label htmlFor="password">{t('login.password')}</label>
              <div style={{ position: 'relative' }}>
                <input
                  id="password"
                  className="input"
                  type={showPwd ? 'text' : 'password'}
                  autoComplete="current-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  style={{ paddingRight: 38 }}
                />
                <button
                  type="button"
                  className="btn ghost icon sm"
                  aria-label={showPwd ? t('login.hide_password') : t('login.show_password')}
                  title={showPwd ? t('login.hide_password') : t('login.show_password')}
                  onClick={() => setShowPwd((v) => !v)}
                  style={{ position: 'absolute', right: 4, top: '50%', transform: 'translateY(-50%)' }}
                >
                  <Icon name={showPwd ? 'eye-off' : 'eye'} size={16} />
                </button>
              </div>
            </div>
            {error && <div className="alert pink" style={{ marginBottom: 14 }}>{error}</div>}
            <button className="btn primary login-submit" disabled={busy || !login || !password}>
              {busy ? <span className="spinner" /> : <Icon name="key" size={16} />}
              {t('common.sign_in')}
            </button>
            <div className="login-foot muted small">
              {opts.bot && (
                <div>
                  <Trans
                    k="login.without_a_password_the_login"
                    v={{ bot: <> <a href={`https://t.me/${opts.bot}`} target="_blank" rel="noreferrer">@{opts.bot}</a></> }}
                  />
                </div>
              )}
              <div><Trans k="login.forgot_the_password_on_the" tags={cliTags} /></div>
            </div>
          </form>
        )}
      </div>
    </div>
  )
}
