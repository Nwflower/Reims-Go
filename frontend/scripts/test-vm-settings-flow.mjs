import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'

const dir = dirname(fileURLToPath(import.meta.url))
const srcDir = join(dir, '..', 'src')

test('SettingsModal notifies host when ApplyVMSettings commits after a stale generation', () => {
  const src = readFileSync(join(srcDir, 'components', 'SettingsModal.tsx'), 'utf8')
  const start = src.indexOf('await api.ApplyVMSettings(diff)')
  assert.ok(start > 0, 'ApplyVMSettings call missing')
  const block = src.slice(start, start + 320)
  assert.match(block, /if \(generation !== saveSessionRef\.current\)\s*\{[\s\S]*?onHostChanged\?\.\(\)[\s\S]*?return\s*\}/)
})

test('useCreateVMFlow refreshes on E_NETWORK_CREATE_BRIDGE_PENDING before opening settings', () => {
  const src = readFileSync(join(srcDir, 'lib', 'useCreateVMFlow.ts'), 'utf8')
  const catchIdx = src.indexOf("parseAppError(e).code === 'E_NETWORK_CREATE_BRIDGE_PENDING'")
  assert.ok(catchIdx > 0, 'E_NETWORK_CREATE_BRIDGE_PENDING handler missing')
  const preBlock = src.slice(Math.max(0, catchIdx - 120), catchIdx + 300)
  assert.match(preBlock, /void refresh\(\)/)
  assert.match(preBlock, /openVMSettings\(`builtin\.driver\.reims-macos:\$\{name\}`\)/)
})

test('useVMActions.openVMSettings separates driver key from name and prioritizes exact key match', () => {
  const src = readFileSync(join(srcDir, 'lib', 'useVMActions.ts'), 'utf8')
  const start = src.indexOf('const openVMSettings = (ref: string) => {')
  assert.ok(start > 0, 'openVMSettings missing')
  const end = src.indexOf('const onSidebarContextAction', start)
  const fn = src.slice(start, end)
  assert.match(fn, /const hasDriverPrefix = ref\.includes\(':'\)/)
  assert.match(fn, /const bareName = hasDriverPrefix \? ref\.slice\(ref\.indexOf\(':'\) \+ 1\) : ref/)
  assert.match(fn, /if \(targetDriverID && !isMacOSDriver\(targetDriverID\)\) return/)
  assert.match(fn, /api\.GetVMDetail\(targetName\)/)
  assert.match(fn, /vmsRef\.current\.find\(\(v\) => vmRefKey\(v\) === targetKey\)\s*\?\?\s*\(hasDriverPrefix \? undefined : vmsRef\.current\.find\(\(v\) => v\.name === targetName\)\)/)
})
