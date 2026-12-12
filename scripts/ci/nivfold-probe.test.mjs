import assert from 'node:assert/strict'
import test from 'node:test'
import { checkNivfoldProbe } from '../nivfold-probe.mjs'

test('Nivfold protocol 1 permits omitted flags but rejects explicit denial', () => {
  const probe = {
    runtime: 'nivfold', protocol_version: 1, supported: true,
    resources: { minimum_cpu_count: 2, maximum_cpu_count: 8, minimum_memory_mib: 4096, maximum_memory_mib: 8192 },
  }
  checkNivfoldProbe(probe)
  checkNivfoldProbe({ ...probe, entitled: true })
  for (const change of [{ entitled: false }, { virtualization_supported: false }, { supported: false },
    { protocol_version: 2 }, { resources: {} }]) {
    assert.throws(() => checkNivfoldProbe({ ...probe, ...change }))
  }
})
