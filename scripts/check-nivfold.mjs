import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { checkNivfoldProbe } from './nivfold-probe.mjs'

const [runner] = process.argv.slice(2)
const vm = path.join(process.env.REIMS_TMP_DIR, 'native-vm')
fs.mkdirSync(vm, { mode: 0o700 })
const query = (...args) => JSON.parse(execFileSync(runner, args, { encoding: 'utf8', timeout: 5000 }))
const probe = query('probe')
checkNivfoldProbe(probe)
assert.ok(probe.resources.recommended_cpu_count > 0)
assert.deepEqual(query('status', '--vm-dir', vm), { installed: false, pid: 0, state: 'stopped' })
