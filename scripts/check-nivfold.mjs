import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'

const [runner] = process.argv.slice(2)
const vm = path.join(process.env.REIMS_TMP_DIR, 'native-vm')
fs.mkdirSync(vm, { mode: 0o700 })
const query = (...args) => JSON.parse(execFileSync(runner, args, { encoding: 'utf8', timeout: 5000 }))
const probe = query('probe')
assert.equal(probe.runtime, 'nivfold')
assert.equal(probe.protocol_version, 1)
assert.equal(probe.entitled, true)
assert.equal(probe.supported, true)
assert.ok(probe.resources.recommended_cpu_count > 0)
assert.ok(probe.resources.maximum_memory_mib >= probe.resources.minimum_memory_mib)
assert.deepEqual(query('status', '--vm-dir', vm), { installed: false, pid: 0, state: 'stopped' })
