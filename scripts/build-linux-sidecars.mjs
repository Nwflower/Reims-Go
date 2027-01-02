#!/usr/bin/env node
/**
 * Builds standalone Windows x64 L3 Sidecar plugin packages for WSL
 * (reims.driver.wsl), Linux FyRun (reims.driver.linux-fyrun), and Android
 * (reims.driver.android) without launching any VM.
 *
 * Usage:
 *   node scripts/build-linux-sidecars.mjs [--out <dir>] [--fyrun-exe <path> [--gpu-dll-dir <dir>]]
 */
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { resolveStorageRoot, runsPath } from './debug/paths.mjs'

const scriptDir = path.dirname(fileURLToPath(import.meta.url))
const repoRoot = path.resolve(scriptDir, '..')

const args = process.argv.slice(2)
let outDir = runsPath(resolveStorageRoot(), 'linux-sidecars')
let fyrunExe = ''
let gpuDllDir = ''

for (let i = 0; i < args.length; i++) {
  if (args[i] === '--out' && args[i + 1]) {
    outDir = path.resolve(args[++i])
  } else if (args[i] === '--fyrun-exe' && args[i + 1]) {
    fyrunExe = path.resolve(args[++i])
  } else if (args[i] === '--gpu-dll-dir' && args[i + 1] && !args[i + 1].startsWith('--')) {
    gpuDllDir = path.resolve(args[++i])
  } else if (args[i] === '--help' || args[i] === '-h') {
    console.log('Usage: node scripts/build-linux-sidecars.mjs [--out <dir>] [--fyrun-exe <path> [--gpu-dll-dir <dir>]]')
    console.log('Optional VirGL DLLs are taken from --gpu-dll-dir first, then from beside --fyrun-exe.')
    process.exit(0)
  } else {
    console.error(`Unknown argument: ${args[i]}`)
    process.exit(2)
  }
}

if (gpuDllDir && !fyrunExe) {
  console.error('--gpu-dll-dir requires --fyrun-exe')
  process.exit(2)
}

const ext = '.exe'
const targetEnv = { ...process.env, GOOS: 'windows', GOARCH: 'amd64' }
const targets = [
  {
    pluginId: 'reims.driver.wsl',
    pkg: './internal/linux/cmd/reims-driver-wsl',
    manifest: path.join(repoRoot, 'internal', 'linux', 'cmd', 'reims-driver-wsl', 'plugin.json'),
    exeName: `reims-driver-wsl${ext}`,
  },
  {
    pluginId: 'reims.driver.linux-fyrun',
    pkg: './internal/linux/cmd/reims-driver-linux-fyrun',
    manifest: path.join(repoRoot, 'internal', 'linux', 'cmd', 'reims-driver-linux-fyrun', 'plugin.json'),
    exeName: `reims-driver-linux-fyrun${ext}`,
  },
  {
    pluginId: 'reims.driver.android',
    pkg: './internal/android/cmd/reims-driver-android',
    manifest: path.join(repoRoot, 'internal', 'android', 'cmd', 'reims-driver-android', 'plugin.json'),
    exeName: `reims-driver-android${ext}`,
  },
]

for (const t of targets) {
  const pluginDir = path.join(outDir, t.pluginId)
  const binDir = path.join(pluginDir, 'bin')
  fs.mkdirSync(binDir, { recursive: true })

  const exePath = path.join(binDir, t.exeName)
  console.log(`[build-linux-sidecars] building ${t.pluginId} -> ${exePath}`)
  execFileSync('go', ['build', '-trimpath', '-ldflags', '-s -w', '-o', exePath, t.pkg], {
    cwd: repoRoot,
    env: targetEnv,
    stdio: 'inherit',
  })

  const manifestDst = path.join(pluginDir, 'plugin.json')
  fs.copyFileSync(t.manifest, manifestDst)
  const sizeKiB = (fs.statSync(exePath).size / 1024).toFixed(1)
  console.log(`[build-linux-sidecars] packaged ${t.pluginId} (${sizeKiB} KiB + plugin.json)`)
}

if (fyrunExe) {
  if (!fs.existsSync(fyrunExe)) {
    console.error(`[build-linux-sidecars] fyrun executable not found: ${fyrunExe}`)
    process.exit(1)
  }
  const rtBin = path.join(outDir, 'fyrun-runtime', 'bin')
  fs.mkdirSync(rtBin, { recursive: true })
  const dst = path.join(rtBin, path.basename(fyrunExe))
  fs.copyFileSync(fyrunExe, dst)
  console.log(`[build-linux-sidecars] copied ${path.basename(fyrunExe)} -> ${rtBin}`)
  const dllDirs = [gpuDllDir, path.dirname(fyrunExe)].filter(Boolean)
  for (const name of ['libvirglrenderer-1.dll', 'libepoxy-0.dll', 'libwinpthread-1.dll']) {
    const src = dllDirs.map(dir => path.join(dir, name)).find(file => fs.statSync(file, { throwIfNoEntry: false })?.isFile())
    const target = path.join(rtBin, name)
    if (!src) {
      // Reusing an output directory must not ship DLLs from a previous build.
      fs.rmSync(target, { force: true })
      console.log(`[build-linux-sidecars] skipped optional ${name} (not found)`)
      continue
    }
    fs.copyFileSync(src, target)
    console.log(`[build-linux-sidecars] bundled ${src} -> ${rtBin}`)
  }
}

console.log(`[build-linux-sidecars] done: ${outDir}`)
