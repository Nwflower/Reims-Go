import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { defaultGuestDriver, eligibleGuestDrivers, hasRestoreImagePicker, needsRuntimeSetup, restoreImageField } = await loadTestModule(`export * from './lib/guestDrivers'`)

const mac = { os: 'darwin', arch: 'arm64' }
const win = { os: 'windows', arch: 'amd64' }
const restore = { type: 'string', 'x-filePattern': '*.ipsw' }
const create_schema = { properties: { restore_path: restore } }
const native = { id: 'example.native', runtime_kind: 'external', builtin: true, create_schema }
const thirdParty = { id: 'example.additional', runtime_kind: 'external', create_schema }
const legacy = { id: 'builtin.driver.reims-macos', runtime_kind: 'reims-vgpu', builtin: true }

test('Windows IPSW requires the built-in ARM installer or Golden Gate IPSW driver and never selects x86', () => {
  const arm = { id: 'builtin.driver.stambha', builtin: true, create_schema: { properties: { restore_ipsw: restore } } }
  const gg = { id: 'builtin.driver.golden-gate', builtin: true, create_schema: { properties: { restore_ipsw: restore } } }
  assert.equal(defaultGuestDriver([legacy, arm], win, 'ipsw'), arm)
  assert.equal(defaultGuestDriver([legacy, gg], win, 'ipsw'), gg)
  assert.equal(defaultGuestDriver([legacy, { ...arm, create_schema: {} }], win, 'ipsw'), undefined)
  assert.equal(defaultGuestDriver([{ ...arm, builtin: false }], win, 'ipsw'), undefined)
})

test('Apple Silicon skips portable runtime setup, but Windows still offers it when missing', () => {
  assert.equal(needsRuntimeSetup(mac, false), false)
  assert.equal(needsRuntimeSetup(win, false), true)
  assert.equal(needsRuntimeSetup(win, true), false)
  assert.equal(needsRuntimeSetup({ os: 'darwin', arch: 'amd64' }, false), false)
})

test('a host-provided external driver can create without a portable runtime', () => {
  const eligible = eligibleGuestDrivers([legacy, native, thirdParty], false)
  assert.deepEqual(eligible, [native, thirdParty])
  assert.equal(defaultGuestDriver(eligible, mac), native)
  assert.equal(defaultGuestDriver([thirdParty, native], mac), thirdParty)
  assert.equal(defaultGuestDriver(eligible, mac, 'offline'), undefined)
  assert.equal(defaultGuestDriver([thirdParty, legacy], win), legacy)
  assert.equal(defaultGuestDriver([thirdParty, legacy], win, 'online'), legacy)
  assert.deepEqual(eligibleGuestDrivers([legacy, native], true), [legacy, native])
})

test('Windows exposes only the managed drivers with their matching runtime', () => {
  const arm = { id: 'builtin.driver.stambha', runtime_kind: 'stambha-hosted', builtin: true }
  const gg = { id: 'builtin.driver.golden-gate', runtime_kind: 'golden-gate', builtin: true }
  const drivers = [legacy, arm, gg]
  assert.deepEqual(eligibleGuestDrivers(drivers, false, true, undefined, false), [arm, gg])
  assert.equal(defaultGuestDriver([arm], win), arm)
  assert.deepEqual(eligibleGuestDrivers(drivers, true, false, undefined, true), [legacy, gg])
  assert.deepEqual(eligibleGuestDrivers(drivers, true, true, undefined, true), drivers)
})

test('cached IPSW routes only to the trusted native restore driver', () => {
  const gg = { id: 'builtin.driver.golden-gate', runtime_kind: 'golden-gate', builtin: true, create_schema: { properties: { restore_ipsw: restore } } }
  assert.equal(defaultGuestDriver([thirdParty, legacy, native], mac, 'ipsw'), native)
  assert.equal(defaultGuestDriver([gg, thirdParty, legacy, native], mac, 'ipsw'), native)
  assert.equal(defaultGuestDriver([gg, thirdParty, legacy], mac, 'ipsw'), undefined)
  assert.deepEqual(eligibleGuestDrivers([legacy, gg, native], true, false, mac, true), [legacy, native])
  assert.equal(restoreImageField(gg, mac), undefined)
  assert.equal(restoreImageField(gg, win), 'restore_ipsw')
  assert.equal(defaultGuestDriver([thirdParty, legacy], mac, 'ipsw'), undefined)
  assert.equal(defaultGuestDriver([legacy, native], win, 'ipsw'), undefined)
  assert.equal(restoreImageField(native, mac), 'restore_path')
})

test('only a host-trusted create schema can add the IPSW picker', () => {
  assert.equal(hasRestoreImagePicker(native, restore), true)
  assert.equal(hasRestoreImagePicker(thirdParty, restore), false)
  assert.equal(hasRestoreImagePicker(native, { ...restore, 'x-filePattern': '*.ipsw;*' }), false)
  assert.equal(hasRestoreImagePicker(native, { ...restore, type: 'integer' }), false)
})
