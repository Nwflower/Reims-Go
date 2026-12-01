import {
  Activity, AlertTriangle, BadgeCheck, Binary, Check, Clipboard, Code2, Download, Files, Globe,
  Keyboard, Monitor, PanelsTopLeft, Palette, Puzzle, Search, ShieldAlert, ShieldCheck, Users,
} from 'lucide-react'
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import '../i18n/domains/plugins.gen'
import { I18nKey, t } from '../i18n'
import { Locale, MarketBrowseResult, MarketCatalogItem, PluginInfo } from '../types'
import { Button, Tip } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { api, events, MarketInstallProgress } from '../wails'
import { locText } from './SchemaForm'
import { WordmarkLoader } from './WordmarkLoader'

// Cards are revealed in pages as the feed scrolls into view.
const PAGE_SIZE = 24
// A manual refresh keeps the loader up at least this long, so it reads as a
// response instead of a flicker.
const MIN_REFRESH_MS = 900
const QUERY_DEBOUNCE_MS = 180

const KIND_LABELS: Record<string, I18nKey> = {
  theme: 'pluginMarketKindTheme',
  locale: 'pluginMarketKindLocale',
  driver: 'pluginMarketKindDriver',
  tool: 'pluginMarketKindTool',
  template: 'pluginMarketKindTemplate',
  runtime: 'pluginMarketKindRuntime',
}

const RISKS: Record<string, { key: I18nKey; icon: React.ReactNode; high: boolean }> = {
  native: { key: 'pluginRiskNative', icon: <Binary size={15} aria-hidden="true" />, high: true },
  background: { key: 'pluginRiskBackground', icon: <Activity size={15} aria-hidden="true" />, high: true },
  network: { key: 'pluginRiskNetwork', icon: <Globe size={15} aria-hidden="true" />, high: true },
  files: { key: 'pluginRiskFiles', icon: <Files size={15} aria-hidden="true" />, high: true },
  vm: { key: 'pluginRiskVm', icon: <Monitor size={15} aria-hidden="true" />, high: true },
  clipboard: { key: 'pluginRiskClipboard', icon: <Clipboard size={15} aria-hidden="true" />, high: true },
  input: { key: 'pluginRiskInput', icon: <Keyboard size={15} aria-hidden="true" />, high: false },
  ui: { key: 'pluginRiskUi', icon: <PanelsTopLeft size={15} aria-hidden="true" />, high: false },
}

/** Plain-language list of what a plugin can do (backend risk categories). */
export const RiskList: React.FC<{ locale: Locale; risks?: string[] }> = ({ locale, risks }) => {
  const known = (risks ?? []).filter((r) => RISKS[r])
  if (known.length === 0) return null
  return (
    <ul className="plugin-risk-list">
      {known.map((r) => (
        <li key={r} className={`plugin-risk${RISKS[r].high ? ' is-high' : ''}`}>
          <span className="plugin-risk-icon">{RISKS[r].icon}</span>
          <span>{t(locale, RISKS[r].key)}</span>
        </li>
      ))}
    </ul>
  )
}

function kindVisual(kind?: string): { tone: string; icon: React.ReactNode } {
  switch (kind) {
    case 'theme': return { tone: 'purple', icon: <Palette size={20} aria-hidden="true" /> }
    case 'locale': return { tone: 'sky', icon: <Globe size={20} aria-hidden="true" /> }
    case 'driver':
    case 'runtime': return { tone: 'indigo', icon: <Monitor size={20} aria-hidden="true" /> }
    default: return { tone: 'teal', icon: <Puzzle size={20} aria-hidden="true" /> }
  }
}

interface Props {
  locale: Locale
  safeMode?: boolean
  /** Installed plugins; a change re-reads install state from the cache. */
  installed: PluginInfo[]
  /** Bumped by the page's refresh button to force a network fetch. */
  refreshSignal: number
  onBusyChange: (busy: boolean) => void
  /** Called after an install or enable so the page reloads its plugin list. */
  onChanged: (opts: { enabled?: PluginInfo }) => Promise<void> | void
  onError: (title: string, e: unknown) => void
}

type ProgressMap = Record<string, MarketInstallProgress>

/**
 * Plugin market feed: a multi-column card grid that paints from the local
 * cache first, revalidates over the network, and reveals cards page by page.
 */
export const PluginMarket: React.FC<Props> = ({
  locale, safeMode, installed, refreshSignal, onBusyChange, onChanged, onError,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [query, setQuery] = useState('')
  const [kind, setKind] = useState('')
  const [result, setResult] = useState<MarketBrowseResult | null>(null)
  const [syncing, setSyncing] = useState(false)
  const [refreshing, setRefreshing] = useState(false)
  const [visible, setVisible] = useState(PAGE_SIZE)
  const [progress, setProgress] = useState<ProgressMap>({})
  const [prompt, setPrompt] = useState<PluginInfo | null>(null)
  const [promptChecked, setPromptChecked] = useState(false)
  const [enabling, setEnabling] = useState(false)

  const seq = useRef(0)
  const synced = useRef(false)
  const sentinel = useRef<HTMLDivElement>(null)
  const params = useRef({ query, kind })
  params.current = { query, kind }

  useEffect(() => { onBusyChange(syncing) }, [syncing])

  // Network load. Stale responses (an older query) are dropped.
  const sync = useCallback(async (force: boolean) => {
    const id = ++seq.current
    const { query: q, kind: k } = params.current
    setSyncing(true)
    const started = Date.now()
    if (force) setRefreshing(true)
    try {
      const res = await api.BrowsePluginMarket(q, k, false, force)
      if (force) {
        const wait = MIN_REFRESH_MS - (Date.now() - started)
        if (wait > 0) await new Promise((r) => window.setTimeout(r, wait))
      }
      if (id !== seq.current) return
      setResult(res)
      synced.current = true
    } catch (e) {
      if (id === seq.current) onError(tr('pluginFailMarketLoad'), e)
    } finally {
      if (id === seq.current) {
        setSyncing(false)
        setRefreshing(false)
      }
    }
  }, [])

  // Cache-only read: instant, no network.
  const peek = useCallback(async (keepNetworkState: boolean) => {
    const { query: q, kind: k } = params.current
    try {
      const res = await api.PeekPluginMarket(q, k)
      setResult((prev) => {
        if (keepNetworkState && prev) {
          res.stale = prev.stale
          res.fetch_error = prev.fetch_error
        }
        return res
      })
    } catch (e) {
      // the network load reports errors
      console.warn('[market] PeekPluginMarket failed:', e)
    }
  }, [])

  // First open: paint from cache, then revalidate.
  useEffect(() => {
    void peek(false).then(() => sync(false))
  }, [])

  // Query and category changes; the first render is handled above.
  const firstFilter = useRef(true)
  useEffect(() => {
    if (firstFilter.current) { firstFilter.current = false; return }
    setVisible(PAGE_SIZE)
    const timer = window.setTimeout(() => { void sync(false) }, query ? QUERY_DEBOUNCE_MS : 0)
    return () => window.clearTimeout(timer)
  }, [query, kind])

  const firstRefresh = useRef(true)
  useEffect(() => {
    if (firstRefresh.current) { firstRefresh.current = false; return }
    void sync(true)
  }, [refreshSignal])

  // Install state lives in the plugin list; re-read it without the network.
  const firstInstalled = useRef(true)
  useEffect(() => {
    if (firstInstalled.current) { firstInstalled.current = false; return }
    if (synced.current) void peek(true)
  }, [installed])

  useEffect(() => events.onPluginInstall((p) => {
    setProgress((prev) => prev[p.id] ? { ...prev, [p.id]: p } : prev)
  }), [])

  const items = result?.items ?? []
  const shown = items.slice(0, visible)
  const hasMore = items.length > visible

  // Reveal the next page as the sentinel nears the viewport.
  useEffect(() => {
    const el = sentinel.current
    if (!el || !hasMore || typeof IntersectionObserver === 'undefined') return
    const io = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting)) setVisible((v) => v + PAGE_SIZE)
    }, { rootMargin: '240px 0px' })
    io.observe(el)
    return () => io.disconnect()
  }, [hasMore, visible, items.length])

  const install = async (item: MarketCatalogItem) => {
    const id = item.entry.id
    setProgress((prev) => ({ ...prev, [id]: { id, phase: 'download', done: 0, total: item.entry.size_bytes ?? 0 } }))
    try {
      const info = await api.InstallMarketPlugin(id, false)
      await onChanged({})
      if (info && !info.enabled) {
        setPromptChecked(false)
        setPrompt(info)
      }
    } catch (e) {
      onError(tr('pluginFailMarketInstall'), e)
    } finally {
      setProgress((prev) => {
        const next = { ...prev }
        delete next[id]
        return next
      })
    }
  }

  const enablePrompted = async () => {
    if (!prompt) return
    setEnabling(true)
    try {
      const target = prompt
      await api.EnablePlugin(target.id, target.needs_approval)
      setPrompt(null)
      await onChanged({ enabled: target })
    } catch (e) {
      onError(tr('pluginFailEnable'), e)
    } finally {
      setEnabling(false)
    }
  }

  const facets = useMemo(() => {
    const list = [...(result?.kinds ?? [])]
    if (kind && !list.some((f) => f.kind === kind)) list.push({ kind, count: 0 })
    return list
  }, [result, kind])
  const kindLabel = (k: string) => KIND_LABELS[k] ? tr(KIND_LABELS[k]) : k.charAt(0).toUpperCase() + k.slice(1)

  const publisherMark = (trust: string, publisher: string) => {
    const meta = trust === 'official'
      ? { cls: 'is-official', icon: <BadgeCheck size={13} aria-hidden="true" />, label: tr('pluginTrustOfficial') }
      : trust === 'verified'
        ? { cls: 'is-verified', icon: <ShieldCheck size={13} aria-hidden="true" />, label: tr('pluginTrustVerified') }
        : trust === 'dev'
          ? { cls: 'is-dev', icon: <Code2 size={13} aria-hidden="true" />, label: tr('pluginTrustDev') }
          : { cls: 'is-community', icon: <Users size={13} aria-hidden="true" />, label: tr('pluginTrustCommunity') }
    return (
      <Tip label={meta.label}>
        <span className={`market-publisher ${meta.cls}`} tabIndex={0}>
          {meta.icon}
          <span className="market-publisher-name">{publisher || meta.label}</span>
        </span>
      </Tip>
    )
  }

  const action = (item: MarketCatalogItem) => {
    const e = item.entry
    const p = progress[e.id]
    if (p) {
      const pct = p.phase === 'download' && p.total > 0 ? Math.min(100, Math.round((p.done / p.total) * 100)) : null
      const text = p.phase === 'install' ? tr('pluginMarketInstalling') : pct === null ? tr('pluginMarketDownloading') : `${pct}%`
      return (
        <div
          className={`market-progress rg-p-progress${pct === null ? ' is-indeterminate' : ''}`}
          role="progressbar"
          aria-label={tr('pluginMarketDownloading')}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={pct ?? undefined}
        >
          <span className="market-progress-fill" style={pct === null ? undefined : { width: `${pct}%` }} />
          <span className="market-progress-text">{text}</span>
        </div>
      )
    }
    if (item.withdrawn) {
      const why = locText(item.withdrawn.reason, locale, '')
        + (item.withdrawn.instead_id ? ` · ${tr('pluginMarketWithdrawnInstead', { target: item.withdrawn.instead_name || item.withdrawn.instead_id })}` : '')
      return <Tip label={why || tr('pluginMarketWithdrawn')}><span tabIndex={0}><Button className="market-btn" disabled>{tr('pluginMarketWithdrawn')}</Button></span></Tip>
    }
    if (!item.compatible) {
      return <Tip label={item.incompatible_reason || tr('pluginMarketIncompatible')}><span tabIndex={0}><Button className="market-btn" disabled>{tr('pluginMarketIncompatible')}</Button></span></Tip>
    }
    if (item.installed && !item.update_available) {
      return <Button className="market-btn" disabled icon={<Check size={13} aria-hidden="true" />}>{tr('pluginMarketInstalled')}</Button>
    }
    if (item.update_available) {
      return (
        <Tip label={tr('pluginMarketVersionTip', { installed: item.installed_version ?? '', version: e.version })}>
          <span>
            <Button className="market-btn" variant="primary" disabled={!!safeMode} icon={<Download size={13} aria-hidden="true" />} onClick={() => void install(item)}>
              {tr('pluginMarketUpdateShort')}
            </Button>
          </span>
        </Tip>
      )
    }
    return (
      <Button className="market-btn" disabled={!!safeMode} icon={<Download size={13} aria-hidden="true" />} onClick={() => void install(item)}>
        {tr('pluginMarketInstall')}
      </Button>
    )
  }

  // The loader covers the feed when there is nothing to show yet, or when the
  // user asked for a refresh and should see it happen.
  const showLoader = refreshing || (syncing && items.length === 0) || (!result && !synced.current)
  const emptyAfterSync = !showLoader && items.length === 0

  return (
    <section className="section plugin-market">
      <div className="market-toolbar">
        <div className="plugins-search-wrap market-search-wrap">
          <Search size={13} className="plugins-search-icon" aria-hidden="true" />
          <input
            type="search"
            className="input rg-p-input market-search"
            aria-label={tr('pluginMarketSearchPlaceholder')}
            placeholder={tr('pluginMarketSearchPlaceholder')}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>
        {facets.length > 1 && (
          <div className="market-kinds" role="radiogroup" aria-label={tr('pluginMarketKindAll')}>
            {[{ kind: '', count: 0 }, ...facets].map((f) => (
              <button
                key={f.kind || 'all'}
                type="button"
                role="radio"
                aria-checked={kind === f.kind}
                className={`market-kind${kind === f.kind ? ' is-active' : ''}`}
                onClick={() => setKind(f.kind)}
              >
                {f.kind ? kindLabel(f.kind) : tr('pluginMarketKindAll')}
                {f.kind && f.count > 0 && <span className="market-kind-count">{f.count}</span>}
              </button>
            ))}
          </div>
        )}
      </div>

      {!showLoader && result?.stale && result.fetch_error && (
        <div className="notice notice-warn">
          <span className="notice-main">
            <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
            <span>{tr('pluginMarketStaleBanner')}</span>
          </span>
        </div>
      )}

      {(result?.withdrawn_installed ?? []).map((w) => (
        <div className="notice notice-warn" key={w.id}>
          <span className="notice-main">
            <ShieldAlert size={15} className="notice-icon" aria-hidden="true" />
            <span>
              {tr('pluginMarketWithdrawnInstalledWarn', { id: w.id, reason: locText(w.reason, locale, '') })}
              {w.instead_id ? ` · ${tr('pluginMarketWithdrawnInstead', { target: w.instead_name || w.instead_id })}` : ''}
            </span>
          </span>
        </div>
      ))}

      {showLoader ? (
        <WordmarkLoader className="market-loader" label={tr(refreshing || result ? 'pluginMarketSyncing' : 'pluginMarketLoading')} />
      ) : emptyAfterSync ? (
        <div className="plugins-empty">{query || kind ? tr('pluginSearchEmpty') : tr('pluginMarketEmpty')}</div>
      ) : (
        <>
          <div className="market-grid">
            {shown.map((item, i) => {
              const e = item.entry
              const vis = kindVisual(e.kind)
              const desc = locText(e.description, locale, '')
              const muted = !!item.withdrawn || !item.compatible
              return (
                <article
                  className={`market-card rg-p-card${muted ? ' is-muted' : ''}`}
                  key={e.id}
                  style={{ '--i': i % PAGE_SIZE } as React.CSSProperties}
                >
                  <div className="market-card-head">
                    <div className={`plugin-app-icon tone-${vis.tone}`}>{vis.icon}</div>
                    <div className="market-card-titles">
                      <h3 className="market-card-name" title={locText(e.name, locale, e.id)}>{locText(e.name, locale, e.id)}</h3>
                      <div className="market-card-byline">
                        {publisherMark(e.trust, e.publisher)}
                        <span className="market-card-dot" aria-hidden="true">·</span>
                        <span className="market-card-version">v{e.version}</span>
                      </div>
                    </div>
                    <div className="market-card-action">{action(item)}</div>
                  </div>
                  <p className="market-card-desc" title={desc}>{desc}</p>
                </article>
              )
            })}
          </div>
          {hasMore
            ? <div ref={sentinel} className="market-sentinel" aria-hidden="true" />
            : items.length > PAGE_SIZE && <div className="market-feed-end">{tr('pluginMarketFeedEnd', { count: items.length })}</div>}
        </>
      )}

      {prompt && (
        <Modal
          title={tr('pluginEnablePromptTitle', { name: locText(prompt.name, locale, prompt.id) })}
          subtitle={`${prompt.publisher || tr('pluginTrustCommunity')} · v${prompt.version}`}
          closeLabel={tr('close')}
          onClose={() => { if (!enabling) setPrompt(null) }}
        >
          <div className="stack-3 plugin-enable-body">
            {(prompt.risks?.length ?? 0) > 0 ? (
              <>
                <p className="plugin-enable-lead">{tr('pluginEnablePromptBody')}</p>
                <RiskList locale={locale} risks={prompt.risks} />
              </>
            ) : (
              <p className="plugin-enable-lead">{tr('pluginEnablePromptNoRisk')}</p>
            )}
            {prompt.needs_approval && (
              <label className="hstack plugin-enable-ack">
                <input type="checkbox" checked={promptChecked} onChange={(e) => setPromptChecked(e.target.checked)} />
                <span>{tr('pluginApproveCheckbox')}</span>
              </label>
            )}
          </div>
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" disabled={enabling} onClick={() => setPrompt(null)}>{tr('pluginEnableLater')}</Button>
              <Button
                variant="primary"
                disabled={enabling || !!safeMode || (prompt.needs_approval && !promptChecked)}
                onClick={() => void enablePrompted()}
              >
                {tr('pluginEnableNow')}
              </Button>
            </span>
          </div>
        </Modal>
      )}
    </section>
  )
}
