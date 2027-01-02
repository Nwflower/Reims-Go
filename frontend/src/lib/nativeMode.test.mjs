import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { loadTestModule } from '../../scripts/load-test-module.mjs'

const vm = {
  name: 'guest', driver_id: 'reims.driver.linux-fyrun', state: 'stopped',
  capabilities: ['hosted', 'native_display'],
}
const calls = []
let fixture
before(async () => {
  globalThis.window = { go: { app: { App: {
    StartVMNativeMode: async (...args) => { calls.push(args) },
  } } } }
  fixture = await loadTestModule(`
    import { createElement } from 'react'
    import { renderToStaticMarkup } from 'react-dom/server.edge'
    import { useVMActions } from './lib/useVMActions'
    import { vmFeatures, canStartNativeMode } from './lib/endpoints'
    import { vmRefKey } from './lib/vmRef'
    export { nativeModeLabel } from './i18n/nativeMode'

    export const available = (vm, state) => canStartNativeMode(vm, state, vmFeatures(vm))

    export function actions(vm, overrides = {}) {
      let result
      const key = vmRefKey(vm)
      function Harness() {
        result = useVMActions({
          state: { transitions: {} }, vms: [vm], selected: key, selectedVM: vm,
          selectedFeatures: vmFeatures(vm), locale: 'en-US',
          canSuspendVM: () => false, findVM: ref => ref === key ? vm : undefined,
          vmBusy: { current: () => undefined, begin: () => 1, end() {} },
          refresh: async () => {}, fail: (_, err) => { throw err }, ...overrides,
        })
        return null
      }
      renderToStaticMarkup(createElement(Harness))
      return result
    }
  `)
})
after(() => { delete globalThis.window })

test('native launch requires a stopped, windowed Linux FyRun guest', () => {
  assert.equal(fixture.available(vm, 'stopped'), true)
  for (const state of ['running', 'starting', 'suspending', 'suspended', 'broken', 'driver_unavailable']) {
    assert.equal(fixture.available(vm, state), false)
    assert.equal(fixture.available({ ...vm, state }, 'stopped'), false)
  }
  for (const patch of [{ driver_id: 'other' }, { headless: true }, { capabilities: ['hosted'] }]) {
    assert.equal(fixture.available({ ...vm, ...patch }, 'stopped'), false)
  }
  assert.equal(fixture.nativeModeLabel('zh-CN'), '以原生模式启动')
  assert.equal(fixture.nativeModeLabel('en-US'), 'Launch in Native Mode')
})

test('native launch dispatches the exact VM ref and rejects stale or frozen actions', async () => {
  const key = vm.driver_id + ':' + vm.name
  for (const opts of [
    { showReadOnly: true },
    { state: { transitions: { [key]: 'starting' } } },
    { state: { transitions: {}, quit_mode: 'native-handoff' } },
    { vmBusy: { current: () => 'start' } },
  ]) {
    await fixture.actions(vm, opts).onVMAction('startNativeMode')
  }
  assert.deepEqual(calls, [])
  await fixture.actions(vm).onVMAction('startNativeMode')
  fixture.actions(vm).onSidebarContextAction(key, 'startNativeMode')
  assert.deepEqual(calls, [[vm.driver_id, vm.name], [vm.driver_id, vm.name]])
})
