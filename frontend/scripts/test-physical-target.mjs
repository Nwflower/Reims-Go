import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { buildCreatePayload } = await loadTestModule(
  `export { buildCreatePayload } from './components/createWizard/wizardDefaults'`,
)

test('an offline physical target keeps the chosen installation source and omits virtual disk sizing', () => {
  const disk = String.raw`\\.\PhysicalDrive4`
  for (const source_mode of ['offline', 'apple', 'installer']) {
    const opts = { source_mode, disk, disk_size: '128G', disk_mode: 'copy', physical_disk_id: 'chosen',
      macos: 'tahoe', installer: 'setup.img' }
    const payload = buildCreatePayload(opts, false)
    assert.equal(payload.disk, disk)
    assert.equal(payload.disk_mode, 'in-place')
    assert.equal(payload.disk_size, '')
    assert.equal(payload.physical_disk_id, 'chosen')
    assert.equal(payload.offline, source_mode === 'offline')
    assert.equal(payload.macos, source_mode === 'installer' ? '' : 'tahoe')
    assert.equal(payload.installer, source_mode === 'installer' ? 'setup.img' : '')
    assert.equal(opts.disk_mode, 'copy')
  }
})

test('an unconfirmed path never becomes an installation target and existing imports keep their mode', () => {
  const opts = { source_mode: 'apple', disk_size: '128G', disk_mode: 'copy', disk: 'existing.img' }
  const fresh = buildCreatePayload(opts, true)
  assert.equal(fresh.disk, '')
  assert.equal(fresh.disk_size, '128G')
  const imported = buildCreatePayload({ ...opts, source_mode: 'disk' }, true)
  assert.equal(imported.disk, 'existing.img')
  assert.equal(imported.disk_mode, 'copy')
  assert.equal(imported.disk_size, '')
})
