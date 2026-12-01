import path from 'node:path'
import { createRequire } from 'node:module'

const frontend = path.resolve(import.meta.dirname, '..')
// Use Vite's esbuild without installing a separate test toolchain.
const fromFrontend = createRequire(path.join(frontend, 'package.json'))
const fromVite = createRequire(fromFrontend.resolve('vite/package.json'))
const esbuild = fromVite('esbuild')

export async function loadTestModule(source) {
  const { outputFiles } = await esbuild.build({
    stdin: { contents: source, resolveDir: path.join(frontend, 'src'), loader: 'ts' },
    bundle: true,
    write: false,
    format: 'esm',
    platform: 'browser',
    target: 'es2022',
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputFiles[0].text).toString('base64')}`)
}
