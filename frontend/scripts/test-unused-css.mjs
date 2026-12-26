// Rejects classes in frontend stylesheets that no source file uses. A class
// built from a template such as `status-${kind}` counts as used by its prefix.
import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { readStyleSources } from './read-style-sources.mjs'

const src = path.resolve(import.meta.dirname, '..', 'src')

test('every class in frontend stylesheets is used', () => {
  const code = fs.readdirSync(src, { recursive: true })
    .filter((name) => /\.tsx?$/.test(name))
    .map((name) => fs.readFileSync(path.join(src, name), 'utf8'))
    .join('\n')
  const { byFile, combined } = readStyleSources(path.join(src, 'styles'))
  assert.ok(byFile.length >= 6, `expected >=6 stylesheets, read ${byFile.length}`)
  const css = combined
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/url\([^)]*\)|"[^"]*"|'[^']*'/g, '')

  const words = new Set(code.match(/[A-Za-z_][\w-]*/g))
  const prefixes = [...code.matchAll(/([A-Za-z][\w-]*-)\$\{/g)].map((m) => m[1])
  const classes = new Set([...css.matchAll(/\.([A-Za-z_][\w-]*)/g)].map((m) => m[1]))
  assert.ok(classes.size > 400, `found only ${classes.size} classes across stylesheets`)
  assert.deepEqual([...classes].filter((c) => !words.has(c) && !prefixes.some((p) => c.startsWith(p))), [])
})
