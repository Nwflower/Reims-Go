// Compresses text/vector assets in frontend/dist/ to .gz so `//go:embed all:frontend/dist`
// stores compressed bytes in the desktop executable. The Go host wraps the embedded FS in
// newCompressedAssetsFS() to serve transparent uncompressed streams to Wails AssetServer.
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import zlib from 'node:zlib'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const distDir = path.resolve(__dirname, '..', 'dist')
const compressibleExts = new Set(['.js', '.css', '.html', '.svg', '.json', '.txt', '.xml', '.map'])

let count = 0
let rawBytes = 0
let gzBytes = 0

function walk(dir) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) {
      walk(full)
      continue
    }
    if (!entry.isFile() || entry.name.endsWith('.gz')) continue
    const ext = path.extname(entry.name).toLowerCase()
    if (!compressibleExts.has(ext)) continue
    const raw = fs.readFileSync(full)
    const gz = zlib.gzipSync(raw, { level: zlib.constants.Z_BEST_COMPRESSION })
    if (gz.length < raw.length) {
      fs.writeFileSync(`${full}.gz`, gz)
      fs.unlinkSync(full)
      count++
      rawBytes += raw.length
      gzBytes += gz.length
    }
  }
}

if (fs.existsSync(distDir)) {
  walk(distDir)
  const savedKiB = ((rawBytes - gzBytes) / 1024).toFixed(1)
  console.log(`[pack-dist] gzipped ${count} files (${(rawBytes / 1024).toFixed(1)} KiB -> ${(gzBytes / 1024).toFixed(1)} KiB, saved ${savedKiB} KiB)`)
}
