import { useState } from 'react'
import { NodeNeeds, PortRule, PortRuleKind, RuleProblem, WizardCheck } from '../api'
import { t } from '../i18n'
import { scrubDemoText, useDemo } from '../mode'
import { Badge, copyText, Field, Icon, Info, Select, useToast } from '../ui'

export function extractInboundTagsFromJson(raw: string): string[] {
  try {
    const doc = JSON.parse(raw)
    if (!doc || typeof doc !== 'object' || !Array.isArray(doc.inbounds)) return []
    const out: string[] = []
    for (const inb of doc.inbounds) {
      if (inb && typeof inb === 'object' && typeof inb.tag === 'string' && inb.tag.trim()) {
        if (inb.protocol === 'dokodemo-door' && (inb.tag === 'api' || inb.tag === 'API')) continue
        out.push(inb.tag.trim())
      }
    }
    return out
  } catch {
    return []
  }
}

export function PortRulesEditor({
  rules,
  onChange,
  inboundTags,
  needs,
  problems,
  onDetect,
  detecting,
}: {
  rules: PortRule[]
  onChange: (next: PortRule[]) => void
  inboundTags: string[]
  needs?: NodeNeeds
  problems?: RuleProblem[]
  onDetect?: () => void
  detecting?: boolean
}) {
  const [openExtra, setOpenExtra] = useState<Record<number, boolean>>({})

  const updateAt = (idx: number, patch: Partial<PortRule>) => {
    onChange(rules.map((r, i) => (i === idx ? { ...r, ...patch } : r)))
  }

  const changeKind = (idx: number, kind: PortRuleKind) => {
    const firstTag = inboundTags[0] || ''
    const base: PortRule =
      kind === 'direct' ? { kind, inboundTag: firstTag }
      : kind === 'nginx_tls' ? { kind, inboundTag: firstTag, port: 443, domain: '$NODE_DOMAIN' }
      : kind === 'reality_fallback' ? { kind, inboundTag: firstTag, domain: '$NODE_DOMAIN' }
      : kind === 'cert' ? { kind, domain: '$NODE_DOMAIN' }
      : { kind: 'open_port', port: 443, proto: 'tcp', note: '' }
    onChange(rules.map((r, i) => (i === idx ? base : r)))
  }

  const addRule = () => {
    const firstTag = inboundTags[0] || ''
    onChange([
      ...rules,
      firstTag ? { kind: 'direct', inboundTag: firstTag } : { kind: 'open_port', port: 443, proto: 'tcp', note: '' },
    ])
  }

  const removeAt = (idx: number) => {
    onChange(rules.filter((_, i) => i !== idx))
  }

  const autoPorts = (needs?.ports || []).filter((p) => p.auto)

  return (
    <div className="card">
      <div className="card-head">
        <div>
          <h3>
            {t('profiles.ports_and_forwarding')}{' '}
            <Info>{t('profiles.ports_and_forwarding_info')}</Info>
          </h3>
          <div className="card-sub">{t('profiles.ports_and_forwarding_sub')}</div>
        </div>
        <div className="row" style={{ gap: 8 }}>
          {onDetect && (
            <button type="button" className="btn sm" disabled={detecting} onClick={onDetect}>
              {detecting ? <span className="spinner" /> : <Icon name="refresh" />} {t('profiles.detect_from_config')}
            </button>
          )}
          <button type="button" className="btn sm" onClick={addRule}>
            <Icon name="plus" /> {t('profiles.add_port_rule')}
          </button>
        </div>
      </div>

      <div className="card-pad">
        {rules.length === 0 ? (
          <div className="muted small">{t('profiles.no_port_rules')}</div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
            {rules.map((r, idx) => {
              const rowProblems = (problems || []).filter((p) => p.index === idx)
              const hasNginxExtra = !!(r.nginxLocation || r.nginxServer || (r.serverNames && r.serverNames.length > 0) || openExtra[idx])
              return (
                <div
                  key={idx}
                  className="port-rule-card"
                  style={{
                    padding: 12,
                    borderRadius: 'var(--shape-md)',
                    background: 'var(--container-low)',
                    border: rowProblems.length > 0 ? '1px solid var(--error)' : '1px solid var(--outline-variant)',
                  }}
                >
                  <div className="row between" style={{ gap: 8, marginBottom: 8 }}>
                    <Select
                      className="input sm"
                      style={{ maxWidth: 'min(260px, 100%)', fontWeight: 500 }}
                      value={r.kind}
                      onChange={(e) => changeKind(idx, e.target.value as PortRuleKind)}
                    >
                      <option value="direct">{t('profiles.rule_direct')}</option>
                      <option value="nginx_tls">{t('profiles.rule_nginx_tls')}</option>
                      <option value="reality_fallback">{t('profiles.rule_reality_fallback')}</option>
                      <option value="cert">{t('profiles.rule_cert')}</option>
                      <option value="open_port">{t('profiles.rule_open_port')}</option>
                    </Select>
                    <div className="row" style={{ gap: 4 }}>
                      {r.kind === 'nginx_tls' && (
                        <button
                          type="button"
                          className="btn sm ghost"
                          onClick={() => setOpenExtra((o) => ({ ...o, [idx]: !hasNginxExtra }))}
                        >
                          {t('profiles.nginx_extra_btn')}
                        </button>
                      )}
                      <button
                        type="button"
                        className="btn ghost icon sm"
                        title={t('common.remove')}
                        onClick={() => removeAt(idx)}
                      >
                        <Icon name="trash" />
                      </button>
                    </div>
                  </div>

                  {r.kind === 'direct' && (
                    <InboundTagField
                      value={r.inboundTag || ''}
                      tags={inboundTags}
                      onChange={(v) => updateAt(idx, { inboundTag: v })}
                    />
                  )}

                  {r.kind === 'nginx_tls' && (
                    <>
                      <div className="grid2" style={{ gap: 8 }}>
                        <InboundTagField
                          value={r.inboundTag || ''}
                          tags={inboundTags}
                          onChange={(v) => updateAt(idx, { inboundTag: v })}
                        />
                        <Field label={t('nodes.domain')}>
                          <input
                            className="input sm mono"
                            value={r.domain || ''}
                            placeholder="$NODE_DOMAIN"
                            onChange={(e) => updateAt(idx, { domain: e.target.value })}
                          />
                        </Field>
                        <Field label={t('nodes.port')}>
                          <input
                            className="input sm mono num"
                            inputMode="numeric"
                            value={r.port ? String(r.port) : ''}
                            placeholder="443"
                            onChange={(e) => updateAt(idx, { port: Number(e.target.value.replace(/\D/g, '')) || 0 })}
                          />
                        </Field>
                        <Field label={t('profiles.rule_path')}>
                          <input
                            className="input sm mono"
                            value={r.path || ''}
                            placeholder={t('profiles.rule_path_from_inbound')}
                            onChange={(e) => updateAt(idx, { path: e.target.value })}
                          />
                        </Field>
                      </div>
                      {hasNginxExtra && (
                        <div style={{ marginTop: 8, display: 'flex', flexDirection: 'column', gap: 8 }}>
                          <Field label={t('profiles.rule_server_names')}>
                            <input
                              className="input sm mono"
                              value={(r.serverNames || []).join(', ')}
                              placeholder="cdn.example.com"
                              onChange={(e) =>
                                updateAt(idx, {
                                  serverNames: e.target.value
                                    .split(',')
                                    .map((s) => s.trim())
                                    .filter(Boolean),
                                })
                              }
                            />
                          </Field>
                          <Field label="nginx location { … }">
                            <textarea
                              className="input mono small"
                              rows={3}
                              value={r.nginxLocation || ''}
                              onChange={(e) => updateAt(idx, { nginxLocation: e.target.value })}
                            />
                          </Field>
                          <Field label="nginx server { … }">
                            <textarea
                              className="input mono small"
                              rows={3}
                              value={r.nginxServer || ''}
                              onChange={(e) => updateAt(idx, { nginxServer: e.target.value })}
                            />
                          </Field>
                        </div>
                      )}
                    </>
                  )}

                  {r.kind === 'reality_fallback' && (
                    <div className="grid2" style={{ gap: 8 }}>
                      <InboundTagField
                        value={r.inboundTag || ''}
                        tags={inboundTags}
                        onChange={(v) => updateAt(idx, { inboundTag: v })}
                      />
                      <Field label={t('nodes.domain')}>
                        <input
                          className="input sm mono"
                          value={r.domain || ''}
                          placeholder="$NODE_DOMAIN"
                          onChange={(e) => updateAt(idx, { domain: e.target.value })}
                        />
                      </Field>
                    </div>
                  )}

                  {r.kind === 'cert' && (
                    <div className="grid2" style={{ gap: 8 }}>
                      <Field label={t('nodes.domain')}>
                        <input
                          className="input sm mono"
                          value={r.domain || ''}
                          placeholder="$NODE_DOMAIN"
                          onChange={(e) => updateAt(idx, { domain: e.target.value })}
                        />
                      </Field>
                      <InboundTagField
                        value={r.inboundTag || ''}
                        tags={inboundTags}
                        optional
                        onChange={(v) => updateAt(idx, { inboundTag: v })}
                      />
                    </div>
                  )}

                  {r.kind === 'open_port' && (
                    <div className="grid3" style={{ gap: 8 }}>
                      <Field label={t('nodes.port')}>
                        <input
                          className="input sm mono num"
                          inputMode="numeric"
                          value={r.port ? String(r.port) : ''}
                          placeholder="443"
                          onChange={(e) => updateAt(idx, { port: Number(e.target.value.replace(/\D/g, '')) || 0 })}
                        />
                      </Field>
                      <Field label={t('profiles.rule_proto')}>
                        <Select
                          className="input sm"
                          value={r.proto || 'tcp'}
                          onChange={(e) => updateAt(idx, { proto: e.target.value as 'tcp' | 'udp' | 'both' })}
                        >
                          <option value="tcp">TCP</option>
                          <option value="udp">UDP</option>
                          <option value="both">TCP + UDP</option>
                        </Select>
                      </Field>
                      <Field label={t('profiles.rule_note')}>
                        <input
                          className="input sm"
                          value={r.note || ''}
                          placeholder="SSH / WireGuard"
                          onChange={(e) => updateAt(idx, { note: e.target.value })}
                        />
                      </Field>
                    </div>
                  )}

                  {rowProblems.map((p, pi) => (
                    <div key={pi} className="small pink-text" style={{ marginTop: 6 }}>
                      {p.message}
                    </div>
                  ))}
                </div>
              )
            })}
          </div>
        )}

        {autoPorts.length > 0 && (
          <div className="row small" style={{ gap: 6, marginTop: 12, flexWrap: 'wrap' }}>
            <span className="muted">{t('profiles.auto_ports_label')}</span>
            {autoPorts.map((p) => (
              <span key={`${p.port}/${p.proto}`} className="chip static mono num">
                {p.port}/{p.proto} <span className="muted">· {p.reason}</span>
              </span>
            ))}
          </div>
        )}
      </div>
    </div>
  )
}

function InboundTagField({
  value,
  tags,
  optional,
  onChange,
}: {
  value: string
  tags: string[]
  optional?: boolean
  onChange: (v: string) => void
}) {
  const hasCurrent = !value || tags.includes(value)
  return (
    <Field label={t('profiles.inbound_tag')}>
      {tags.length > 0 && hasCurrent ? (
        <Select className="input sm mono" value={value} onChange={(e) => onChange(e.target.value)}>
          {optional && <option value="">{t('common.not_set')}</option>}
          {!optional && !value && <option value="">—</option>}
          {tags.map((tg) => (
            <option key={tg} value={tg}>
              {tg}
            </option>
          ))}
        </Select>
      ) : (
        <input
          className="input sm mono"
          value={value}
          placeholder={tags[0] || 'vless-in'}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
    </Field>
  )
}

const checkIcons: Record<string, string> = { ok: '✓', wait: '…', fail: '!', skip: '–' }

export function NodeNeedsSummary({
  needs,
  checklist,
  compact,
}: {
  needs?: NodeNeeds
  checklist?: WizardCheck[]
  compact?: boolean
}) {
  const { demo } = useDemo()
  if (!needs && (!checklist || checklist.length === 0)) return null
  const ports = needs?.ports || []
  const domains = needs?.domains || []
  const sysctl = needs?.sysctl || []

  if (compact) {
    return (
      <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}>
        {needs?.needsDomain && <Badge color="amber">{t('profiles.needs_node_domain')}</Badge>}
        {!demo && domains
          .filter((d) => d !== '$NODE_DOMAIN')
          .map((d) => (
            <span key={d} className="chip static mono">
              DNS · {d}
            </span>
          ))}
        {ports.map((p) => (
          <span key={`${p.port}/${p.proto}`} className="chip static mono num">
            {p.port}/{p.proto}
          </span>
        ))}
      </div>
    )
  }

  return (
    <div className="card">
      <div className="card-head">
        <h3>{t('profiles.node_needs_title')}</h3>
      </div>
      <div className="card-pad">
        {checklist && checklist.length > 0 ? (
          <div className="checklist">
            {checklist.map((s) => (
              <div key={s.key} className={'check-step ' + s.state}>
                <span className="check-icon">{checkIcons[s.state] || '–'}</span>
                <div>
                  <div>{s.title}</div>
                  {s.detail && <div className={'small ' + (s.state === 'fail' ? 'pink-text' : 'muted')}>{demo ? scrubDemoText(s.detail) : s.detail}</div>}
                </div>
              </div>
            ))}
          </div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
            <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}>
              <span className="muted" style={{ minWidth: 84 }}>{t('nodes.domain')}:</span>
              {domains.length === 0 && !needs?.needsDomain ? (
                <span>{t('profiles.needs_no_domain')}</span>
              ) : (
                domains.map((d) => (
                  <span key={d} className="chip static mono">
                    {d === '$NODE_DOMAIN' || demo ? t('profiles.needs_domain_a_record') : `${d} (A → IP)`}
                  </span>
                ))
              )}
            </div>
            <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}>
              <span className="muted" style={{ minWidth: 84 }}>{t('profiles.needs_ports_label')}:</span>
              {ports.length === 0 ? (
                <span className="muted">—</span>
              ) : (
                ports.map((p) => (
                  <span key={`${p.port}/${p.proto}`} className="chip static mono num">
                    {p.port}/{p.proto} <span className="muted">· {p.reason}</span>
                  </span>
                ))
              )}
            </div>
            {sysctl.length > 0 && (
              <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}>
                <span className="muted" style={{ minWidth: 84 }}>sysctl:</span>
                {sysctl.map((s) => (
                  <span key={s} className="chip static mono">
                    {s}
                  </span>
                ))}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  )
}

import type { Key } from '../i18n'

const TOKENS: { token: string; hintKey: Key }[] = [
  { token: '$NODE_DOMAIN', hintKey: 'profiles.tok_domain' },
  { token: '$NODE_IP', hintKey: 'profiles.tok_ip' },
  { token: '$NODE_CODE', hintKey: 'profiles.tok_code' },
  { token: '$REALITY_PRIVATE_KEY', hintKey: 'profiles.tok_rkey' },
  { token: '$REALITY_SHORT_ID', hintKey: 'profiles.tok_sid' },
  { token: 'vynel:cert:$NODE_DOMAIN', hintKey: 'profiles.tok_cert' },
]

export function TokenBar() {
  const toast = useToast()
  return (
    <div className="row small" style={{ gap: 6, flexWrap: 'wrap', marginBottom: 8 }}>
      <span className="muted">{t('profiles.tokens_label')}:</span>
      {TOKENS.map((tk) => (
        <button
          key={tk.token}
          type="button"
          className="chip mono"
          title={t(tk.hintKey)}
          onClick={() => copyText(tk.token).then(() => toast(`${tk.token} — ${t('ui.copied')}`))}
        >
          {tk.token}
        </button>
      ))}
    </div>
  )
}
