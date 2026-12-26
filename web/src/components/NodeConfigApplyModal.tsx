import { ChangeEvent, useEffect, useMemo, useRef, useState } from 'react'
import {
  AnalyzedConfig,
  ApiError,
  get,
  Group,
  Node,
  NodeConfigPreviewResult,
  PortRule,
  post,
  RuleProblem,
  TemplateInboundSummary,
  XrayTemplateInfo,
} from '../api'
import { CodeEditor, parseObject, pretty } from '../code'
import { t } from '../i18n'
import { scrubDemoText, useDemo } from '../mode'
import { Badge, CopyField, Field, Icon, Loading, Modal, useAction, useLoad, useToast } from '../ui'
import { hasBlockRuTraffic } from '../xrayRouting'
import { extractInboundTagsFromJson, NodeNeedsSummary, PortRulesEditor } from './PortRulesEditor'

type ApplyPreview = NodeConfigPreviewResult & {
  blocked?: boolean
  portRuleIndexes?: number[]
}

export function NodeConfigApplyModal({
  node,
  initialMode = 'template',
  initialTemplateId,
  onClose,
  onApplied,
}: {
  node: Node
  initialMode?: 'template' | 'paste'
  initialTemplateId?: string
  onClose: () => void
  onApplied: () => void
}) {
  const { demo } = useDemo()
  const firstConfig = !node.hasConfig && !node.inbounds?.length
  const templates = useLoad(() => get<XrayTemplateInfo[]>('xray/templates'), [], 0, {
    cacheKey: 'xray/templates',
    staleTimeMs: 15000,
  })
  const groups = useLoad(() => get<Group[]>('groups'), [], 0, {
    cacheKey: 'groups',
    staleTimeMs: 15000,
    enabled: firstConfig,
  })
  const defaultGroup = groups.data?.find((g) => g.name === 'Основная')
  const defaultGroupCovered = groups.data != null && (
    !defaultGroup ||
    defaultGroup.rules?.some((r) =>
      r.kind === 'all' || r.kind === 'all_everything' ||
      ((r.kind === 'node' || r.kind === 'node_exclude') && r.refId === node.id),
    )
  )
  const showGrantDefaultGroup = firstConfig && !defaultGroupCovered
  const [mode, setMode] = useState<'template' | 'paste'>(initialMode)
  const [selection, setSelection] = useState<string[] | null>(null)
  const [appendRequested, setAppend] = useState(false)
  const append = !!node.hasConfig && appendRequested
  const [grantDefaultGroup, setGrantDefaultGroup] = useState(false)
  const [domainDraft, setDomainDraft] = useState<string>(node.domain || '')

  // Paste mode state
  const [rawPaste, setRawPaste] = useState('')
  const [analyzed, setAnalyzed] = useState<AnalyzedConfig | null>(null)
  const [analyzeErr, setAnalyzeErr] = useState<string | null>(null)
  const [pastePorts, setPastePorts] = useState<PortRule[]>([])
  const [importClients, setImportClients] = useState(true)
  const [saveAsTpl, setSaveAsTpl] = useState(false)
  const [tplTitle, setTplTitle] = useState('')
  const [replaceTemplateID, setReplaceTemplateID] = useState('')
  const replaceTemplate = templates.data?.find((tpl) => !tpl.builtin && tpl.id === replaceTemplateID)
  const fileRef = useRef<HTMLInputElement>(null)

  // Preview state
  const [previewTab, setPreviewTab] = useState<'summary' | 'xray' | 'nginx'>('summary')
  const [preview, setPreview] = useState<ApplyPreview | null>(null)
  const [previewErr, setPreviewErr] = useState<string | null>(null)
  const [previewLoading, setPreviewLoading] = useState(false)
  const [applying, setApplying] = useState(false)
  const act = useAction()

  const currentTemplateIds = useMemo(
    () => new Set((node.inbounds ?? []).map((inbound) => inbound.templateId).filter((id): id is string => !!id)),
    [node.inbounds],
  )
  const defaultIds = useMemo(() => {
    if (initialTemplateId) return [initialTemplateId]
    const fromNode = node.templateIds?.length
      ? node.templateIds.filter(Boolean)
      : Array.from(currentTemplateIds)
    if (fromNode.length > 0) return fromNode
    if (node.templateId) return [node.templateId]
    return templates.data?.[0]?.id ? [templates.data[0].id] : []
  }, [initialTemplateId, node.templateIds, currentTemplateIds, node.templateId, templates.data])
  const selectedIds = useMemo(() => {
    const ids = selection ?? defaultIds
    return append ? ids.filter((id) => !currentTemplateIds.has(id)) : ids
  }, [selection, defaultIds, append, currentTemplateIds])

  // Debounced analyze when pasting custom config.json
  useEffect(() => {
    if (mode !== 'paste') return
    if (!rawPaste.trim()) {
      setAnalyzed(null)
      setAnalyzeErr(null)
      setPastePorts([])
      return
    }
    const ac = new AbortController()
    const timer = setTimeout(() => {
      post<AnalyzedConfig>('xray/analyze', { raw: rawPaste, forTemplate: false }, ac.signal)
        .then((res) => {
          if (ac.signal.aborted) return
          setAnalyzed(res)
          setPastePorts(res.ports || [])
          setAnalyzeErr(null)
        })
        .catch((e: any) => {
          if (ac.signal.aborted) return
          setAnalyzed(null)
          setAnalyzeErr(e?.message || String(e))
        })
    }, 300)
    return () => {
      clearTimeout(timer)
      ac.abort()
    }
  }, [rawPaste, mode])

  const templateTitleMissing = mode === 'paste' && !append && saveAsTpl && !tplTitle.trim()
  const replaceTemplateMissing = mode === 'paste' && !append && saveAsTpl && !!replaceTemplateID && !replaceTemplate
  const templateSaveIncomplete = templateTitleMissing || replaceTemplateMissing
  const applyPayload = useMemo(() => {
    const dom = domainDraft.trim()
    const domainPart = dom && dom !== node.domain ? { domain: dom } : {}
    const appendPart = append ? { append: true } : {}
    if (mode === 'template') {
      if (selectedIds.length === 0) return null
      return {
        ...(selectedIds.length === 1 ? { templateId: selectedIds[0] } : { templateIds: selectedIds }),
        grantDefaultGroup: showGrantDefaultGroup && grantDefaultGroup,
        ...domainPart,
        ...appendPart,
      }
    }
    if (!analyzed) return null
    const saveTemplate = !append && saveAsTpl && !templateSaveIncomplete
    const title = tplTitle.trim()
    return {
      configJson: analyzed.configJson,
      ports: pastePorts,
      importClients: importClients && (analyzed.clients?.length || 0) > 0,
      grantDefaultGroup: showGrantDefaultGroup && grantDefaultGroup,
      detachTemplate: !saveTemplate,
      ...(saveTemplate ? { saveAsTemplate: {
        id: replaceTemplate?.id ?? '', title, summary: replaceTemplate?.summary ?? '', replace: !!replaceTemplate,
      } } : {}),
      ...domainPart,
      ...appendPart,
    }
  }, [mode, selectedIds, analyzed, pastePorts, importClients, saveAsTpl, tplTitle, templateSaveIncomplete, replaceTemplate, domainDraft, node.domain, append, showGrantDefaultGroup, grantDefaultGroup])

  // Live preview of what will happen on the node
  useEffect(() => {
    if (!applyPayload) {
      setPreview(null)
      setPreviewErr(null)
      setPreviewLoading(false)
      return
    }
    const ac = new AbortController()
    setPreviewLoading(true)
    const timer = setTimeout(() => {
      post<ApplyPreview>(`nodes/${node.id}/xray-config/preview`, applyPayload, ac.signal)
        .then((res) => {
          if (ac.signal.aborted) return
          setPreview(res)
          setPreviewErr(null)
          setPreviewLoading(false)
        })
        .catch((e: any) => {
          if (ac.signal.aborted) return
          setPreview(null)
          setPreviewErr(e?.message || String(e))
          setPreviewLoading(false)
        })
    }, 220)
    return () => {
      clearTimeout(timer)
      ac.abort()
    }
  }, [node.id, JSON.stringify(applyPayload)])

  const onPickFile = (e: ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0]
    if (!f) return
    const reader = new FileReader()
    reader.onload = () => setRawPaste(String(reader.result || ''))
    reader.readAsText(f)
    e.target.value = ''
  }

  const needsDomainInput =
    !node.domain &&
    ((mode === 'template' && templates.data?.some((tpl) => selectedIds.includes(tpl.id) && tpl.needs.needsDomain)) ||
      !!preview?.needs.needsDomain || (mode === 'paste' && !!analyzed?.needs.needsDomain))

  const hasBlockingProblem =
    !applyPayload ||
    templateSaveIncomplete ||
    !preview?.compiledXray ||
    previewLoading ||
    !!previewErr ||
    !!preview?.blocked ||
    preview?.problems?.some((problem) => problem.startsWith('xray: ')) ||
    (preview?.ruleProblems && preview.ruleProblems.length > 0) ||
    (needsDomainInput && !domainDraft.trim())

  const submitApply = async () => {
    if (!applyPayload || hasBlockingProblem) return
    setApplying(true)
    const res = await act(
      () => post(`nodes/${node.id}/xray-config/apply`, applyPayload).catch((error: unknown) => {
        if (error instanceof ApiError && error.status === 409 && error.message === 'node configuration changed during apply; retry') {
          throw new Error(t('nodes.config_changed_during_apply'))
        }
        throw error
      }),
      t('nodes.config_applied_ok'),
    )
    setApplying(false)
    if (res !== undefined) {
      onApplied()
      onClose()
    }
  }

  const pasteInboundTags = useMemo(
    () => (analyzed ? extractInboundTagsFromJson(analyzed.configJson) : []),
    [analyzed],
  )
  const editorProblems: RuleProblem[] = []
  const previewProblems = [...(preview?.problems ?? [])]
  for (const problem of preview?.ruleProblems ?? []) {
    const index = append ? preview?.portRuleIndexes?.[problem.index] : problem.index
    if (mode === 'paste' && index !== undefined && index >= 0 && index < pastePorts.length) {
      editorProblems.push({ ...problem, index })
    } else {
      previewProblems.push(index === -1
        ? t('nodes.existing_port_rule_problem', { message: problem.message })
        : t('nodes.port_rule_problem', { n: problem.index + 1, message: problem.message }))
    }
  }

  return (
    <Modal
      title={`${node.flag ? node.flag + ' ' : ''}${node.name} · ${t('nodes.apply_config_title')}`}
      xl
      onClose={onClose}
      footer={
        <>
          <div className="grow small muted">
            {previewLoading
              ? t('nodes.preview_updating')
              : (preview || previewErr) && hasBlockingProblem
                ? t('nodes.preview_blocked_hint')
                : preview
                  ? t('nodes.preview_ready_hint')
                  : ''}
          </div>
          <button type="button" className="btn ghost" onClick={onClose}>
            {t('common.cancel')}
          </button>
          <button
            type="button"
            className="btn primary"
            disabled={applying || hasBlockingProblem}
            onClick={submitApply}
          >
            {applying ? <span className="spinner" /> : <Icon name="check" />} {t('nodes.apply_to_this_node')}
          </button>
        </>
      }
    >
      <div className="row between" style={{ marginBottom: 16, gap: 12, flexWrap: 'wrap' }}>
        <div className="seg">
          <button type="button" className={mode === 'template' ? 'on' : ''} onClick={() => setMode('template')}>
            {t('nodes.apply_mode_template')}
          </button>
          <button type="button" className={mode === 'paste' ? 'on' : ''} onClick={() => setMode('paste')}>
            {t('nodes.apply_mode_paste')}
          </button>
        </div>
        {node.hasConfig && (
          <label className="check">
            <input type="checkbox" checked={append} onChange={(e) => setAppend(e.target.checked)} />
            {t('nodes.append_to_current_config')}
          </label>
        )}
        {showGrantDefaultGroup && (
          <label className="check">
            <input type="checkbox" checked={grantDefaultGroup} onChange={(e) => setGrantDefaultGroup(e.target.checked)} />
            {t('nodes.grant_default_group')}
          </label>
        )}
        {mode === 'paste' && (
          <div>
            <input ref={fileRef} type="file" accept=".json,application/json,text/plain" hidden onChange={onPickFile} />
            <button type="button" className="btn sm" onClick={() => fileRef.current?.click()}>
              <Icon name="upload" /> {t('nodes.load_json_file')}
            </button>
          </div>
        )}
      </div>

      <div className="editor-split">
        {/* Left column: template picker OR paste config.json */}
        <div>
          {mode === 'template' ? (
            !templates.data ? (
              <Loading error={templates.error} />
            ) : (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                {templates.data.map((tpl) => {
                  const active = selectedIds.includes(tpl.id)
                  const current = currentTemplateIds.has(tpl.id)
                  const unavailable = append && current
                  return (
                    <div key={tpl.id} className="tpl-pick">
                      <button
                        type="button"
                        className={'tpl-pick-btn' + (active ? ' selected' : '')}
                        disabled={unavailable}
                        onClick={() => setSelection(active
                          ? selectedIds.filter((id) => id !== tpl.id)
                          : [...selectedIds, tpl.id])}
                      >
                        <div className="row between" style={{ gap: 8, marginBottom: 4 }}>
                          <b style={{ fontSize: 14 }}>{tpl.title}</b>
                          <div className="row" style={{ gap: 6 }}>
                            {current && <Badge color="green">{t('nodes.current_on_node')}</Badge>}
                            {hasBlockRuTraffic(tpl.configJson) && <Badge color="pink">{t('profiles.block_ru_badge')}</Badge>}
                            <Badge>{tpl.builtin ? t('profiles.built_in') : t('profiles.own_2')}</Badge>
                          </div>
                        </div>
                        {tpl.summary && (
                          <div className="small text-2" style={{ marginBottom: 8 }}>
                            {tpl.summary}
                          </div>
                        )}
                        <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}>
                          {tpl.inbounds.map((inb) => (
                            <span key={inb.tag} className="chip static mono num">
                              {inb.protocol} · {inb.network}
                              {inb.security ? ` · ${inb.security}` : ''} · {inb.port}
                            </span>
                          ))}
                          <NodeNeedsSummary needs={tpl.needs} compact />
                        </div>
                      </button>
                      <input
                        className="tpl-pick-check"
                        type="checkbox"
                        aria-label={tpl.title}
                        checked={active}
                        disabled={unavailable}
                        onChange={(e) => setSelection(e.target.checked
                          ? [...selectedIds, tpl.id]
                          : selectedIds.filter((id) => id !== tpl.id))}
                      />
                    </div>
                  )
                })}
              </div>
            )
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
              <Field label="config.json" help={t('nodes.paste_json_help')}>
                <CodeEditor lang="json" value={rawPaste} onChange={setRawPaste} height={240} />
              </Field>
              {analyzeErr && <div className="alert pink">{analyzeErr}</div>}
              {analyzed && (
                <>
                  {analyzed.notes && analyzed.notes.length > 0 && (
                    <div className="alert" style={{ padding: '10px 12px' }}>
                      <div className="small" style={{ fontWeight: 600, marginBottom: 4 }}>
                        {t('nodes.analyzed_notes_title')}
                      </div>
                      <ul className="list-plain small muted">
                        {analyzed.notes.map((n, i) => (
                          <li key={i}>{n}</li>
                        ))}
                      </ul>
                    </div>
                  )}

                  {(analyzed.clients?.length || 0) > 0 && (
                    <label className="check">
                      <input
                        type="checkbox"
                        checked={importClients}
                        onChange={(e) => setImportClients(e.target.checked)}
                      />{' '}
                      {t('nodes.import_extracted_clients', { n: analyzed.clients!.length })}
                    </label>
                  )}

                  {!append && (
                    <label className="check">
                      <input
                        type="checkbox"
                        checked={saveAsTpl}
                        onChange={(e) => setSaveAsTpl(e.target.checked)}
                      />{' '}
                      {t('nodes.also_save_as_template')}
                    </label>
                  )}
                  {!append && saveAsTpl && (
                    <>
                      <Field label={t('profiles.template_title')}>
                        <input
                          className="input sm"
                          value={tplTitle}
                          placeholder={`${node.name} Xray`}
                          onChange={(e) => setTplTitle(e.target.value)}
                        />
                      </Field>
                      <Field label={t('nodes.template_save_target')}>
                        <select className="input sm" value={replaceTemplateID} onChange={(e) => {
                          const existing = templates.data?.find((tpl) => tpl.id === e.target.value)
                          setReplaceTemplateID(e.target.value)
                          if (existing) setTplTitle(existing.title)
                        }}>
                          <option value="">{t('nodes.template_save_new')}</option>
                          {templates.data?.filter((tpl) => !tpl.builtin).map((tpl) => (
                            <option key={tpl.id} value={tpl.id}>{t('nodes.template_save_replace', { title: tpl.title })}</option>
                          ))}
                        </select>
                      </Field>
                      {templateSaveIncomplete && (
                        <div className="small amber-text" role="status">
                          {templateTitleMissing ? t('nodes.template_save_incomplete') : t('nodes.template_save_target_missing')}
                        </div>
                      )}
                    </>
                  )}

                  <PortRulesEditor
                    rules={pastePorts}
                    onChange={setPastePorts}
                    inboundTags={pasteInboundTags}
                    needs={preview?.needs || analyzed.needs}
                    problems={editorProblems}
                  />
                </>
              )}
            </div>
          )}
        </div>

        {/* Right column: live "What will happen on the node" preview */}
        <div className="preview-pane" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          {needsDomainInput && (
            <div className="card card-pad" style={{ border: '1px solid var(--warning)' }}>
              <Field label={t('nodes.node_domain')} help={t('nodes.an_a_record_to_the')}>
                <input
                  className="input mono"
                  value={domainDraft}
                  placeholder="nl.example.com"
                  onChange={(e) => setDomainDraft(e.target.value)}
                />
              </Field>
            </div>
          )}

          <div className="card">
            <div className="card-head">
              <h3>{t('nodes.what_will_be_on_node')}</h3>
              <div className="seg sm">
                <button
                  type="button"
                  className={previewTab === 'summary' ? 'on' : ''}
                  onClick={() => setPreviewTab('summary')}
                >
                  {t('nodes.preview_summary')}
                </button>
                <button
                  type="button"
                  className={previewTab === 'xray' ? 'on' : ''}
                  onClick={() => setPreviewTab('xray')}
                >
                  config.json
                </button>
                <button
                  type="button"
                  className={previewTab === 'nginx' ? 'on' : ''}
                  onClick={() => setPreviewTab('nginx')}
                >
                  nginx.conf
                </button>
              </div>
            </div>

            {!previewErr && previewProblems.length > 0 && (
              <div className="card-pad">
                <div className="alert pink">
                  <ul className="list-plain" style={{ color: 'inherit' }}>
                    {previewProblems.map((p, i) => (
                      <li key={i}>{demo ? scrubDemoText(p) : p}</li>
                    ))}
                  </ul>
                </div>
              </div>
            )}
            <div className="card-pad">
              {previewErr ? (
                <div className="alert pink">{demo ? scrubDemoText(previewErr) : previewErr}</div>
              ) : !preview ? (
                <div className="muted small">
                  {mode === 'paste' && !rawPaste.trim()
                    ? t('nodes.paste_to_see_preview')
                    : mode === 'template' && templates.data && selectedIds.length === 0
                      ? t('nodes.select_templates')
                      : t('common.loading')}
                </div>
              ) : previewTab === 'xray' ? (
                preview.compiledXray && <CodeEditor lang="json" value={demo ? scrubDemoText(preview.compiledXray) : preview.compiledXray} readOnly height={420} />
              ) : previewTab === 'nginx' ? (
                preview.compiledNginx && <pre className="code" style={{ maxHeight: 420, fontSize: 12.5, lineHeight: 1.55 }}>
                  {demo ? scrubDemoText(preview.compiledNginx) : preview.compiledNginx}
                </pre>
              ) : preview.ruleProblems?.length ? null : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
                  {preview.removedInbounds && preview.removedInbounds.length > 0 && (
                    <div className="alert amber">
                      <div style={{ fontWeight: 600, marginBottom: 4 }}>{t('nodes.removed_inbounds_warn')}</div>
                      <ul className="list-plain small">
                        {preview.removedInbounds.map((ri) => {
                          const refs = [
                            ri.cascades?.length ? `${t('profiles.cascades')}: ${ri.cascades.join(', ')}` : '',
                            ri.balancers?.length ? `${t('profiles.balancers')}: ${ri.balancers.join(', ')}` : '',
                          ].filter(Boolean)
                          return (
                            <li key={ri.id} className="mono">
                              {ri.tag}
                              {refs.length > 0 ? ` (${refs.join(' · ')})` : ''}
                            </li>
                          )
                        })}
                      </ul>
                    </div>
                  )}

                  <div>
                    <div className="label" style={{ marginBottom: 8 }}>
                      {t('nodes.subscription_endpoints')}
                    </div>
                    {!preview.inbounds?.length ? (
                      <div className="muted small">{t('nodes.no_client_inbounds_in_cfg')}</div>
                    ) : (
                      preview.inbounds.map((ep) => (
                        <div key={ep.tag} className="inb">
                          <div className="row between" style={{ gap: 8 }}>
                            <div>
                              <b className="mono">{ep.tag}</b>{' '}
                              <span className="muted small">
                                · {ep.protocol}/{ep.network}
                                {ep.security ? `/${ep.security}` : ''}
                              </span>
                              <div className="small text-2 mono num">
                                {demo ? `:${ep.port}` : `${ep.address}:${ep.port}${ep.sni ? ` · SNI ${ep.sni}` : ''}`}
                                {ep.path ? ` · ${ep.path}` : ''}
                              </div>
                            </div>
                            <Badge color="green">{demo ? scrubDemoText(ep.remark) : ep.remark}</Badge>
                          </div>
                          {!demo && ep.sampleLink && (
                            <div style={{ marginTop: 8 }}>
                              <CopyField value={ep.sampleLink} />
                            </div>
                          )}
                        </div>
                      ))
                    )}
                  </div>

                  <NodeNeedsSummary needs={preview.needs} checklist={preview.checklist} />
                </div>
              )}
            </div>
          </div>
        </div>
      </div>
    </Modal>
  )
}

export function InboundPickerModal({
  onClose,
  onPick,
}: {
  onClose: () => void
  onPick: (inboundObj: Record<string, any>, ports: PortRule[], source?: { templateId: string; templateTag: string }) => void
}) {
  const templates = useLoad(() => get<XrayTemplateInfo[]>('xray/templates'), [], 0, {
    cacheKey: 'xray/templates',
    staleTimeMs: 15000,
  })
  const toast = useToast()

  const pick = (templateId: string, inb: TemplateInboundSummary) => {
    try {
      const parsed = JSON.parse(inb.inboundJson)
      onPick(parsed, inb.ports || [], { templateId, templateTag: inb.tag })
      onClose()
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), true)
    }
  }

  return (
    <Modal title={t('profiles.add_inbound_from_template')} wide onClose={onClose}>
      {!templates.data ? (
        <Loading error={templates.error} />
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          {templates.data.map((tpl) => (
            <div key={tpl.id} className="card card-pad" style={{ background: 'var(--container-low)' }}>
              <div className="row between" style={{ marginBottom: 8 }}>
                <b>{tpl.title}</b>
                <span className="muted mono small">{tpl.id}</span>
              </div>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                {tpl.inbounds.map((inb) => (
                  <div key={inb.tag} className="row between inb" style={{ margin: 0 }}>
                    <div>
                      <b className="mono">{inb.tag}</b>{' '}
                      <span className="muted small num">
                        · {inb.protocol} / {inb.network}
                        {inb.security ? ` / ${inb.security}` : ''} · {inb.port}
                      </span>
                    </div>
                    <button type="button" className="btn sm primary" onClick={() => pick(tpl.id, inb)}>
                      <Icon name="plus" /> {t('common.add')}
                    </button>
                  </div>
                ))}
              </div>
            </div>
          ))}
        </div>
      )}
    </Modal>
  )
}

export function mergeInboundIntoConfig(
  currentConfigJson: string,
  currentPorts: PortRule[],
  inboundObj: Record<string, any>,
  inboundPorts: PortRule[],
): { configJson: string; ports: PortRule[]; tag: string } {
  const { value, error } = parseObject(currentConfigJson)
  if (error) throw new Error(error)
  const doc = value ?? { inbounds: [] }
  const list = Array.isArray(doc.inbounds) ? [...doc.inbounds] : []
  const usedTags = new Set(list.map((x: any) => String(x?.tag || '')))
  const baseTag = String(inboundObj.tag || inboundObj.protocol || 'inbound')
  let newTag = baseTag
  let n = 2
  while (usedTags.has(newTag)) {
    newTag = `${baseTag}-${n++}`
  }
  const cloned = JSON.parse(JSON.stringify(inboundObj))
  cloned.tag = newTag
  list.push(cloned)
  doc.inbounds = list

  const incomingPorts = inboundPorts.map((rule) =>
    rule.inboundTag === baseTag ? { ...rule, inboundTag: newTag } : rule,
  )
  const seen = new Set<string>()
  const nextPorts = [...currentPorts, ...incomingPorts].filter((rule) => {
    const normalized = { ...rule, proto: rule.proto?.trim().toLowerCase() || 'tcp' }
    const key = JSON.stringify(
      Object.entries(normalized)
        .filter(([, value]) => value != null && value !== '' && value !== 0 && !(Array.isArray(value) && value.length === 0))
        .sort(([a], [b]) => a.localeCompare(b)),
    )
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
  return { configJson: pretty(doc), ports: nextPorts, tag: newTag }
}
