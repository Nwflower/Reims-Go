import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

globalThis.window = {}
const {
  canExecuteFyRunMigration,
  fyRunMigrationNeedsAction,
  isFyRunMigrationBlockedError,
} = await loadTestModule(`export * from './lib/fyrunMigration'`)
delete globalThis.window

const baseReport = (overrides = {}) => ({
  vm_dir: 'D:/Data/reims-go/data/reims-ctl/vms/macos-tahoe',
  ready: false,
  can_migrate: true,
  blockers: [],
  actions: ['upgrade_opencore_virtualsmc'],
  storage_bus: 'nvme',
  needs_storage_bus_nvme: false,
  legacy_suspend: false,
  mid_install_sata: false,
  disk: { path: 'disk.qcow2', format: 'qcow2', compatible: true, valid: true },
  opencore_state: 'needs_upgrade',
  opencore_backup_exists: false,
  ...overrides,
})

test('isFyRunMigrationBlockedError detects FyRun migration start failures', () => {
  assert.equal(
    isFyRunMigrationBlockedError(new Error('VM migration to FyRun is blocked: migrate to NVMe and VirtualSMC OpenCore before starting FyRun (upgrade_opencore_virtualsmc)')),
    true,
  )
  assert.equal(
    isFyRunMigrationBlockedError('resolve the QEMU suspend state before starting FyRun'),
    true,
  )
  assert.equal(
    isFyRunMigrationBlockedError('custom EFI detected, restore standard OpenCore before starting FyRun'),
    true,
  )
  assert.equal(isFyRunMigrationBlockedError('WHP hypervisor not enabled'), false)
})

test('canExecuteFyRunMigration allows standard VirtualSMC upgrade', () => {
  const rep = baseReport()
  assert.equal(fyRunMigrationNeedsAction(rep), true)
  assert.equal(canExecuteFyRunMigration(rep, { discardLegacySuspend: false, upgradeNVMe: false }), true)
})

test('canExecuteFyRunMigration fails closed on legacy suspend until explicitly confirmed', () => {
  const rep = baseReport({
    legacy_suspend: true,
    blockers: [{ code: 'legacy_suspend', message: 'legacy suspend present', acknowledgeable: true }],
  })
  assert.equal(canExecuteFyRunMigration(rep, { discardLegacySuspend: false, upgradeNVMe: false }), false)
  assert.equal(canExecuteFyRunMigration(rep, { discardLegacySuspend: true, upgradeNVMe: false }), true)
})

test('canExecuteFyRunMigration fails closed on non-acknowledgeable blockers and SATA upgrade consent', () => {
  for (const code of ['active_qemu_pid', 'fyrun_running', 'custom_efi', 'disk_incompatible', 'mid_install_sata']) {
    const rep = baseReport({ blockers: [{ code, message: code }] })
    assert.equal(canExecuteFyRunMigration(rep, { discardLegacySuspend: true, upgradeNVMe: true }), false, code)
  }

  const sataRep = baseReport({ storage_bus: 'sata', needs_storage_bus_nvme: true })
  assert.equal(canExecuteFyRunMigration(sataRep, { discardLegacySuspend: false, upgradeNVMe: false }), false)
  assert.equal(canExecuteFyRunMigration(sataRep, { discardLegacySuspend: false, upgradeNVMe: true }), true)

  const readyRep = baseReport({ ready: true, opencore_state: 'ready', actions: [] })
  assert.equal(fyRunMigrationNeedsAction(readyRep), false)
  assert.equal(canExecuteFyRunMigration(readyRep, { discardLegacySuspend: false, upgradeNVMe: false }), false)
})
