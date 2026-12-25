#!/usr/bin/env node
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { cachePath, REPO_ROOT, resolveStorageRoot, runsPath } from './debug/paths.mjs'
import { createTemporaryFiles } from './debug/temporary-files.mjs'
import { checkNivfoldProbe } from './nivfold-probe.mjs'

if (process.platform !== 'darwin' || process.arch !== 'arm64') {
  console.error('This build requires an Apple silicon Mac and the Xcode toolchain.')
  process.exit(1)
}

const root = resolveStorageRoot()
const temps = createTemporaryFiles(root)
const output = runsPath(root, 'macos-client')
const goCache = cachePath(root, 'go-build')
const input = process.argv.slice(2)
let external = null
let skipFrontendInstall = false
for (let i = 0; i < input.length; i += 1) {
  if (input[i] === '--runtime' && input[i + 1]) {
    external = path.resolve(input[++i])
  } else if (input[i] === '--skip-frontend-install') {
    skipFrontendInstall = true
  } else {
    console.error('Usage: node scripts/build-macos.mjs [--runtime <built-nivfold>] [--skip-frontend-install]')
    process.exit(1)
  }
}
const directory = temps.create('build-macos', process.pid)
const env = {
  ...process.env, TMPDIR: directory, GOTMPDIR: directory, GOCACHE: goCache,
  CGO_ENABLED: '1', GOOS: 'darwin', GOARCH: 'arm64',
  REIMS_GO_DATA_ROOT: path.join(directory, 'data'), REIMS_GO_LOCATION_FILE: path.join(directory, 'location.json'),
  REIMS_GO_FIRST_RUN: '', REIMS_CTL_CONFIG_DIR: path.join(directory, 'ctl-config'),
  REIMS_CTL_DATA_DIR: path.join(directory, 'ctl-data'),
}
const read = (command, args) => execFileSync(command, args, { cwd: REPO_ROOT, env, encoding: 'utf8', timeout: 30000 }).trim()

function verifyClient(client) {
  const arch = read('lipo', ['-archs', client])
  if (arch !== 'arm64') throw new Error(`Expected ARM64 client, found ${arch}`)
  run('codesign', ['--verify', '--strict', '--verbose=2', client])
  const version = fs.readFileSync(path.join(REPO_ROOT, 'internal/version/version.go'), 'utf8').match(/var Version = "(v[^"]+)"/)?.[1]
  const actual = read(client, ['version'])
  if (!version || actual !== `reims-go ${version}`) throw new Error(`Unexpected version: ${actual}, expected ${version}`)
  console.log(`Verified ${actual} (${arch})`)
}
const run = (command, args) => execFileSync(command, args, { cwd: REPO_ROOT, env, stdio: 'inherit' })

function stageRuntime(source) {
  const staged = path.join(directory, 'nivfold')
  fs.copyFileSync(source, staged, fs.constants.COPYFILE_EXCL)
  fs.accessSync(staged, fs.constants.X_OK)
  run('codesign', ['--verify', '--strict', staged])
  const report = JSON.parse(execFileSync(staged, ['probe'], { cwd: REPO_ROOT, env, timeout: 5000, encoding: 'utf8' }))
  checkNivfoldProbe(report)
  return staged
}

try {
  for (const dir of [output, goCache]) fs.mkdirSync(dir, { recursive: true })
  for (const [tool, args] of [['go', ['version']], ['pnpm', ['--version']], ['xcrun', ['--find', 'clang']]]) {
    try { console.log(tool, read(tool, args)) }
    catch (err) { throw new Error(`Check ${tool} and the Xcode command line tools: ${err.message}`) }
  }
  const helper = external ? stageRuntime(external) : null
  if (!skipFrontendInstall) {
    run('pnpm', ['--dir', 'frontend', '--store-dir', cachePath(root, 'pnpm-store'), 'install', '--frozen-lockfile'])
  }
  run('pnpm', ['--dir', 'frontend', 'run', skipFrontendInstall ? 'bundle' : 'build'])
  const client = path.join(directory, 'reims-go')
  run('go', ['build', '-trimpath', '-tags', 'desktop,production', '-o', client, '.'])
  verifyClient(client)
  if (helper) fs.renameSync(helper, path.join(output, 'nivfold'))
  fs.renameSync(client, path.join(output, 'reims-go'))
  temps.close(directory)
  console.log(`Native macOS client: ${path.join(output, 'reims-go')}`)
  if (!helper) console.log('The client build does not install a VM runtime. Pass --runtime with a trusted Nivfold build to install it beside the client.')
} catch (error) {
  console.error(`macOS build failed: ${error.message}\nBuild directory retained: ${directory}`)
  process.exitCode = 1
}
