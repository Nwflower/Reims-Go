// Guards UI hygiene rules from docs/design-guidelines.md via TypeScript AST:
// dropdowns must use the custom themed Select component, never native <select>.
import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const srcDir = path.resolve(__dirname, '..', 'src')

export function findNativeSelects(sourceText, filePath = 'sample.tsx') {
  const sf = ts.createSourceFile(filePath, sourceText, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  const findings = []
  function visit(node) {
    if ((ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) && ts.isIdentifier(node.tagName) && node.tagName.text === 'select') {
      const pos = sf.getLineAndCharacterOfPosition(node.getStart(sf))
      findings.push(`${filePath}:${pos.line + 1}:${pos.character + 1}`)
    }
    ts.forEachChild(node, visit)
  }
  visit(sf)
  return findings
}

function walkTsx(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) walkTsx(full, out)
    else if (entry.name.endsWith('.tsx')) out.push(full)
  }
  return out
}

test('detector self-test: catches native <select> and ignores custom <Select> and comments', () => {
  const bad = findNativeSelects('export const A = () => <div><select><option /></select><select /></div>')
  assert.equal(bad.length, 2)
  const good = findNativeSelects('// native <select> is avoided\nexport const B = () => <Select value="a" />')
  assert.deepEqual(good, [])
})

test('frontend uses custom Select instead of native <select> elements', () => {
  const files = walkTsx(srcDir)
  assert.ok(files.length > 10, `expected >10 tsx files, found ${files.length}`)
  const violations = []
  for (const file of files) {
    const rel = path.relative(srcDir, file).split(path.sep).join('/')
    violations.push(...findNativeSelects(fs.readFileSync(file, 'utf8'), rel))
  }
  assert.deepEqual(violations, [], `native <select> found; use the themed Select control from ui/settings.tsx`)
})
