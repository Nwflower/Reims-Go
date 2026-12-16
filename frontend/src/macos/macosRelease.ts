import type { CachedInstaller } from '../types'

// Which macOS major version a VM runs, for its icon. The release comes from
// GetVMMacOS (.reims-go-macos, written at creation: "26.7.3" or "tahoe");
// VMs without one are guessed from their name or display name.

const CODENAMES: [string, number][] = [
  ['golden gate', 27],
  ['goldengate', 27],
  ['tahoe', 26],
  ['sequoia', 15],
  ['sonoma', 14],
  ['ventura', 13],
  ['monterey', 12],
  ['bigsur', 11],
  ['big sur', 11],
  ['big-sur', 11],
]

function fromText(text: string): number | null {
  const s = text.trim().toLowerCase()
  if (!s) return null
  const ver = /^(\d{2})(?:\.\d+)*$/.exec(s)
  if (ver) return Number(ver[1])
  for (const [name, major] of CODENAMES) if (s.includes(name)) return major
  const tagged = /macos[\s_-]*(\d{2})(?!\d)/.exec(s)
  if (tagged) {
    const n = Number(tagged[1])
    if (n >= 10 && n <= 60) return n
  }
  return null
}

/** The major version (26, 15, …) from the recorded release, else from the hints. */
export function macOSMajor(release: string | undefined, ...hints: (string | undefined)[]): number | null {
  for (const text of [release, ...hints]) {
    const n = text ? fromText(text) : null
    if (n !== null) return n
  }
  return null
}

const SUPPORTED_LOCAL_IMAGE_EXT = /\.(ipsw|dmg|iso|img)$/i

/** Infer CachedInstaller metadata quickly from a user-picked local restore/installer file. */
export function detectLocalInstaller(path: string): CachedInstaller | null {
  const file = path.split(/[\\/]/).pop() || path
  const extMatch = SUPPORTED_LOCAL_IMAGE_EXT.exec(file)
  if (!extMatch) return null
  const isIPSW = extMatch[1].toLowerCase() === 'ipsw'
  const stem = file.replace(/\.[^.]+$/, '')
  let version = ''
  for (const m of stem.matchAll(/(?:^|[_\s-])(\d{1,2}\.\d+(?:\.\d+)?)(?=[_.\s-]|$)/g)) {
    const major = Number(m[1].split('.')[0])
    if (major >= 10 && major <= 60) {
      version = m[1]
      break
    }
  }
  const major = version ? Number(version.split('.')[0]) : fromText(stem)
  if (!version && major !== null) version = String(major)
  const buildMatch = /(?:^|[_\s-])(\d{2}[A-Z]\d{2,4}[a-z]?)(?=[_\s-]|$)/.exec(stem)
  return {
    path,
    name: file,
    title: stem,
    version,
    build: buildMatch?.[1],
    bytes: 0,
    partial: false,
    kind: isIPSW ? 'ipsw' : 'online',
  }
}
