import { FormEvent, useEffect, useMemo, useState } from 'react'
import {
  AnalyzedConfig,
  ClientRouting,
  del,
  FleetUpdatePreview,
  FleetUpdateResult,
  get,
  Node,
  PortRule,
  post,
  ProfileClient,
  put,
  SubConfig,
  XrayTemplateCheckResult,
  XrayTemplateInfo,
} from '../api'
import { invalidateCache } from '../cache'
import { CodeEditor, parseObject, pretty } from '../code'
import { InboundPickerModal, mergeInboundIntoConfig, NodeConfigApplyModal } from '../components/NodeConfigApplyModal'
import { extractInboundTagsFromJson, NodeNeedsSummary, PortRulesEditor, TokenBar } from '../components/PortRulesEditor'
import { t, Trans } from '../i18n'
import { RoutingForm } from '../routing'
import { DEFAULT_STARTER_JSON, DEFAULT_STARTER_PORTS } from '../templateStarter'
import {
  formatRuExceptionEntry,
  getBlockRuExceptions,
  hasBlockRuIp,
  hasBlockRuTraffic,
  parseRuExceptionEntries,
  setBlockRuExceptions,
  setBlockRuIp,
  setBlockRuTraffic,
} from '../xrayRouting'
import { Badge, Empty, Field, Icon, Loading, Menu, Modal, Switch, useAction, useConfirm, useLoad } from '../ui'

export function XrayTemplatesPage() {
  const templates = useLoad(() => get<XrayTemplateInfo[]>('xray/templates'), [], 0, {
    cacheKey: 'xray/templates',
    staleTimeMs: 15000,
  })
  const nodes = useLoad(() => get<Node[]>('nodes'), [], 0, { cacheKey: 'nodes', staleTimeMs: 10000 })

  const [editorState, setEditorState] = useState<
    | { mode: 'edit'; tpl: XrayTemplateInfo }
    | { mode: 'create'; title: string; summary: string; configJson: string; ports: PortRule[]; client?: ProfileClient }
    | null
  >(null)
  const [pasteCreateOpen, setPasteCreateOpen] = useState(false)
  const [fleetTplId, setFleetTplId] = useState<string | null>(null)
  const [pickNodeForTpl, setPickNodeForTpl] = useState<XrayTemplateInfo | null>(null)
  const [applyModal, setApplyModal] = useState<{ node: Node; templateId: string } | null>(null)

  const act = useAction()
  const confirm = useConfirm()

  const reloadAll = () => {
    invalidateCache(['xray/templates', 'nodes', 'groups', 'subscription', 'balancers', 'cascades'])
    templates.reload()
    nodes.reload()
  }

  if (!templates.data) return <Loading error={templates.error} onRetry={reloadAll} />

  return (
    <>
      <div className="toolbar">
        <div className="muted small grow">{t('profiles.templates_page_intro')}</div>
        <button type="button" className="btn" onClick={() => setPasteCreateOpen(true)}>
          <Icon name="code" /> {t('profiles.create_from_config_btn')}
        </button>
        <button
          type="button"
          className="btn primary"
          onClick={() =>
            setEditorState({
              mode: 'create',
              title: '',
              summary: '',
              configJson: DEFAULT_STARTER_JSON,
              ports: DEFAULT_STARTER_PORTS,
            })
          }
        >
          <Icon name="plus" /> {t('profiles.new_xray_template')}
        </button>
      </div>

      {templates.data.length === 0 ? (
        <div className="card">
          <Empty
            action={
              <button
                type="button"
                className="btn primary"
                onClick={() =>
                  setEditorState({
                    mode: 'create',
                    title: '',
                    summary: '',
                    configJson: DEFAULT_STARTER_JSON,
                    ports: DEFAULT_STARTER_PORTS,
                  })
                }
              >
                <Icon name="plus" /> {t('profiles.new_xray_template')}
              </button>
            }
          >
            {t('profiles.no_profiles')}
          </Empty>
        </div>
      ) : (
        <div className="cards cols">
          {templates.data.map((tpl) => (
            <div key={tpl.id} className="card">
              <div className="card-head nowrap">
                <div style={{ minWidth: 0 }}>
                  <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                    <h3>{tpl.title}</h3>
                    <Badge>{tpl.builtin ? t('profiles.built_in') : t('profiles.own_2')}</Badge>
                    {tpl.overridden && <Badge color="amber">{t('nodes.config_modified_badge')}</Badge>}
                    {hasBlockRuTraffic(tpl.configJson) && <Badge color="pink">{t('profiles.block_ru_badge')}</Badge>}
                    <span className="muted mono small">v{tpl.version}</span>
                  </div>
                  <div className="card-sub mono small">{tpl.id}</div>
                </div>
                <div className="row" style={{ gap: 4, flexWrap: 'nowrap' }}>
                  <button
                    type="button"
                    className="btn sm"
                    onClick={() => setEditorState({ mode: 'edit', tpl })}
                  >
                    <Icon name="edit" /> {t('common.edit')}
                  </button>
                  <Menu
                    title={t('common.more_actions')}
                    items={[
                      {
                        label: t('profiles.apply_to_node_menu'),
                        icon: 'nodes',
                        onClick: () => setPickNodeForTpl(tpl),
                      },
                      {
                        label: t('profiles.duplicate'),
                        icon: 'copy',
                        onClick: () =>
                          setEditorState({
                            mode: 'create',
                            title: `${tpl.title} (${t('profiles.copy').toLowerCase()})`,
                            summary: tpl.summary,
                            configJson: tpl.configJson,
                            ports: tpl.ports,
                            client: tpl.client,
                          }),
                      },
                      ...(tpl.nodes.some((ns) => !ns.combined)
                        ? [
                            {
                              label: t('profiles.update_nodes_btn', {
                                n: tpl.nodesOutdated || tpl.nodes.filter((ns) => !ns.combined).length,
                              }),
                              icon: 'refresh',
                              onClick: () => setFleetTplId(tpl.id),
                            },
                          ]
                        : []),
                      ...(tpl.builtin && tpl.overridden
                        ? [
                            'divider' as const,
                            {
                              label: t('profiles.reset_builtin_template'),
                              icon: 'refresh',
                              danger: true,
                              onClick: async () => {
                                if (await confirm(t('profiles.reset_builtin_confirm', { title: tpl.title }), t('xray.restore'))) {
                                  const r = await act(() => del(`xray/templates/${tpl.id}`), t('common.saved'))
                                  if (r !== undefined) reloadAll()
                                }
                              },
                            },
                          ]
                        : []),
                      ...(!tpl.builtin
                        ? [
                            'divider' as const,
                            {
                              label: t('common.delete'),
                              icon: 'trash',
                              danger: true,
                              onClick: async () => {
                                if (await confirm(<><Trans k="profiles.delete_the_template" v={{ title: tpl.title }} /></>, t('common.delete'))) {
                                  const r = await act(() => del(`xray/templates/${tpl.id}`), t('profiles.template_deleted'))
                                  if (r !== undefined) reloadAll()
                                }
                              },
                            },
                          ]
                        : []),
                    ]}
                  />
                </div>
              </div>

              <div className="card-pad">
                {tpl.summary && (
                  <div className="small text-2" style={{ marginBottom: 10 }}>
                    {tpl.summary}
                  </div>
                )}

                <div className="row small" style={{ gap: 6, flexWrap: 'wrap', marginBottom: 10 }}>
                  {tpl.inbounds.map((inb) => (
                    <span key={inb.tag} className="chip static mono num">
                      {inb.tag} · {inb.protocol}/{inb.network}
                      {inb.security ? `/${inb.security}` : ''} · {inb.port}
                    </span>
                  ))}
                </div>

                <NodeNeedsSummary needs={tpl.needs} compact />

                <div className="profile-foot" style={{ marginTop: 12 }}>
                  <div className="row between" style={{ gap: 8, flexWrap: 'wrap' }}>
                    <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}>
                      <span className="muted">{t('profiles.on_nodes')}</span>
                      {tpl.nodes.length === 0 ? (
                        <span className="muted">{t('profiles.not_applied_yet')}</span>
                      ) : (
                        tpl.nodes.map((ns) => (
                          <a
                            key={ns.nodeId}
                            href={`#/nodes/${ns.nodeId}`}
                            className="chip mono"
                            title={
                              ns.combined
                                ? t('profiles.combined_node_config_hint')
                                : ns.modified
                                  ? t('nodes.config_modified_badge')
                                  : ns.outdated
                                    ? `v${ns.appliedVersion} → v${ns.latestVersion}`
                                    : ns.appliedVersion > 0
                                      ? `v${ns.appliedVersion}`
                                      : ns.nodeName
                            }
                          >
                            {ns.flag} {ns.nodeCode}
                            {ns.outdated && <span className="amber-text"> ↑</span>}
                            {ns.modified && <span className="muted"> *</span>}
                          </a>
                        ))
                      )}
                    </div>

                    <div className="row" style={{ gap: 6 }}>
                      {tpl.nodesOutdated > 0 && (
                        <button
                          type="button"
                          className="btn sm primary"
                          onClick={() => setFleetTplId(tpl.id)}
                        >
                          <Icon name="refresh" /> {t('profiles.update_nodes_btn', { n: tpl.nodesOutdated })}
                        </button>
                      )}
                      <button
                        type="button"
                        className="btn sm"
                        onClick={() => setPickNodeForTpl(tpl)}
                      >
                        <Icon name="nodes" /> {t('profiles.apply_to_node_short')}
                      </button>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          ))}
        </div>
      )}

      {pasteCreateOpen && (
        <CreateFromPasteModal
          onClose={() => setPasteCreateOpen(false)}
          onAnalyzed={(res) => {
            setPasteCreateOpen(false)
            setEditorState({
              mode: 'create',
              title: '',
              summary: '',
              configJson: res.configJson,
              ports: res.ports || [],
            })
          }}
        />
      )}

      {editorState && (
        <XrayTemplateEditorModal
          state={editorState}
          onClose={() => setEditorState(null)}
          onSaved={(saved) => {
            setEditorState(null)
            reloadAll()
            if (saved.nodesOutdated > 0) {
              setFleetTplId(saved.id)
            }
          }}
        />
      )}

      {fleetTplId && (
        <FleetUpdateModal
          templateId={fleetTplId}
          onClose={() => setFleetTplId(null)}
          onUpdated={reloadAll}
        />
      )}

      {pickNodeForTpl && (
        <PickNodeForTemplateModal
          tpl={pickNodeForTpl}
          nodes={nodes.data || []}
          onClose={() => setPickNodeForTpl(null)}
          onPickNode={(node) => {
            const tplId = pickNodeForTpl.id
            setPickNodeForTpl(null)
            setApplyModal({ node, templateId: tplId })
          }}
          onApplied={reloadAll}
        />
      )}

      {applyModal && (
        <NodeConfigApplyModal
          node={applyModal.node}
          initialMode="template"
          initialTemplateId={applyModal.templateId}
          onClose={() => setApplyModal(null)}
          onApplied={reloadAll}
        />
      )}
    </>
  )
}

export const ProfileList = XrayTemplatesPage
export const TemplateList = XrayTemplatesPage
export const Profiles = XrayTemplatesPage

function CreateFromPasteModal({
  onClose,
  onAnalyzed,
}: {
  onClose: () => void
  onAnalyzed: (res: AnalyzedConfig) => void
}) {
  const [raw, setRaw] = useState('')
  const [busy, setBusy] = useState(false)
  const act = useAction()

  const run = async () => {
    setBusy(true)
    const res = await act(() => post<AnalyzedConfig>('xray/analyze', { raw, forTemplate: true }))
    setBusy(false)
    if (res) onAnalyzed(res)
  }

  return (
    <Modal
      title={t('profiles.create_from_config_btn')}
      wide
      dirty={!!raw.trim() && !busy}
      onClose={onClose}
      footer={
        <>
          <button type="button" className="btn ghost" onClick={onClose}>{t('common.cancel')}</button>
          <button type="button" className="btn primary" disabled={busy || !raw.trim()} onClick={run}>
            {busy ? <span className="spinner" /> : <Icon name="check" />} {t('profiles.parse_and_open_editor')}
          </button>
        </>
      }
    >
      <p className="text-2" style={{ marginTop: 0 }}>{t('profiles.paste_an_xray_config')}</p>
      <CodeEditor lang="json" value={raw} onChange={setRaw} height={320} />
    </Modal>
  )
}

function XrayTemplateEditorModal({
  state,
  onClose,
  onSaved,
}: {
  state:
    | { mode: 'edit'; tpl: XrayTemplateInfo }
    | { mode: 'create'; title: string; summary: string; configJson: string; ports: PortRule[]; client?: ProfileClient }
  onClose: () => void
  onSaved: (saved: XrayTemplateInfo) => void
}) {
  const isEdit = state.mode === 'edit'
  const initTpl = state.mode === 'edit' ? state.tpl : null
  const initId = state.mode === 'edit' ? state.tpl.id : ''
  const initTitle = state.mode === 'edit' ? state.tpl.title : state.title
  const initSummary = state.mode === 'edit' ? state.tpl.summary : state.summary
  const initConfigJson = state.mode === 'edit' ? state.tpl.configJson : state.configJson
  const initPorts = state.mode === 'edit' ? state.tpl.ports : state.ports
  const initClient: ProfileClient = (state.mode === 'edit' ? state.tpl.client : state.client) || { custom: false, mode: '' }

  const [id, setId] = useState(initId)
  const [title, setTitle] = useState(initTitle)
  const [summary, setSummary] = useState(initSummary)
  const [configText, setConfigText] = useState(initConfigJson)
  const [ports, setPorts] = useState<PortRule[]>(initPorts)
  const [client, setClient] = useState<ProfileClient>(initClient)
  const initPortsJson = useMemo(() => JSON.stringify(initPorts), [initPorts])
  const initClientJson = useMemo(() => JSON.stringify(initClient), [initClient])

  const subCfg = useLoad(() => get<SubConfig>('subscription'), [], 0, {
    cacheKey: 'subscription',
    staleTimeMs: 30000,
    enabled: client.custom,
  })

  const [view, setView] = useState<'edit' | 'xray' | 'nginx'>('edit')
  const [syntaxErr, setSyntaxErr] = useState<string | null>(null)
  const [check, setCheck] = useState<XrayTemplateCheckResult | null>(null)
  const [checking, setChecking] = useState(false)
  const [saving, setSaving] = useState(false)
  const [detecting, setDetecting] = useState(false)
  const [pickerOpen, setPickerOpen] = useState(false)
  const act = useAction()

  const inboundTags = useMemo(() => extractInboundTagsFromJson(configText), [configText])
  const blockRu = useMemo(() => hasBlockRuTraffic(configText), [configText])
  const blockRuIp = useMemo(() => hasBlockRuIp(configText), [configText])
  const ruExceptions = useMemo(() => getBlockRuExceptions(configText), [configText])
  const [ruAllowText, setRuAllowText] = useState(() =>
    getBlockRuExceptions(initTpl ? initTpl.configJson : DEFAULT_STARTER_JSON).map(formatRuExceptionEntry).join('\n'),
  )

  // Синхронизируем поле исключений, только если JSON поменяли извне (редактором или сбросом блока),
  // чтобы не перебивать ввод пользователя при наборе доменов.
  useEffect(() => {
    const parsed = parseRuExceptionEntries(ruAllowText)
    const localNorm = [...parsed.domains, ...parsed.ips]
    if (localNorm.length !== ruExceptions.length || localNorm.some((v, i) => v !== ruExceptions[i])) {
      setRuAllowText(ruExceptions.map(formatRuExceptionEntry).join('\n'))
    }
  }, [ruExceptions])

  const toggleBlockRu = (on: boolean) => {
    const next = setBlockRuTraffic(configText, on)
    if (next !== null) setConfigText(next)
  }

  const toggleBlockRuIp = (on: boolean) => {
    const next = setBlockRuIp(configText, on)
    if (next !== null) setConfigText(next)
  }

  const updateRuAllow = (text: string) => {
    setRuAllowText(text)
    const next = setBlockRuExceptions(configText, text)
    if (next !== null) setConfigText(next)
  }

  // Live debounced check via POST /api/xray/templates/check
  useEffect(() => {
    if (syntaxErr || !configText.trim()) {
      setCheck(null)
      setChecking(false)
      return
    }
    setChecking(true)
    // live drops answers of checks superseded by a newer edit, so a slow old reply can't win.
    let live = true
    const timer = setTimeout(() => {
      post<XrayTemplateCheckResult>('xray/templates/check', {
        id: id || 'draft',
        title: title || 'Draft',
        summary,
        configJson: configText,
        ports,
        client,
      })
        .then((res) => {
          if (!live) return
          setCheck(res)
          setChecking(false)
        })
        .catch((e: any) => {
          if (!live) return
          setCheck({ ok: false, error: e?.message || String(e) })
          setChecking(false)
        })
    }, 260)
    return () => { live = false; clearTimeout(timer) }
  }, [id, title, summary, configText, JSON.stringify(ports), JSON.stringify(client), syntaxErr])

  const detectRules = async () => {
    setDetecting(true)
    const res = await act(() => post<AnalyzedConfig>('xray/analyze', { raw: configText, forTemplate: true }))
    setDetecting(false)
    if (res) setPorts(res.ports || [])
  }

  const formatJson = () => {
    const p = parseObject(configText)
    if (!('error' in p) && p.value) setConfigText(pretty(p.value))
  }

  const canSave =
    !!title.trim() &&
    !syntaxErr &&
    !saving &&
    (!check || (check.ok && (!check.ruleProblems || check.ruleProblems.length === 0)))

  const save = async (e?: FormEvent) => {
    if (e) e.preventDefault()
    if (!canSave) return
    setSaving(true)
    const payload = {
      id: id.trim(),
      title: title.trim(),
      summary: summary.trim(),
      configJson: configText,
      ports,
      client,
    }
    const saved = await act(
      () =>
        isEdit
          ? put<XrayTemplateInfo>(`xray/templates/${initTpl!.id}`, payload)
          : post<XrayTemplateInfo>('xray/templates', payload),
      t('common.saved'),
    )
    setSaving(false)
    if (saved) onSaved(saved)
  }

  const defaultRouting: ClientRouting = subCfg.data?.defaultRouting || {
    ruDirect: true,
    dnsDirect: ['localhost', '77.88.8.8'],
    dnsProxy: ['https://1.1.1.1/dns-query'],
    torrent: 'direct',
    blockAds: false,
    direct: [],
    proxy: [],
    block: [],
  }

  const dirty =
    id !== initId ||
    title !== initTitle ||
    summary !== initSummary ||
    configText !== initConfigJson ||
    JSON.stringify(ports) !== initPortsJson ||
    JSON.stringify(client) !== initClientJson

  return (
    <Modal
      title={isEdit ? `${initTpl!.title} · v${initTpl!.version}` : t('profiles.new_xray_template')}
      xl
      dirty={dirty && !saving}
      onClose={onClose}
      footer={
        <>
          <div className="grow small">
            {syntaxErr ? (
              <span className="pink-text">{syntaxErr}</span>
            ) : checking ? (
              <span className="muted">{t('nodes.preview_updating')}</span>
            ) : check?.error ? (
              <span className="pink-text">{check.error}</span>
            ) : check?.ok ? (
              <span className="code-ok">
                ✓ {check.tested ? t('profiles.checked_xray_and_nginx') : t('profiles.checked_structure_and_nginx')}
              </span>
            ) : null}
          </div>
          <button type="button" className="btn ghost" onClick={onClose}>
            {t('common.cancel')}
          </button>
          <button type="button" className="btn primary" disabled={!canSave} onClick={() => void save()}>
            {saving ? <span className="spinner" /> : <Icon name="check" />} {t('common.save')}
          </button>
        </>
      }
    >
      <div className="grid3" style={{ marginBottom: 14 }}>
        <Field label={t('profiles.template_title')}>
          <input
            className="input"
            value={title}
            placeholder="VLESS Reality + Hysteria2"
            onChange={(e) => setTitle(e.target.value)}
          />
        </Field>
        <Field label="ID">
          <input
            className="input mono"
            value={id}
            disabled={isEdit}
            placeholder={t('nodes.auto')}
            onChange={(e) => setId(e.target.value.toLowerCase().replace(/[^a-z0-9_-]/g, ''))}
          />
        </Field>
        <Field label={t('groups.description')}>
          <input
            className="input"
            value={summary}
            placeholder={t('profiles.summary_placeholder')}
            onChange={(e) => setSummary(e.target.value)}
          />
        </Field>
      </div>

      <div className="editor-split">
        {/* Left: config.json editor & trial compilation */}
        <div className="card">
          <div className="card-head">
            <div className="seg sm">
              <button type="button" className={view === 'edit' ? 'on' : ''} onClick={() => setView('edit')}>
                config.json
              </button>
              <button type="button" className={view === 'xray' ? 'on' : ''} onClick={() => setView('xray')}>
                {t('profiles.sample_compiled_xray')}
              </button>
              <button type="button" className={view === 'nginx' ? 'on' : ''} onClick={() => setView('nginx')}>
                nginx.conf
              </button>
            </div>
            <div className="row" style={{ gap: 6 }}>
              {view === 'edit' && (
                <>
                  <button type="button" className="btn sm" onClick={() => setPickerOpen(true)}>
                    <Icon name="plus" /> {t('profiles.add_inbound_from_template')}
                  </button>
                  <button type="button" className="btn sm ghost" onClick={formatJson}>
                    {t('nodes.format_json_btn')}
                  </button>
                </>
              )}
            </div>
          </div>
          <div className="card-pad">
            {view === 'edit' ? (
              <>
                <TokenBar />
                <CodeEditor
                  lang="json"
                  value={configText}
                  onChange={setConfigText}
                  onValidity={setSyntaxErr}
                  height="max(420px, calc(100vh - 380px))"
                />
              </>
            ) : view === 'xray' ? (
              <CodeEditor
                lang="json"
                value={check?.sampleXray || '{}'}
                readOnly
                height="max(420px, calc(100vh - 380px))"
              />
            ) : (
              <pre className="code" style={{ maxHeight: 'calc(100vh - 380px)', fontSize: 12.5, lineHeight: 1.55 }}>
                {check?.sampleNginx || '# nginx is not needed for this template'}
              </pre>
            )}
          </div>
        </div>

        {/* Right: template routing toggles + sidecar PortRules + NodeNeeds + optional client profile */}
        <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          <div className="card">
            <div
              className="card-pad row between"
              style={{
                padding: '12px 14px',
                gap: 12,
                alignItems: 'center',
                flexWrap: 'nowrap',
                cursor: syntaxErr ? 'not-allowed' : 'pointer',
              }}
              onClick={(e) => {
                if (!syntaxErr && !(e.target as HTMLElement).closest('.switch')) {
                  toggleBlockRu(!blockRu)
                }
              }}
            >
              <div style={{ minWidth: 0 }}>
                <div style={{ fontWeight: 500, fontSize: 13.5 }}>{t('profiles.block_ru_title')}</div>
                <div className="muted small" style={{ marginTop: 2 }}>{t('profiles.block_ru_desc')}</div>
              </div>
              <Switch checked={blockRu} disabled={!!syntaxErr} onChange={toggleBlockRu} />
            </div>
            {blockRu && (
              <div
                style={{
                  borderTop: '1px solid var(--outline-variant)',
                  padding: '12px 14px',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: 12,
                }}
              >
                <div
                  className="row between"
                  style={{
                    gap: 12,
                    alignItems: 'center',
                    flexWrap: 'nowrap',
                    cursor: syntaxErr ? 'not-allowed' : 'pointer',
                  }}
                  onClick={(e) => {
                    if (!syntaxErr && !(e.target as HTMLElement).closest('.switch')) {
                      toggleBlockRuIp(!blockRuIp)
                    }
                  }}
                >
                  <div style={{ minWidth: 0 }}>
                    <div style={{ fontWeight: 500, fontSize: 13 }}>{t('profiles.block_ru_ip_title')}</div>
                    <div className="muted small" style={{ marginTop: 2 }}>{t('profiles.block_ru_ip_desc')}</div>
                  </div>
                  <Switch checked={blockRuIp} disabled={!!syntaxErr} onChange={toggleBlockRuIp} />
                </div>
                <Field label={t('profiles.block_ru_allow_title')} help={t('profiles.block_ru_allow_desc')}>
                  <textarea
                    className="input mono"
                    rows={2}
                    disabled={!!syntaxErr}
                    value={ruAllowText}
                    onChange={(e) => updateRuAllow(e.target.value)}
                    placeholder={'habr.com\naeza.net\n1cent.host'}
                  />
                </Field>
              </div>
            )}
          </div>

          <PortRulesEditor
            rules={ports}
            onChange={setPorts}
            inboundTags={inboundTags}
            needs={check?.needs}
            problems={check?.ruleProblems}
            onDetect={detectRules}
            detecting={detecting}
          />

          <NodeNeedsSummary needs={check?.needs} />

          <details className="form-section" open={client.custom}>
            <summary>{t('profiles.custom_client_profile_2')}</summary>
            <div className="form-section-body">
              <label className="row" style={{ gap: 10, marginBottom: 12 }}>
                <Switch
                  checked={client.custom}
                  onChange={(on) =>
                    setClient({
                      ...client,
                      custom: on,
                      mode: on ? client.mode || 'routing' : '',
                      routing: client.routing || defaultRouting,
                    })
                  }
                />
                <span className="small">{t('profiles.its_own_routes_and_dns')}</span>
              </label>

              {client.custom && (
                <>
                  <div className="seg sm" style={{ marginBottom: 12 }}>
                    <button
                      type="button"
                      className={(client.mode || 'routing') === 'routing' ? 'on' : ''}
                      onClick={() => setClient({ ...client, mode: 'routing', routing: client.routing || defaultRouting })}
                    >
                      {t('xray.routing')}
                    </button>
                    <button
                      type="button"
                      className={client.mode === 'json' ? 'on' : ''}
                      onClick={() => setClient({ ...client, mode: 'json' })}
                    >
                      {t('profiles.a_full_xray_client_config')}
                    </button>
                  </div>
                  {(client.mode || 'routing') === 'routing' ? (
                    <RoutingForm
                      r={client.routing || defaultRouting}
                      set={(r) => setClient({ ...client, routing: r })}
                    />
                  ) : (
                    <Field label={t('profiles.a_full_xray_client_config')} help={t('profiles.the_outbound_with_the_proxy')}>
                      <CodeEditor
                        lang="json"
                        value={client.config || '{\n  "outbounds": [{"tag": "proxy"}]\n}'}
                        onChange={(v) => setClient({ ...client, config: v })}
                        height={220}
                      />
                    </Field>
                  )}
                </>
              )}
            </div>
          </details>
        </div>
      </div>

      {pickerOpen && (
        <InboundPickerModal
          onClose={() => setPickerOpen(false)}
          onPick={(inbObj, inbPorts) => {
            const merged = mergeInboundIntoConfig(configText, ports, inbObj, inbPorts)
            setConfigText(merged.configJson)
            setPorts(merged.ports)
            setView('edit')
          }}
        />
      )}
    </Modal>
  )
}

function FleetUpdateModal({
  templateId,
  onClose,
  onUpdated,
}: {
  templateId: string
  onClose: () => void
  onUpdated: () => void
}) {
  const preview = useLoad(() => get<FleetUpdatePreview>(`xray/templates/${templateId}/update-nodes`), [templateId])
  const [selectedIds, setSelectedIds] = useState<number[]>([])
  const [overwriteIds, setOverwriteIds] = useState<number[]>([])
  const [openDiff, setOpenDiff] = useState<Record<number, boolean>>({})
  const [busy, setBusy] = useState(false)
  const act = useAction()

  useEffect(() => {
    if (!preview.data) return
    setSelectedIds(preview.data.nodes.filter((n) => !n.modified && n.outdated).map((n) => n.nodeId))
  }, [preview.data])

  const toggleClean = (nid: number, checked: boolean) => {
    setSelectedIds((prev) => (checked ? [...prev, nid] : prev.filter((x) => x !== nid)))
  }

  const toggleOverwrite = (nid: number, checked: boolean) => {
    setOverwriteIds((prev) => (checked ? [...prev, nid] : prev.filter((x) => x !== nid)))
    setSelectedIds((prev) => (checked ? Array.from(new Set([...prev, nid])) : prev.filter((x) => x !== nid)))
  }

  const runUpdate = async () => {
    if (selectedIds.length === 0) return
    setBusy(true)
    const res = await act(
      () =>
        post<FleetUpdateResult>(`xray/templates/${templateId}/update-nodes`, {
          nodeIds: selectedIds,
          overwriteNodeIds: overwriteIds,
        }),
    )
    setBusy(false)
    if (res) {
      await act(
        () => Promise.resolve(true),
        t('profiles.fleet_updated_toast', { ok: res.updated.length, skip: res.skipped.length }),
      )
      onUpdated()
      onClose()
    }
  }

  if (!preview.data) {
    return (
      <Modal title={t('profiles.fleet_update_title')} wide onClose={onClose}>
        <Loading error={preview.error} />
      </Modal>
    )
  }

  const cleanNodes = preview.data.nodes.filter((n) => !n.modified)
  const modifiedNodes = preview.data.nodes.filter((n) => n.modified)

  return (
    <Modal
      title={`${preview.data.templateTitle} · v${preview.data.latestVersion}`}
      wide
      onClose={onClose}
      footer={
        <>
          <span className="muted small grow">{t('profiles.fleet_keys_preserved_note')}</span>
          <button type="button" className="btn ghost" onClick={onClose}>{t('common.cancel')}</button>
          <button
            type="button"
            className="btn primary"
            disabled={busy || selectedIds.length === 0}
            onClick={runUpdate}
          >
            {busy ? <span className="spinner" /> : <Icon name="refresh" />}{' '}
            {t('profiles.update_nodes_btn', { n: selectedIds.length })}
          </button>
        </>
      }
    >
      {preview.data.nodes.length === 0 ? (
        <div className="muted">{t('profiles.not_applied_yet')}</div>
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
          {cleanNodes.length > 0 && (
            <div>
              <div className="label" style={{ marginBottom: 8 }}>{t('profiles.fleet_clean_nodes')}</div>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                {cleanNodes.map((n) => (
                  <label key={n.nodeId} className="row between inb pick-row" style={{ margin: 0, cursor: 'pointer' }}>
                    <div className="row" style={{ gap: 8 }}>
                      <input
                        type="checkbox"
                        checked={selectedIds.includes(n.nodeId)}
                        onChange={(e) => toggleClean(n.nodeId, e.target.checked)}
                      />
                      <span>
                        {n.flag} <b>{n.nodeName}</b> <span className="muted mono small">({n.nodeCode})</span>
                      </span>
                    </div>
                    <span className="mono small muted num">
                      v{n.appliedVersion} → v{n.latestVersion}
                    </span>
                  </label>
                ))}
              </div>
            </div>
          )}

          {modifiedNodes.length > 0 && (
            <div>
              <div className="label" style={{ marginBottom: 8 }}>{t('profiles.fleet_modified_nodes')}</div>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                {modifiedNodes.map((n) => (
                  <div
                    key={n.nodeId}
                    className="inb"
                    style={{ margin: 0, border: '1px solid var(--warning)' }}
                  >
                    <div className="row between" style={{ gap: 8 }}>
                      <label className="row" style={{ gap: 8, cursor: 'pointer' }}>
                        <input
                          type="checkbox"
                          checked={overwriteIds.includes(n.nodeId)}
                          onChange={(e) => toggleOverwrite(n.nodeId, e.target.checked)}
                        />
                        <span>
                          {n.flag} <b>{n.nodeName}</b> <span className="muted mono small">({n.nodeCode})</span>{' '}
                          <Badge color="amber">{t('profiles.overwrite_manual_edits')}</Badge>
                        </span>
                      </label>
                      <button
                        type="button"
                        className="btn sm ghost"
                        onClick={() => setOpenDiff((o) => ({ ...o, [n.nodeId]: !o[n.nodeId] }))}
                      >
                        {openDiff[n.nodeId] ? t('common.close') : t('profiles.show_diff_btn')}
                      </button>
                    </div>
                    {openDiff[n.nodeId] && (
                      <div className="grid2" style={{ gap: 8, marginTop: 10 }}>
                        <div>
                          <div className="small muted" style={{ marginBottom: 4 }}>{t('profiles.diff_current_on_node')}</div>
                          <CodeEditor lang="json" value={n.oldConfigJson} readOnly height={220} />
                        </div>
                        <div>
                          <div className="small muted" style={{ marginBottom: 4 }}>{t('profiles.diff_new_from_template')}</div>
                          <CodeEditor lang="json" value={n.newConfigJson} readOnly height={220} />
                        </div>
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}
    </Modal>
  )
}

type BatchApplyRowStatus =
  | { state: 'pending' }
  | { state: 'running' }
  | { state: 'ok' }
  | { state: 'error'; message: string }

function PickNodeForTemplateModal({
  tpl,
  nodes,
  onClose,
  onPickNode,
  onApplied,
}: {
  tpl: XrayTemplateInfo
  nodes: Node[]
  onClose: () => void
  onPickNode: (n: Node) => void
  onApplied: () => void
}) {
  const [selectedIds, setSelectedIds] = useState<number[]>([])
  const [running, setRunning] = useState(false)
  const [finished, setFinished] = useState(false)
  const [statuses, setStatuses] = useState<Record<number, BatchApplyRowStatus>>({})
  const confirm = useConfirm()

  const isEligible = (n: Node) => !tpl.needs.needsDomain || !!n.domain?.trim()
  const eligibleIds = useMemo(() => nodes.filter(isEligible).map((n) => n.id), [nodes, tpl.needs.needsDomain])
  const allEligibleSelected = eligibleIds.length > 0 && eligibleIds.every((id) => selectedIds.includes(id))
  const selectedNodes = nodes.filter((n) => selectedIds.includes(n.id))

  const toggleNode = (id: number) => {
    if (running || finished) return
    setSelectedIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
  }

  const toggleAllEligible = () => {
    if (running || finished) return
    setSelectedIds(allEligibleSelected ? [] : eligibleIds)
  }

  const applyBatch = async () => {
    if (selectedNodes.length === 0 || running) return
    if (selectedNodes.length === 1) {
      onPickNode(selectedNodes[0])
      return
    }
    const ok = await confirm(
      t('profiles.batch_apply_confirm', { title: tpl.title, n: selectedNodes.length }),
      t('profiles.apply_to_n_nodes', { n: selectedNodes.length }),
      false,
    )
    if (!ok) return

    setRunning(true)
    setFinished(false)
    const initial: Record<number, BatchApplyRowStatus> = {}
    for (const n of selectedNodes) initial[n.id] = { state: 'pending' }
    setStatuses(initial)

    let appliedCount = 0
    for (const n of selectedNodes) {
      setStatuses((prev) => ({ ...prev, [n.id]: { state: 'running' } }))
      try {
        await post(`nodes/${n.id}/xray-config/apply`, { templateId: tpl.id })
        appliedCount++
        setStatuses((prev) => ({ ...prev, [n.id]: { state: 'ok' } }))
      } catch (e: any) {
        setStatuses((prev) => ({ ...prev, [n.id]: { state: 'error', message: e?.message || String(e) } }))
      }
    }
    setRunning(false)
    setFinished(true)
    if (appliedCount > 0) onApplied()
  }

  const okCount = Object.values(statuses).filter((s) => s.state === 'ok').length
  const errCount = Object.values(statuses).filter((s) => s.state === 'error').length

  return (
    <Modal
      title={t('profiles.apply_to_nodes_title', { title: tpl.title })}
      wide={nodes.length > 0}
      onClose={() => { if (!running) onClose() }}
      footer={
        nodes.length > 0 ? (
          finished ? (
            <>
              <span className="muted small grow">
                {t('profiles.batch_summary', { ok: okCount, failed: errCount })}
              </span>
              <button type="button" className="btn primary" onClick={onClose}>
                {t('common.done')}
              </button>
            </>
          ) : (
            <>
              <button type="button" className="btn ghost" disabled={running} onClick={onClose}>
                {t('common.cancel')}
              </button>
              <button
                type="button"
                className="btn primary"
                disabled={running || selectedNodes.length === 0}
                onClick={() => void applyBatch()}
              >
                {running ? <span className="spinner" /> : <Icon name="check" />}{' '}
                {selectedNodes.length <= 1
                  ? t('nodes.apply_template_btn')
                  : t('profiles.apply_to_n_nodes', { n: selectedNodes.length })}
              </button>
            </>
          )
        ) : undefined
      }
    >
      {nodes.length === 0 ? (
        <div className="muted">{t('nodes.no_nodes')}</div>
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          {!running && !finished && eligibleIds.length > 0 && (
            <div className="row between" style={{ gap: 8 }}>
              <button type="button" className="btn sm ghost" onClick={toggleAllEligible}>
                {allEligibleSelected
                  ? t('profiles.clear_selection')
                  : t('profiles.select_all_eligible', { n: eligibleIds.length })}
              </button>
              {selectedIds.length > 0 && (
                <span className="muted small num">{selectedIds.length} / {nodes.length}</span>
              )}
            </div>
          )}
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
            {nodes.map((n) => {
              const checked = selectedIds.includes(n.id)
              const eligible = isEligible(n)
              const st = statuses[n.id]
              return (
                <label
                  key={n.id}
                  className="row between inb pick-row"
                  style={{ margin: 0, cursor: running || finished ? 'default' : 'pointer', alignItems: 'center', gap: 10 }}
                >
                  <div className="row" style={{ gap: 10, minWidth: 0, flex: 1 }}>
                    <input
                      type="checkbox"
                      checked={checked}
                      disabled={running || finished}
                      onChange={() => toggleNode(n.id)}
                    />
                    <div style={{ minWidth: 0 }}>
                      <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                        <span>{n.flag} <b>{n.name}</b> <span className="muted mono small">({n.code})</span></span>
                        {!eligible && <Badge color="amber">{t('profiles.needs_node_domain')}</Badge>}
                      </div>
                      <div className="small muted">{n.domain || t('nodes.no_domain')}</div>
                      {st?.state === 'error' && (
                        <div className="small pink-text" style={{ marginTop: 4 }}>{st.message}</div>
                      )}
                    </div>
                  </div>
                  <div className="row" style={{ gap: 6, flexWrap: 'nowrap' }}>
                    {st ? (
                      st.state === 'pending' ? (
                        <Badge>{t('profiles.batch_status_pending')}</Badge>
                      ) : st.state === 'running' ? (
                        <span className="row small muted" style={{ gap: 6 }}>
                          <span className="spinner" /> {t('profiles.batch_status_running')}
                        </span>
                      ) : st.state === 'ok' ? (
                        <Badge color="green">✓ {t('profiles.batch_status_ok')}</Badge>
                      ) : (
                        <Badge color="red">{t('profiles.batch_status_error')}</Badge>
                      )
                    ) : !running && !finished && selectedIds.length === 0 ? (
                      <button
                        type="button"
                        className="btn sm ghost"
                        onClick={(e) => {
                          e.preventDefault()
                          onPickNode(n)
                        }}
                      >
                        {t('nodes.apply_template_btn')}
                      </button>
                    ) : null}
                  </div>
                </label>
              )
            })}
          </div>
        </div>
      )}
    </Modal>
  )
}
