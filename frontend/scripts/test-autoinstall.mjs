import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const {
  defaultAutoInstallDraft,
  getAutoInstallFieldErrors,
  requiresAppleSLAConfirmation,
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
