import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { defaultGuestDriver, eligibleGuestDrivers, hasRestoreImagePicker, needsRuntimeSetup } = await loadTestModule(`export * from './lib/guestDrivers'`)

const mac = { os: 'darwin', arch: 'arm64' }
const win = { os: 'windows', arch: 'amd64' }
const native = { id: 'example.native', runtime_kind: 'external', builtin: true }
const thirdParty = { id: 'example.additional', runtime_kind: 'external' }
const legacy = { id: 'builtin.driver.reims-macos', runtime_kind: 'reims-vgpu', builtin: true }

test('Apple Silicon skips portable runtime setup, but Windows still offers it when missing', () => {
  assert.equal(needsRuntimeSetup(mac, false), false)
  assert.equal(needsRuntimeSetup(win, false), true)
  assert.equal(needsRuntimeSetup(win, true), false)
  assert.equal(needsRuntimeSetup({ os: 'darwin', arch: 'amd64' }, false), true)
})

test('a host-provided external driver can create without a portable runtime', () => {
  const eligible = eligibleGuestDrivers([legacy, native, thirdParty], false)
  assert.deepEqual(eligible, [native, thirdParty])
  assert.equal(defaultGuestDriver(eligible, mac, false), native)
  assert.equal(defaultGuestDriver([thirdParty, native], mac, false), thirdParty)
  assert.equal(defaultGuestDriver(eligible, mac, true), undefined)
  assert.equal(defaultGuestDriver([thirdParty, legacy], win, false), legacy)
  assert.equal(defaultGuestDriver([thirdParty, legacy], win, true), legacy)
  assert.deepEqual(eligibleGuestDrivers([legacy, native], true), [legacy, native])
})

test('only a host-trusted create schema can add the IPSW picker', () => {
  const restore = { type: 'string', 'x-filePattern': '*.ipsw' }
  assert.equal(hasRestoreImagePicker(native, restore), true)
  assert.equal(hasRestoreImagePicker(thirdParty, restore), false)
  assert.equal(hasRestoreImagePicker(native, { ...restore, 'x-filePattern': '*.ipsw;*' }), false)
  assert.equal(hasRestoreImagePicker(native, { ...restore, type: 'integer' }), false)
})
