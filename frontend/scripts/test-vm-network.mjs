import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { networkControls, networkUplink } = await loadTestModule(`
  export * from './components/vmSettings/vmNetworkHelpers'
`)

const state = {
  mode: 'bridge', uplink_guid: 'saved', running: false, recovery_pending: false,
  adapters: [{ guid: 'down', status: 'Down' }, { guid: 'up', status: 'Up' }],
}
const bridge = { state, mode: 'bridge', uplink: 'up', quick: true }

test('adapter preselection never replaces a saved uplink and only runs in the inspector', () => {
  assert.equal(networkUplink(state, true), 'saved')
  const unconfigured = { ...state, uplink_guid: '' }
  assert.equal(networkUplink(unconfigured, true), 'up')
  assert.equal(networkUplink(unconfigured, false), '')
  assert.equal(networkUplink(null, true), '')
})

test('a running VM can switch an existing bridge uplink but cannot change mode or repair', () => {
  const live = { ...bridge, running: true }
  const controls = networkControls(live)
  assert.equal(controls.modeDisabled, true)
  assert.equal(controls.uplinkDisabled, false)
  assert.equal(controls.canApply, true)
  assert.equal(networkControls({ ...live, mode: 'nat' }).canApply, false)
  const pending = networkControls({ ...bridge, state: { ...state, running: true, recovery_pending: true } })
  assert.equal(pending.canApply, false)
  assert.equal(pending.canRepair, false)
})

test('both VM editors block invalid submissions and retain their own repair policy', () => {
  for (const quick of [true, false]) {
    const options = { ...bridge, quick }
    for (const patch of [{ state: null }, { disabled: true }, { custom: true }, { planBlocked: true }, { uplink: '' }]) {
      assert.equal(networkControls({ ...options, ...patch }).canApply, false)
    }
    const unchanged = { ...options, uplink: state.uplink_guid }
    assert.equal(networkControls(unchanged).canRepair, !quick)
    assert.equal(networkControls({ ...unchanged, state: { ...state, recovery_pending: true } }).canApply, true)
  }
})
