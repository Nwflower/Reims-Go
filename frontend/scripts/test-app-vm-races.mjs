import assert from 'node:assert/strict'
import { after, afterEach, test } from 'node:test'
import { JSDOM } from 'jsdom'
import { loadTestModule } from './load-test-module.mjs'

const dom = new JSDOM('<!doctype html><div id="root"></div>', {
  url: 'http://localhost/',
  pretendToBeVisual: true,
})
const { window } = dom
const { document } = window
for (const key of ['window', 'document', 'navigator', 'localStorage', 'Node', 'NodeFilter', 'Element',
  'HTMLElement', 'HTMLInputElement', 'HTMLButtonElement', 'MutationObserver', 'CustomEvent', 'DOMRect',
  'ResizeObserver', 'Event', 'getComputedStyle', 'requestAnimationFrame', 'cancelAnimationFrame']) {
  Object.defineProperty(globalThis, key, { configurable: true, value: window[key] })
}
globalThis.IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} })
window.HTMLElement.prototype.scrollIntoView = function () {}

const builtin = 'builtin.driver.reims-macos'
const linux = 'test.driver.linux'
const vm = (name, state = 'stopped', driver_id = builtin) => ({ name, state, driver_id })
const a = vm('A')
const b = vm('B', 'running')
const key = (item) => item.driver_id ? `${item.driver_id}:${item.name}` : item.name
const host = { os: 'windows', arch: 'amd64', whpx: 'ready', physical_cores: 8, logical_cpus: 16, total_ram_gb: 32, free_disk_gb: 100, gpus: [] }
const runtime = { commit: 'runtime', manifest: { capabilities: [] } }
const snapshot = (vms = [a, b], overrides = {}) => ({
  vms, host, needs_setup: false, config: { locale: 'en', data_dir: 'D:\\VMs' }, active_runtime: runtime,
  runtimes: [], transitions: {}, pending_changes: {}, optimizations: [], ...overrides,
})
const detail = (name, overrides = {}) => ({
  name, cpus: name === 'A' ? 4 : 8, memory: '8G', disk: 'disk.qcow2', disk_controller: 'nvme',
  graphics: 'vmware-svga', resolution: '1920x1080', extra_args: '', stop_timeout: 90, ...overrides,
})

const requests = {}
const listeners = new Map()
const bindings = {}
for (const method of ['GetState', 'GetVMDetail', 'ValidateSet', 'ApplyVMSettings', 'CreateVM']) {
  bindings[method] = (...args) => {
    const { promise, resolve, reject } = Promise.withResolvers()
    requests[method].push({ args, resolve, reject })
    return promise
  }
}
for (const [method, value] of Object.entries({
  GetTasks: [], GetActiveTheme: null, GetPluginUIContributions: {}, ListAutoInstallers: [],
  GetStorageBreakdown: null, GetVMNote: '', GetVMMacOS: null, GetVMInfo: {}, GetVMStats: null,
  ReadVMLogs: '', GetVMThumbnail: null, GetVMSSHUser: '', ListSnapshots: [], GetGuestToolsHostDNS: null,
  GetVMDisplay: null, GetVMAffinity: null, GetVMTimezone: null, GetVMSMBIOS: null,
  GetVMDriveShareSettings: null, GetVMSharedFolderSettings: null, ListPlugins: [], GetVMPluginSettings: [],
  ListDrivers: [{ id: builtin, name: 'macOS', builtin: true }], ListInstallers: [], ListOfflineReleases: [], ListRemoteRuntimes: [],
  ValidateCreate: [], PreviewCreate: 'reims-ctl create', CheckAppUpdate: null,
  ListNetworkAdapters: [{ guid: 'test-uplink', status: 'Up', name: 'Ethernet' }],
  GetVMNetworkSettings: { mode: 'nat', adapters: [] },
  GetVMNetworkPlan: { npcap_installed: true, running_vms: [] },
  GetCreatePlan: null, GetVMActivity: [], GetFullscreenHotkey: { enabled: false, hotkey: '' }, OpenDataRootFolder: undefined,
  SuggestDataRoots: [{ path: 'D:\\VMs', free_gb: 100, recommended: true }], SuggestLanguagePack: null,
  CheckDataRoot: { free_gb: 100 }, CompleteSetup: undefined,
})) {
  bindings[method] = async () => structuredClone(value)
}
window.go = { app: { App: bindings } }
window.runtime = {
  EventsOnMultiple(name, callback) {
    if (!listeners.has(name)) listeners.set(name, new Set())
    listeners.get(name).add(callback)
    return () => listeners.get(name).delete(callback)
  },
  EventsEmit() {}, OnFileDrop() {}, OnFileDropOff() {},
}

const { App, act, createElement, createRoot, t } = await loadTestModule(`
  export { App } from './App'
  export { act, createElement } from 'react'
  export { createRoot } from 'react-dom/client'
  export { t } from './i18n'
`, { nativeReact: true })
const text = (id, values) => t('en', id, values)
const request = (method) => requests[method].at(-1)
const settle = (call, value) => act(async () => call.resolve(value))
const reject = (call, error) => act(async () => call.reject(error))
const emit = (name, ...args) => act(async () => {
  const callbacks = listeners.get(`reims:${name}`)
  assert.ok(callbacks?.size, name)
  for (const callback of callbacks) callback(...args)
})
const visibilityRefresh = () => act(async () => document.dispatchEvent(new window.Event('visibilitychange')))
const click = (element) => act(async () => element.click())
const option = (item) => document.querySelector(`[role="option"][data-id="${key(item)}"]`)
const shortcut = (keyboardKey) => act(async () => {
  window.dispatchEvent(new window.KeyboardEvent('keydown', { key: keyboardKey, ctrlKey: true, bubbles: true }))
})
const dialog = () => document.querySelector('[role="dialog"]')
const label = (element) => element.ownerDocument.getElementById(element.getAttribute('aria-labelledby'))?.textContent
const button = (scope, name) => [...scope.querySelectorAll('button')].find((item) => item.textContent.trim() === name)
const extraArgs = (scope) => scope.querySelector(`input[aria-label="${text('extraArgs')}"]`)
const change = (input, value) => act(async () => {
  Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set.call(input, value)
  input.dispatchEvent(new window.Event('input', { bubbles: true }))
})
const save = (scope) => click(scope.querySelector('button[title="Ctrl+S"]'))
const assertNoSave = () => {
  assert.equal(requests.ValidateSet.length, 0)
  assert.equal(requests.ApplyVMSettings.length, 0)
}

let root
async function mount(initial = snapshot()) {
  for (const method of ['GetState', 'GetVMDetail', 'ValidateSet', 'ApplyVMSettings', 'CreateVM']) requests[method] = []
  root = createRoot(document.getElementById('root'))
  await act(async () => root.render(createElement(App)))
  await settle(request('GetState'), initial)
}

afterEach(async () => {
  await act(async () => root.unmount())
  listeners.clear()
  window.localStorage.clear()
})
after(() => dom.window.close())

async function selectWithDetail(item) {
  await click(option(item))
  assert.deepEqual(request('GetVMDetail').args, [item.name])
  await settle(request('GetVMDetail'), detail(item.name))
}

async function triggerVMSettingsViaPalette() {
  await shortcut('k')
  const item = document.getElementById('cmdk-opt-vm-settings')
  if (item) await click(item)
  else await shortcut('k')
}

async function openVMSettings(item) {
  const entry = document.querySelector('.insp-advanced-entry')
  assert.ok(entry && !entry.disabled, `inspector settings entry for ${item.name}`)
  await click(entry)
  const current = dialog()
  assert.ok(current?.matches('.settings-dialog'), `settings dialog for ${item.name}`)
  assert.equal(label(current), item.name)
  return current
}

async function openContextSettings(item) {
  await act(async () => option(item).dispatchEvent(new window.MouseEvent('contextmenu', { bubbles: true, button: 2 })))
  const settings = [...document.querySelectorAll('[role="menuitem"]')]
    .find((entry) => entry.textContent.trim() === text('settingsEllipsis'))
  assert.ok(settings)
  await click(settings)
}

async function editAndSave(scope, value = '-no-reboot') {
  await click(button(scope, text('catAdvanced')))
  await change(extraArgs(scope), value)
  assert.equal(extraArgs(scope).value, value)
  await save(scope)
}

async function confirmSave(name, value = '-no-reboot') {
  assert.deepEqual(request('ValidateSet').args, [{ name, extra_args: value }])
  await settle(request('ValidateSet'), [])
  assert.deepEqual(request('ApplyVMSettings').args, request('ValidateSet').args)
}

test('keeps B selected when an older snapshot omits B', async () => {
  await mount(snapshot([a]))
  await visibilityRefresh()
  const older = request('GetState')
  await visibilityRefresh()
  await settle(request('GetState'), snapshot())
  await selectWithDetail(b)
  await settle(older, snapshot([a]))
  const assertSelection = () => {
    assert.equal(option(b).getAttribute('aria-selected'), 'true')
    assert.equal(option(a).getAttribute('aria-selected'), 'false')
    assert.equal(document.documentElement.dataset.vmState, 'running')
  }
  assertSelection()
  await visibilityRefresh()
  await settle(request('GetState'), snapshot())
  assertSelection()
})

for (const latestFails of [false, true]) {
  test(`only the newest refresh controls the error state when ${latestFails ? 'it' : 'the older request'} rejects`, async () => {
    await mount()
    await selectWithDetail(b)
    await visibilityRefresh()
    const older = request('GetState')
    await visibilityRefresh()
    const latest = request('GetState')
    if (latestFails) {
      await reject(latest, new Error('current-error'))
      await settle(older, snapshot([a]))
      assert.equal(document.documentElement.dataset.hasError, 'true')
      assert.equal(option(b).getAttribute('aria-selected'), 'true')
      await visibilityRefresh()
      await settle(request('GetState'), snapshot())
    } else {
      await settle(latest, snapshot())
      await reject(older, new Error('old-error'))
    }
    assert.equal(document.documentElement.dataset.hasError, 'false')
    assert.equal(option(b).getAttribute('aria-selected'), 'true')
  })

  test(`carries detail invalidation when an overlapping refresh ${latestFails ? 'rejects' : 'succeeds'}`, async () => {
    await mount()
    await selectWithDetail(b)
    const count = requests.GetVMDetail.length
    await emit('state-changed')
    const older = request('GetState')
    await visibilityRefresh()
    const latest = request('GetState')
    if (latestFails) {
      await reject(latest, new Error('current-error'))
      await settle(older, snapshot())
      assert.equal(requests.GetVMDetail.length, count)
      await visibilityRefresh()
      await settle(request('GetState'), snapshot())
    } else {
      await settle(latest, snapshot())
      assert.equal(requests.GetVMDetail.length, count + 1)
      await settle(older, snapshot())
    }
    assert.equal(requests.GetVMDetail.length, count + 1)
    assert.deepEqual(request('GetVMDetail').args, ['B'])
  })
}

test('does not open stale A settings from B quick entries before B detail loads', async () => {
  await mount()
  await selectWithDetail(a)
  await click(option(b))
  assert.equal(document.querySelector('.insp-advanced-entry')?.disabled, true)
  await triggerVMSettingsViaPalette()
  await shortcut('s')
  assert.equal(dialog(), null)
  assertNoSave()
  await settle(request('GetVMDetail'), detail('B'))
  await triggerVMSettingsViaPalette()
  const current = dialog()
  assert.ok(current?.matches('.settings-dialog'))
  assert.equal(label(current), 'B')
  assert.ok(current.textContent.includes(text('state_running')))
  await editAndSave(current)
  await confirmSave('B')
  assert.equal(requests.ValidateSet.length, 1)
  assert.equal(requests.ApplyVMSettings.length, 1)
})

for (const fails of [false, true]) {
  test(`ignores a superseded context-menu detail ${fails ? 'failure' : 'success'}`, async () => {
    await mount()
    const before = requests.GetVMDetail.length
    await openContextSettings(a)
    const older = request('GetVMDetail')
    assert.deepEqual(requests.GetVMDetail.slice(before).map((call) => call.args), [['A']])
    await selectWithDetail(b)
    if (fails) await reject(older, new Error('old detail'))
    else await settle(older, detail('A'))
    assert.equal(option(b).getAttribute('aria-selected'), 'true')
    assert.equal(dialog(), null)
    assert.equal(document.documentElement.dataset.hasError, 'false')
    assertNoSave()
    await selectWithDetail(a)
    assert.equal(dialog(), null)
  })
}

test('reports the selected VM detail failure once and allows retrying', async () => {
  await mount()
  await openContextSettings(a)
  await reject(request('GetVMDetail'), new Error('detail failed'))
  assert.equal(dialog(), null)
  assert.equal(document.querySelectorAll('.toast[data-tone="error"]').length, 1)
  assert.ok(document.body.textContent.includes('detail failed'))
  await openContextSettings(a)
  await settle(request('GetVMDetail'), detail('A'))
  assert.equal(label(dialog()), 'A')
})

test('switching via the tray during validation cancels the old save', async () => {
  await mount()
  await selectWithDetail(a)
  await editAndSave(await openVMSettings(a))
  const older = request('ValidateSet')
  assert.deepEqual(older.args, [{ name: 'A', extra_args: '-no-reboot' }])
  await emit('tray-select-vm', key(b))
  await settle(request('GetVMDetail'), detail('B'))
  const current = await openVMSettings(b)
  await settle(older, [])
  assert.equal(requests.ApplyVMSettings.length, 0)
  assert.equal(dialog(), current)
  assert.equal(document.documentElement.dataset.hasError, 'false')
  await editAndSave(current, '-no-shutdown')
  await confirmSave('B', '-no-shutdown')
  assert.equal(requests.ApplyVMSettings.length, 1)
})

test('switching via the tray during inspector validation cancels the old save', async () => {
  await mount()
  await selectWithDetail(a)
  await change(document.querySelector(`input[aria-label="${text('inspectorFieldCPU')}"]`), '6')
  await click(button(document, text('inspectorSave')))
  const older = request('ValidateSet')
  assert.deepEqual(older.args, [{ name: 'A', cpus: 6 }])
  await emit('tray-select-vm', key(b))
  await settle(request('GetVMDetail'), detail('B'))
  await settle(older, [])
  assert.equal(requests.ApplyVMSettings.length, 0)
  assert.equal(document.documentElement.dataset.hasError, 'false')
  await change(document.querySelector(`input[aria-label="${text('inspectorFieldCPU')}"]`), '6')
  await click(button(document, text('inspectorSave')))
  assert.deepEqual(request('ValidateSet').args, [{ name: 'B', cpus: 6 }])
  await settle(request('ValidateSet'), [])
  assert.deepEqual(request('ApplyVMSettings').args, [{ name: 'B', cpus: 6 }])
})

for (const fails of [false, true]) {
  test(`ignores ${fails ? 'failure' : 'success'} from a write already sent for A`, async () => {
    await mount()
    await selectWithDetail(a)
    await editAndSave(await openVMSettings(a))
    await confirmSave('A')
    const older = request('ApplyVMSettings')
    await emit('tray-select-vm', key(b))
    await settle(request('GetVMDetail'), detail('B'))
    const current = await openVMSettings(b)
    if (fails) await reject(older, new Error('old write failed'))
    else await settle(older)
    assert.deepEqual(requests.ApplyVMSettings.map((call) => call.args), [[{ name: 'A', extra_args: '-no-reboot' }]])
    assert.equal(dialog(), current)
    assert.equal(document.querySelectorAll('.toast').length, 0)
    assert.equal(document.body.textContent.includes('old write failed'), false)
    assert.equal(document.documentElement.dataset.hasError, 'false')
  })
}

test('retains the draft and updates untouched fields on a same-VM refresh', async () => {
  await mount()
  await selectWithDetail(a)
  const current = await openVMSettings(a)
  await click(button(current, text('catAdvanced')))
  await change(extraArgs(current), '-no-reboot')
  await emit('state-changed')
  await settle(request('GetState'), snapshot())
  await settle(request('GetVMDetail'), detail('A', { stop_timeout: 180 }))
  assert.equal(dialog(), current)
  assert.equal(extraArgs(current).value, '-no-reboot')
  assert.equal(current.querySelector(`input[aria-label="${text('stopTimeout')}"]`).value, '180')
  await save(current)
  await confirmSave('A')
  assert.equal(requests.ApplyVMSettings.length, 1)
})

test('separates same-name VMs from different drivers', async () => {
  const otherA = vm('A', 'stopped', linux)
  await mount(snapshot([a, otherA]))
  await openContextSettings(a)
  const older = request('GetVMDetail')
  await emit('tray-select-vm', key(otherA))
  await settle(older, detail('A'))
  assert.equal(document.querySelector('.insp-advanced-entry'), null)
  await shortcut('k')
  assert.equal(document.getElementById('cmdk-opt-vm-settings'), null)
  await shortcut('k')
  assert.equal(option(otherA).getAttribute('aria-selected'), 'true')
  assert.equal(dialog(), null)
  assertNoSave()
})

test('opens and saves settings for a legacy VM with a bare name', async () => {
  const legacy = { name: 'A', state: 'stopped' }
  await mount(snapshot([legacy]))
  await selectWithDetail(legacy)
  await editAndSave(await openVMSettings(legacy))
  await confirmSave('A')
})

for (const outcome of ['runtime needed', 'runtime installed', 'stale failure']) {
  test(`completes folder setup with the newest snapshot when ${outcome}`, async () => {
    await mount(snapshot([], { needs_setup: true, active_runtime: null }))
    await click(button(document, text('setupContinue')))
    const older = request('GetState')
    assert.equal(requests.GetState.length, 2)
    await visibilityRefresh()
    const wantsRuntime = outcome !== 'runtime installed'
    await settle(request('GetState'), snapshot([b], { active_runtime: wantsRuntime ? null : runtime }))
    if (outcome === 'stale failure') await reject(older, new Error('old folder failure'))
    else await settle(older, snapshot([a], { active_runtime: wantsRuntime ? runtime : null }))
    assert.equal(!!document.querySelector('.setup'), wantsRuntime)
    if (wantsRuntime) assert.ok(button(document, text('setupRuntimeTitle')) || document.querySelector('.setup h1').textContent === text('setupRuntimeTitle'))
    else assert.ok(option(b))
    assert.equal(document.documentElement.dataset.hasError, 'false')
  })
}

test('cancels the bridge-pending settings intent when navigating to another VM', async ({ mock }) => {
  mock.timers.enable({ apis: ['setTimeout'] })
  await mount(snapshot([b]))
  await shortcut('n')
  const wizard = dialog()
  assert.ok(wizard?.matches('.wizard-dialog'))
  await click(button(wizard, text('next')))
  await change(wizard.querySelector(`input[aria-label="${text('vmName')}"]`), 'A')
  await click(wizard.querySelector('.v2-wiz-custom-toggle'))
  await click(button(wizard, text('networkBridge')))
  await act(async () => mock.timers.tick(250))
  await click(button(wizard, text('createNow')))
  assert.equal(requests.CreateVM.length, 1)
  assert.equal(request('CreateVM').args[0].name, 'A')
  assert.equal(request('CreateVM').args[0].network_mode, 'bridge')
  await reject(request('CreateVM'), new Error('Bridge pending [E_NETWORK_CREATE_BRIDGE_PENDING]'))
  await settle(request('GetState'), snapshot())

  const settings = button(document.querySelector('.toast'), text('settings'))
  assert.equal(settings?.textContent.trim(), text('settings'))
  await click(settings)
  assert.equal(option(a).getAttribute('aria-selected'), 'true')
  const older = request('GetVMDetail')
  assert.deepEqual(older.args, ['A'])
  assert.equal(dialog(), null)
  await emit('tray-select-vm', key(b))
  assert.deepEqual(request('GetVMDetail').args, ['B'])
  await settle(request('GetVMDetail'), detail('B'))
  assert.equal(option(b).getAttribute('aria-selected'), 'true')
  assert.equal(dialog(), null)
  await settle(older, detail('A'))
  assert.equal(option(b).getAttribute('aria-selected'), 'true')
  assert.equal(dialog(), null)
  assertNoSave()
})
