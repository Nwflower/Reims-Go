import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'

const dir = dirname(fileURLToPath(import.meta.url))
const srcDir = join(dir, '..', 'src')

test('SettingsModal notifies host and shows toast when ApplyVMSettings commits after a stale generation', () => {
  const src = readFileSync(join(srcDir, 'components', 'SettingsModal.tsx'), 'utf8')
  const start = src.indexOf('await api.ApplyVMSettings(diff)')
  assert.ok(start > 0, 'ApplyVMSettings call missing')
  const block = src.slice(start, start + 480)
  assert.match(block, /if \(generation !== saveSessionRef\.current\)\s*\{[\s\S]*?onToast\(\{ kind: 'ok', title: tr\(running && !immediate \? 'toastSavedNextStart' : 'toastSaved'\) \}\)[\s\S]*?onHostChanged\?\.\(\)[\s\S]*?return\s*\}/)
})

test('useCreateVMFlow awaits refresh before pushing E_NETWORK_CREATE_BRIDGE_PENDING toast', () => {
  const src = readFileSync(join(srcDir, 'lib', 'useCreateVMFlow.ts'), 'utf8')
  const catchIdx = src.indexOf("parseAppError(e).code === 'E_NETWORK_CREATE_BRIDGE_PENDING'")
  assert.ok(catchIdx > 0, 'E_NETWORK_CREATE_BRIDGE_PENDING handler missing')
  const block = src.slice(catchIdx, catchIdx + 360)
  assert.match(block, /await refresh\(\)[\s\S]*?openVMSettings\(`builtin\.driver\.reims-macos:\$\{name\}`\)/)
})

test('useVMActions.openVMSettings resolves refreshed entry before selecting and prioritizes exact key match', () => {
  const src = readFileSync(join(srcDir, 'lib', 'useVMActions.ts'), 'utf8')
  const start = src.indexOf('const openVMSettings = (ref: string) => {')
  assert.ok(start > 0, 'openVMSettings missing')
  const end = src.indexOf('const onSidebarContextAction', start)
  const fn = src.slice(start, end)
  assert.match(fn, /const hasDriverPrefix = ref\.includes\(':'\)/)
  assert.match(fn, /const bareName = hasDriverPrefix \? ref\.slice\(ref\.indexOf\(':'\) \+ 1\) : ref/)
  assert.match(fn, /if \(!isMacOSDriver\(vm\.driver_id\)\) \{[\s\S]*?opts\.openDriverSettings\?\.\(vm\)/)
  assert.match(fn, /api\.GetVMDetail\(vm\.name\)/)
  assert.match(fn, /list\.find\(\(v\) => vmRefKey\(v\) === ref\)/)
  assert.match(fn, /isMacOSDriver\(prefixDriver\) \? list\.find\(\(v\) => !v\.driver_id && v\.name === bareName\) : undefined/)
  assert.match(fn, /void refresh\(\)\s*\.then\(/)
})
