import assert from 'node:assert/strict'

export function checkNivfoldProbe(probe) {
  assert.equal(probe.runtime, 'nivfold', 'Expected Nivfold')
  assert.equal(probe.protocol_version, 1, 'Expected Nivfold protocol 1')
  // Older protocol 1 runners report only aggregate support.
  if (probe.entitled != null) assert.equal(probe.entitled, true, 'Missing virtualization entitlement')
  if (probe.virtualization_supported != null) {
    assert.equal(probe.virtualization_supported, true, 'Virtualization is unavailable')
  }
  assert.equal(probe.supported, true, 'Nivfold does not support this host')
  for (const field of ['cpu_count', 'memory_mib']) {
    const min = probe.resources?.['minimum_' + field]
    const max = probe.resources?.['maximum_' + field]
    assert.ok(Number.isSafeInteger(min) && Number.isSafeInteger(max) && min > 0 && max >= min,
      'Invalid Nivfold limits for ' + field)
  }
}
