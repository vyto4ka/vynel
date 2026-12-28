import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { createElement } from 'react'
import * as jsxRuntime from 'react/jsx-runtime'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript'

const source = readFileSync(new URL('../src/pages/Profiles.tsx', import.meta.url), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { jsx: ts.JsxEmit.ReactJSX, module: ts.ModuleKind.CommonJS },
})
const loadProfiles = new Function('require', 'exports', outputText)

function renderTemplatesPage(templatesData) {
  let loadIndex = 0
  const modules = {
    'react/jsx-runtime': jsxRuntime,
    react: {
      useState: (initial) => [typeof initial === 'function' ? initial() : initial, () => {}],
      useEffect: () => {},
      useMemo: (compute) => compute(),
    },
    '../api': {},
    '../cache': { invalidateCache: () => {} },
    '../code': { CodeEditor: () => null, parseObject: () => ({}), pretty: () => '{}' },
    '../components/NodeConfigApplyModal': {
      InboundPickerModal: () => null,
      mergeInboundIntoConfig: () => ({}),
      NodeConfigApplyModal: () => null,
    },
    '../components/PortRulesEditor': {
      extractInboundTagsFromJson: () => [],
      NodeNeedsSummary: () => null,
      PortRulesEditor: () => null,
      TokenBar: () => null,
    },
    '../i18n': {
      t: (key, vars) => (vars && 'n' in vars ? `${key} n=${vars.n}` : key),
      Trans: ({ k }) => k,
    },
    '../routing': { RoutingForm: () => null },
    '../templateStarter': { DEFAULT_STARTER_JSON: '{}', DEFAULT_STARTER_PORTS: [] },
    '../xrayRouting': {
      formatRuExceptionEntry: (x) => x,
      getBlockRuExceptions: () => [],
      hasBlockRuIp: () => false,
      hasBlockRuTraffic: () => false,
      parseRuExceptionEntries: () => ({ domains: [], ips: [] }),
      setBlockRuExceptions: (x) => x,
      setBlockRuIp: (x) => x,
      setBlockRuTraffic: (x) => x,
    },
    '../ui': {
      Badge: ({ children }) => createElement('span', null, children),
      Empty: ({ children }) => createElement('div', null, children),
      Field: ({ children }) => createElement('div', null, children),
      Icon: () => null,
      Loading: () => null,
      Menu: ({ items }) =>
        createElement(
          'div',
          { 'data-menu': '1' },
          items
            .filter((item) => item !== 'divider')
            .map((item, idx) => createElement('button', { key: idx, type: 'button' }, item.label)),
        ),
      Modal: ({ children }) => createElement('div', null, children),
      Switch: () => null,
      useAction: () => () => Promise.resolve(),
      useConfirm: () => () => Promise.resolve(false),
      useLoad: () => {
        const idx = loadIndex++
        return idx === 0 ? { data: templatesData, reload: () => {} } : { data: [], reload: () => {} }
      },
    },
  }
  const exports = {}
  loadProfiles((module) => modules[module], exports)
  return renderToStaticMarkup(createElement(exports.XrayTemplatesPage))
}

function makeTemplate(overrides = {}) {
  return {
    id: 'tpl-1',
    title: 'Template 1',
    summary: '',
    configJson: '{"inbounds":[]}',
    ports: [],
    client: { custom: false, mode: '' },
    needs: { needsDomain: false },
    tokens: [],
    inbounds: [],
    version: 2,
    builtin: true,
    overridden: false,
    nodesTotal: 0,
    nodesOutdated: 0,
    nodesModified: 0,
    nodes: [],
    updatedAt: 0,
    ...overrides,
  }
}

test('combined-only template shows node chip with combined hint and omits fleet update menu item', () => {
  const html = renderTemplatesPage([
    makeTemplate({
      id: 'hysteria2',
      title: 'Hysteria2',
      nodesTotal: 1,
      nodes: [
        {
          nodeId: 1,
          nodeCode: 'NL',
          nodeName: 'Netherlands',
          flag: '🇳🇱',
          appliedVersion: 0,
          latestVersion: 2,
          outdated: false,
          modified: false,
          combined: true,
        },
      ],
    }),
  ])
  assert.doesNotMatch(html, /profiles\.not_applied_yet/)
  assert.match(html, /href="#\/nodes\/1"/)
  assert.match(html, /title="profiles\.combined_node_config_hint"/)
  assert.doesNotMatch(html, /title="v0"/)
  assert.doesNotMatch(html, /profiles\.update_nodes_btn/)
})

test('mixed fleet template shows both node chips and counts only standalone fleet nodes for update', () => {
  const html = renderTemplatesPage([
    makeTemplate({
      id: 'vless-xhttp-tls',
      title: 'VLESS XHTTP',
      nodesTotal: 2,
      nodesOutdated: 0,
      nodes: [
        {
          nodeId: 1,
          nodeCode: 'NL',
          nodeName: 'Netherlands',
          flag: '🇳🇱',
          appliedVersion: 0,
          latestVersion: 2,
          outdated: false,
          modified: false,
          combined: true,
        },
        {
          nodeId: 2,
          nodeCode: 'DE',
          nodeName: 'Germany',
          flag: '🇩🇪',
          appliedVersion: 2,
          latestVersion: 2,
          outdated: false,
          modified: false,
          combined: false,
        },
      ],
    }),
  ])
  assert.match(html, /href="#\/nodes\/1"[^>]*title="profiles\.combined_node_config_hint"/)
  assert.match(html, /href="#\/nodes\/2"[^>]*title="v2"/)
  assert.match(html, /profiles\.update_nodes_btn n=1/)
  assert.doesNotMatch(html, /profiles\.update_nodes_btn n=2/)

  const outdatedHtml = renderTemplatesPage([
    makeTemplate({
      id: 'vless-xhttp-tls',
      title: 'VLESS XHTTP',
      nodesTotal: 2,
      nodesOutdated: 1,
      nodes: [
        {
          nodeId: 1,
          nodeCode: 'NL',
          nodeName: 'Netherlands',
          flag: '🇳🇱',
          appliedVersion: 0,
          latestVersion: 2,
          outdated: false,
          modified: false,
          combined: true,
        },
        {
          nodeId: 2,
          nodeCode: 'DE',
          nodeName: 'Germany',
          flag: '🇩🇪',
          appliedVersion: 1,
          latestVersion: 2,
          outdated: true,
          modified: false,
          combined: false,
        },
      ],
    }),
  ])
  assert.match(outdatedHtml, /href="#\/nodes\/2"[^>]*title="v1 → v2"/)
  assert.match(outdatedHtml, /profiles\.update_nodes_btn n=1/)
})

test('unapplied template shows not applied yet placeholder', () => {
  const html = renderTemplatesPage([makeTemplate()])
  assert.match(html, /profiles\.not_applied_yet/)
})
