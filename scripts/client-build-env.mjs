import { execFileSync } from 'node:child_process'
import path from 'node:path'
import { REPO_ROOT } from './debug/paths.mjs'

export function createClientBuildEnv({ directory, goCache, goos, goarch }) {
  const env = {
    ...process.env,
    TMPDIR: directory,
    GOTMPDIR: directory,
    GOCACHE: goCache,
    CGO_ENABLED: '1',
    GOOS: goos,
    GOARCH: goarch,
    REIMS_GO_DATA_ROOT: path.join(directory, 'data'),
    REIMS_GO_LOCATION_FILE: path.join(directory, 'location.json'),
    REIMS_GO_FIRST_RUN: '',
    REIMS_CTL_CONFIG_DIR: path.join(directory, 'ctl-config'),
    REIMS_CTL_DATA_DIR: path.join(directory, 'ctl-data'),
  }
  const read = (command, args) => execFileSync(command, args, { cwd: REPO_ROOT, env, encoding: 'utf8', timeout: 30000 }).trim()
  const run = (command, args) => execFileSync(command, args, { cwd: REPO_ROOT, env, stdio: 'inherit' })
  return { env, read, run }
}
