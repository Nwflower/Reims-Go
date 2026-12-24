import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { defaultProvider, managedNetworkMode, networkUplink, offersProviderMode, providerOptions } = await loadTestModule(`
  export * from './lib/networkMode'
`)

const proxy = { ref: 'community.proxy/socks', plugin_id: 'community.proxy', title: 'SOCKS gateway', description: 'Routes the VM through SOCKS5' }

test('managed modes keep plugin networks and fall back for custom topologies', () => {
  assert.equal(managedNetworkMode('provider', 'nat'), 'provider')
  assert.equal(managedNetworkMode('bridge', 'nat'), 'bridge')
  assert.equal(managedNetworkMode('custom', 'nat'), 'nat')
  assert.equal(managedNetworkMode(undefined, 'off'), 'off')
})

test('apply sends the adapter for a bridge and the plugin uplink for a provider', () => {
  assert.equal(networkUplink('bridge', '{GUID}', proxy.ref), '{GUID}')
  assert.equal(networkUplink('provider', '{GUID}', proxy.ref), proxy.ref)
  assert.equal(networkUplink('nat', '{GUID}', proxy.ref), '')
  assert.equal(networkUplink('off', '{GUID}', proxy.ref), '')
})

test('plugin networks stay hidden until a plugin provides one or the VM already uses one', () => {
  assert.equal(offersProviderMode(null), false)
  assert.equal(offersProviderMode({ mode: 'nat', providers: [] }), false)
  assert.equal(offersProviderMode({ mode: 'nat', providers: [proxy] }), true)
  assert.equal(offersProviderMode({ mode: 'provider', providers: [] }), true)
})

test('a VM keeps its provider; otherwise the first active one is offered', () => {
  assert.equal(defaultProvider({ provider: 'other.vpn/wg', providers: [proxy] }), 'other.vpn/wg')
  assert.equal(defaultProvider({ provider: '', providers: [proxy] }), proxy.ref)
  assert.equal(defaultProvider({ provider: '', providers: [] }), '')
})

test('a provider whose plugin is gone stays listed but cannot be picked', () => {
  const options = providerOptions([proxy], 'gone.vpn/wg', 'WireGuard')
  assert.deepEqual(options.map((o) => [o.value, o.label, !!o.disabled]), [
    ['gone.vpn/wg', 'WireGuard', true],
    [proxy.ref, 'SOCKS gateway', false],
  ])
  assert.equal(providerOptions([proxy], proxy.ref).length, 1)
  assert.deepEqual(providerOptions(undefined), [])
})
