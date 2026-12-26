#!/usr/bin/env node
// Generates and validates docs/adr/README.md from docs/adr/D*.md and retired.txt (D1).
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const REPO_ROOT = path.resolve(__dirname, '..', '..')
const REQUIRED_SECTIONS = ['## 背景', '## 决定', '## 后果', '## 重审条件']

function nonFenceLines(raw) {
  const lines = []
  let fence = null
  for (const line of raw.split('\n')) {
    const m = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line)
    if (fence) {
      if (m && m[1][0] === fence.char && m[1].length >= fence.len && !m[2].trim()) {
        fence = null
      }
      continue
    }
    if (m && !(m[1][0] === '`' && m[2].includes('`'))) {
      fence = { char: m[1][0], len: m[1].length }
      continue
    }
    lines.push(line)
  }
  return lines
}

export function collectAdrIndex(adrDir) {
  const problems = []
  if (!fs.existsSync(adrDir)) {
    return { markdown: '', problems: [`ADR directory missing: ${adrDir}`] }
  }

  const files = fs.readdirSync(adrDir).filter((name) => /^D\d+-.*\.md$/.test(name))
  const decisions = []
  const liveNumbers = new Map()
  const replacedBy = new Map()

  for (const name of files) {
    const match = name.match(/^D(\d+)-/)
    const num = Number(match[1])
    if (liveNumbers.has(num)) {
      problems.push(`Duplicate ADR number D${num}: ${liveNumbers.get(num)} and ${name}`)
      continue
    }
    liveNumbers.set(num, name)

    const fullPath = path.join(adrDir, name)
    const raw = fs.readFileSync(fullPath, 'utf8').replace(/\r\n/g, '\n')
    const lines = nonFenceLines(raw)
    let titleMatch = null
    let replaceLine = null
    const headings = []
    for (const line of lines) {
      const trimmed = line.trimEnd()
      if (!titleMatch) {
        const m = /^#\s+D(\d+)\s+(.+)$/.exec(trimmed)
        if (m) titleMatch = m
      }
      if (!replaceLine) {
        const m = /^取代：(.+)$/.exec(trimmed)
        if (m) replaceLine = m
      }
      if (trimmed.startsWith('## ')) {
        headings.push(trimmed)
      }
    }
    if (!titleMatch) {
      problems.push(`${name}: missing heading "# D${num} <title>"`)
      continue
    }
    if (Number(titleMatch[1]) !== num) {
      problems.push(`${name}: heading number D${titleMatch[1]} does not match filename D${num}`)
    }

    const headingSet = new Set(headings)
    const missingSections = REQUIRED_SECTIONS.filter((sec) => !headingSet.has(sec))
    for (const sec of missingSections) {
      problems.push(`${name}: missing required section "${sec}"`)
    }
    if (missingSections.length === 0) {
      const reqOrder = headings.filter((h) => REQUIRED_SECTIONS.includes(h))
      if (reqOrder.join(' / ') !== REQUIRED_SECTIONS.join(' / ')) {
        problems.push(`${name}: required sections must appear in order ${REQUIRED_SECTIONS.join('、')}`)
      }
      const reviewIdx = lines.findIndex((line) => line.trimEnd() === '## 重审条件')
      if (reviewIdx >= 0) {
        const nextHeading = lines.findIndex((line, i) => i > reviewIdx && line.trimEnd().startsWith('## '))
        const reviewBody = lines.slice(reviewIdx + 1, nextHeading >= 0 ? nextHeading : undefined)
        if (reviewBody.every((line) => line.trim() === '')) {
          problems.push(`${name}: section "## 重审条件" must not be empty`)
        }
      }
    }

    const replaces = []
    if (replaceLine) {
      const value = replaceLine[1].trim()
      if (value !== '无' && value !== '无。') {
        for (const m of value.matchAll(/D(\d+)/g)) {
          const oldNum = Number(m[1])
          if (oldNum === num) {
            problems.push(`${name}: cannot replace itself (D${num})`)
          } else if (replacedBy.has(oldNum)) {
            problems.push(`${name}: D${oldNum} is already marked replaced by D${replacedBy.get(oldNum)}`)
          } else {
            replaces.push(oldNum)
            replacedBy.set(oldNum, num)
          }
        }
      }
    }

    decisions.push({ num, name, title: titleMatch[2].trim(), replaces })
  }

  const bareRetired = new Set()
  const retiredPath = path.join(adrDir, 'retired.txt')
  if (fs.existsSync(retiredPath)) {
    const lines = fs.readFileSync(retiredPath, 'utf8').replace(/\r\n/g, '\n').split('\n')
    lines.forEach((line, idx) => {
      const trimmed = line.trim()
      if (trimmed === '' || trimmed.startsWith('#')) return
      const m = trimmed.match(/^D(\d+)$/)
      if (!m) {
        problems.push(`retired.txt:${idx + 1}: expected bare "D<number>", got "${trimmed}"`)
        return
      }
      const n = Number(m[1])
      if (bareRetired.has(n)) {
        problems.push(`retired.txt:${idx + 1}: duplicate retired number D${n}`)
        return
      }
      if (liveNumbers.has(n)) {
        problems.push(`retired.txt:${idx + 1}: D${n} is still live (${liveNumbers.get(n)})`)
      }
      bareRetired.add(n)
    })
  }

  for (const [oldNum, newNum] of replacedBy.entries()) {
    if (liveNumbers.has(oldNum)) {
      problems.push(`D${oldNum} is marked replaced by D${newNum} but file ${liveNumbers.get(oldNum)} still exists`)
    }
  }

  decisions.sort((a, b) => a.num - b.num)
  const rows = decisions.map((d) => {
    const rep = d.replaces.length > 0 ? d.replaces.map((n) => `D${n}`).join('、') : ''
    return `| [D${d.num}](${d.name}) | ${d.title} | ${rep} |`
  })

  const retiredEntries = []
  const allRetired = new Set([...replacedBy.keys(), ...bareRetired])
  for (const n of [...allRetired].sort((a, b) => a - b)) {
    if (replacedBy.has(n)) {
      retiredEntries.push(`D${n}（由 D${replacedBy.get(n)} 取代）`)
    } else {
      retiredEntries.push(`D${n}（作废，无取代）`)
    }
  }

  const lines = [
    '# 架构决策',
    '',
    '本文件由 `node scripts/docs/adr-index.mjs` 从各决策文件生成，勿手改。',
    '',
    '每条决策记一个方向，正文包含背景、决定、后果与重审条件；编号永久固定且不复用，代码注释按 `D<n>` 引用。',
    '',
    '| 编号 | 决策 | 取代 |',
    '| --- | --- | --- |',
    ...rows,
    '',
    '## 作废的编号',
    '',
    retiredEntries.length > 0 ? `${retiredEntries.join('、')}。` : '暂无。',
    '',
  ]

  return {
    markdown: lines.join('\n'),
    problems,
    live: new Set(liveNumbers.keys()),
    retired: allRetired,
    decisionsCount: decisions.length,
  }
}

export function checkAdrIndex(repoRoot = REPO_ROOT) {
  const adrDir = path.join(repoRoot, 'docs', 'adr')
  const readmePath = path.join(adrDir, 'README.md')
  const { markdown, problems, live, retired, decisionsCount } = collectAdrIndex(adrDir)
  const out = [...problems]
  if (out.length === 0) {
    const current = fs.existsSync(readmePath)
      ? fs.readFileSync(readmePath, 'utf8').replace(/\r\n/g, '\n')
      : ''
    if (current !== markdown) {
      out.push('docs/adr/README.md is out of date. Run: node scripts/docs/adr-index.mjs')
    }
  }
  return { problems: out, live, retired, decisionsCount }
}

function main(args) {
  const mode = args[0] ?? 'write'
  if (mode !== 'write' && mode !== 'check') {
    console.error('Usage: node scripts/docs/adr-index.mjs [write|check]')
    process.exit(1)
  }
  const adrDir = path.join(REPO_ROOT, 'docs', 'adr')
  const readmePath = path.join(adrDir, 'README.md')
  const { markdown, problems } = collectAdrIndex(adrDir)

  if (problems.length > 0) {
    for (const p of problems) console.error(`[adr-index] ${p}`)
    process.exit(1)
  }

  if (mode === 'check') {
    const current = fs.existsSync(readmePath)
      ? fs.readFileSync(readmePath, 'utf8').replace(/\r\n/g, '\n')
      : ''
    if (current !== markdown) {
      console.error('[adr-index] docs/adr/README.md is out of date. Run: node scripts/docs/adr-index.mjs')
      process.exit(1)
    }
    console.log('[adr-index] PASS docs/adr/README.md is up to date')
    return
  }

  fs.writeFileSync(readmePath, markdown, 'utf8')
  console.log('[adr-index] updated docs/adr/README.md')
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main(process.argv.slice(2))
}
