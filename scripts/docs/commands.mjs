#!/usr/bin/env node
/** commands.mjs — generate and verify docs/COMMANDS.md from maintained repository commands (zero external deps). */
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const REPO_ROOT = path.resolve(__dirname, '..', '..')
const START_MARKER = '<!-- commands:start -->'
const END_MARKER = '<!-- commands:end -->'

const COMMAND_SPECS = [
  { command: 'node scripts/lint.mjs', script: 'scripts/lint.mjs', summary: '运行全仓库只读静态门禁（Go archtest、前端卫生、契约、文档/ADR/引用与重复代码检测）' },
  { command: 'node scripts/test.mjs --help', script: 'scripts/test.mjs', summary: '查看分层测试入口（quick/ci/release/webview2/applevz）' },
  { command: 'node scripts/debug/check.mjs', script: 'scripts/debug/check.mjs', summary: '校验 `.debug/` 工作区卫生与当前工作树的持久文档链接、锚点与术语' },
  { command: 'node scripts/debug/work.mjs --help', script: 'scripts/debug/work.mjs', summary: '管理 `.debug/work/` 跨会话工单（new/start/verify/review/close/gc）' },
  { command: 'node scripts/debug/tmp.mjs --help', script: 'scripts/debug/tmp.mjs', summary: '创建、运行或回收 `.debug/tmp/` 带属主记录的临时会话目录' },
  { command: 'node scripts/debug/worktree.mjs', script: 'scripts/debug/worktree.mjs', summary: '在 `.debug/worktrees/` 下创建或安全移除带脏检查的临时工作树' },
  { command: 'node scripts/docs/adr-index.mjs [write|check]', script: 'scripts/docs/adr-index.mjs', summary: '从 `docs/adr/D*.md` 与 `retired.txt` 生成或校验 ADR 索引' },
  { command: 'node scripts/docs/commands.mjs [write|check]', script: 'scripts/docs/commands.mjs', summary: '生成或校验 `docs/COMMANDS.md` 受维护命令表' },
  { command: 'node scripts/changelog.mjs check|preview|prepare', script: 'scripts/changelog.mjs', summary: '校验 `.github/changes/` 变更片段与 `CHANGELOG.md` 或准备发版归档' },
  { command: 'node scripts/build-linux.mjs', script: 'scripts/build-linux.mjs', summary: '构建并校验 Linux x86_64 原生客户端' },
  { command: 'node scripts/build-macos.mjs [--runtime <path>]', script: 'scripts/build-macos.mjs', summary: '构建并校验 Apple Silicon 原生 macOS 客户端' },
  { command: 'node scripts/build-linux-sidecars.mjs', script: 'scripts/build-linux-sidecars.mjs', summary: '构建 Windows x64 WSL/Linux/Android L3 Sidecar 插件到 `.debug/runs/linux-sidecars`' },
  { command: 'node scripts/check-nivfold.mjs <helper>', script: 'scripts/check-nivfold.mjs', summary: '校验 Apple Virtualization 运行时 helper 协议探针输出' },
  { command: 'go test ./internal/archtest', script: 'internal/archtest/doc.go', summary: '运行 Go 跨平台 AST 架构守卫、分层 DAG 与包/文件预算检查' },
  { command: 'pnpm --dir frontend run build', script: 'frontend/package.json', summary: '执行前端类型检查、Vite 打包、UI 契约写入与 dist 压缩' },
  { command: 'node frontend/scripts/check-ui-contract.mjs [--check|--write]', script: 'frontend/scripts/check-ui-contract.mjs', summary: '校验（默认只读）或生成 `ui-contract.json` 与 `bridge-contract.json`' },
]

// Pure library helpers and test files under scripts/ or scripts/debug/ that are not standalone CLI entrypoints.
const EXEMPT_SCRIPTS = new Set([
  'scripts/client-build-env.mjs',
  'scripts/nivfold-probe.mjs',
  'scripts/debug/paths.mjs',
  'scripts/debug/temporary-files.mjs',
  'scripts/debug/work-store.mjs',
])

export function collectCommandsTable(repoRoot = REPO_ROOT) {
  const problems = []
  const declaredScripts = new Set()

  for (const spec of COMMAND_SPECS) {
    const abs = path.join(repoRoot, spec.script)
    if (!fs.existsSync(abs)) {
      problems.push(`command "${spec.command}" references missing file ${spec.script}`)
    }
    if (!spec.summary || spec.summary.trim() === '') {
      problems.push(`command "${spec.command}" has an empty summary`)
    }
    declaredScripts.add(spec.script)
  }

  for (const relDir of ['scripts', 'scripts/debug']) {
    const absDir = path.join(repoRoot, relDir)
    if (!fs.existsSync(absDir)) continue
    for (const entry of fs.readdirSync(absDir, { withFileTypes: true })) {
      if (!entry.isFile() || !entry.name.endsWith('.mjs') || entry.name.endsWith('.test.mjs')) continue
      const rel = `${relDir}/${entry.name}`
      if (!declaredScripts.has(rel) && !EXEMPT_SCRIPTS.has(rel)) {
        problems.push(`${rel} is not listed in scripts/docs/commands.mjs (add to COMMAND_SPECS or EXEMPT_SCRIPTS)`)
      }
    }
  }

  const rows = COMMAND_SPECS.map((spec) => `| \`${spec.command}\` | ${spec.summary} |`)
  const table = [
    '| 命令 | 用途 |',
    '| --- | --- |',
    ...rows,
  ].join('\n')

  return { table, problems, count: COMMAND_SPECS.length }
}

export function renderCommandsDoc(existing, table) {
  if (!existing) {
    return [
      '# 仓库命令参考',
      '',
      '本表由 `node scripts/docs/commands.mjs` 生成与校验，勿手改标记区间。',
      '',
      START_MARKER,
      table,
      END_MARKER,
      '',
    ].join('\n')
  }
  const start = existing.indexOf(START_MARKER)
  const end = existing.indexOf(END_MARKER)
  if (start < 0 || end < 0 || end < start) {
    throw new Error('docs/COMMANDS.md is missing commands:start / commands:end markers')
  }
  return `${existing.slice(0, start + START_MARKER.length)}\n${table}\n${existing.slice(end)}`
}

export function checkCommandsDoc(repoRoot = REPO_ROOT) {
  const { table, problems, count } = collectCommandsTable(repoRoot)
  const docPath = path.join(repoRoot, 'docs', 'COMMANDS.md')
  const out = [...problems]
  if (!fs.existsSync(docPath)) {
    out.push('docs/COMMANDS.md is missing. Run: node scripts/docs/commands.mjs')
  } else {
    const current = fs.readFileSync(docPath, 'utf8').replace(/\r\n/g, '\n')
    try {
      const expected = renderCommandsDoc(current, table)
      if (current !== expected) {
        out.push('docs/COMMANDS.md is out of date. Run: node scripts/docs/commands.mjs')
      }
    } catch (error) {
      out.push(error.message)
    }
  }
  return { problems: out, count }
}

function main(args) {
  const mode = args[0] ?? 'write'
  if (mode !== 'write' && mode !== 'check') {
    console.error('Usage: node scripts/docs/commands.mjs [write|check]')
    process.exit(1)
  }
  const docPath = path.join(REPO_ROOT, 'docs', 'COMMANDS.md')
  const { table, problems, count } = collectCommandsTable(REPO_ROOT)
  if (problems.length > 0) {
    for (const p of problems) console.error(`[commands] ${p}`)
    process.exit(1)
  }
  if (mode === 'check') {
    const { problems: checkProblems } = checkCommandsDoc(REPO_ROOT)
    if (checkProblems.length > 0) {
      for (const p of checkProblems) console.error(`[commands] ${p}`)
      process.exit(1)
    }
    console.log(`[commands] PASS docs/COMMANDS.md is up to date (${count} commands)`)
    return
  }
  const current = fs.existsSync(docPath) ? fs.readFileSync(docPath, 'utf8').replace(/\r\n/g, '\n') : ''
  const next = renderCommandsDoc(current, table)
  fs.writeFileSync(docPath, next, 'utf8')
  console.log(`[commands] updated docs/COMMANDS.md (${count} commands)`)
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main(process.argv.slice(2))
}
