import type { I18nKey } from '../i18n'

export const DEFAULT_GITHUB_MIRROR_URL = 'https://gh-proxy.org'
export const CUSTOM_GITHUB_MIRROR_VALUE = '__custom__'

export const GITHUB_MIRROR_PRESETS: ReadonlyArray<{ url: string; labelKey: I18nKey; host: string }> = [
  { url: 'https://gh-proxy.org', labelKey: 'githubMirrorPresetGhProxy', host: 'gh-proxy.org' },
  { url: 'https://edgeone.gh-proxy.org', labelKey: 'githubMirrorPresetGhProxyEdgeOne', host: 'edgeone.gh-proxy.org' },
  { url: 'https://hk.gh-proxy.org', labelKey: 'githubMirrorPresetGhProxyHK', host: 'hk.gh-proxy.org' },
  { url: 'https://ghfast.top', labelKey: 'githubMirrorPresetGhFast', host: 'ghfast.top' },
  { url: 'https://gh-proxy.com', labelKey: 'githubMirrorPresetGhProxyCom', host: 'gh-proxy.com' },
]

const DIRECT_GITHUB_HOSTS = new Set([
  'github.com',
  'www.github.com',
  'api.github.com',
  'raw.githubusercontent.com',
])

const GITHUB_SUFFIXES = [
  '/https://github.com',
  '/http://github.com',
  '/https:/github.com',
  '/http:/github.com',
]

function normalizeCandidate(raw: string): string | null {
  const trimmed = raw.trim()
  if (!trimmed) return null
  for (let i = 0; i < trimmed.length; i++) {
    const code = trimmed.charCodeAt(i)
    if (code <= 0x20 || code === 0x7f) return null
  }
  if (trimmed.includes('{') || trimmed.includes('}')) {
    const urlCount = trimmed.split('{url}').length - 1
    const pathCount = trimmed.split('{path}').length - 1
    const stripped = trimmed.replaceAll('{url}', '').replaceAll('{path}', '')
    if (urlCount + pathCount !== 1 || stripped.includes('{') || stripped.includes('}')) {
      return null
    }
  }
  const probe = trimmed.replaceAll('{url}', 'PLACEHOLDER_URL').replaceAll('{path}', 'PLACEHOLDER_PATH')
  let parsed: URL
  try {
    parsed = new URL(probe)
  } catch {
    return null
  }
  if (parsed.protocol !== 'https:' || !parsed.hostname || parsed.username || parsed.password || parsed.search || parsed.hash) {
    return null
  }
  if (parsed.host.includes('PLACEHOLDER_')) return null
  const host = parsed.hostname.toLowerCase()
  if (DIRECT_GITHUB_HOSTS.has(host)) return null

  let cleanPath = parsed.pathname.replace(/\/+$/, '')
  if (cleanPath) {
    const lowerPath = cleanPath.toLowerCase()
    for (const suffix of GITHUB_SUFFIXES) {
      if (lowerPath.endsWith(suffix)) {
        cleanPath = cleanPath.slice(0, cleanPath.length - suffix.length).replace(/\/+$/, '')
        break
      }
    }
  }
  const port = parsed.port && parsed.port !== '443' ? `:${parsed.port}` : ''
  const hostPart = host.includes(':') && !host.startsWith('[') ? `[${host}]` : host
  const restored = `https://${hostPart}${port}${cleanPath}`
    .replaceAll('PLACEHOLDER_URL', '{url}')
    .replaceAll('PLACEHOLDER_PATH', '{path}')
  return restored.replace(/\/+$/, '')
}

export function normalizeGitHubMirrorURL(raw?: string): string {
  const trimmed = raw?.trim() ?? ''
  if (!trimmed) return DEFAULT_GITHUB_MIRROR_URL
  return normalizeCandidate(trimmed) ?? trimmed
}

export function isPresetGitHubMirrorURL(url: string): boolean {
  const canonical = normalizeCandidate(url) ?? url.trim()
  return GITHUB_MIRROR_PRESETS.some((p) => p.url === canonical)
}

export function isValidGitHubMirrorURL(raw: string): boolean {
  return normalizeCandidate(raw) !== null
}
