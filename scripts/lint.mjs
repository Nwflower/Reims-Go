#!/usr/bin/env node
/**
 * lint.mjs — single read-only static governance entry point for Reims-Go.
 *
 * Usage: node scripts/lint.mjs [--area go,frontend,contracts,docs,duplication]
 *                              [--update-ledgers] [--base <git-ref>] [--help]
 */
import { execFileSync, spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { checkChangelog } from './changelog.mjs'
import { checkDebugHygiene } from './debug/check.mjs'
import { REPO_ROOT, resolveStorageRoot } from './debug/paths.mjs'
import { createTemporaryFiles } from './debug/temporary-files.mjs'
import { checkAdrIndex } from './docs/adr-index.mjs'
import { checkCommandsDoc } from './docs/commands.mjs'
import { checkDocRefs } from './docs/doc-refs.mjs'

const ALL_AREAS = ['go', 'frontend', 'contracts', 'docs', 'duplication']
const GO_DUPLICATION_BASELINE = path.join(REPO_ROOT, 'scripts', 'lint', 'jscpd-go-baseline.json')
const JSCPD_BIN = path.join(REPO_ROOT, 'frontend', 'node_modules', 'jscpd', 'run-jscpd.js')

const FRONTEND_HYGIENE_TESTS = [
  'frontend/scripts/test-file-size.mjs',
  'frontend/scripts/test-import-cycles.mjs',
  'frontend/scripts/test-no-empty-catch.mjs',
  'frontend/scripts/test-ui-hygiene.mjs',
  'frontend/scripts/test-unused-css.mjs',
  'frontend/scripts/test-unused-exports.mjs',
  'frontend/scripts/test-macos-boundary.mjs',
]

function usage() {
  return `Usage: node scripts/lint.mjs [options]
  --area <list>       Comma-separated subset of: ${ALL_AREAS.join(', ')}
  --update-ledgers    Refresh scripts/lint/jscpd-go-baseline.json to exact current Go clones
  --base <git-ref>    Reject ratchet growth compared to <git-ref> (merge-base)
  --help              Show this help`
}

function parseArgs(argv) {
  let areas = new Set(ALL_AREAS)
  let updateLedgers = false
  let baseRef = null
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i]
    if (arg === '--help' || arg === '-h') {
      console.log(usage())
      process.exit(0)
    }
    if (arg === '--update-ledgers') {
      updateLedgers = true
      continue
    }
    if (arg === '--area') {
      const raw = argv[++i]
      if (!raw) throw new Error('--area requires a comma-separated list')
      const chosen = raw.split(',').map((s) => s.trim()).filter(Boolean)
      for (const name of chosen) {
        if (!ALL_AREAS.includes(name)) throw new Error(`unknown area "${name}" (expected ${ALL_AREAS.join(', ')})`)
      }
      areas = new Set(chosen)
      continue
    }
    if (arg === '--base') {
      baseRef = argv[++i]
      if (!baseRef) throw new Error('--base requires a git ref')
      continue
    }
    throw new Error(`unknown argument "${arg}"`)
  }
  return { areas, updateLedgers, baseRef }
}

function runCommand(command, args, cwd = REPO_ROOT) {
  return new Promise((resolve) => {
    const child = spawn(command, args, { cwd, stdio: ['ignore', 'pipe', 'pipe'] })
    let stdout = ''
    let stderr = ''
    child.stdout.setEncoding('utf8')
    child.stderr.setEncoding('utf8')
    child.stdout.on('data', (chunk) => { stdout += chunk })
    child.stderr.on('data', (chunk) => { stderr += chunk })
    child.on('error', (error) => resolve({ status: 1, stdout, stderr: `${stderr}\n${error.message}`.trim() }))
    child.on('close', (status) => resolve({ status: status ?? 1, stdout, stderr }))
  })
}

function relPosix(filePath) {
  return path.relative(REPO_ROOT, path.resolve(REPO_ROOT, filePath)).split(path.sep).join('/')
}

function cloneFingerprint(dup) {
  const files = [relPosix(dup.firstFile.name), relPosix(dup.secondFile.name)].sort()
  const norm = String(dup.fragment ?? '').replace(/\r\n/g, '\n').replace(/[ \t]+/g, ' ').trim()
  const hash = createHash('sha256').update(norm).digest('hex').slice(0, 12)
  return `${files[0]}::${files[1]}#${hash}`
}

async function checkDuplication(updateLedgers) {
  const problems = []
  if (!fs.existsSync(JSCPD_BIN)) {
    return {
      problems: ['duplication: jscpd is not installed under frontend/node_modules; run `pnpm --dir frontend install --frozen-lockfile`'],
      summary: 'skipped',
    }
  }

  const frontendTask = runCommand(process.execPath, [
    JSCPD_BIN,
    '--min-tokens', '60',
    '--min-lines', '5',
    '--skip-comments',
    '--threshold', '0',
    '--fail-on-empty',
    '-f', 'typescript,tsx,javascript,jsx,css',
    '-i', '**/*.gen.ts,**/*.d.ts,**/wailsjs/**,**/node_modules/**,**/dist/**,**/.debug/**,**/*.test.mjs,**/test-*.mjs',
    '-r', 'console',
    '--no-colors',
    'frontend/src', 'frontend/scripts', 'scripts', 'internal/guesttools',
  ])

  const temps = createTemporaryFiles(resolveStorageRoot())
  const tmpDir = temps.create('lint-jscpd', process.pid)
  let goSummary = ''
  try {
    const goTask = runCommand(process.execPath, [
      JSCPD_BIN,
      '--min-tokens', '70',
      '--min-lines', '5',
      '--skip-comments',
      '--fail-on-empty',
      '-f', 'go',
      '-i', '**/*_test.go,**/*_gen.go,**/wailsjs/**,**/node_modules/**,**/.debug/**',
      '-r', 'json',
      '-o', tmpDir,
      '--silent',
      'internal', 'pkg', 'scripts',
    ])

    const [frontendRes, goRes] = await Promise.all([frontendTask, goTask])
    if (frontendRes.status !== 0) {
      problems.push(`duplication (frontend/scripts): copied code detected (threshold 0):\n${(frontendRes.stdout + frontendRes.stderr).trim()}`)
    }

    const reportPath = path.join(tmpDir, 'jscpd-report.json')
    if (goRes.status !== 0 || !fs.existsSync(reportPath)) {
      problems.push(`duplication (go): jscpd failed:\n${(goRes.stdout + goRes.stderr).trim()}`)
    } else {
      const report = JSON.parse(fs.readFileSync(reportPath, 'utf8'))
      const sources = report.statistics?.total?.sources ?? 0
      if (sources < 300) {
        problems.push(`duplication (go): scanned only ${sources} Go files (expected >= 300)`)
      }
      const counts = {}
      for (const dup of report.duplicates ?? []) {
        const key = cloneFingerprint(dup)
        counts[key] = (counts[key] ?? 0) + 1
      }
      const sortedEntries = Object.fromEntries(Object.entries(counts).sort((a, b) => a[0].localeCompare(b[0])))
      const totalClones = Object.values(counts).reduce((a, b) => a + b, 0)
      goSummary = `${sources} Go files, ${totalClones} baseline clones`

      if (updateLedgers) {
        fs.mkdirSync(path.dirname(GO_DUPLICATION_BASELINE), { recursive: true })
        const payload = {
          version: 1,
          minTokens: 70,
          minLines: 5,
          totalClones,
          clones: sortedEntries,
        }
        fs.writeFileSync(GO_DUPLICATION_BASELINE, `${JSON.stringify(payload, null, 2)}\n`, 'utf8')
      } else if (!fs.existsSync(GO_DUPLICATION_BASELINE)) {
        problems.push('duplication (go): scripts/lint/jscpd-go-baseline.json is missing; run `node scripts/lint.mjs --update-ledgers`')
      } else {
        const baseline = JSON.parse(fs.readFileSync(GO_DUPLICATION_BASELINE, 'utf8')).clones ?? {}
        let added = 0
        let removed = 0
        for (const [key, count] of Object.entries(sortedEntries)) {
          const prev = baseline[key] ?? 0
          if (count > prev) {
            added += count - prev
            problems.push(`duplication (go): new clone ${key} (${count} > baseline ${prev}); extract shared helper instead of copying`)
          }
        }
        for (const [key, prev] of Object.entries(baseline)) {
          const cur = sortedEntries[key] ?? 0
          if (cur < prev) {
            removed += prev - cur
          }
        }
        if (removed > 0) {
          problems.push(`duplication (go): ${removed} recorded baseline clone(s) were eliminated; run \`node scripts/lint.mjs --update-ledgers\` to tighten scripts/lint/jscpd-go-baseline.json`)
        }
        if (added === 0 && removed === 0 && totalClones !== Object.values(baseline).reduce((a, b) => a + b, 0)) {
          problems.push('duplication (go): baseline total mismatch; run `node scripts/lint.mjs --update-ledgers`')
        }
      }
    }
  } finally {
    temps.close(tmpDir)
  }

  return { problems, summary: `frontend 0 clones; ${goSummary}` }
}

function checkBaseMonotonicity(baseRef) {
  const problems = []
  let mergeBase
  try {
    mergeBase = execFileSync('git', ['merge-base', baseRef, 'HEAD'], { cwd: REPO_ROOT, encoding: 'utf8' }).trim()
  } catch (error) {
    return [`ratchet-base: could not resolve merge-base against "${baseRef}": ${error.message}`]
  }
  const readAtBase = (rel) => {
    try {
      return execFileSync('git', ['show', `${mergeBase}:${rel}`], { cwd: REPO_ROOT, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] })
    } catch {
      return null
    }
  }

  const baseGoDup = readAtBase('scripts/lint/jscpd-go-baseline.json')
  if (baseGoDup && fs.existsSync(GO_DUPLICATION_BASELINE)) {
    const prev = JSON.parse(baseGoDup).clones ?? {}
    const cur = JSON.parse(fs.readFileSync(GO_DUPLICATION_BASELINE, 'utf8')).clones ?? {}
    for (const [k, v] of Object.entries(cur)) {
      if (v > (prev[k] ?? 0)) {
        problems.push(`ratchet-base: Go clone baseline grew for ${k} (${v} > ${prev[k] ?? 0} at ${mergeBase.slice(0, 8)})`)
      }
    }
  }

  const parseOversize = (text) => {
    const m = /const OVERSIZE_FILES = \{([\s\S]*?)\}/.exec(text)
    if (!m) return {}
    const out = {}
    for (const entry of m[1].matchAll(/'([^']+)':\s*(\d+)/g)) out[entry[1]] = Number(entry[2])
    return out
  }
  const baseFileSize = readAtBase('frontend/scripts/test-file-size.mjs')
  if (baseFileSize) {
    const prev = parseOversize(baseFileSize)
    const cur = parseOversize(fs.readFileSync(path.join(REPO_ROOT, 'frontend', 'scripts', 'test-file-size.mjs'), 'utf8'))
    for (const [file, limit] of Object.entries(cur)) {
      if (!(file in prev)) problems.push(`ratchet-base: new OVERSIZE_FILES entry "${file}" (${limit}) is forbidden`)
      else if (limit > prev[file]) problems.push(`ratchet-base: OVERSIZE_FILES ceiling grew for "${file}" (${limit} > ${prev[file]})`)
    }
  }

  return problems
}

async function main() {
  const { areas, updateLedgers, baseRef } = parseArgs(process.argv.slice(2))
  const started = performance.now()
  const tasks = []

  if (areas.has('go')) {
    tasks.push(runCommand('go', ['test', './internal/archtest', '-count=1']).then((res) => ({
      name: 'go',
      problems: res.status === 0 ? [] : [`go archtest failed:\n${(res.stdout + res.stderr).trim()}`],
      summary: 'archtest clean',
    })))
  }

  if (areas.has('frontend')) {
    tasks.push(runCommand(process.execPath, ['--test', ...FRONTEND_HYGIENE_TESTS]).then((res) => ({
      name: 'frontend',
      problems: res.status === 0 ? [] : [`frontend hygiene failed:\n${(res.stdout + res.stderr).trim()}`],
      summary: `${FRONTEND_HYGIENE_TESTS.length} suites clean`,
    })))
  }

  if (areas.has('contracts')) {
    tasks.push(runCommand(process.execPath, ['frontend/scripts/check-ui-contract.mjs', '--check']).then((res) => ({
      name: 'contracts',
      problems: res.status === 0 ? [] : [`ui-contract failed:\n${(res.stdout + res.stderr).trim()}`],
      summary: 'ui/bridge contracts clean',
    })))
  }

  if (areas.has('duplication')) {
    tasks.push(checkDuplication(updateLedgers).then((res) => ({ name: 'duplication', ...res })))
  }

  if (areas.has('docs')) {
    tasks.push(Promise.resolve().then(() => {
      const problems = []
      const warnings = []

      const hygiene = checkDebugHygiene()
      problems.push(...hygiene.problems)
      warnings.push(...hygiene.warnings)

      const adr = checkAdrIndex(REPO_ROOT)
      problems.push(...adr.problems)

      const cmds = checkCommandsDoc(REPO_ROOT)
      problems.push(...cmds.problems)

      const refs = checkDocRefs(REPO_ROOT)
      problems.push(...refs.problems)
      if (refs.metrics.prosePathsChecked === 0) problems.push('doc-refs: scanned 0 prose paths (vacuous rule)')
      if (refs.metrics.adrRefsChecked === 0) problems.push('doc-refs: scanned 0 ADR citations (vacuous rule)')

      let changelogInfo = ''
      try {
        const cl = checkChangelog(REPO_ROOT)
        changelogInfo = `${cl.versionsCount}v+${cl.pendingCount}p`
      } catch (error) {
        problems.push(`changelog: ${error.message}`)
      }

      for (const w of warnings) console.warn(`lint: ${w}`)
      return {
        name: 'docs',
        problems,
        summary: `${adr.decisionsCount} ADRs, ${cmds.count} cmds, ${refs.metrics.prosePathsChecked} paths, ${refs.metrics.adrRefsChecked} ADR refs, changelog ${changelogInfo}`,
      }
    }))
  }

  const results = await Promise.all(tasks)
  const problems = results.flatMap((r) => r.problems)
  if (baseRef) problems.push(...checkBaseMonotonicity(baseRef))

  const elapsed = ((performance.now() - started) / 1000).toFixed(2)
  if (problems.length > 0) {
    for (const p of problems) console.error(`lint: ${p}`)
    console.error(`lint: FAIL (${problems.length} problem(s)) in ${elapsed}s`)
    process.exitCode = 1
    return
  }
  const summary = results.map((r) => `${r.name}(${r.summary})`).join(', ')
  console.log(`lint: PASS in ${elapsed}s — ${summary}`)
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((error) => {
    console.error(`lint: ${error.message}`)
    process.exitCode = 1
  })
}
