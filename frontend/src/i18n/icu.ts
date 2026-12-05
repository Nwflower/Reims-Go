// Zero-dependency isomorphic lightweight ICU MessageFormat evaluator + en-XA pseudo-localizer.
// Matches internal/i18n/icu.go 1:1 while delegating plural selection & number formatting
// to native zero-bundle-cost browser Intl APIs.

export type ICUVars = Record<string, string | number | boolean | undefined | null>

type ICUNode =
  | { kind: 'text'; text: string }
  | { kind: 'pound' }
  | { kind: 'var'; name: string }
  | { kind: 'number'; name: string; precision: number }
  | { kind: 'plural' | 'select'; name: string; branches: Array<{ selector: string; nodes: ICUNode[] }> }

const astCache = new Map<string, ICUNode[] | null>()
const pluralRulesCache = new Map<string, Intl.PluralRules>()
const numberFormatCache = new Map<string, Intl.NumberFormat>()

function getPluralRules(locale: string): Intl.PluralRules {
  const key = locale === 'en-XA' ? 'en-US' : locale
  let pr = pluralRulesCache.get(key)
  if (!pr) {
    try {
      pr = new Intl.PluralRules(key)
    } catch {
      pr = new Intl.PluralRules('en-US')
    }
    pluralRulesCache.set(key, pr)
  }
  return pr
}

export function formatLocaleNumber(locale: string, value: number, precision = -1): string {
  const cleanLoc = locale === 'en-XA' ? 'en-US' : locale
  const cacheKey = `${cleanLoc}:${precision}`
  let nf = numberFormatCache.get(cacheKey)
  if (!nf) {
    const opts: Intl.NumberFormatOptions =
      precision >= 0
        ? { minimumFractionDigits: precision, maximumFractionDigits: precision, useGrouping: false }
        : { useGrouping: false }
    try {
      nf = new Intl.NumberFormat(cleanLoc, opts)
    } catch {
      nf = new Intl.NumberFormat('en-US', opts)
    }
    numberFormatCache.set(cacheKey, nf)
  }
  return nf.format(value)
}

const MAX_ICU_DEPTH = 16
const MAX_ICU_TEMPLATE_LEN = 16384

function parseICU(tmpl: string): ICUNode[] | null {
  if (tmpl.length > MAX_ICU_TEMPLATE_LEN) return null
  if (astCache.has(tmpl)) {
    return astCache.get(tmpl) ?? null
  }
  let pos = 0
  const len = tmpl.length

  const skipWS = () => {
    while (pos < len) {
      const c = tmpl.charCodeAt(pos)
      if (c === 32 || c === 9 || c === 10 || c === 13) pos++
      else break
    }
  }

  const readIdent = (): string => {
    const start = pos
    while (pos < len) {
      const c = tmpl.charCodeAt(pos)
      if (
        (c >= 97 && c <= 122) ||
        (c >= 65 && c <= 90) ||
        (c >= 48 && c <= 57) ||
        c === 95 || // _
        c === 45 || // -
        c === 46 || // .
        c === 61 // =
      ) {
        pos++
      } else {
        break
      }
    }
    return tmpl.slice(start, pos)
  }

  const parseNodes = (stopAtBrace: boolean, inPlural: boolean, depth: number): ICUNode[] | null => {
    if (depth > MAX_ICU_DEPTH) return null
    const nodes: ICUNode[] = []
    let buf = ''
    const flush = () => {
      if (buf.length > 0) {
        nodes.push({ kind: 'text', text: buf })
        buf = ''
      }
    }

    while (pos < len) {
      const ch = tmpl[pos]
      if (ch === "'") {
        if (pos + 1 < len && tmpl[pos + 1] === "'") {
          buf += "'"
          pos += 2
          continue
        }
        const next = pos + 1 < len ? tmpl[pos + 1] : ''
        if (next === '{' || next === '}' || (inPlural && next === '#')) {
          pos++
          while (pos < len) {
            if (tmpl[pos] === "'") {
              if (pos + 1 < len && tmpl[pos + 1] === "'") {
                buf += "'"
                pos += 2
                continue
              }
              pos++
              break
            }
            buf += tmpl[pos++]
          }
          continue
        }
        buf += "'"
        pos++
        continue
      }

      if (ch === '}') {
        if (stopAtBrace) {
          flush()
          return nodes
        }
        return null
      }

      if (ch === '#' && inPlural) {
        flush()
        nodes.push({ kind: 'pound' })
        pos++
        continue
      }

      if (ch === '{') {
        flush()
        const node = parsePlaceholder(inPlural, depth + 1)
        if (!node) return null
        nodes.push(node)
        continue
      }

      buf += ch
      pos++
    }

    if (stopAtBrace) return null
    flush()
    return nodes
  }

  const parsePlaceholder = (parentInPlural: boolean, depth: number): ICUNode | null => {
    if (depth > MAX_ICU_DEPTH) return null
    pos++ // skip '{'
    skipWS()
    const name = readIdent()
    if (!name) return null
    skipWS()
    if (pos < len && tmpl[pos] === '}') {
      pos++
      return { kind: 'var', name }
    }
    if (pos >= len || tmpl[pos] !== ',') return null
    pos++
    skipWS()
    const fn = readIdent()
    skipWS()

    if (fn === 'number') {
      let precision = -1
      if (pos < len && tmpl[pos] === ',') {
        pos++
        skipWS()
        const style = readIdent()
        if (/^\.[0-6]$/.test(style)) {
          precision = Number.parseInt(style.slice(1), 10)
        } else if (style !== '') {
          return null
        }
        skipWS()
      }
      if (pos >= len || tmpl[pos] !== '}') return null
      pos++
      return { kind: 'number', name, precision }
    }

    if (fn === 'plural' || fn === 'select') {
      if (pos >= len || tmpl[pos] !== ',') return null
      pos++
      const isPlural = fn === 'plural'
      const branches: Array<{ selector: string; nodes: ICUNode[] }> = []
      let hasOther = false
      while (true) {
        skipWS()
        if (pos < len && tmpl[pos] === '}') {
          pos++
          break
        }
        const selector = readIdent()
        if (!selector) return null
        if (selector === 'other') hasOther = true
        skipWS()
        if (pos >= len || tmpl[pos] !== '{') return null
        pos++
        const childNodes = parseNodes(true, isPlural || parentInPlural, depth + 1)
        if (!childNodes || pos >= len || tmpl[pos] !== '}') return null
        pos++
        branches.push({ selector, nodes: childNodes })
      }
      if (!hasOther) return null
      return { kind: fn, name, branches }
    }

    return null
  }

  const parsed = parseNodes(false, false, 0)
  const valid = parsed && pos === len ? parsed : null
  if (astCache.size > 3000) astCache.clear()
  astCache.set(tmpl, valid)
  return valid
}

export function formatICU(locale: string, tmpl: string, vars?: ICUVars, strictVars = false): string | null {
  if (!vars && !tmpl.includes('{') && !tmpl.includes('}') && !tmpl.includes("'")) {
    return tmpl
  }
  const nodes = parseICU(tmpl)
  if (!nodes) return null

  const evalList = (list: ICUNode[], poundVal?: string): string | null => {
    let out = ''
    for (const nd of list) {
      switch (nd.kind) {
        case 'text':
          out += nd.text
          break
        case 'pound':
          out += poundVal !== undefined ? poundVal : '#'
          break
        case 'var': {
          const val = vars?.[nd.name]
          if (val === undefined || val === null) {
            if (strictVars) return null
            out += `{${nd.name}}`
          } else {
            out += String(val)
          }
          break
        }
        case 'number': {
          const val = vars?.[nd.name]
          if (val === undefined || val === null) {
            if (strictVars) return null
            out += `{${nd.name}}`
          } else {
            const num = typeof val === 'number' ? val : Number(val)
            out += Number.isFinite(num) ? formatLocaleNumber(locale, num, nd.precision) : String(val)
          }
          break
        }
        case 'plural': {
          const raw = vars?.[nd.name]
          if ((raw === undefined || raw === null) && strictVars) return null
          const num = typeof raw === 'number' ? raw : Number(raw ?? 0)
          const safeNum = Number.isFinite(num) ? num : 0
          const exact = Number.isInteger(safeNum) ? `=${safeNum}` : ''
          const cat = getPluralRules(locale).select(safeNum)
          const chosen =
            (exact ? nd.branches.find((b) => b.selector === exact) : undefined) ??
            nd.branches.find((b) => b.selector === cat) ??
            nd.branches.find((b) => b.selector === 'other') ??
            nd.branches[nd.branches.length - 1]
          const formattedNum = formatLocaleNumber(locale, safeNum, -1)
          const inner = evalList(chosen ? chosen.nodes : [], formattedNum)
          if (inner === null) return null
          out += inner
          break
        }
        case 'select': {
          const raw = vars?.[nd.name]
          if ((raw === undefined || raw === null) && strictVars) return null
          const key = raw === undefined || raw === null ? '' : String(raw)
          const chosen =
            nd.branches.find((b) => b.selector === key) ??
            nd.branches.find((b) => b.selector === 'other') ??
            nd.branches[nd.branches.length - 1]
          const inner = evalList(chosen ? chosen.nodes : [], poundVal)
          if (inner === null) return null
          out += inner
          break
        }
      }
    }
    return out
  }

  return evalList(nodes)
}

const PSEUDO_MAP: Record<string, string> = {
  a: 'à', b: 'ƀ', c: 'č', d: 'ď', e: 'ë', f: 'ƒ', g: 'ğ', h: 'ĥ', i: 'î', j: 'ĵ', k: 'ķ', l: 'ľ', m: 'ɱ',
  n: 'ñ', o: 'ô', p: 'þ', q: 'ǫ', r: 'ŕ', s: 'ś', t: 'ť', u: 'ü', v: 'ṽ', w: 'ŵ', x: 'ẋ', y: 'ÿ', z: 'ž',
  A: 'À', B: 'Ɓ', C: 'Č', D: 'Ď', E: 'Ë', F: 'Ƒ', G: 'Ğ', H: 'Ĥ', I: 'Î', J: 'Ĵ', K: 'Ķ', L: 'Ľ', M: 'Ṁ',
  N: 'Ñ', O: 'Ô', P: 'Þ', Q: 'Ǫ', R: 'Ŕ', S: 'Š', T: 'Ť', U: 'Ü', V: 'Ṽ', W: 'Ŵ', X: 'Ẋ', Y: 'Ÿ', Z: 'Ž',
}

function accentString(s: string): string {
  let out = ''
  for (const ch of s) {
    out += PSEUDO_MAP[ch] ?? ch
  }
  return out
}

export function pseudoLocalizeICU(enTmpl: string): string {
  const nodes = parseICU(enTmpl)
  if (!nodes) return `⟦${enTmpl}⟧`

  const countChars = (list: ICUNode[]): number =>
    list.reduce((acc, n) => acc + (n.kind === 'text' ? [...n.text].length : 0), 0)

  const topChars = countChars(nodes)
  const topPad =
    topChars === 0
      ? 0
      : topChars <= 8
        ? Math.max(4, Math.ceil(topChars * 0.85))
        : Math.ceil(topChars * 0.35)

  const serialize = (list: ICUNode[], pad: number, isTop: boolean): string => {
    let s = ''
    for (const nd of list) {
      if (nd.kind === 'text') {
        s += accentString(nd.text)
          .replaceAll("'", "''")
          .replaceAll('{', "'{'")
          .replaceAll('}', "'}'")
          .replaceAll('#', "'#'")
      } else if (nd.kind === 'pound') {
        s += '#'
      } else if (nd.kind === 'var') {
        s += `{${nd.name}}`
      } else if (nd.kind === 'number') {
        s += nd.precision >= 0 ? `{${nd.name}, number, .${nd.precision}}` : `{${nd.name}, number}`
      } else {
        s += `{${nd.name}, ${nd.kind}, `
        s += nd.branches
          .map((br) => {
            const brPad = isTop && topChars === 0 ? Math.max(3, Math.ceil(countChars(br.nodes) * 0.35)) : 0
            return `${br.selector} {${serialize(br.nodes, brPad, false)}}`
          })
          .join(' ')
        s += '}'
      }
    }
    if (pad > 0) {
      s += ' ' + '·'.repeat(pad)
    }
    return s
  }

  return `⟦${serialize(nodes, topPad, true)}⟧`
}
