import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const {
  commitSettingsSaveOutcome,
  handleBridgePendingCreateError,
  resolveVMSettingsTarget,
} = await loadTestModule(`export * from './lib/vmSettingsFlow'`)

test('commitSettingsSaveOutcome toasts and notifies host without calling onSaved when generation is stale', () => {
  const events = []
  commitSettingsSaveOutcome({
    stale: true,
    running: true,
    immediate: false,
    toastTitle: 'Saved for next start',
    onToast: (toast) => events.push(['toast', toast]),
    onHostChanged: () => events.push(['hostChanged']),
    onSaved: (imm) => events.push(['saved', imm]),
  })
  assert.deepEqual(events, [
    ['toast', { kind: 'ok', title: 'Saved for next start' }],
    ['hostChanged'],
  ])

  events.length = 0
  commitSettingsSaveOutcome({
    stale: false,
    running: true,
    immediate: true,
    toastTitle: 'Saved',
    onToast: (toast) => events.push(['toast', toast]),
    onHostChanged: () => events.push(['hostChanged']),
    onSaved: (imm) => events.push(['saved', imm]),
  })
  assert.deepEqual(events, [['saved', true]])
})

test('handleBridgePendingCreateError awaits refresh before pushing toast and opens prefixed macOS ref', async () => {
  const order = []
  let openAction = null
  await handleBridgePendingCreateError({
    name: 'Tahoe',
    refresh: async () => {
      await Promise.resolve()
      order.push('refresh-done')
    },
    openVMSettings: (ref) => order.push(`open:${ref}`),
    pushBridgePendingToast: (openSettings) => {
      order.push('toast-pushed')
      openAction = openSettings
    },
  })
  assert.deepEqual(order, ['refresh-done', 'toast-pushed'])
  assert.equal(typeof openAction, 'function')
  openAction()
  assert.deepEqual(order, ['refresh-done', 'toast-pushed', 'open:builtin.driver.reims-macos:Tahoe'])
})

test('resolveVMSettingsTarget prioritizes exact composite key and limits empty-driver fallback to macOS refs', () => {
  const macExplicit = { name: 'dev', driver_id: 'builtin.driver.reims-macos', state: 'stopped' }
  const macLegacy = { name: 'legacy-mac', driver_id: '', state: 'stopped' }
  const linux = { name: 'dev', driver_id: 'reims.driver.linux-fyrun', state: 'stopped' }
  const list = [linux, macExplicit, macLegacy]

  assert.equal(resolveVMSettingsTarget(list, 'reims.driver.linux-fyrun:dev'), linux)
  assert.equal(resolveVMSettingsTarget(list, 'builtin.driver.reims-macos:dev'), macExplicit)
  assert.equal(resolveVMSettingsTarget(list, 'builtin.driver.reims-macos:legacy-mac'), macLegacy)
  assert.equal(resolveVMSettingsTarget(list, 'reims.driver.linux-fyrun:legacy-mac'), undefined)
  assert.equal(resolveVMSettingsTarget(list, 'legacy-mac'), macLegacy)
})
