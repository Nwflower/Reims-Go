// Expands frontend/src/styles/ CSS entry points (recursively resolving local
// @import statements) so style checks inspect all committed stylesheets.
import fs from 'node:fs'
import path from 'node:path'

function readWithImports(filePath, seen) {
  const resolved = path.resolve(filePath)
  if (seen.has(resolved) || !fs.existsSync(resolved)) return ''
  seen.add(resolved)
  const raw = fs.readFileSync(resolved, 'utf8')
  const dir = path.dirname(resolved)
  return raw.replace(/@import\s+["']([^"']+)["']\s*;/g, (match, target) => {
    if (!target.startsWith('.')) return match
    return readWithImports(path.resolve(dir, target), seen)
  })
}

export function readStyleSources(stylesDir) {
  const entries = fs.readdirSync(stylesDir)
    .filter((name) => name.endsWith('.css') && name !== 'tokens.css')
    .sort()
  const seen = new Set()
  const byFile = []
  for (const name of entries) {
    const full = path.join(stylesDir, name)
    const content = readWithImports(full, seen)
    if (content) byFile.push({ name, content })
  }
  return {
    byFile,
    combined: byFile.map((item) => item.content).join('\n'),
  }
}
