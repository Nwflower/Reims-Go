import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { nestedVirtAvailable } = await loadTestModule(`export * from './lib/nestedVirt'`)

test('nested virtualization enables VMX and AMD SVM/NPT only with a usable partition', () => {
  const host = { whpx: 'ready', whpx_caps: { nested_virt_property: true, kernel_irqchip_available: true, nested_vmx: true } }
  assert.equal(nestedVirtAvailable(host), true)
  host.whpx_caps = { ...host.whpx_caps, nested_vmx: false, nested_svm: true, nested_npt: true }
  assert.equal(nestedVirtAvailable(host), true)
  assert.equal(nestedVirtAvailable({ ...host, whpx_caps: { ...host.whpx_caps, nested_npt: false } }), false)
  assert.equal(nestedVirtAvailable({ ...host, whpx_caps: { ...host.whpx_caps, kernel_irqchip_available: false } }), false)
  assert.equal(nestedVirtAvailable({ ...host, whpx: 'hypervisor_off' }), false)
  assert.equal(nestedVirtAvailable({ ...host, needs_cold_reboot_workaround: true }), false)
  assert.equal(nestedVirtAvailable({ whpx: 'ready' }), false)
})
