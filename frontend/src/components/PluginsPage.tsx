import {
  AlertTriangle, BadgeCheck, Boxes, CheckCircle2, Clipboard, Code2, Compass, Cpu, Disc3,
  FolderOpen, Keyboard, Layers, Monitor, PackagePlus, Palette, Puzzle, RefreshCw, RotateCcw,
  Search, Settings2, Shield, ShieldAlert, ShieldCheck, Sparkles, Terminal, Trash2,
} from 'lucide-react'
import React, { useEffect, useMemo, useState } from 'react'
import '../i18n/domains/plugins.gen'
import '../i18n/domains/settings.gen'
import { I18nKey, t } from '../i18n'
import {
  ActiveThemePayload, CustomThemeScheme, Locale, PluginInfo, PluginUIContributions, ScanReport,
} from '../types'
import { Button, IconButton, Tip } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { PopupSelect, Segmented, Switch } from '../ui/settings'
import { api } from '../wails'
import { PluginMarket, RiskList } from './PluginMarket'
import { PluginPanelFrame } from './PluginPanelFrame'
import { SchemaForm, locText } from './SchemaForm'

// Search only earns its space once the list is long enough to scan.
const SEARCH_THRESHOLD = 12
// A manual refresh spins at least this long so the click visibly lands.
const MIN_SPIN_MS = 500

interface Props {
  locale: Locale
  appearance: 'light' | 'dark'
  safeMode?: boolean
  onRefresh: () => void
  onError: (title: string, e: unknown) => void
  onThemeChanged?: () => void
  /** Switches the app language (used after enabling a language pack). */
  onLocaleSwitch?: (l: Locale) => void
}

interface PluginVisual {
  tone: string
  icon: React.ReactNode
}

function resolvePluginVisual(p: PluginInfo): PluginVisual {
  if (p.system) return { tone: 'indigo', icon: <Boxes size={19} aria-hidden="true" /> }
  const id = p.id.toLowerCase()
  const perms = new Set((p.permissions ?? []).map((x) => x.name))
  if (id.includes('theme') || perms.has('ui:script')) {
    return { tone: 'purple', icon: <Palette size={19} aria-hidden="true" /> }
  }
  if (id.includes('driver') || perms.has('driver:vm') || perms.has('runtime:provider')) {
    return { tone: 'indigo', icon: <Monitor size={19} aria-hidden="true" /> }
  }
  if (id.includes('clipboard') || perms.has('host:clipboard')) {
    return { tone: 'sky', icon: <Clipboard size={19} aria-hidden="true" /> }
  }
  if (id.includes('ime') || id.includes('input') || id.includes('wheel') || perms.has('input:filter')) {
    return { tone: 'rose', icon: <Keyboard size={19} aria-hidden="true" /> }
  }
  if (id.includes('reboot')) {
    return { tone: 'amber', icon: <RotateCcw size={19} aria-hidden="true" /> }
  }
  if (id.includes('whpx') || id.includes('irq')) {
    return { tone: 'emerald', icon: <Cpu size={19} aria-hidden="true" /> }
  }
  if (id.includes('guide')) {
    return { tone: 'teal', icon: <Compass size={19} aria-hidden="true" /> }
  }
  if (id.includes('offline') || id.includes('installer') || id.includes('helper') || id.includes('image')) {
    return { tone: 'teal', icon: <Disc3 size={19} aria-hidden="true" /> }
  }
  if (p.tier === 'L3') {
    return { tone: 'slate', icon: <Layers size={19} aria-hidden="true" /> }
  }
  return { tone: 'purple', icon: <Puzzle size={19} aria-hidden="true" /> }
}

// The plugin settings dialog shows app-scope fields only; per-VM fields live in
// each VM's settings. Same scope rule as SchemaForm.
function hasAppSettings(p: PluginInfo): boolean {
  const schema = p.settings
  if (!schema) return false
  return Object.values(schema.properties ?? {}).some((prop) => (prop['x-scope'] || schema['x-scope'] || 'app') === 'app')
}

/**
 * Dedicated top-level Plugins & Themes management page (§5.1, §8.1, §10).
 * Grouped inset list, same pattern as the installers page.
 */
export const PluginsPage: React.FC<Props> = ({
  locale, appearance, safeMode, onRefresh, onError, onThemeChanged, onLocaleSwitch,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [activeTab, setActiveTab] = useState<'installed' | 'market'>('installed')
  const [query, setQuery] = useState('')
  const [plugins, setPlugins] = useState<PluginInfo[]>([])
  const [contribs, setContribs] = useState<PluginUIContributions | null>(null)
  const [activeTheme, setActiveTheme] = useState<ActiveThemePayload | null>(null)
  const [loading, setLoading] = useState(true)
  const [busyID, setBusyID] = useState('')
  const [approveTarget, setApproveTarget] = useState<PluginInfo | null>(null)
  const [approveReport, setApproveReport] = useState<ScanReport | null>(null)
  const [approveChecked, setApproveChecked] = useState(false)
  const [settingsTarget, setSettingsTarget] = useState<PluginInfo | null>(null)
  const [settingsValues, setSettingsValues] = useState<Record<string, unknown>>({})
  const [logTarget, setLogTarget] = useState<{ id: string; text: string } | null>(null)
  const [removeTarget, setRemoveTarget] = useState<PluginInfo | null>(null)
  const [disableTarget, setDisableTarget] = useState<PluginInfo | null>(null)
  const [deleteSchemeTarget, setDeleteSchemeTarget] = useState<CustomThemeScheme | null>(null)

  // Static risk scan modal state (pre-install .zip preview or installed plugin scan)
  const [scanModal, setScanModal] = useState<{
    mode: 'archive' | 'installed'
    archivePath?: string
    report: ScanReport
  } | null>(null)
  const [scanBusy, setScanBusy] = useState(false)

  // The market mounts (and touches the network) only once its tab is opened (§8.1).
  const [marketOpened, setMarketOpened] = useState(false)
  const [marketRefresh, setMarketRefresh] = useState(0)
  const [marketBusy, setMarketBusy] = useState(false)
  const [reloading, setReloading] = useState(false)

  // Theme scheme editor state (§5.1)
  const [schemeEditorOpen, setSchemeEditorOpen] = useState(false)
  const [schemeName, setSchemeName] = useState('')
  const [seedAccent, setSeedAccent] = useState('#007aff')
  const [seedSurface, setSeedSurface] = useState('')

  const reload = async () => {
    try {
      const [list, ui, th] = await Promise.all([
        api.ListPlugins(),
        api.GetPluginUIContributions(),
        api.GetActiveTheme(),
      ])
      setPlugins(list ?? [])
      setContribs(ui)
      setActiveTheme(th)
    } catch (e) {
      onError(tr('pluginFailLoad'), e)
    } finally {
      setLoading(false)
    }
  }

  const manualReload = async () => {
    setReloading(true)
    const started = Date.now()
    await reload()
    const wait = MIN_SPIN_MS - (Date.now() - started)
    if (wait > 0) await new Promise((r) => window.setTimeout(r, wait))
    setReloading(false)
  }

  // Enabling a language pack means the user wants that language: switch to
  // its first locale unless the current one is already among them.
  const adoptPluginLocale = (p: PluginInfo) => {
    const tags = p.locales ?? []
    if (tags.length > 0 && !tags.includes(locale)) onLocaleSwitch?.(tags[0])
  }

  const onMarketChanged = async ({ enabled }: { enabled?: PluginInfo }) => {
    await reload()
    onRefresh()
    if (enabled) {
      onThemeChanged?.()
      adoptPluginLocale(enabled)
    }
  }

  useEffect(() => { void reload() }, [safeMode])

  useEffect(() => { if (activeTab === 'market') setMarketOpened(true) }, [activeTab])

  const togglePlugin = async (p: PluginInfo, enable: boolean, confirmed = false) => {
    // Disabling a plugin that still owns VMs leaves them "driver unavailable": say so first.
    if (!enable && p.in_use && !confirmed) {
      setDisableTarget(p)
      return
    }
    if (enable && p.needs_approval) {
      setApproveChecked(false)
      setApproveReport(null)
      setApproveTarget(p)
      void api.ScanInstalledPlugin(p.id).then(setApproveReport).catch((e) => console.warn('[plugins] ScanInstalledPlugin failed:', p.id, e))
      return
    }
    setBusyID(p.id)
    try {
      if (enable) await api.EnablePlugin(p.id, false)
      else await api.DisablePlugin(p.id)
      await reload()
      onRefresh()
      onThemeChanged?.()
      if (enable) adoptPluginLocale(p)
    } catch (e) {
      onError(tr('pluginFailToggle'), e)
    } finally {
      setBusyID('')
    }
  }

  const confirmApprove = async () => {
    if (!approveTarget || !approveChecked) return
    const target = approveTarget
    setApproveTarget(null)
    setApproveReport(null)
    setBusyID(target.id)
    try {
      await api.EnablePlugin(target.id, true)
      await reload()
      onRefresh()
      onThemeChanged?.()
      adoptPluginLocale(target)
    } catch (e) {
      onError(tr('pluginFailEnable'), e)
    } finally {
      setBusyID('')
    }
  }

  const importLocalZip = async () => {
    try {
      const path = await api.PickFile(tr('pluginImportTitle'), '*.zip')
      if (!path) return
      setScanBusy(true)
      const report = await api.InspectPluginArchive(path)
      setScanModal({ mode: 'archive', archivePath: path, report })
    } catch (e) {
      onError(tr('pluginFailScan'), e)
    } finally {
      setScanBusy(false)
    }
  }

  const confirmInstallScannedArchive = async () => {
    if (!scanModal || scanModal.mode !== 'archive' || !scanModal.archivePath || scanModal.report.hard_blocked) return
    const archivePath = scanModal.archivePath
    setScanBusy(true)
    try {
      await api.InstallPluginArchive(archivePath)
      setScanModal(null)
      await reload()
      onRefresh()
    } catch (e) {
      onError(tr('pluginFailImport'), e)
    } finally {
      setScanBusy(false)
    }
  }

  const inspectInstalledPlugin = async (p: PluginInfo) => {
    setScanBusy(true)
    try {
      const report = await api.ScanInstalledPlugin(p.id)
      setScanModal({ mode: 'installed', report })
    } catch (e) {
      onError(tr('pluginFailScan'), e)
    } finally {
      setScanBusy(false)
    }
  }

  const linkDevDir = async () => {
    try {
      const dir = await api.PickDirectory(tr('pluginLinkDevTitle'))
      if (!dir) return
      await api.LinkPluginDev(dir)
      await reload()
      onRefresh()
    } catch (e) {
      onError(tr('pluginFailLinkDev'), e)
    }
  }

  const removePlugin = async (p: PluginInfo) => {
    setBusyID(p.id)
    try {
      await api.RemovePlugin(p.id, false)
      await reload()
      onRefresh()
      onThemeChanged?.()
    } catch (e) {
      onError(tr('pluginFailRemove'), e)
    } finally {
      setBusyID('')
    }
  }

  const openPluginSettings = async (p: PluginInfo) => {
    try {
      const vals = await api.GetPluginSettings(p.id, '')
      setSettingsValues((vals ?? {}) as Record<string, unknown>)
      setSettingsTarget(p)
    } catch (e) {
      onError(tr('pluginFailLoadSettings'), e)
    }
  }

  const savePluginSettings = async (next: Record<string, unknown>) => {
    setSettingsValues(next)
    if (!settingsTarget) return
    try {
      await api.SetPluginSettings(settingsTarget.id, '', next)
      onRefresh()
    } catch (e) {
      onError(tr('pluginFailSaveSettings'), e)
    }
  }

  const openPluginLog = async (p: PluginInfo) => {
    try {
      const txt = await api.ReadPluginLog(p.id)
      setLogTarget({ id: p.id, text: txt || tr('pluginLogEmpty') })
    } catch (e) {
      onError(tr('pluginFailReadLog'), e)
    }
  }

  const selectTheme = async (themeID: string, schemeID = '') => {
    try {
      await api.SetActiveTheme(themeID, schemeID)
      await reload()
      onThemeChanged?.()
    } catch (e) {
      onError(tr('pluginFailSwitchTheme'), e)
    }
  }

  const saveScheme = async () => {
    if (!activeTheme || !schemeName.trim()) return
    const id = `custom-${Date.now()}`
    const scheme: CustomThemeScheme = {
      id,
      theme_id: activeTheme.theme_id,
      name: schemeName.trim(),
      appearance,
      seeds: {
        accent: seedAccent,
        ...(seedSurface.trim() ? { surface: seedSurface.trim() } : {}),
      },
    }
    try {
      await api.SaveCustomThemeScheme(scheme)
      await api.SetActiveTheme(activeTheme.theme_id, id)
      setSchemeEditorOpen(false)
      setSchemeName('')
      setSeedSurface('')
      await reload()
      onThemeChanged?.()
    } catch (e) {
      onError(tr('pluginFailSaveScheme'), e)
    }
  }

  const deleteScheme = async (schemeID: string) => {
    try {
      await api.DeleteCustomThemeScheme(schemeID)
      await reload()
      onThemeChanged?.()
    } catch (e) {
      onError(tr('pluginFailDeleteScheme'), e)
    }
  }

  const q = query.trim().toLowerCase()
  const matchesFilter = (p: PluginInfo) => {
    if (!q) return true
    const name = locText(p.name, locale, p.id).toLowerCase()
    const desc = locText(p.description, locale, '').toLowerCase()
    return name.includes(q) || desc.includes(q) || p.id.toLowerCase().includes(q)
  }

  // System plugins are part of the host and never listed; builtins keep backend order.
  const builtins = useMemo(() => plugins.filter((p) => p.source === 'builtin'), [plugins])
  const external = useMemo(() => plugins.filter((p) => p.source !== 'builtin'), [plugins])
  const filteredBuiltins = useMemo(() => builtins.filter(matchesFilter), [builtins, q, locale])
  const filteredExternal = useMemo(() => external.filter(matchesFilter), [external, q, locale])
  const themes = contribs?.themes ?? []
  const settingsPanels = (contribs?.panels ?? []).filter((p) => p.slot === 'settings.plugin')
  const presetSchemes = activeTheme?.theme?.schemes ?? []
  const customSchemes = (activeTheme?.custom_schemes ?? []).filter((s) => s.theme_id === activeTheme?.theme_id)
  const activeCount = useMemo(() => plugins.filter((p) => p.state === 'active').length, [plugins])

  const activeThemeObj = themes.find((th) => th.id === (activeTheme?.theme_id || 'builtin.theme.default')) ?? themes[0]
  const activeSchemeSeeds = useMemo(() => {
    const base = { ...(activeTheme?.theme?.seeds ?? {}) }
    if (activeTheme?.active_scheme) {
      const custom = customSchemes.find((s) => s.id === activeTheme.active_scheme)
      const preset = presetSchemes.find((s) => s.id === activeTheme.active_scheme)
      if (custom?.seeds) return { ...base, ...custom.seeds }
      if (preset?.seeds) return { ...base, ...preset.seeds }
    }
    return base
  }, [activeTheme, customSchemes, presetSchemes])

  const trustMeta = (trLevel: string) => {
    if (trLevel === 'official') return { label: tr('pluginTrustOfficial'), cls: 'is-official', icon: <BadgeCheck size={12} aria-hidden="true" /> }
    if (trLevel === 'verified') return { label: tr('pluginTrustVerified'), cls: 'is-verified', icon: <ShieldCheck size={12} aria-hidden="true" /> }
    if (trLevel === 'dev') return { label: tr('pluginTrustDev'), cls: 'is-dev', icon: <Code2 size={12} aria-hidden="true" /> }
    return { label: tr('pluginTrustCommunity'), cls: 'is-community', icon: <Shield size={12} aria-hidden="true" /> }
  }

  // The switch already says on/off, so only surface states that need attention.
  const stateBadge = (p: PluginInfo) => {
    if (p.state === 'degraded') return <span className="badge rg-p-badge badge-warn">{tr('pluginStateDegraded')}</span>
    if (p.state === 'failed') return <span className="badge rg-p-badge badge-warn">{tr('pluginStateFailed')}</span>
    if (p.state === 'pending' && p.enabled) return <span className="badge rg-p-badge">{tr('pluginStatePending')}</span>
    return null
  }

  const renderRow = (p: PluginInfo) => {
    const visual = resolvePluginVisual(p)
    const isBuiltin = p.source === 'builtin'
    const trust = trustMeta(p.trust)
    const perms = p.permissions ?? []
    const highPerms = perms.filter((x) => x.level === 'high')
    const desc = locText(p.description, locale, '')
    const fault = p.error || p.degraded_reason
    const alert = fault || (p.needs_approval && highPerms.length > 0 ? tr('pluginHighRiskNotice') : '')

    return (
      <div className={`row plugin-row${p.enabled ? ' is-enabled' : ''}`} key={p.id}>
        <div className={`plugin-app-icon tone-${visual.tone}`}>{visual.icon}</div>
        <div className="row-main">
          <div className="row-title">
            <span className="plugin-row-name">{locText(p.name, locale, p.id)}</span>
            {stateBadge(p)}
          </div>
          {desc && <div className="row-sub plugin-row-desc" title={desc}>{desc}</div>}
          {!isBuiltin && (
            <div className="row-sub plugin-row-meta">
              <span className={`plugin-trust ${trust.cls}`}>{trust.icon}{p.publisher || trust.label}</span>
              <span className="mono">v{p.version}</span>
              {perms.length > 0 && (
                <Tip label={tr('pluginPermissionsLabel', { list: perms.map((x) => x.name).join(', ') })}>
                  <span>{tr('pluginPermCount', { count: perms.length })}</span>
                </Tip>
              )}
            </div>
          )}
          {alert && (
            <div className="row-sub plugin-row-alert">
              {fault ? <AlertTriangle size={12} aria-hidden="true" /> : <ShieldAlert size={12} aria-hidden="true" />}
              <span>{alert}</span>
            </div>
          )}
        </div>
        <div className="row-right">
          {!isBuiltin && (
            <IconButton label={tr('pluginScanInspect')} icon={<Shield size={15} />} onClick={() => void inspectInstalledPlugin(p)} />
          )}
          {hasAppSettings(p) && (
            <IconButton label={tr('pluginSettings')} icon={<Settings2 size={15} />} onClick={() => void openPluginSettings(p)} />
          )}
          {p.log_path && (
            <IconButton label={tr('pluginViewLog')} icon={<Terminal size={15} />} onClick={() => void openPluginLog(p)} />
          )}
          {p.removable && (
            <IconButton
              disabled={p.in_use || busyID === p.id}
              label={p.in_use ? tr('pluginInUse') : tr('pluginRemove')}
              icon={<Trash2 size={15} />}
              onClick={() => setRemoveTarget(p)}
            />
          )}
          {p.system ? (
            // Locked on: a disabled switch keeps the column aligned; the
            // wrapper lets the tooltip work on a disabled control.
            <Tip label={tr('pluginAlwaysOn')}>
              <span className="plugin-row-locked" tabIndex={0}>
                <Switch label={locText(p.name, locale, p.id)} checked disabled onChange={() => {}} />
              </span>
            </Tip>
          ) : (
            <Switch
              label={locText(p.name, locale, p.id)}
              disabled={busyID === p.id || (!!safeMode && !isBuiltin)}
              checked={p.enabled}
              onChange={(checked) => void togglePlugin(p, checked)}
            />
          )}
        </div>
      </div>
    )
  }

  const renderScanReportBody = (report: ScanReport) => {
    const hard = report.hard_findings ?? []
    const caps = report.capabilities ?? []
    const pending = report.pending_findings ?? []
    const execs = report.executables ?? []
    return (
      <div className="stack-3">
        <div className={`notice ${report.hard_blocked ? 'notice-error' : report.needs_approval ? 'notice-warn' : 'notice-ok'}`}>
          <span className="notice-main">
            {report.hard_blocked
              ? <ShieldAlert size={15} className="notice-icon" aria-hidden="true" />
              : report.needs_approval
                ? <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
                : <CheckCircle2 size={15} className="notice-icon" aria-hidden="true" />}
            <span>{locText(report.headline, locale, report.hard_blocked ? 'Blocked' : 'Passed')}</span>
          </span>
        </div>

        {report.native_exec_notice && locText(report.native_exec_notice, locale, '') && (
          <div className="notice notice-warn">
            <span className="notice-main">
              <ShieldAlert size={15} className="notice-icon" aria-hidden="true" />
              <span>{locText(report.native_exec_notice, locale, '')}</span>
            </span>
          </div>
        )}

        {hard.length > 0 && (
          <div className="plugin-scan-section">
            <div className="plugin-scan-section-title is-danger">{tr('pluginScanHardSection')}</div>
            <div className="list">
              {hard.map((f, idx) => (
                <div className="row" key={`${f.check}-${idx}`}>
                  <div className="row-main">
                    <div className="row-title">
                      <span className="badge rg-p-badge badge-danger">{f.check}</span>
                      {f.target && <span className="mono">{f.target}</span>}
                    </div>
                    <div className="row-sub">{locText(f.localized, locale, f.message)}</div>
                  </div>
                </div>
              ))}
            </div>
          </div>
        )}

        {caps.length > 0 && (
          <div className="plugin-scan-section">
            <div className="plugin-scan-section-title">{tr('pluginScanCapabilitiesSection')}</div>
            <div className="list">
              {caps.map((c) => (
                <div className="row" key={c.id}>
                  <div className="row-main">
                    <div className="row-title">
                      <span className={`badge rg-p-badge${c.level === 'high' ? ' badge-warn' : ''}`}>{c.level.toUpperCase()}</span>
                      <span>{locText(c.title, locale, c.id)}</span>
                      <span className="mono muted" style={{ fontSize: 'var(--fs-11)' }}>{c.id}</span>
                    </div>
                    <div className="row-sub">{locText(c.summary, locale, '')}</div>
                    {(c.examples?.length ?? 0) > 0 && (
                      <div className="plugin-scan-examples mono">
                        {c.examples!.map((ex, i) => <div key={i}>· {ex}</div>)}
                        {(c.extra_count ?? 0) > 0 && (
                          <div className="muted">· {tr('pluginScanMoreItems', { count: c.extra_count! })}</div>
                        )}
                      </div>
                    )}
                  </div>
                </div>
              ))}
            </div>
          </div>
        )}

        {(pending.length > 0 || execs.length > 0) && (
          <div className="plugin-scan-section">
            <div className="plugin-scan-section-title">{tr('pluginScanAdvisoriesSection')}</div>
            <div className="list">
              {pending.map((f, idx) => (
                <div className="row" key={`pend-${f.check}-${idx}`}>
                  <div className="row-main">
                    <div className="row-title">
                      <span className="badge rg-p-badge">{f.check}</span>
                      {f.target && <span className="mono">{f.target}</span>}
                    </div>
                    <div className="row-sub">{locText(f.localized, locale, f.message)}</div>
                  </div>
                </div>
              ))}
              {execs.map((ex) => (
                <div className="row" key={ex.path}>
                  <div className="row-main">
                    <div className="row-title">
                      <span className={`badge rg-p-badge${ex.declared ? '' : ' badge-danger'}`}>{ex.declared ? 'EXE' : 'UNLISTED'}</span>
                      <span className="mono">{ex.path}</span>
                    </div>
                    <div className="row-sub mono selectable">SHA-256: {ex.sha256}</div>
                  </div>
                </div>
              ))}
            </div>
          </div>
        )}
      </div>
    )
  }

  const showThemeHero = themes.length > 1 && !q
  const showSearch = plugins.length > SEARCH_THRESHOLD
  const noMatches = !loading && !!q && filteredBuiltins.length === 0 && filteredExternal.length === 0

  const previewAccent = activeSchemeSeeds.accent || 'var(--accent)'
  const previewSurface = activeSchemeSeeds.surface || 'var(--surface-canvas)'

  return (
    <div className="page plugins-page">
      <header className="page-head">
        <div className="page-title plugins-page-title">
          <h1>{tr('sidebarPlugins')}</h1>
          {!loading && <span>{tr('pluginActiveCount', { active: activeCount, total: plugins.length })}</span>}
        </div>
        <div className="actions">
          {activeTab === 'installed' && showSearch && (
            <div className="plugins-search-wrap">
              <Search size={13} className="plugins-search-icon" aria-hidden="true" />
              <input
                type="search"
                className="input rg-p-input plugins-search"
                aria-label={tr('pluginSearchPlaceholder')}
                placeholder={tr('pluginSearchPlaceholder')}
                value={query}
                onChange={(e) => setQuery(e.target.value)}
              />
            </div>
          )}
          <IconButton
            label={activeTab === 'market' ? tr('pluginMarketRefresh') : tr('refresh')}
            icon={<RefreshCw size={16} className={(activeTab === 'market' ? marketBusy : reloading) ? 'spin' : undefined} />}
            disabled={activeTab === 'market' ? marketBusy : reloading}
            onClick={() => activeTab === 'market' ? setMarketRefresh((n) => n + 1) : void manualReload()}
          />
          <IconButton label={tr('pluginLinkDevBtn')} icon={<FolderOpen size={16} />} onClick={linkDevDir} />
          <Button variant="primary" disabled={scanBusy} icon={<PackagePlus size={14} aria-hidden="true" />} onClick={importLocalZip}>
            {tr('pluginImportBtn')}
          </Button>
        </div>
      </header>

      <div className="plugins-switch">
        <Segmented
          label={tr('sidebarPlugins')}
          value={activeTab}
          onChange={setActiveTab}
          options={[
            { value: 'installed', label: tr('pluginTabInstalled') },
            { value: 'market', label: tr('pluginTabMarket') },
          ]}
        />
      </div>

      {marketOpened && (
        <div hidden={activeTab !== 'market'}>
          <PluginMarket
            locale={locale}
            safeMode={safeMode}
            installed={plugins}
            refreshSignal={marketRefresh}
            onBusyChange={setMarketBusy}
            onChanged={onMarketChanged}
            onError={onError}
          />
        </div>
      )}

      {activeTab === 'installed' && (
        <>
          {showThemeHero && (
        <section className="section">
          <div className="section-title">{tr('pluginThemeSection')}</div>
          <div className="theme-hero-card">
            <div className="theme-mini-preview" style={{ background: previewSurface }} aria-hidden="true">
              <div className="theme-mini-chrome">
                <span className="theme-mini-dot" />
                <span className="theme-mini-dot" />
                <span className="theme-mini-dot" />
              </div>
              <div className="theme-mini-body">
                <div className="theme-mini-sidebar">
                  <span className="theme-mini-pill" style={{ background: previewAccent }} />
                  <span className="theme-mini-line" />
                  <span className="theme-mini-line short" />
                </div>
                <div className="theme-mini-main">
                  <div className="theme-mini-bar" />
                  <div className="theme-mini-cta" style={{ background: previewAccent }} />
                </div>
              </div>
            </div>
            <div className="theme-hero-info">
              <div className="theme-hero-top">
                <div>
                  <div className="theme-hero-kicker">
                    <Sparkles size={12} aria-hidden="true" />
                    {tr('pluginActiveTheme')}
                  </div>
                  <div className="theme-hero-title">
                    {activeThemeObj ? locText(activeThemeObj.name, locale, activeThemeObj.id) : tr('pluginSchemeDefault')}
                  </div>
                  <div className="row-sub">
                    {safeMode ? tr('pluginThemeSafeModeHint') : tr('pluginThemeHint')}
                  </div>
                </div>
                <div className="hstack">
                  <PopupSelect
                    label={tr('pluginThemePackLabel')}
                    value={activeTheme?.theme_id || 'builtin.theme.default'}
                    options={themes.map((th) => ({
                      value: th.id,
                      label: locText(th.name, locale, th.id),
                      disabled: !!safeMode && th.id !== 'builtin.theme.default',
                    }))}
                    onChange={(id) => { if (!safeMode) void selectTheme(id) }}
                  />
                  {activeTheme && activeTheme.theme_id !== 'builtin.theme.default' && (
                    <Button icon={<Palette size={14} aria-hidden="true" />} onClick={() => setSchemeEditorOpen(true)}>
                      {tr('pluginNewScheme')}
                    </Button>
                  )}
                </div>
              </div>

              {activeTheme && activeTheme.theme_id !== 'builtin.theme.default' ? (
                <div className="theme-scheme-strip">
                  <span className="muted" style={{ fontSize: 'var(--fs-12)' }}>{tr('pluginColorSchemes')}</span>
                  <div className="theme-scheme-chips">
                    <button
                      type="button"
                      className={`plugin-cat-pill${!activeTheme.active_scheme ? ' is-active' : ''}`}
                      onClick={() => void selectTheme(activeTheme.theme_id, '')}
                    >
                      {tr('pluginSchemeDefault')}
                    </button>
                    {presetSchemes.map((s) => (
                      <button
                        key={s.id}
                        type="button"
                        className={`plugin-cat-pill${activeTheme.active_scheme === s.id ? ' is-active' : ''}`}
                        onClick={() => void selectTheme(activeTheme.theme_id, s.id)}
                      >
                        {s.seeds?.accent && <span className="plugins-scheme-dot" style={{ background: s.seeds.accent }} aria-hidden="true" />}
                        {locText(s.name, locale, s.id)}
                      </button>
                    ))}
                    {customSchemes.map((s) => (
                      <span className="hstack" style={{ gap: 2 }} key={s.id}>
                        <button
                          type="button"
                          className={`plugin-cat-pill${activeTheme.active_scheme === s.id ? ' is-active' : ''}`}
                          onClick={() => void selectTheme(activeTheme.theme_id, s.id)}
                        >
                          {s.seeds?.accent && <span className="plugins-scheme-dot" style={{ background: s.seeds.accent }} aria-hidden="true" />}
                          {s.name}
                        </button>
                        <IconButton small label={tr('pluginDeleteScheme')} icon={<Trash2 size={12} />} onClick={() => setDeleteSchemeTarget(s)} />
                      </span>
                    ))}
                  </div>
                </div>
              ) : (
                <div className="row-sub">{tr('pluginThemeEmptyHint')}</div>
              )}
            </div>
          </div>
        </section>
      )}

      {noMatches && <div className="plugins-empty">{tr('pluginSearchEmpty')}</div>}

      {filteredExternal.length > 0 && (
        <section className="section">
          <div className="section-title">
            <span>{tr('pluginExternalSection')}</span>
            <span className="section-count">{filteredExternal.length}</span>
          </div>
          <div className="list">{filteredExternal.map(renderRow)}</div>
        </section>
      )}

      {(loading || filteredBuiltins.length > 0) && (
        <section className="section">
          <div className="section-title">
            <span>{tr('pluginBuiltinSection')}</span>
            {!loading && <span className="section-count">{filteredBuiltins.length}</span>}
          </div>
          {loading ? (
            <div className="list"><div className="row plugin-row"><span className="muted">…</span></div></div>
          ) : (
            <div className="list">{filteredBuiltins.map(renderRow)}</div>
          )}
        </section>
      )}

      {settingsPanels.length > 0 && contribs?.asset_token ? (
        <section className="section" data-rg-slot="settings.plugin">
          <div className="section-title">{tr('pluginPanelsSection')}</div>
          {settingsPanels.map((panel) => (
            <PluginPanelFrame
              key={`${panel.pluginId}:${panel.id}`}
              locale={locale}
              panel={panel}
              assetToken={contribs.asset_token!}
              appearance={appearance}
            />
          ))}
        </section>
      ) : (
        <div className="rg-slot-anchor" data-rg-slot="settings.plugin" />
      )}
        </>
      )}

      {scanModal && (
        <Modal
          title={scanModal.mode === 'archive' ? tr('pluginScanArchiveTitle') : tr('pluginScanModalTitle')}
          subtitle={scanModal.report.plugin_id ? `${locText(scanModal.report.name, locale, scanModal.report.plugin_id)} · v${scanModal.report.version || '—'}` : scanModal.archivePath}
          closeLabel={tr('close')}
          onClose={() => { if (!scanBusy) setScanModal(null) }}
        >
          <div style={{ padding: 'var(--sp-4)', maxHeight: 440, overflow: 'auto' }}>
            {renderScanReportBody(scanModal.report)}
          </div>
          <div className="dialog-foot">
            <span className="muted mono" style={{ fontSize: 'var(--fs-11)' }}>
              {scanModal.report.tier ? `${scanModal.report.tier} · ${scanModal.report.trust || 'community'}` : ''}
            </span>
            <span className="hstack">
              {scanModal.mode === 'archive' ? (
                <>
                  <Button variant="ghost" disabled={scanBusy} onClick={() => setScanModal(null)}>{tr('cancel')}</Button>
                  <Button
                    variant="primary"
                    disabled={scanBusy || scanModal.report.hard_blocked}
                    onClick={() => void confirmInstallScannedArchive()}
                  >
                    {scanModal.report.hard_blocked ? tr('pluginScanBlockedBtn') : tr('pluginScanInstallConfirm')}
                  </Button>
                </>
              ) : (
                <Button variant="primary" onClick={() => setScanModal(null)}>{tr('pluginDone')}</Button>
              )}
            </span>
          </div>
        </Modal>
      )}

      {approveTarget && (
        <Modal
          title={tr('pluginApproveTitle')}
          subtitle={locText(approveTarget.name, locale, approveTarget.id)}
          closeLabel={tr('close')}
          onClose={() => { setApproveTarget(null); setApproveReport(null) }}
        >
          <div className="stack-3" style={{ padding: 'var(--sp-4)', maxHeight: 440, overflow: 'auto' }}>
            {(approveTarget.tier === 'L3' || (approveTarget.permissions ?? []).some((p) => p.name === 'ui:script')) && (
              <div className="notice notice-warn">
                <span className="notice-main">
                  <ShieldAlert size={15} className="notice-icon" aria-hidden="true" />
                  <span>{approveReport?.native_exec_notice ? locText(approveReport.native_exec_notice, locale, tr('pluginApproveL3Warn')) : tr('pluginApproveL3Warn')}</span>
                </span>
              </div>
            )}
            <RiskList locale={locale} risks={approveTarget.risks} />
            <div className="list">
              <div className="row"><div className="row-main"><div className="row-title">{tr('pluginPublisherLicense')}</div><div className="row-sub">{approveTarget.publisher || '—'} · {approveTarget.license || '—'}</div></div></div>
              {approveTarget.entry_path && (
                <div className="row"><div className="row-main"><div className="row-title">{tr('pluginEntryPath')}</div><div className="row-sub mono selectable">{approveTarget.entry_path}</div></div></div>
              )}
              {approveTarget.entry_hash && (
                <div className="row"><div className="row-main"><div className="row-title">SHA-256</div><div className="row-sub mono selectable">{approveTarget.entry_hash}</div></div></div>
              )}
              <div className="row"><div className="row-main"><div className="row-title">{tr('pluginRequestedPerms')}</div><div className="row-sub mono">{(approveTarget.permissions ?? []).length > 0 ? (approveTarget.permissions ?? []).map((p) => `${p.name} (${p.level})`).join(', ') : '—'}</div></div></div>
            </div>
            {(approveReport?.capabilities?.length ?? 0) > 0 && (
              <div className="plugin-scan-section">
                <div className="plugin-scan-section-title">{tr('pluginScanCapabilitiesSection')}</div>
                <div className="list">
                  {approveReport!.capabilities!.map((c) => (
                    <div className="row" key={c.id}>
                      <div className="row-main">
                        <div className="row-title">
                          <span className={`badge rg-p-badge${c.level === 'high' ? ' badge-warn' : ''}`}>{c.level.toUpperCase()}</span>
                          <span>{locText(c.title, locale, c.id)}</span>
                        </div>
                        <div className="row-sub">{locText(c.summary, locale, '')}</div>
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}
            <label className="hstack" style={{ cursor: 'pointer' }}>
              <input type="checkbox" checked={approveChecked} onChange={(e) => setApproveChecked(e.target.checked)} />
              <span>{tr('pluginApproveCheckbox')}</span>
            </label>
          </div>
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" onClick={() => { setApproveTarget(null); setApproveReport(null) }}>{tr('cancel')}</Button>
              <Button variant="primary" disabled={!approveChecked} onClick={() => void confirmApprove()}>
                {tr('pluginApproveConfirm')}
              </Button>
            </span>
          </div>
        </Modal>
      )}

      {settingsTarget && settingsTarget.settings && (
        <Modal
          title={locText(settingsTarget.name, locale, settingsTarget.id)}
          subtitle={tr('pluginGlobalSettings')}
          closeLabel={tr('close')}
          onClose={() => setSettingsTarget(null)}
        >
          <div style={{ padding: 'var(--sp-4)' }}>
            <SchemaForm
              locale={locale}
              schema={settingsTarget.settings}
              values={settingsValues}
              scopeFilter="app"
              onChange={(next) => void savePluginSettings(next)}
            />
          </div>
          <div className="dialog-foot">
            <span />
            <Button variant="primary" onClick={() => setSettingsTarget(null)}>{tr('pluginDone')}</Button>
          </div>
        </Modal>
      )}

      {disableTarget && (
        <Modal
          title={tr('pluginDisableInUseTitle')}
          subtitle={locText(disableTarget.name, locale, disableTarget.id)}
          closeLabel={tr('close')}
          onClose={() => setDisableTarget(null)}
        >
          <div style={{ padding: 'var(--sp-4)', fontSize: 'var(--fs-13)', color: 'var(--text-2)' }}>
            {tr('pluginDisableInUseBody')}
          </div>
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" onClick={() => setDisableTarget(null)}>{tr('cancel')}</Button>
              <Button
                variant="danger"
                onClick={() => {
                  const target = disableTarget
                  setDisableTarget(null)
                  void togglePlugin(target, false, true)
                }}
              >
                {tr('pluginDisable')}
              </Button>
            </span>
          </div>
        </Modal>
      )}

      {removeTarget && (
        <Modal
          title={tr('pluginRemove')}
          subtitle={locText(removeTarget.name, locale, removeTarget.id)}
          closeLabel={tr('close')}
          onClose={() => setRemoveTarget(null)}
        >
          <div style={{ padding: 'var(--sp-4)', fontSize: 'var(--fs-13)', color: 'var(--text-2)' }}>
            <span className="mono">{removeTarget.id}@{removeTarget.version}</span>
          </div>
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" onClick={() => setRemoveTarget(null)}>{tr('cancel')}</Button>
              <Button
                variant="danger"
                onClick={() => {
                  const target = removeTarget
                  setRemoveTarget(null)
                  void removePlugin(target)
                }}
              >
                {tr('pluginRemove')}
              </Button>
            </span>
          </div>
        </Modal>
      )}

      {deleteSchemeTarget && (
        <Modal
          title={tr('pluginDeleteScheme')}
          subtitle={deleteSchemeTarget.name}
          closeLabel={tr('close')}
          onClose={() => setDeleteSchemeTarget(null)}
        >
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" onClick={() => setDeleteSchemeTarget(null)}>{tr('cancel')}</Button>
              <Button
                variant="danger"
                onClick={() => {
                  const target = deleteSchemeTarget
                  setDeleteSchemeTarget(null)
                  void deleteScheme(target.id)
                }}
              >
                {tr('pluginDeleteScheme')}
              </Button>
            </span>
          </div>
        </Modal>
      )}

      {logTarget && (
        <Modal
          title={tr('pluginLogTitle', { id: logTarget.id })}
          closeLabel={tr('close')}
          onClose={() => setLogTarget(null)}
        >
          <pre className="mono selectable" style={{ padding: 'var(--sp-4)', maxHeight: 360, overflow: 'auto', margin: 0, whiteSpace: 'pre-wrap', wordBreak: 'break-word' }}>
            {logTarget.text}
          </pre>
        </Modal>
      )}

      {schemeEditorOpen && (
        <Modal
          title={tr('pluginSchemeModalTitle')}
          closeLabel={tr('close')}
          onClose={() => setSchemeEditorOpen(false)}
        >
          <div className="stack-3" style={{ padding: 'var(--sp-4)' }}>
            <label className="stack-1">
              <span>{tr('pluginSchemeName')}</span>
              <input className="input rg-p-input" value={schemeName} onChange={(e) => setSchemeName(e.target.value)} placeholder={tr('pluginSchemePlaceholder')} />
            </label>
            <label className="hstack">
              <span>{tr('pluginAccentSeed')}</span>
              <input type="color" value={seedAccent} onChange={(e) => setSeedAccent(e.target.value)} />
              <span className="mono">{seedAccent}</span>
            </label>
            <label className="stack-1">
              <span>{tr('pluginSurfaceSeed')}</span>
              <input className="input rg-p-input mono" value={seedSurface} onChange={(e) => setSeedSurface(e.target.value)} placeholder="#1d1e23" />
            </label>
          </div>
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" onClick={() => setSchemeEditorOpen(false)}>{tr('cancel')}</Button>
              <Button variant="primary" disabled={!schemeName.trim()} onClick={() => void saveScheme()}>{tr('save')}</Button>
            </span>
          </div>
        </Modal>
      )}
    </div>
  )
}
