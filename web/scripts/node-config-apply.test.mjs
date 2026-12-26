import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { createElement } from 'react'
import * as jsxRuntime from 'react/jsx-runtime'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript'

const source = readFileSync(new URL('../src/components/NodeConfigApplyModal.tsx', import.meta.url), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { jsx: ts.JsxEmit.ReactJSX, module: ts.ModuleKind.CommonJS },
})
const loadModal = new Function('require', 'exports', outputText)

function renderModal({ tab = 'summary', preview = null, paste = false, append = false, grantDefaultGroup = false, node = {}, templates = [], groups = null, initialTemplateId = 'new', saveAsTemplate = false, title = '', replace = '', needsDomain = false, onPreviewPayload } = {}) {
  // Seed the modal between requests so all preview tabs can be rendered without a browser.
  const states = {
    2: append,
    3: grantDefaultGroup,
    6: paste ? { configJson: '{"inbounds":[]}', needs: { needsDomain } } : null,
    8: [{ kind: 'open_port', port: 8080 }, { kind: 'open_port', port: 70000 }],
    10: saveAsTemplate,
    11: title,
    12: replace,
    13: tab,
    14: preview,
  }
  let stateIndex = 0
  const modules = {
    'react/jsx-runtime': jsxRuntime,
    react: {
      useState: (initial) => {
        const index = stateIndex++
        return [Object.hasOwn(states, index) ? states[index] : initial, () => {}]
      },
      useEffect: (_fn, deps) => {
        if (typeof deps?.[1] === 'string' && deps[1].startsWith('{')) onPreviewPayload?.(JSON.parse(deps[1]))
      },
      useMemo: (compute) => compute(),
      useRef: () => ({ current: null }),
    },
    '../api': {},
    '../code': { CodeEditor: ({ readOnly }) => readOnly ? createElement('div', null, 'preview editor') : null },
    '../i18n': { t: (key, vars) => vars ? `${key} ${vars.message}` : key },
    '../mode': { useDemo: () => ({ demo: false }) },
    '../ui': {
      Badge: ({ children }) => children,
      Field: ({ children }) => children,
      Icon: () => null,
      Modal: ({ children, footer }) => createElement('section', null, children, footer),
      useLoad: (_fn, _deps, _refresh, opts) => ({
        data: (typeof opts === 'string' ? opts : opts?.cacheKey) === 'groups' ? groups : templates,
      }),
      useAction: () => {},
    },
    '../xrayRouting': { hasBlockRuTraffic: () => false },
    './PortRulesEditor': {
      extractInboundTagsFromJson: () => [],
      NodeNeedsSummary: () => null,
      PortRulesEditor: ({ problems }) => createElement('div', null,
        problems.map(({ index, message }) => createElement('p', { key: index }, `row ${index}: ${message}`))),
    },
  }
  const exports = {}
  loadModal((module) => modules[module], exports)
  return renderToStaticMarkup(createElement(exports.NodeConfigApplyModal, {
    node: { id: 1, name: 'Test', domain: 'node.example', hasConfig: true, inbounds: [], ...node },
    initialMode: paste ? 'paste' : 'template',
    initialTemplateId,
  }))
}

test('append preview highlights the pasted row and explains errors in retained port rules', () => {
  const html = renderModal({
    paste: true,
    append: true,
    preview: {
      needs: {},
      portRuleIndexes: [-1, -1, 1],
      ruleProblems: [{ index: 0, message: 'invalid retained port' }, { index: 2, message: 'invalid pasted port' }],
    },
  })
  assert.match(html, /row 1: invalid pasted port/)
  assert.match(html, /nodes\.existing_port_rule_problem invalid retained port/)
  assert.doesNotMatch(html, /row 0: invalid retained port/)
  assert.match(html, /class="btn primary" disabled=""/)
})

test('an unfinished template save keeps the preview and domain field active, but blocks Apply', () => {
  for (const [draft, wantKey] of [
    [{}, /nodes\.template_save_incomplete/],
    [{ title: 'Template', replace: 'missing' }, /nodes\.template_save_target_missing/],
  ]) {
    let payload
    const html = renderModal({
      paste: true, saveAsTemplate: true, ...draft, needsDomain: true,
      node: { domain: '', hasConfig: false },
      preview: { needs: { needsDomain: true }, inbounds: [], compiledXray: '{}' },
      onPreviewPayload: value => { payload = value },
    })
    assert.equal(payload.configJson, '{"inbounds":[]}')
    assert.equal(payload.saveAsTemplate, undefined)
    assert.equal(payload.grantDefaultGroup, false)
    assert.match(html, wantKey)
    assert.match(html, /preview-pane[\s\S]+placeholder=/)
    assert.match(html, /class="btn primary" disabled=""/)
  }
})

test('blocking preview messages appear on all tabs and replace the ready hint', () => {
  for (const tab of ['summary', 'xray', 'nginx']) {
    const html = renderModal({
      tab,
      preview: { needs: {}, inbounds: [], blocked: true, problems: ['xray config failed'], compiledXray: '' },
    })
    assert.match(html, /xray config failed/)
    assert.match(html, /nodes\.preview_blocked_hint/)
    assert.doesNotMatch(html, /nodes\.preview_ready_hint|preview editor/)
    assert.match(html, /class="btn primary" disabled=""/)
  }

  const html = renderModal({
    tab: 'xray',
    preview: { needs: {}, blocked: true, problems: ['nginx listener conflict'], compiledXray: '{}' },
  })
  assert.match(html, /nginx listener conflict/)
  assert.match(html, /preview editor/)
  assert.match(html, /class="btn primary" disabled=""/)

  const xrayCheck = renderModal({
    tab: 'xray',
    preview: { needs: {}, problems: ['xray: invalid config'], compiledXray: '{}' },
  })
  assert.match(xrayCheck, /xray: invalid config/)
  assert.match(xrayCheck, /nodes\.preview_blocked_hint/)
  assert.match(xrayCheck, /class="btn primary" disabled=""/)
})

test('append is hidden on an empty node and uses inbound provenance on configured nodes', () => {
  assert.doesNotMatch(renderModal({ node: { hasConfig: false } }), /nodes\.append_to_current_config/)

  const html = renderModal({
    node: { templateId: 'stale-link', inbounds: [{ templateId: 'new', enabled: false }] },
    append: true,
    templates: ['new', 'stale-link'].map((id) => ({ id, title: id, inbounds: [] })),
  })
  assert.match(html, /class="tpl-pick-btn" disabled=""><div[^>]*><b[^>]*>new<\/b>/)
  assert.match(html, /class="tpl-pick-btn"><div[^>]*><b[^>]*>stale-link<\/b>/)
  assert.match(html, /nodes\.current_on_node/)
  assert.match(html, /nodes\.select_templates/)
})

test('removedInbounds lists affected cascades and balancers', () => {
  const html = renderModal({
    preview: {
      needs: {},
      inbounds: [],
      compiledXray: '{}',
      removedInbounds: [
        { id: 1, tag: 'vless-in', cascades: ['NL → DE'], balancers: ['EU Auto', 'Fast'] },
        { id: 2, tag: 'hy2-in', balancers: ['Backup'] },
        { id: 3, tag: 'cascade-only', cascades: ['RU → FI'] },
        { id: 4, tag: 'plain-in' },
      ],
    },
  })
  assert.match(html, /nodes\.removed_inbounds_warn/)
  assert.match(html, /vless-in \(profiles\.cascades: NL → DE · profiles\.balancers: EU Auto, Fast\)/)
  assert.match(html, /hy2-in \(profiles\.balancers: Backup\)/)
  assert.match(html, /cascade-only \(profiles\.cascades: RU → FI\)/)
  assert.match(html, /<li class="mono">plain-in<\/li>/)
})

test('multi-template node preselects all applied templates when initialTemplateId is omitted', () => {
  const html = renderModal({
    initialTemplateId: '',
    node: {
      templateIds: ['xhttp', 'hy2'],
      inbounds: [{ templateId: 'xhttp', enabled: true }, { templateId: 'hy2', enabled: true }],
    },
    templates: ['xhttp', 'hy2', 'vision'].map((id) => ({ id, title: id, inbounds: [], needs: {} })),
  })
  assert.match(html, /class="tpl-pick-btn selected"><div[^>]*><b[^>]*>xhttp<\/b>/)
  assert.match(html, /class="tpl-pick-btn selected"><div[^>]*><b[^>]*>hy2<\/b>/)
  assert.match(html, /class="tpl-pick-btn"><div[^>]*><b[^>]*>vision<\/b>/)
})

test('grantDefaultGroup checkbox is shown only on unconfigured nodes when default group lacks AccessAll', () => {
  for (const tc of [
    { name: 'default group absent', groups: [], node: { hasConfig: false } },
    { name: 'default group has all', groups: [{ id: 1, name: 'Основная', rules: [{ kind: 'all', refId: 0 }] }], node: { hasConfig: false } },
    { name: 'default group has all_everything', groups: [{ id: 1, name: 'Основная', rules: [{ kind: 'all_everything', refId: 0 }] }], node: { hasConfig: false } },
    { name: 'default group excludes node', groups: [{ id: 1, name: 'Основная', rules: [{ kind: 'node_exclude', refId: 1 }] }], node: { id: 1, hasConfig: false } },
    { name: 'configured node', groups: [{ id: 1, name: 'Основная', rules: [] }], node: { hasConfig: true } },
  ]) {
    let payload
    const html = renderModal({
      ...tc,
      grantDefaultGroup: true,
      onPreviewPayload: value => { payload = value },
    })
    assert.doesNotMatch(html, /nodes\.grant_default_group/, tc.name)
    assert.equal(payload.grantDefaultGroup, false, tc.name)
  }

  for (const tc of [
    { name: 'loading groups', groups: null },
    { name: 'granular default group', groups: [{ id: 1, name: 'Основная', rules: [{ kind: 'node', refId: 99 }] }] },
  ]) {
    let payload
    const html = renderModal({
      node: { id: 1, hasConfig: false, inbounds: [] },
      groups: tc.groups,
      grantDefaultGroup: true,
      onPreviewPayload: value => { payload = value },
    })
    assert.match(html, /nodes\.grant_default_group/, tc.name)
    assert.equal(payload.grantDefaultGroup, true, tc.name)
  }
})



