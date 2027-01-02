import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const requests = []
globalThis.window = { go: { app: { App: { CreateVMWithDriver: async (request) => requests.push(request) } } } }
const { renderWizard } = await loadTestModule(`
  import { createElement } from 'react'
  import { renderToStaticMarkup } from 'react-dom/server.edge'
  import { isMacOSDriver } from './lib/endpoints'
  import { useDriverCatalogWizard } from './components/createWizard/useDriverCatalogWizard'
  import { useLegacyMacOSWizard } from './components/createWizard/useLegacyMacOSWizard'
  import { useWizardForm } from './components/createWizard/useWizardForm'

  export function renderWizard(driver, draft, patch) {
    let result
    function Wizard() {
      const params = {
        driverID: driver.id, draft, locale: 'en-US', host: { os: 'windows', arch: 'amd64' }, tasks: [],
        autoInstallers: [{ plugin_id: 'test.auto' }], onClose() {}, onDriverCreated() {},
      }
      const form = useWizardForm(params)
      const legacy = isMacOSDriver(driver.id)
      const mac = useLegacyMacOSWizard({ ...params, driverID: legacy ? driver.id : undefined, form: patch ? { ...form, patch } : form })
      const catalog = useDriverCatalogWizard({ ...params, activeDriver: legacy ? undefined : driver, form })
      result = { mac, catalog }
      return null
    }
    renderToStaticMarkup(createElement(Wizard))
    return result
  }
`)
delete globalThis.window

test('changing macOS source releases the physical target and preserves a saved network choice', () => {
  const edits = []
  const { mac, catalog } = renderWizard({ id: 'builtin.driver.reims-macos' }, {
    step: 2, opts: {
      name: 'test', source_mode: 'offline', physical_disk_id: 'confirmed', disk: 'disk-path', disk_mode: 'in-place',
      graphics: 'vmware-svga', network_mode: 'bridge', uplink_guid: 'chosen',
    },
  }, (patch) => edits.push(patch))
  assert.equal(mac.step, 2)
  assert.equal(mac.summary.provisionSupported, false)
  assert.equal(mac.summary.autoInstaller, undefined)
  assert.equal(catalog.createBlocked, true)
  mac.source.onSelectSource('apple')
  assert.deepEqual(edits, [{ source_mode: 'apple', macos: 'tahoe', disk: '', disk_mode: 'copy', physical_disk_id: undefined }])
})

test('ARM64 restore drivers consume a cached IPSW as a schema option and sends the ARM restore request', async () => {
  const draft = { name: 'arm-test', step: 1, restoreImage: { path: 'cached.ipsw' } }
  const driver = { id: 'builtin.driver.stambha', create_schema: { properties: { restore_ipsw: {} } } }
  const { mac, catalog } = renderWizard(driver, draft)
  assert.equal(mac.summary.autoInstaller, undefined)
  assert.equal(mac.summary.provisionSupported, false)
  assert.equal(catalog.source.armMode, 'ipsw')
  assert.equal(catalog.createBlocked, false)
  await catalog.createWithDriver()
  assert.deepEqual(requests, [{ driver_id: driver.id, name: 'arm-test', dir: '', options: { restore_ipsw: 'cached.ipsw' } }])

  requests.length = 0
  const fyrun = renderWizard({ ...driver, id: 'builtin.driver.macos-arm64-fyrun' }, draft).catalog
  assert.equal(fyrun.source.armMode, undefined)
  assert.equal(fyrun.createBlocked, false)
  await fyrun.createWithDriver()
  assert.equal(requests.length, 1)
  assert.equal(requests[0].driver_id, 'builtin.driver.macos-arm64-fyrun')
  assert.deepEqual(requests[0].options, { restore_ipsw: 'cached.ipsw' })

  const other = renderWizard({ ...driver, id: 'another.driver' }, draft).catalog
  assert.equal(other.source.armMode, undefined)
  assert.deepEqual(other.source.driverOpts, {})
})
