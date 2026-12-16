// Use the Wails version pinned in go.mod, without requiring a global CLI.
// Run after building the frontend so the desktop embed has its assets.
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { cachePath, REPO_ROOT, resolveStorageRoot } from '../../scripts/debug/paths.mjs'
import { createTemporaryFiles } from '../../scripts/debug/temporary-files.mjs'

const root = resolveStorageRoot()
const files = createTemporaryFiles(root)
const tmp = files.create('bindings', process.pid)
try {
  execFileSync('go', ['run', '-tags', 'bindings', '.'], {
    cwd: REPO_ROOT, stdio: 'inherit',
    env: {
      ...process.env, GOCACHE: cachePath(root, 'go-build'), GOTMPDIR: tmp, TMPDIR: tmp, TMP: tmp, TEMP: tmp,
      REIMS_GO_FIRST_RUN: '1', REIMS_GO_LOCATION_FILE: path.join(tmp, 'location.json'),
      REIMS_GO_DATA_ROOT: path.join(tmp, 'data'),
    },
  })
  // Wails marks generated text executable and emits tab-only blank lines.
  const bindings = path.join(REPO_ROOT, 'frontend', 'wailsjs')
  for (const file of fs.readdirSync(bindings, { recursive: true })) {
    const target = path.join(bindings, file)
    if (!fs.lstatSync(target).isFile()) continue
    fs.chmodSync(target, 0o644)
    if (file.endsWith('.ts')) {
      const source = fs.readFileSync(target, 'utf8')
      fs.writeFileSync(target, source.replace(/[ \t]+$/gm, ''))
    }
  }
} finally {
  files.close(tmp)
}
