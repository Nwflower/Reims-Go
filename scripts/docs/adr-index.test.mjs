import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { resolveStorageRoot } from '../debug/paths.mjs'
import { createTemporaryFiles } from '../debug/temporary-files.mjs'
import { collectAdrIndex } from './adr-index.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const repoRoot = path.resolve(__dirname, '..', '..')

test('repository docs/adr/README.md matches ADR files without errors', () => {
  const adrDir = path.join(repoRoot, 'docs', 'adr')
  const { markdown, problems } = collectAdrIndex(adrDir)
  assert.deepEqual(problems, [])
  const actual = fs.readFileSync(path.join(adrDir, 'README.md'), 'utf8').replace(/\r\n/g, '\n')
  assert.equal(actual, markdown)
})

test('collectAdrIndex rejects duplicate numbers and missing sections', () => {
  const files = createTemporaryFiles(resolveStorageRoot())
  const tmp = files.create('adr-index-test', process.pid)
  try {
    fs.writeFileSync(
      path.join(tmp, 'D1-first.md'),
      '# D1 第一条\n\n状态：生效\n取代：无\n\n## 背景\nA\n\n## 决定\nB\n\n## 后果\nC\n\n## 重审条件\nD\n',
      'utf8',
    )
    fs.writeFileSync(
      path.join(tmp, 'D1-dup.md'),
      '# D1 重复\n\n## 背景\nA\n\n## 决定\nB\n\n## 后果\nC\n\n## 重审条件\nD\n',
      'utf8',
    )
    fs.writeFileSync(
      path.join(tmp, 'D2-incomplete.md'),
      '# D2 缺节\n\n状态：生效\n取代：无\n\n## 背景\nA\n\n## 决定\nB\n',
      'utf8',
    )
    const { problems } = collectAdrIndex(tmp)
    assert.ok(problems.some((p) => p.includes('Duplicate ADR number D1')))
    assert.ok(problems.some((p) => p.includes('missing required section "## 后果"')))
  } finally {
    files.close(tmp)
  }
})

test('collectAdrIndex ignores headings inside fenced code blocks and trims trailing spaces', () => {
  const files = createTemporaryFiles(resolveStorageRoot())
  const tmp = files.create('adr-index-fence-test', process.pid)
  try {
    fs.writeFileSync(
      path.join(tmp, 'D1-trailing-space.md'),
      '# D1 尾随空格   \n\n状态：生效\n取代：无\n\n## 背景  \nA\n\n## 决定\t\nB\n\n## 后果 \nC\n\n## 重审条件   \nD\n',
      'utf8',
    )
    fs.writeFileSync(
      path.join(tmp, 'D2-fenced-only.md'),
      [
        '# D2 仅代码块含小节',
        '',
        '状态：生效',
        '取代：无',
        '',
        '## 背景',
        '示例模板：',
        '```markdown',
        '## 决定',
        '## 后果',
        '```',
        '~~~markdown',
        '## 重审条件',
        '~~~',
        '',
      ].join('\n'),
      'utf8',
    )
    const { problems } = collectAdrIndex(tmp)
    assert.ok(!problems.some((p) => p.startsWith('D1-trailing-space.md')))
    assert.ok(problems.some((p) => p.includes('D2-fenced-only.md: missing required section "## 决定"')))
    assert.ok(problems.some((p) => p.includes('D2-fenced-only.md: missing required section "## 后果"')))
    assert.ok(problems.some((p) => p.includes('D2-fenced-only.md: missing required section "## 重审条件"')))
  } finally {
    files.close(tmp)
  }
})
