import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { buildCreatePayload } = await loadTestModule(
  `export { buildCreatePayload } from './components/createWizard/wizardDefaults'`,
)

test('runtime support gates physical disk enumeration but never hides the reset action', async () => {
  globalThis.window = {}
  try {
    const { render } = await loadTestModule(`
      import { createElement } from 'react'
      import { renderToStaticMarkup } from 'react-dom/server.edge'
      import { PhysicalTarget } from './components/createWizard/PhysicalTarget'
      export function render(supported, opts = {}) {
        return renderToStaticMarkup(createElement(PhysicalTarget, { locale: 'en-US', opts, supported }))
      }
    `)
    assert.match(render(false), /does not support physical system disks/)
    assert.match(render(false), /<button[^>]*disabled/)
    assert.doesNotMatch(render(true), /<button[^>]*disabled/)
    assert.match(render(true), /Choose an offline disk/)
    assert.match(render(false, { physical_disk_id: 'bound', disk: 'existing' }), /Use a virtual disk/)
  } finally {
    delete globalThis.window
  }
})

test('the VM detail and Recovery hide auto-install for a physical system disk', async () => {
  globalThis.window = {}
  try {
    const { render } = await loadTestModule(`
      import { createElement } from 'react'
      import { renderToStaticMarkup } from 'react-dom/server.edge'
      import { VMPage } from './components/VMPage'
      import { TooltipProvider } from './ui/controls'

      export function render(disk, recovery) {
        return renderToStaticMarkup(createElement(TooltipProvider, null, createElement(VMPage, {
          locale: 'en-US', name: 'mac', driverID: 'builtin.macos', state: 'running', host: {}, pending: [],
          detail: { disk, has_installer: !recovery, recovery_mode: recovery },
          vmInfo: { name: 'mac', disk_path: disk, phase: recovery ? 'recovery' : 'installer' },
          autoInstallers: [{ plugin_id: 'test.auto', title: 'Test auto-installer' }],
        })))
      }
    `)
    for (const recovery of [false, true]) {
      assert.match(render('disk.qcow2', recovery), /Test auto-installer/)
      assert.doesNotMatch(render(String.raw`\\.\PhysicalDrive4`, recovery), /Test auto-installer/)
    }
  } finally {
    delete globalThis.window
  }
})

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
