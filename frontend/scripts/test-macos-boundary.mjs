// macOS UI lives under src/macos so it can leave the app as a plugin. Host
// files may import from it only while listed below; the test fails when a new
// file starts importing it and when a listed file stops, so the list only
// shrinks (same ratchet as internal/archtest on the Go side).
import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const srcDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', 'src')
const macosDir = path.join(srcDir, 'macos')

const MACOS_IMPORTERS = {
  'App.tsx': 'mounts the installers page and online-recovery dialog; macOS release names in the VM list',
  'components/Sidebar.tsx': 'macOS version art next to each VM',
  'components/VMPage.tsx': 'macOS version art in the VM header',
}

function walk(dir) {
  const out = []
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name)
    if (e.isDirectory()) {
      if (p !== macosDir) out.push(...walk(p))
    } else if (/\.(?:[cm]?[jt]s|[jt]sx)$/.test(e.name)) {
      out.push(p)
    }
  }
  return out
}

test('host frontend reaches src/macos only from listed files', () => {
  const importers = new Set()
  for (const file of walk(srcDir)) {
    const text = fs.readFileSync(file, 'utf8')
    for (const { fileName } of ts.preProcessFile(text, true, true).importedFiles) {
      let target
      if (fileName.startsWith('.')) target = path.resolve(path.dirname(file), fileName)
      else if (fileName.startsWith('/src/')) target = path.resolve(srcDir, fileName.slice(5))
      else continue
      if (target === macosDir || target.startsWith(macosDir + path.sep)) {
        importers.add(path.relative(srcDir, file).split(path.sep).join('/'))
      }
    }
  }
  const unexpected = [...importers].filter((f) => !(f in MACOS_IMPORTERS)).sort()
  const stale = Object.keys(MACOS_IMPORTERS).filter((f) => !importers.has(f)).sort()
  assert.deepEqual(unexpected, [], `host files import src/macos without being listed in MACOS_IMPORTERS: ${unexpected.join(', ')}`)
  assert.deepEqual(stale, [], `listed files no longer import src/macos; remove them from MACOS_IMPORTERS: ${stale.join(', ')}`)
})
