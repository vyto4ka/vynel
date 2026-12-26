import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as jsxRuntime from 'react/jsx-runtime'
import ts from 'typescript'
import * as cache from '../src/cache.ts'

const noop = () => {}
const event = { preventDefault: noop }
const input = (value) => ({ target: { value } })
const components = new Map()

function find(node, predicate) {
  if (Array.isArray(node)) return node.flatMap((child) => find(child, predicate))
  if (!node?.props) return []
  return [...(predicate(node) ? [node] : []), ...find(node.props.children, predicate), ...find(node.props.footer, predicate)]
}

function load(path, modules, named = []) {
  const key = [path, ...named].join(':')
  if (!components.has(key)) {
    const source = readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
    const { outputText } = ts.transpileModule(source + '\nexport { ' + named.join(', ') + ' }', {
      compilerOptions: { jsx: ts.JsxEmit.ReactJSX, module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
    })
    components.set(key, new Function('require', 'exports', 'requestAnimationFrame', outputText))
  }
  const exports = {}
  components.get(key)((name) => modules[name] || {}, exports, (fn) => fn())
  return exports
}

function harness({ api = {}, useLoad = () => ({}), extra = {}, confirm = noop, toast = noop, layoutEffect = noop, effect = noop } = {}) {
  const state = []
  let index = 0
  const next = (initial) => {
    const slot = index++
    if (!(slot in state)) state[slot] = typeof initial === 'function' ? initial() : initial
    return slot
  }
  const react = {
    useState(initial) {
      const slot = next(initial)
      return [state[slot], (value) => { state[slot] = typeof value === 'function' ? value(state[slot]) : value }]
    },
    useRef(initial) { return state[next(() => ({ current: initial }))] },
    useEffect: effect,
    useLayoutEffect: layoutEffect,
    useMemo: (fn) => fn(),
  }
  const ui = new Proxy({
    useLoad,
    useAction: () => async (fn) => {
      try { return await fn() } catch { return undefined }
    },
    useConfirm: () => confirm,
    useToast: () => toast,
    useEscape: noop,
  }, { get: (target, key) => target[key] || key })
  const i18n = { t: (key, vars) => vars?.title ? key + ' ' + vars.title : key, Trans: 'Trans', lang: () => 'en' }
  const format = load('format.ts', { './i18n': i18n })
  const modules = {
    react, './api': api, '../api': api, './cache': cache, '../cache': cache, './i18n': i18n, '../i18n': i18n,
    './ui': ui, '../ui': ui, 'react/jsx-runtime': jsxRuntime, './format': format, '../format': format,
    '../mode': { useDemo: () => ({ demo: false }) },
    '../unsaved': { useUnsavedChanges: noop, confirmPageLeave: () => true },
    ...extra,
  }
  return {
    state, format,
    load: (path, named) => load(path, modules, named),
    render(Component, props) {
      index = 0
      return Component(props)
    },
  }
}

function submit(tree) {
  return find(tree, (n) => n.type === 'form')[0].props.onSubmit(event)
}

for (const kind of ['balancer', 'external']) {
  test(kind + ' preserves late grants and retries only unapplied group edits', async () => {
    let rows = [7, 8, 9].map((id) => ({ id, kind, refId: 1, groupId: id }))
    let fail = true
    const writes = []
    const { load, render } = harness({
      api: {
        get: async () => rows,
        patch: async (path) => { writes.push(path); return { id: 1 } },
        del: async (path) => {
          writes.push(path)
          const id = Number(path.split('/')[1])
          assert.ok(rows.some((r) => r.id === id))
          if (id === 8 && fail) {
            fail = false
            throw new Error('temporary error')
          }
          rows = rows.filter((r) => r.id !== id)
        },
      },
    })
    const { BalancerForm, ExternalForm } = load('extras.tsx', ['BalancerForm', 'ExternalForm'])
    const form = kind === 'balancer' ? BalancerForm : ExternalForm
    const path = kind === 'balancer' ? 'balancers/1' : 'externals/1'
    const props = {
      b: { id: 1, name: 'Balance', members: [{ refId: 3 }, { refId: 4 }] },
      x: { id: 1, name: 'External', url: 'https://example.org/' },
      existingNames: [], nodes: [], cascades: [],
      groups: { data: rows.map(({ id }) => ({ id, rules: [], name: String(id) })) },
      grants: { data: null, error: 'network unavailable', reload: noop },
      onSaved: noop,
    }
    let tree = render(form, props)
    assert.equal(find(tree, (n) => n.type === 'Loading')[0].props.error, 'network unavailable')
    await submit(tree)
    assert.deepEqual(writes, [])
    props.grants.data = rows
    props.grants.error = null
    await submit(render(form, props))
    assert.deepEqual(writes, [path])

    tree = render(form, props)
    const checked = find(tree, (n) => n.type === 'input' && n.props.type === 'checkbox' && n.props.checked)
    assert.equal(checked.length, 3)
    for (const checkbox of checked.slice(0, 2)) checkbox.props.onChange({ target: { checked: false } })
    await submit(render(form, props))
    await submit(render(form, props))
    assert.deepEqual(writes, [path, path, 'grants/7', 'grants/8', path, 'grants/8'])
    assert.deepEqual(rows.map((r) => r.id), [9])
  })

  test(kind + ' retracts a partially saved grant before the grant list reloads', async () => {
    let rows = []
    let fail = true
    let finishReload
    const { load, render } = harness({
      api: {
        get: async () => [...rows],
        patch: async () => ({ id: 1 }),
        post: async (_path, grant) => {
          if (grant.groupId === 8 && fail) {
            fail = false
            throw new Error('temporary error')
          }
          rows.push({ id: grant.groupId, ...grant })
        },
        del: async (path) => { rows = rows.filter((row) => path !== `grants/${row.id}`) },
      },
    })
    const { BalancerForm, ExternalForm } = load('extras.tsx', ['BalancerForm', 'ExternalForm'])
    const form = kind === 'balancer' ? BalancerForm : ExternalForm
    const props = {
      b: { id: 1, name: 'Balance', members: [{ refId: 3 }, { refId: 4 }] },
      x: { id: 1, name: 'External', url: 'https://example.org/' },
      existingNames: [], nodes: [], cascades: [],
      groups: { data: [7, 8].map((id) => ({ id, rules: [], name: String(id) })) },
      grants: {
        data: [],
        reload: () => new Promise((resolve) => {
          finishReload = () => { props.grants.data = [...rows]; resolve() }
        }),
      },
      onSaved: noop,
    }
    const checkboxes = () => find(render(form, props), (n) => n.type === 'input' && n.props.type === 'checkbox')
    for (const checkbox of checkboxes()) checkbox.props.onChange({ target: { checked: true } })
    await submit(render(form, props))
    assert.deepEqual(rows.map((row) => row.groupId), [7])
    assert.ok(finishReload)
    checkboxes()[0].props.onChange({ target: { checked: false } })
    await submit(render(form, props))
    assert.deepEqual(rows.map((row) => row.groupId), [8])
    finishReload()
  })
}

test('ordinary node config editing omits the node-wide client profile from the apply request', async () => {
  const edited = '{"inbounds":[{"tag":"public","port":8389}]}'
  const writes = []
  const { load, render } = harness({
    api: { post: async (path, body) => { writes.push({ path, body }); return {} } },
    useLoad: () => ({
      data: { inbounds: [], client: { custom: true }, inboundClients: { public: '{}' } },
      reload: noop,
    }),
    extra: {
      '../code': { CodeEditor: 'CodeEditor' },
      '../components/PortRulesEditor': { extractInboundTagsFromJson: () => ['public'] },
    },
  })
  const { NodeXrayConfigTab } = load('pages/NodeInspector.tsx', ['NodeXrayConfigTab'])
  const tree = () => render(NodeXrayConfigTab, { node: { id: 1 }, onReload: noop })
  find(tree(), (n) => n.type === 'CodeEditor')[0].props.onChange(edited)
  const save = find(tree(), (n) => n.type === 'button' && n.props.children?.includes?.('common.save'))[0]
  assert.equal(save.props.disabled, false)
  await save.props.onClick()
  assert.deepEqual(writes, [{
    path: 'nodes/1/xray-config/apply',
    body: { configJson: edited, ports: [] },
  }])
})

test('switching nodes changes the identity of the Xray editor', () => {
  const { load, render } = harness()
  const { NodeInspector, NodeXrayConfigTab } = load('pages/NodeInspector.tsx', ['NodeXrayConfigTab'])
  const configTab = (id) => find(render(NodeInspector, {
    node: { id, name: 'Node', state: 'offline', metrics: {}, enabled: true, addresses: [], problems: [], inbounds: [] },
    initialTab: 'xray',
    onReload: noop,
  }), (n) => n.type === NodeXrayConfigTab)[0]
  assert.equal(configTab(1).key, '1')
  assert.equal(configTab(2).key, '2')
  assert.equal(configTab(2).props.node.id, 2)
})

test('a manual node does not remain on the unavailable certificates tab', () => {
  let effects = []
  const { load, render } = harness({ effect: (fn, deps) => effects.push({ fn, deps }) })
  const { NodeInspector } = load('pages/NodeInspector.tsx')
  const view = (manual) => {
    effects = []
    return render(NodeInspector, {
      node: { id: 1, name: 'Node', state: 'offline', metrics: {}, enabled: true, addresses: [], problems: [], inbounds: [], manual },
      initialTab: 'certs',
      onReload: noop,
    })
  }
  const tabs = (result) => find(result, (n) => n.type === 'Tabs')[0].props.value
  assert.equal(tabs(view(false)), 'certs')
  view(true)
  effects.find(({ deps }) => deps?.length === 1 && deps[0] === true).fn()
  assert.equal(tabs(view(true)), 'settings')
})

test('the node Xray shortcut does not save under a modal', async (t) => {
  let keydown
  let overlay = null
  let saves = 0
  const previousWindow = globalThis.window
  const previousDocument = globalThis.document
  globalThis.window = { addEventListener: (_type, fn) => { keydown = fn }, removeEventListener: noop }
  globalThis.document = { querySelector: () => overlay }
  t.after(() => { globalThis.window = previousWindow; globalThis.document = previousDocument })
  const { load, render } = harness({
    api: { post: async () => { saves++; return {} } },
    useLoad: () => ({ data: { inbounds: [] }, reload: noop }),
    layoutEffect: (fn) => fn(),
    extra: {
      '../code': { CodeEditor: 'CodeEditor' },
      '../components/PortRulesEditor': { extractInboundTagsFromJson: () => [] },
    },
  })
  const { NodeXrayConfigTab } = load('pages/NodeInspector.tsx', ['NodeXrayConfigTab'])
  const tree = () => render(NodeXrayConfigTab, { node: { id: 1 }, onReload: noop })
  const shortcut = () => keydown({ key: 's', ctrlKey: true, preventDefault: noop })
  find(tree(), (n) => n.type === 'CodeEditor')[0].props.onChange('{"inbounds":[]}')
  tree()
  overlay = {}
  shortcut()
  assert.equal(saves, 0)
  overlay = null
  find(tree(), (n) => n.type === 'button' && n.props.children?.includes?.('nodes.paste_config_btn'))[0].props.onClick()
  tree()
  shortcut()
  assert.equal(saves, 0)
})

test('deleting the inspected node closes its route after success without a draft prompt', async (t) => {
  let reject = true
  let asks = 0
  const routes = []
  const previousHistory = globalThis.history
  const previousLocation = globalThis.location
  globalThis.history = { replaceState: (_state, _unused, url) => { routes.push(url) } }
  globalThis.location = { hash: '#/nodes/7' }
  t.after(() => { globalThis.history = previousHistory; globalThis.location = previousLocation })
  const node = { id: 7, name: 'Node', inbounds: [], state: 'offline' }
  const { load, render } = harness({
    api: { del: async () => { if (reject) throw new Error('failed'); return {} } },
    useLoad: (_fn, _deps, _period, key) => ({ data: key === 'nodes' ? [node] : [], reload: noop }),
    confirm: () => true,
    extra: {
      '../updates': { useUpdates: () => ({}), useCheckUpdates: () => noop, useRunUpdate: () => ({}) },
      '../unsaved': { confirmPageLeave: () => { asks++; return false } },
      './NodeInspector': { NodeInspector: 'NodeInspector' },
    },
  })
  const { Nodes } = load('pages/Nodes.tsx')
  const inspector = find(render(Nodes, { route: '7' }), (n) => n.type === 'NodeInspector')[0]
  const remove = inspector.props.actionsMenu.find((item) => item?.label === 'nodes.delete_the_node')
  await remove.onClick()
  assert.deepEqual(routes, [])
  reject = false
  await remove.onClick()
  assert.deepEqual(routes, ['#/nodes'])
  assert.equal(asks, 0)
})

test('the node wizard grants initial access only if explicitly checked', async () => {
  const payloads = []
  const { load, render } = harness({ api: { post: async (_path, payload) => { payloads.push(payload); return {} } } })
  const { NodeWizardModal } = load('pages/Nodes.tsx', ['NodeWizardModal'])
  const props = { node: { id: 1, inbounds: [], domain: 'example.test' }, templates: [{ id: 'template', needs: {} }] }
  const screen = () => render(NodeWizardModal, props)
  const access = () => find(screen(), (n) => n.type === 'label' && n.props.children?.includes?.('nodes.grant_default_group'))[0].props.children[0].props
  assert.equal(access().checked, false)
  const button = () => find(screen(), (n) => n.type === 'button' && n.props.onClick?.name === 'applyTplStep')[0].props
  access().onChange({ target: { checked: true } })
  await button().onClick()
  assert.equal(payloads[0].grantDefaultGroup, true)
})

test('external refresh reports success only if the response has no fetch error', async () => {
  let error = 'no such host'
  let reloads = 0
  const toasts = []
  const { load, render } = harness({
    api: { post: async () => ({ error }) },
    useLoad: (_fn, _deps, _period, opts) => ({
      data: opts?.cacheKey === 'externals' ? [{ id: 1, servers: [], enabled: true }] : [],
      reload: () => { reloads++ },
    }),
    toast: (text) => toasts.push(text),
  })
  const { ExternalList } = load('extras.tsx')
  const refresh = find(render(ExternalList), (n) => n.props.title === 'extras.download_now')[0].props.onClick
  await refresh()
  assert.deepEqual(toasts, [])
  error = ''
  await refresh()
  assert.deepEqual(toasts, ['common.updated'])
  assert.equal(reloads, 2)
})

for (const fails of [false, true]) {
  test(`node config edits made during a ${fails ? 'failed' : 'successful'} save remain pending`, async () => {
    let finish
    const writes = []
    const submitted = '{"inbounds":[]}'
    const draft = '{"inbounds":[{"tag":"public"}]}'
    const ports = [{ kind: 'open_port', port: 8443 }]
    const { load, render } = harness({
      api: { post: (_path, payload) => {
        writes.push(payload)
        if (writes.length > 1) return Promise.resolve({})
        return new Promise((resolve, reject) => {
          finish = () => fails ? reject(new Error('temporary error')) : resolve({})
        })
      } },
      useLoad: () => ({ data: { inbounds: [] }, reload: noop }),
      extra: {
        '../code': { CodeEditor: 'CodeEditor' },
        '../components/PortRulesEditor': { PortRulesEditor: 'PortRulesEditor', extractInboundTagsFromJson: () => ['public'] },
        '../components/NodeConfigApplyModal': {
          InboundPickerModal: 'InboundPickerModal',
          mergeInboundIntoConfig: () => ({ configJson: draft, ports, tag: 'public' }),
        },
      },
    })
    const { NodeXrayConfigTab } = load('pages/NodeInspector.tsx', ['NodeXrayConfigTab'])
    const tree = () => render(NodeXrayConfigTab, { node: { id: 1 }, onReload: noop })
    const component = (type) => find(tree(), (n) => n.type === type)[0].props
    const button = (label) => find(tree(), (n) => n.type === 'button' && n.props.children?.includes?.(label))[0].props
    component('CodeEditor').onChange(submitted)
    const saving = button('common.save').onClick()
    button('profiles.add_inbound_from_template').onClick()
    const source = { templateId: 'new', templateTag: 'original' }
    component('InboundPickerModal').onPick({}, ports, source)
    finish()
    await saving
    assert.equal(component('CodeEditor').value, draft)
    assert.deepEqual(component('PortRulesEditor').rules, ports)
    await button('common.save').onClick()
    assert.deepEqual(writes, [
      { configJson: submitted, ports: [] },
      { configJson: draft, ports, inboundTemplates: { public: source } },
    ])
    assert.equal(button('common.save').disabled, true)
  })
}

test('a blank part of the user term inherits the template and explicit zero overrides it', async () => {
  let body
  let templates = null
  const { load, render, format } = harness({
    api: { post: async (_path, payload) => { body = payload; return { id: 1 } } },
    useLoad: () => ({ data: templates, reload: noop }),
  })
  const { CreateUser } = load('pages/Users.tsx', ['CreateUser'])
  const props = { groups: [], onCreated: noop }
  const tree = () => render(CreateUser, props)
  const term = () => find(tree(), (n) => n.type === 'input' && n.props.inputMode === 'numeric')
  term()[1].props.onChange(input('10'))
  await submit(tree())
  assert.equal(body, undefined)
  templates = [{ id: 1, isDefault: true, name: 'Month', expireMonths: 1, expireDays: 7 }]
  const expected = format.addMonths(new Date(), 1)
  expected.setDate(expected.getDate() + 10)
  await submit(tree())
  assert.ok(Math.abs(body.expireAt - expected.getTime() / 1000) < 3)
  term()[0].props.onChange(input('0'))
  expected.setTime(Date.now())
  expected.setDate(expected.getDate() + 10)
  await submit(tree())
  assert.ok(Math.abs(body.expireAt - expected.getTime() / 1000) < 3)
})

test('overlapping node form submissions issue one POST before React rerenders', async () => {
  let finish
  let posts = 0
  let added = 0
  const { load, render } = harness({ api: { post: () => {
    posts++
    return new Promise((resolve) => { finish = resolve })
  } } })
  const { AddNode } = load('pages/Nodes.tsx', ['AddNode'])
  const props = { templates: [], onClose: noop, onAdded: () => { added++ } }
  const tree = render(AddNode, props)
  const pending = submit(tree)
  await submit(tree)
  assert.equal(posts, 1)
  assert.equal(find(render(AddNode, props), (n) => n.props.form === 'add-node')[0].props.disabled, true)
  finish({ id: 1 })
  await pending
  assert.equal(added, 1)
})

test('changing node group access during a search clears the unfiltered and groups caches', async () => {
  const cascade = { kind: 'cascade', label: 'DE → NL' }
  const balancer = { kind: 'balancer', label: 'NL fallback' }
  const data = {
    groups: [{ id: 2, name: 'A', direct: true, inherited: [cascade] }],
    users: [{ id: 3, groups: [2], via: [balancer] }], directUsers: [],
  }
  cache.setCacheEntry('node-access:1', data)
  cache.setCacheEntry('groups', data.groups)
  let updated
  let reloads = 0
  const { load, render, state } = harness({
    api: { put: async (path, body) => { updated = { path, body }; return null } },
    useLoad: (_, deps, _interval, opts) => {
      assert.equal(deps[1], 'alice')
      assert.equal(opts.cacheKey, undefined)
      return { data, reload: () => { reloads++ } }
    },
  })
  const { NodeAccessTab } = load('components/NodeAccessTab.tsx')
  state[0] = state[1] = 'alice'
  const tree = render(NodeAccessTab, { nodeId: 1 })
  const badges = find(tree, (n) => n.type === 'Badge').map((n) => n.props.children)
  assert.ok(badges.includes('extras.cascade_3 DE → NL'))
  assert.ok(badges.includes('extras.balancer_option NL fallback'))
  await find(tree, (n) => n.type === 'Switch')[0].props.onChange(false)
  assert.deepEqual(updated, { path: 'nodes/1/access/groups/2', body: { enabled: false } })
  assert.equal(reloads, 1)
  assert.equal(cache.getCacheEntry('node-access:1'), undefined)
  assert.equal(cache.getCacheEntry('groups'), undefined)
})

test('node access switch reflects viaAll and excluded states and toggles cleanly', async () => {
  const writes = []
  const data = {
    groups: [
      { id: 1, name: 'Основная', usersCount: 5, direct: false, viaAll: true, excluded: false, hasAccess: true },
      { id: 2, name: 'AllExcluded', usersCount: 3, direct: false, viaAll: true, excluded: true, hasAccess: false },
    ],
    users: [], directUsers: [], totalUsers: 5, filteredUsers: 5, activeUsers: 5,
  }
  const { load, render } = harness({
    api: { put: async (path, body) => { writes.push({ path, body }); return { ok: true } } },
    useLoad: () => ({ data, reload: noop }),
  })
  const { NodeAccessTab } = load('components/NodeAccessTab.tsx')
  const tree = render(NodeAccessTab, { nodeId: 7 })
  const switches = find(tree, (n) => n.type === 'Switch')
  assert.equal(switches.length, 2)
  assert.equal(switches[0].props.checked, true)
  assert.equal(switches[1].props.checked, false)
  const badges = find(tree, (n) => n.type === 'Badge').map((n) => n.props.children)
  assert.ok(badges.includes('nodes.access_via_all'))
  assert.ok(badges.includes('nodes.access_excluded'))
  await switches[0].props.onChange(false)
  await switches[1].props.onChange(true)
  assert.deepEqual(writes, [
    { path: 'nodes/7/access/groups/1', body: { enabled: false } },
    { path: 'nodes/7/access/groups/2', body: { enabled: true } },
  ])
})

test('creating a provider selects it in the existing billing draft until the form is saved', async () => {
  const writes = []
  const billing = {
    nodes: [{ id: 1, cost: 10, providerId: 0, trafficLimit: 0, used: 0 }],
    providers: [],
  }
  const { load, render } = harness({
    api: { patch: async (path, body) => { writes.push({ path, body }); return {} } },
  })
  const billingModule = load('pages/Billing.tsx')
  const { NodeBillingEditor, PriceCurrencyPeriodFields, ProviderForm } = billingModule
  const inspector = harness({
    extra: { './Billing': billingModule },
    useLoad: (_fn, _deps, _interval, opts) => opts?.cacheKey === 'billing' ? {
      data: billing, setData: (fn) => Object.assign(billing, fn(billing)), reload: noop,
    } : { data: null },
  })
  const { NodeInspector } = inspector.load('pages/NodeInspector.tsx')
  const editor = () => find(inspector.render(NodeInspector, {
    node: { id: 1, name: 'Node', state: 'offline', metrics: {}, enabled: true, addresses: [], problems: [], inbounds: [] },
    initialTab: 'settings',
    onReload: noop,
  }), (n) => n.type === NodeBillingEditor)[0]
  const originalKey = editor().key
  const tree = () => render(NodeBillingEditor, editor().props)
  const field = (type) => find(tree(), (n) => n.type === type)[0].props
  field(PriceCurrencyPeriodFields).setCost('20')
  const paid = find(tree(), (n) => n.type === 'DatePicker')[0]
  paid.props.onChange(input('2030-01-15'))
  find(tree(), (n) => n.type === 'button' && n.props.children?.includes?.('billing.new'))[0].props.onClick()
  field(ProviderForm).onSaved({ id: 9, name: 'Provider' })
  assert.equal(editor().key, originalKey)
  assert.deepEqual(billing.providers, [{ id: 9, name: 'Provider' }])
  assert.equal(field(PriceCurrencyPeriodFields).cost, '20')
  assert.equal(field('DatePicker').value, '2030-01-15')
  assert.equal(field('Select').value, 9)
  assert.deepEqual(writes, [])
  await submit(tree())
  assert.equal(writes.length, 1)
  assert.equal(writes[0].path, 'nodes/1/billing')
  assert.equal(writes[0].body.cost, 20)
  assert.equal(writes[0].body.providerId, 9)
})
