import { BuiltinLocale, Locale, LocalizedText, ResolvedLocalePack } from '../types'
import { formatICU, ICUVars, pseudoLocalizeICU } from './icu'
import type { I18nKey } from './keys.gen'
import { builtinDict, registerBuiltinDomain } from './runtime'

export type { I18nKey }
export { registerBuiltinDomain }

interface LocaleOption {
  value: Locale
  label: string
  detail?: string
  builtin?: boolean
}

export interface ParsedAppError {
  summary: string
  code?: string
  rawDetail?: string
}

const BUILTIN_LOCALES: readonly LocaleOption[] = [
  { value: 'zh-CN', label: '简体中文', builtin: true },
  { value: 'en-US', label: 'English', builtin: true },
]

// Active plugin-contributed language packs keyed by canonical BCP-47 locale tag.
const pluginLocaleMap = new Map<string, ResolvedLocalePack>()

// Per-plugin private message namespaces (`plugin:<pluginId>:<key>`) merged with language pack overrides.
const pluginPrivateBundles = new Map<string, Record<string, Record<string, string>>>()

function hasHostUIMessages(pack: ResolvedLocalePack | undefined): boolean {
  if (!pack) return false
  if (pack.has_ui_messages) return true
  return Boolean(pack.messages && Object.keys(pack.messages).length > 0)
}

export function setPluginLocales(packs: ResolvedLocalePack[] | null | undefined): void {
  pluginLocaleMap.clear()
  pluginPrivateBundles.clear()
  if (!packs) return
  for (const pack of packs) {
    if (!pack?.locale) continue
    if (hasHostUIMessages(pack)) {
      pluginLocaleMap.set(pack.locale, pack)
    }
    const perPlugin = (pack as ResolvedLocalePack & { plugin_messages?: Record<string, Record<string, string>> }).plugin_messages
    if (perPlugin) {
      for (const [pid, table] of Object.entries(perPlugin)) {
        let langMap = pluginPrivateBundles.get(pid)
        if (!langMap) {
          langMap = {}
          pluginPrivateBundles.set(pid, langMap)
        }
        langMap[pack.locale] = { ...(langMap[pack.locale] ?? {}), ...table }
      }
    }
  }
}

function primarySubtag(tag: string): string {
  const s = tag.trim().toLowerCase()
  const idx = s.search(/[-_]/)
  return idx >= 0 ? s.slice(0, idx) : s
}

function isZhLocale(locale: Locale): boolean {
  return primarySubtag(locale) === 'zh'
}

function isCJKLocale(locale: Locale): boolean {
  const p = primarySubtag(locale)
  return p === 'zh' || p === 'ja' || p === 'ko'
}

export function isRTLLocale(locale: Locale): boolean {
  const p = primarySubtag(locale)
  return p === 'ar' || p === 'he' || p === 'iw' || p === 'fa' || p === 'ur' || p === 'ps' || p === 'dv' || p === 'yi'
}

export function localeDir(locale: Locale): 'ltr' | 'rtl' {
  return isRTLLocale(locale) ? 'rtl' : 'ltr'
}

function isBuiltinLocale(locale: string): locale is BuiltinLocale {
  return locale === 'zh-CN' || locale === 'en-US'
}

function canonicalizeTag(raw: string | undefined): string {
  if (!raw) return ''
  const clean = raw.trim().split(/[.@]/)[0].replaceAll('_', '-')
  const low = clean.toLowerCase()
  if (low === 'auto') return 'auto'
  if (low === 'zh' || low === 'zh-cn' || low === 'zh-hans' || low === 'zh-hans-cn') return 'zh-CN'
  if (low === 'en' || low === 'en-us') return 'en-US'
  if (low === 'en-xa' || low === 'qps-ploc') return 'en-XA'
  const parts = clean.split('-').filter(Boolean)
  if (parts.length === 0) return ''
  return parts
    .map((p, idx) => {
      if (idx === 0) return p.toLowerCase()
      if (p.length === 4 && /^[a-zA-Z]+$/.test(p)) return p[0].toUpperCase() + p.slice(1).toLowerCase()
      if (p.length === 2 && /^[a-zA-Z]+$/.test(p)) return p.toUpperCase()
      return p.toLowerCase()
    })
    .join('-')
}

/**
 * Builds the 8-hop cycle-free fallback chain matching Go's i18n.FallbackChain.
 */
export function buildFallbackChain(locale: Locale, packs?: ResolvedLocalePack[] | null): string[] {
  const maxHops = 8
  const rawCanon = canonicalizeTag(locale)
  const start = !rawCanon || rawCanon === 'auto' ? 'zh-CN' : rawCanon
  const out: string[] = []
  const seen = new Set<string>()
  const anchors = primarySubtag(start) === 'zh' ? ['zh-CN', 'en-US'] : ['en-US', 'zh-CN']
  const addWithLimit = (cand: string, limit: number) => {
    if (!cand || cand === 'auto' || out.length >= limit || seen.has(cand)) return
    seen.add(cand)
    out.push(cand)
  }
  const add = (cand: string) => {
    let reserved = 0
    for (const a of anchors) {
      if (!seen.has(a) && cand !== a) reserved++
    }
    addWithLimit(cand, maxHops - reserved)
  }

  add(start)
  if (start === 'en-XA') {
    addWithLimit('en-US', maxHops)
    addWithLimit('zh-CN', maxHops)
    return out
  }

  const lookupPack = (tag: string): ResolvedLocalePack | undefined => {
    if (packs) return packs.find((p) => p.locale === tag)
    return pluginLocaleMap.get(tag)
  }

  let cur = start
  for (let i = 0; i < 4; i++) {
    const fb = canonicalizeTag(lookupPack(cur)?.fallback)
    if (!fb || seen.has(fb)) break
    add(fb)
    cur = fb
  }

  const low = start.toLowerCase()
  if (low === 'zh-hk' || low === 'zh-mo' || low.startsWith('zh-hant-hk') || low.startsWith('zh-hant-mo')) {
    add('zh-Hant')
    add('zh-TW')
    add('zh-CN')
  } else if (low === 'zh-tw' || low === 'zh-hant' || low.startsWith('zh-hant')) {
    add('zh-Hant')
    add('zh-TW')
    add('zh-CN')
  } else if (low.startsWith('zh')) {
    add('zh-CN')
  }

  const parts = start.split('-')
  for (let n = parts.length - 1; n >= 1; n--) {
    const parent = canonicalizeTag(parts.slice(0, n).join('-'))
    if (parent) add(parent)
  }

  addWithLimit(anchors[0], maxHops)
  addWithLimit(anchors[1], maxHops)
  return out
}

/**
 * Resolves the configured locale ("auto" or concrete tag) against built-in +
 * active plugin locales so installing a language pack activates automatically
 * when set to System Default, and disabling a pack falls back cleanly.
 */
export function resolveActiveLocale(
  raw: string | undefined,
  packs?: ResolvedLocalePack[] | null,
  detectedOSLocale?: string,
): Locale {
  const list = (packs ?? Array.from(pluginLocaleMap.values())).filter(hasHostUIMessages)
  const hasPack = (tag: string) => list.some((p) => p.locale === tag)

  let target = canonicalizeTag(raw)
  if (!target || target === 'auto') {
    const browserTag = typeof navigator !== 'undefined' ? navigator.language : ''
    target = canonicalizeTag(detectedOSLocale || browserTag) || 'zh-CN'
  }
  if (target === 'en-XA' || isBuiltinLocale(target) || hasPack(target)) {
    return target
  }
  for (const cand of buildFallbackChain(target, list)) {
    if (isBuiltinLocale(cand) || hasPack(cand)) {
      return cand
    }
  }
  return isZhLocale(target) ? 'zh-CN' : 'en-US'
}

/**
 * Returns selectable UI languages: System Default ("auto"), built-in zh-CN & en-US,
 * active plugin language packs, and (in dev mode or when active) en-XA pseudo-locale.
 */
export function getLocaleOptions(
  packs?: ResolvedLocalePack[] | null,
  activeLocale: Locale = 'zh-CN',
  detectedOSLocale?: string,
  includeAuto = true,
): LocaleOption[] {
  const out: LocaleOption[] = []
  if (includeAuto) {
    const sysTag = canonicalizeTag(detectedOSLocale || (typeof navigator !== 'undefined' ? navigator.language : '')) || activeLocale
    out.push({
      value: 'auto',
      label: t(activeLocale, 'localeAuto'),
      detail: t(activeLocale, 'localeAutoDetail', { tag: sysTag }),
      builtin: true,
    })
  }
  for (const b of BUILTIN_LOCALES) {
    out.push({ ...b })
  }
  const seen = new Set<string>(out.map((o) => o.value))
  const list = (packs ?? Array.from(pluginLocaleMap.values())).filter(hasHostUIMessages)
  for (const pack of list) {
    if (!pack?.locale || seen.has(pack.locale)) continue
    seen.add(pack.locale)
    const label = (pack.label || '').trim() || pack.locale
    out.push({
      value: pack.locale,
      label,
      detail: label !== pack.locale ? pack.locale : undefined,
    })
  }
  const isDev = Boolean((import.meta as ImportMeta & { env?: { DEV?: boolean } }).env?.DEV)
  if ((isDev || activeLocale === 'en-XA') && !seen.has('en-XA')) {
    out.push({
      value: 'en-XA',
      label: '⟦Þśëüďô-Ľôčàľë⟧',
      detail: 'en-XA (QA)',
      builtin: true,
    })
  }
  return out
}

let activeHostOS = ''

/** Set once from AppState.host.os so Windows-only wording can be adapted at runtime. */
export function setHostPlatform(os: string | undefined): void {
  activeHostOS = (os || '').toLowerCase()
}

export function isLinuxHost(): boolean {
  return activeHostOS === 'linux'
}

const ZH_HOST_SWAPS: ReadonlyArray<readonly [string, string]> = [
  ['Windows 虚拟机监控程序平台', 'KVM'],
  ['Windows Hypervisor Platform', 'KVM'],
  ['Windows Hypervisor', 'KVM'],
  ['Windows Defender', '系统实时防护'],
  ['Windows 安全中心', '系统安全设置'],
  ['Windows 10', 'Linux 宿主机'],
  ['Windows 11', 'Linux 宿主机'],
  ['Hyper-V', 'KVM'],
  ['WHPX', 'KVM'],
  ['Npcap', '内核网桥'],
  ['UAC', '管理员授权'],
  ['Win 键', 'Super 键'],
  ['重启 Windows', '重启宿主机'],
  ['Windows', 'Linux'],
]

const EN_HOST_SWAPS: ReadonlyArray<readonly [string, string]> = [
  ['Windows Hypervisor Platform', 'KVM'],
  ['Windows Defender', 'system real-time protection'],
  ['Windows Security', 'system security settings'],
  ['Windows 10', 'Linux host'],
  ['Windows 11', 'Linux host'],
  ['Hyper-V', 'KVM'],
  ['WHPX', 'KVM'],
  ['Npcap', 'kernel bridge'],
  ['UAC', 'administrator approval'],
  ['Windows key', 'Super key'],
  ['restart Windows', 'restart the host'],
  ['reboot Windows', 'reboot the host'],
  ['Windows', 'Linux'],
]

// Guest-OS labels name the operating system installed inside a VM, not the
// host OS, so they must never be rewritten by the host-OS text adaptation
// (which turns "Windows" into "Linux" on a Linux host).
const HOST_ADAPT_EXEMPT_KEYS: ReadonlySet<I18nKey> = new Set<I18nKey>([
  'sidebarWindowsVM',
])

function adaptHostText(text: string, locale: Locale): string {
  if (activeHostOS !== 'linux' || !text) return text
  const swaps = isZhLocale(locale) ? ZH_HOST_SWAPS : EN_HOST_SWAPS
  let out = text
  for (const [from, to] of swaps) {
    out = out.split(from).join(to)
  }
  return out
}

function tRaw(locale: Locale, key: I18nKey, vars?: ICUVars): string {
  const chain = buildFallbackChain(locale)
  const hasVars = Boolean(vars && Object.keys(vars).length > 0)

  for (const step of chain) {
    if (step === 'en-XA') {
      const enRaw = builtinDict['en-US'][key]
      if (enRaw !== undefined) {
        const pseudo = pseudoLocalizeICU(enRaw)
        return formatICU('en-US', pseudo, vars, false) ?? pseudo
      }
      continue
    }

    const pluginMsg = pluginLocaleMap.get(step)?.messages?.[key]
    if (pluginMsg) {
      const formatted = formatICU(step, pluginMsg, vars, hasVars)
      if (formatted !== null) return formatted
      // Fault isolation: broken plugin ICU template falls through to next locale in chain.
    }

    if (isBuiltinLocale(step)) {
      const baseMsg = builtinDict[step][key]
      if (baseMsg !== undefined) {
        return formatICU(step, baseMsg, vars, false) ?? baseMsg
      }
    }
  }
  return key
}

export function t(locale: Locale, key: I18nKey, vars?: ICUVars): string {
  const raw = tRaw(locale, key, vars)
  if (HOST_ADAPT_EXEMPT_KEYS.has(key)) return raw
  return adaptHostText(raw, locale)
}

/** Looks up a message in a specific plugin's private namespace (`plugin:<id>:<key>`). */
export function tPlugin(pluginId: string, locale: Locale, key: string, vars?: ICUVars, fallback = ''): string {
  const byLang = pluginPrivateBundles.get(pluginId)
  const chain = buildFallbackChain(locale)
  const hasVars = Boolean(vars && Object.keys(vars).length > 0)
  for (const step of chain) {
    if (step === 'en-XA') {
      const enBase =
        byLang?.['en-US']?.[key] ??
        pluginLocaleMap.get('en-US')?.messages?.[`plugin:${pluginId}:${key}`] ??
        fallback
      if (enBase) {
        const pseudo = pseudoLocalizeICU(enBase)
        return formatICU('en-US', pseudo, vars, false) ?? pseudo
      }
      continue
    }
    const msg = byLang?.[step]?.[key] ?? pluginLocaleMap.get(step)?.messages?.[`plugin:${pluginId}:${key}`]
    if (msg) {
      const res = formatICU(step, msg, vars, hasVars)
      if (res !== null) return res
    }
  }
  return fallback || key
}

/** Returns the merged message dictionary for a sandboxed L4 plugin panel iframe. */
export function getPluginMessageBundle(pluginId: string, locale: Locale): Record<string, string> {
  const out: Record<string, string> = {}
  const byLang = pluginPrivateBundles.get(pluginId)
  const chain = [...buildFallbackChain(locale)].reverse()
  const prefix = `plugin:${pluginId}:`
  for (const step of chain) {
    if (step === 'en-XA') continue
    const hostPack = pluginLocaleMap.get(step)?.messages
    if (hostPack) {
      for (const [k, v] of Object.entries(hostPack)) {
        if (k.startsWith(prefix)) {
          out[k.slice(prefix.length)] = v
        }
      }
    }
    const priv = byLang?.[step]
    if (priv) {
      Object.assign(out, priv)
    }
  }
  if (locale === 'en-XA') {
    for (const [k, v] of Object.entries(out)) {
      out[k] = pseudoLocalizeICU(v)
    }
  }
  return out
}

export function joinNotices(locale: Locale, items: string[]): string {
  const clean = items.filter(Boolean)
  if (clean.length <= 1) return clean[0] ?? ''
  const loc = locale === 'en-XA' ? 'en-US' : locale
  try {
    const lf = new Intl.ListFormat(loc, { style: 'short', type: 'unit' })
    return lf.format(clean)
  } catch {
    return clean.join(isCJKLocale(locale) ? '；' : '; ')
  }
}

export function locText(lt: LocalizedText | undefined, locale: Locale, fallback = ''): string {
  if (!lt) return fallback
  const firstExtra = () => {
    if (!lt.extra) return ''
    for (const k of Object.keys(lt.extra).sort()) {
      if (lt.extra[k]) return lt.extra[k]
    }
    return ''
  }
  const chain = buildFallbackChain(locale)
  for (const step of chain) {
    if (step === 'en-XA') {
      const base = lt['en-US'] || lt['zh-CN'] || firstExtra() || fallback
      return base ? pseudoLocalizeICU(base) : fallback
    }
    if (step === 'zh-CN' && lt['zh-CN']) return lt['zh-CN']
    if (step === 'en-US' && lt['en-US']) return lt['en-US']
    const hit = lt.extra?.[step]
    if (hit) return hit
  }
  return lt['en-US'] || lt['zh-CN'] || firstExtra() || fallback
}

/**
 * Decodes a backend CodedError wire string ("<summary> [E_CODE]\n[detail] <raw>")
 * or plain Error into human summary + supportable error code + collapsible raw detail.
 */
export function parseAppError(err: unknown): ParsedAppError {
  const rawInput =
    err instanceof Error
      ? err.message
      : typeof err === 'object' && err !== null && 'message' in err
        ? String((err as { message: unknown }).message ?? '')
        : String(err ?? '')
  const raw = rawInput.replace(/^Error:\s*/, '').trim()
  if (!raw) return { summary: '' }

  let mainPart = raw
  let rawDetail: string | undefined
  const detailMatch = /\r?\n\[detail\]\s*([\s\S]+)$/.exec(raw)
  if (detailMatch && detailMatch.index !== undefined) {
    mainPart = raw.slice(0, detailMatch.index).trim()
    rawDetail = detailMatch[1].trim() || undefined
  }

  const suffixMatch = /^([\s\S]*?)\s*\[(E_[A-Z0-9_]+)\]$/.exec(mainPart)
  if (suffixMatch) {
    return {
      summary: suffixMatch[1].trim(),
      code: suffixMatch[2],
      rawDetail,
    }
  }
  const prefixMatch = /^\[(E_[A-Z0-9_]+)\]\s*([\s\S]*)$/.exec(mainPart)
  if (prefixMatch) {
    return {
      summary: prefixMatch[2].trim(),
      code: prefixMatch[1],
      rawDetail,
    }
  }
  return { summary: mainPart, rawDetail }
}
