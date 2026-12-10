import path from 'node:path'
import { createRequire } from 'node:module'
import { pathToFileURL } from 'node:url'

const frontend = path.resolve(import.meta.dirname, '..')
// Use Vite's esbuild without installing a separate test toolchain.
const fromFrontend = createRequire(path.join(frontend, 'package.json'))
const fromVite = createRequire(fromFrontend.resolve('vite/package.json'))
const esbuild = fromVite('esbuild')

export async function loadTestModule(source, { nativeReact = false } = {}) {
  const { outputFiles } = await esbuild.build({
    stdin: { contents: source, resolveDir: path.join(frontend, 'src'), loader: 'ts' },
    bundle: true,
    write: false,
    format: 'esm',
    platform: 'browser',
    target: 'es2022',
    plugins: nativeReact ? [{
      name: 'native-react',
      setup(build) {
        build.onResolve({ filter: /^react(-dom)?(\/|$)/ }, ({ path: specifier }) => {
          return { path: pathToFileURL(fromFrontend.resolve(specifier)).href, external: true }
        })
      },
    }] : [],
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputFiles[0].text).toString('base64')}`)
}
