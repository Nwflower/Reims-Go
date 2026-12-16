import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const {
  defaultAutoInstallDraft,
  getAutoInstallFieldErrors,
  isOfflineInstallerPath,
  requiresAppleSLAConfirmation,
  supportsAutoInstallerForSource,
  supportsAutoInstallerForVM,
  supportsOfflineProvisioningSource,
  validateAutoInstallCredentials,
} = await loadTestModule(
  `export * from './lib/autoInstallDraft'`
)

test('recovery_only auto-install needs no account credentials and triggers Apple SLA dialog', () => {
  const draft = defaultAutoInstallDraft()
  assert.equal(draft.enabled, false)
  assert.equal(draft.autoInstall, true)
  assert.equal(validateAutoInstallCredentials(draft), true)
  assert.deepEqual(getAutoInstallFieldErrors(draft), {})
  assert.equal(requiresAppleSLAConfirmation(false, true), true)
  assert.equal(requiresAppleSLAConfirmation(false, false), false)
})

test('full mode and provisioning validate ASCII credentials and report per-field error keys', () => {
  const base = {
    ...defaultAutoInstallDraft(),
    enabled: true,
    fullName: 'Reims User',
    accountName: 'reims',
    password: 'Password123',
  }
  assert.equal(validateAutoInstallCredentials(base), true)
  assert.deepEqual(getAutoInstallFieldErrors(base), {})
  assert.equal(requiresAppleSLAConfirmation(true, false), true)
  assert.equal(requiresAppleSLAConfirmation(true, true), true)

  assert.equal(validateAutoInstallCredentials({ ...base, password: '' }), false)
  assert.deepEqual(getAutoInstallFieldErrors({ ...base, password: '123' }), {
    password: 'autoInstallPasswordErr',
  })
  assert.deepEqual(getAutoInstallFieldErrors({ ...base, fullName: '中文' }), {
    fullName: 'autoInstallFullNameErr',
  })
  assert.deepEqual(getAutoInstallFieldErrors({ ...base, accountName: '1admin' }), {
    accountName: 'autoInstallAccountNameErr',
  })
  assert.deepEqual(
    getAutoInstallFieldErrors({ ...base, fullName: '   ', accountName: 'bad name', password: 'abc' }),
    {
      fullName: 'autoInstallFullNameErr',
      accountName: 'autoInstallAccountNameErr',
      password: 'autoInstallPasswordErr',
    },
  )
})

test('offline installer detection rejects local DMG media and enforces requires_offline_installer', () => {
  const officialImg = 'D:\\ReimsData\\installers\\macOS-Sequoia-15.8.4-24H326-offline-installer.img'
  const localDmg = 'D:\\Images\\Install_macOS_Sequoia_15.8.3(24H241).dmg'
  const misnamedDmg = 'D:\\Images\\macOS-Sequoia-offline-installer.dmg'

  assert.equal(isOfflineInstallerPath(officialImg), true)
  assert.equal(isOfflineInstallerPath(localDmg), false)
  assert.equal(isOfflineInstallerPath(misnamedDmg), false)
  assert.equal(isOfflineInstallerPath(''), false)

  assert.equal(supportsOfflineProvisioningSource('offline', ''), true)
  assert.equal(supportsOfflineProvisioningSource('installer', officialImg), true)
  assert.equal(supportsOfflineProvisioningSource('installer', localDmg), false)
  assert.equal(supportsOfflineProvisioningSource('installer', misnamedDmg), false)
  assert.equal(supportsOfflineProvisioningSource('apple', ''), false)
  assert.equal(supportsOfflineProvisioningSource('disk', ''), false)

  const offlineOnly = { requires_offline_installer: true }
  const flexible = { requires_offline_installer: false }

  assert.equal(supportsAutoInstallerForSource(offlineOnly, 'offline', ''), true)
  assert.equal(supportsAutoInstallerForSource(offlineOnly, 'installer', officialImg), true)
  assert.equal(supportsAutoInstallerForSource(offlineOnly, 'installer', localDmg), false)
  assert.equal(supportsAutoInstallerForSource(flexible, 'installer', localDmg), true)
  assert.equal(supportsAutoInstallerForSource(undefined, 'offline', ''), false)

  assert.equal(supportsAutoInstallerForVM(offlineOnly, { has_installer: true, installer_path: officialImg }, false), true)
  assert.equal(supportsAutoInstallerForVM(offlineOnly, { has_installer: true, installer_path: localDmg }, false), false)
  assert.equal(supportsAutoInstallerForVM(offlineOnly, { has_installer: false, installer_path: '' }, false), false)
  assert.equal(supportsAutoInstallerForVM(offlineOnly, { has_installer: false, installer_path: '' }, true), true)
  assert.equal(supportsAutoInstallerForVM(flexible, { has_installer: true, installer_path: localDmg }, false), true)
})
