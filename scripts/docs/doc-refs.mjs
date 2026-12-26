/**
 * doc-refs.mjs — validates backticked repository file paths in durable docs
 * and ADR decision number citations (D<n>) in docs and source comments.
 */
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { collectDurableDocs } from '../debug/work-store.mjs'
import { collectAdrIndex } from './adr-index.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const REPO_ROOT = path.resolve(__dirname, '..', '..')

const SKIP_DIRS = new Set(['.git', '.debug', 'node_modules', 'dist', 'build', 'wailsjs'])
const SOURCE_EXTS = new Set(['.go', '.ts', '.tsx', '.js', '.mjs', '.cjs', '.css'])
const PROSE_PATH_RE = /`((?:docs|scripts|internal|pkg|frontend\/src|frontend\/scripts|\.github)\/[^`\s]+?\.[a-z0-9]+)(?::\d+(?:-\d+)?)?`/gi
const ADR_REF_RE = /(?<![\w/#-])D(\d{1,3})(?![\w-])/g
const REPLACES_LINE = /^取代：/
const COMMENT_PREFIX = /^\s*(?:\/\/|\/\*|\*)/

function stripFencedBlocks(markdown) {
  const lines = markdown.replace(/\r\n/g, '\n').split('\n')
  let fence = null
  return lines.map((line) => {
    const m = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line)
    if (fence) {
      if (m && m[1][0] === fence.char && m[1].length >= fence.len && !m[2].trim()) {
        fence = null
      }
      return ''
    }
    if (m && !(m[1][0] === '`' && m[2].includes('`'))) {
      fence = { char: m[1][0], len: m[1].length }
      return ''
    }
    return line
  })
}

function walkSources(dir, out = []) {
  if (!fs.existsSync(dir)) return out
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (SKIP_DIRS.has(entry.name)) continue
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) walkSources(full, out)
    else if (SOURCE_EXTS.has(path.extname(entry.name).toLowerCase())) out.push(full)
  }
  return out
}

export function checkDocRefs(repoRoot = REPO_ROOT) {
  const root = path.resolve(repoRoot)
  const problems = []
  const adrDir = path.join(root, 'docs', 'adr')
  const { live, retired } = collectAdrIndex(adrDir)

  const docs = collectDurableDocs(root).filter((rel) => rel !== 'CHANGELOG.md')
  if (fs.existsSync(path.join(root, 'NOTICE.md')) && !docs.includes('NOTICE.md')) {
    docs.push('NOTICE.md')
  }

  let prosePathsChecked = 0
  let adrRefsChecked = 0

  for (const rel of docs) {
    const full = path.join(root, rel)
    if (!fs.existsSync(full)) continue
    const lines = stripFencedBlocks(fs.readFileSync(full, 'utf8'))
    const isAdrFile = /^docs\/adr\/D\d+-.*\.md$/.test(rel)
    const isAdrIndex = rel === 'docs/adr/README.md'

    lines.forEach((line, idx) => {
      for (const match of line.matchAll(PROSE_PATH_RE)) {
        const mention = match[1]
        if (mention.includes('<') || mention.includes('*') || mention.includes('...')) continue
        prosePathsChecked += 1
        if (!fs.existsSync(path.resolve(root, mention))) {
          problems.push(`${rel}:${idx + 1}: references missing repository path "${mention}"`)
        }
      }

      if (isAdrIndex) return
      const plainLine = line.replace(/`[^`]*`/g, '')
      for (const match of plainLine.matchAll(ADR_REF_RE)) {
        const num = Number(match[1])
        adrRefsChecked += 1
        if (live.has(num)) continue
        if (retired.has(num)) {
          if (isAdrFile && REPLACES_LINE.test(line.trim())) continue
          problems.push(`${rel}:${idx + 1}: cites retired decision D${num}; cite its live successor instead`)
          continue
        }
        problems.push(`${rel}:${idx + 1}: cites unknown decision D${num}`)
      }
    })
  }

  // Scan source comments for ADR citations and stale docs/*.md mentions.
  const sourceRoots = [
    path.join(root, 'internal'),
    path.join(root, 'pkg'),
    path.join(root, 'frontend', 'src'),
    path.join(root, 'frontend', 'scripts'),
    path.join(root, 'scripts'),
  ]
  const sourceFiles = sourceRoots.flatMap((dir) => walkSources(dir))
  const commentDocRe = /\b(docs\/[A-Za-z0-9_./-]+\.md)\b/g
  const commentAdrRe = /\b(?:ADR\s+)?D(\d{1,3})\b|\((D\d{1,3})\)/g

  for (const full of sourceFiles) {
    const rel = path.relative(root, full).split(path.sep).join('/')
    if (rel.endsWith('.test.mjs') || rel.endsWith('_test.go') || rel.includes('/test-')) continue
    const lines = fs.readFileSync(full, 'utf8').replace(/\r\n/g, '\n').split('\n')
    lines.forEach((line, idx) => {
      if (!COMMENT_PREFIX.test(line)) return
      for (const match of line.matchAll(commentDocRe)) {
        const mention = match[1]
        if (mention.includes('<') || mention.includes('*')) continue
        prosePathsChecked += 1
        if (!fs.existsSync(path.resolve(root, mention))) {
          problems.push(`${rel}:${idx + 1}: comment references missing doc "${mention}"`)
        }
      }
      for (const match of line.matchAll(commentAdrRe)) {
        const num = Number(match[1] ?? match[2]?.slice(1))
        if (!Number.isFinite(num)) continue
        // Only treat standalone D<n> inside parens or after "ADR " / "D<n>." as an ADR citation.
        adrRefsChecked += 1
        if (live.has(num)) continue
        if (retired.has(num)) {
          problems.push(`${rel}:${idx + 1}: comment cites retired decision D${num}`)
        } else {
          problems.push(`${rel}:${idx + 1}: comment cites unknown decision D${num}`)
        }
      }
    })
  }

  return { problems, metrics: { prosePathsChecked, adrRefsChecked, docsScanned: docs.length, sourcesScanned: sourceFiles.length } }
}
