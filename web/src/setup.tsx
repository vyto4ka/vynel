import { useEffect, useState } from 'react'
import { get, Node, post } from './api'
import { invalidateCache } from './cache'
import { Icon, Select, useAction, useLoad } from './ui'
import { t } from './i18n'
import { useEngineer, useMigrant } from './mode'

// SetupChecklist — ведущий чеклист на дашборде, пока серверной статистике меньше 1 суток.
// При завершении всех шагов скрывается полностью; иначе сворачивается в компактную плашку.
export function SetupChecklist({ showWelcome, usersTotal }: { showWelcome?: boolean; usersTotal?: number }) {
  const standard = useEngineer()
  const [migrant, setMigrant] = useMigrant()
  const [collapsed, setCollapsed] = useState(loadCollapsed)
  const [linkCopied, setLinkCopied] = useState(linkDone)
  const [busy, setBusy] = useState(false)
  const [selectedNodeId, setSelectedNodeId] = useState<string>('')
  const enabled = !!showWelcome
  const nodes = useLoad(() => get<Node[]>('nodes'), [collapsed], enabled && !collapsed ? 15000 : 0, {
    cacheKey: 'nodes',
    staleTimeMs: 10000,
    enabled,
  })
  const act = useAction()

  useEffect(() => {
    const sync = () => setLinkCopied(linkDone())
    linkListeners.add(sync)
    window.addEventListener('storage', sync)
    return () => {
      linkListeners.delete(sync)
      window.removeEventListener('storage', sync)
    }
  }, [])

  if (!enabled) return null
  if (!nodes.data) return null
  const list = nodes.data
  const hasNode = list.length > 0
  const hasAccess = list.some((n) => n.inbounds.length > 0)
  const hasUser = (usersTotal ?? 0) > 0
  const autoTargets = list.filter((n) => n.enabled && n.domain)
  const chosenAutoId = autoTargets.some((n) => String(n.id) === selectedNodeId)
    ? Number(selectedNodeId)
    : autoTargets[0]?.id

  const steps: Step[] = migrant
    ? [
        { key: 'node', done: hasNode, title: t('setup.step_node'), action: { href: '#/nodes/new', label: t('setup.add_server') } },
        { key: 'transfer', done: hasUser, title: t('setup.step_transfer'), action: { href: '#/users/transfer', label: t('setup.transfer_users') } },
      ]
    : [
        { key: 'node', done: hasNode, title: t('setup.step_node'), action: { href: '#/nodes/new', label: t('setup.add_server') } },
        {
          key: 'access',
          done: hasAccess,
          title: t('setup.step_access'),
          action: standard || (hasNode && autoTargets.length === 0)
            ? { href: '#/nodes', label: t('setup.set_up_access'), disabled: !hasNode, disabledTitle: t('setup.need_node_first') }
            : { auto: true, label: t('setup.auto_access'), disabled: !hasNode, disabledTitle: t('setup.need_node_first') },
        },
        { key: 'user', done: hasUser, title: t('setup.step_user'), action: { href: '#/users/new', label: t('setup.create_user') } },
        {
          key: 'link',
          done: linkCopied,
          title: t('setup.step_link'),
          action: { href: '#/users', label: t('setup.open_users'), disabled: !hasUser, disabledTitle: t('setup.need_user_first') },
        },
      ]

  const doneCount = steps.filter((s) => s.done).length
  const doneAll = doneCount === steps.length

  if (doneAll) return null

  const toggleCollapsed = (next: boolean) => {
    saveCollapsed(next)
    setCollapsed(next)
  }

  if (collapsed) {
    return (
      <div className="card setup-collapsed section-gap">
        <div className="setup-collapsed-main">
          <span className="setup-num num">{doneCount}/{steps.length}</span>
          <span className="setup-collapsed-title">
            {t('setup.progress', { title: t('setup.title'), done: doneCount, total: steps.length })}
          </span>
        </div>
        <button type="button" className="btn sm ghost" onClick={() => toggleCollapsed(false)}>
          {t('setup.expand')}
        </button>
      </div>
    )
  }

  const runAuto = async () => {
    if (busy || !chosenAutoId) return
    setBusy(true)
    try {
      await act(() => post('setup/auto-access', { nodeId: chosenAutoId }), t('setup.access_ready'))
      invalidateCache(['nodes', 'xray/templates', 'groups', 'subscription', 'balancers', 'cascades'])
      nodes.reload()
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="card setup-card section-gap">
      <div className="card-head">
        <div>
          <h3>{t('setup.title')}</h3>
          <div className="card-sub">{migrant ? t('setup.sub_migrant') : t('setup.sub')}</div>
        </div>
        <div className="setup-head-actions">
          <div className="seg sm" role="group" aria-label={t('setup.title')}>
            <button type="button" className={!migrant ? 'on' : ''} onClick={() => setMigrant(false)}>
              {t('setup.mode_fresh')}
            </button>
            <button type="button" className={migrant ? 'on' : ''} onClick={() => setMigrant(true)}>
              {t('setup.mode_migration')}
            </button>
          </div>
          <button type="button" className="btn sm ghost" onClick={() => toggleCollapsed(true)}>
            {t('setup.collapse')}
          </button>
        </div>
      </div>
      <div className="card-pad setup-steps">
        {steps.map((s, i) => (
          <div key={s.key} className={'setup-step' + (s.done ? ' done' : '') + (!s.done && steps.slice(0, i).every((x) => x.done) ? ' current' : '')}>
            <span className="setup-num">{s.done ? <Icon name="check" size={16} /> : i + 1}</span>
            <div className="grow">
              <div>{s.title}</div>
              {!s.done && s.action && (
                s.action.auto ? (
                  <div className="setup-auto-row">
                    {hasNode && autoTargets.length > 1 && (
                      <Select
                        className="input sm"
                        style={{ maxWidth: 220 }}
                        value={String(chosenAutoId ?? '')}
                        onChange={(e) => setSelectedNodeId(e.target.value)}
                        disabled={busy}
                      >
                        {autoTargets.map((n) => (
                          <option key={n.id} value={String(n.id)}>
                            {n.flag ? `${n.flag} ` : ''}{n.name}
                          </option>
                        ))}
                      </Select>
                    )}
                    <button
                      type="button"
                      className="btn sm primary"
                      disabled={busy || s.action.disabled}
                      title={s.action.disabled ? s.action.disabledTitle : undefined}
                      onClick={runAuto}
                    >
                      {busy ? <span className="spinner" /> : <Icon name="check" />}{' '}{s.action.label}
                    </button>
                  </div>
                ) : s.action.disabled ? (
                  <button
                    type="button"
                    className="btn sm primary"
                    style={{ marginTop: 8 }}
                    disabled
                    title={s.action.disabledTitle}
                  >
                    {s.action.label}
                  </button>
                ) : (
                  <a className="btn sm primary" style={{ marginTop: 8 }} href={s.action.href}>
                    {s.action.label}
                  </a>
                )
              )}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}

interface Step {
  key: string
  done: boolean
  title: string
  action?: { href?: string; label: string; auto?: boolean; disabled?: boolean; disabledTitle?: string }
}

const dismissedKey = 'vynel.setup.dismissed'
const linkKey = 'vynel.setup.link'
const linkListeners = new Set<() => void>()

function loadCollapsed(): boolean {
  try { return localStorage.getItem(dismissedKey) === '1' } catch { return false }
}

function saveCollapsed(v: boolean) {
  try {
    if (v) localStorage.setItem(dismissedKey, '1')
    else localStorage.removeItem(dismissedKey)
  } catch { /* приватный режим */ }
}

function linkDone(): boolean {
  try { return localStorage.getItem(linkKey) === '1' } catch { return false }
}

// markSetupLinkCopied отмечает шаг «Отправьте себе ссылку» выполненным при реальном копировании ссылки подписки.
export function markSetupLinkCopied() {
  try { localStorage.setItem(linkKey, '1') } catch { /* приватный режим */ }
  linkListeners.forEach((fn) => fn())
}
