import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { defaultAutoInstallDraft, validateAutoInstallDraft } = await loadTestModule(
  `export * from './lib/autoInstallDraft'`
)

test('recovery_only auto-install requires explicit Apple SLA confirmation', () => {
  const draft = defaultAutoInstallDraft()
  assert.equal(draft.enabled, false)
  assert.equal(draft.autoInstall, false)
  assert.equal(draft.slaAccepted, false)
  // Without explicit SLA confirmation, starting recovery_only auto-install must be blocked.
  assert.equal(validateAutoInstallDraft(draft, true), false)
  // Once user explicitly confirms Apple SLA, recovery_only is valid without account credentials.
  assert.equal(validateAutoInstallDraft({ ...draft, slaAccepted: true }, true), true)
})

test('full mode auto-install requires SLA confirmation and valid ASCII credentials', () => {
  const base = {
    ...defaultAutoInstallDraft(),
    enabled: true,
    fullName: 'Reims User',
    accountName: 'reims',
    password: 'Password123',
    slaAccepted: false,
  }
  assert.equal(validateAutoInstallDraft(base, true), false)
  assert.equal(validateAutoInstallDraft({ ...base, slaAccepted: true }, true), true)
  assert.equal(validateAutoInstallDraft({ ...base, slaAccepted: true, password: '123' }, true), false)
  assert.equal(validateAutoInstallDraft({ ...base, slaAccepted: true, fullName: '中文' }, true), false)
})
