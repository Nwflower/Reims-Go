import {
  Activity, BadgeCheck, Binary, Clipboard, Code2, Files, Globe,
  Keyboard, Monitor, PanelsTopLeft, Search, ShieldCheck, Users,
} from 'lucide-react'
import React from 'react'
import '../i18n/domains/plugins.gen'
import { I18nKey, t } from '../i18n'
import { Locale } from '../types'
import { Tip } from '../ui/controls'

export { PluginAppIcon, resolvePluginVisual, type PluginVisual, type PluginVisualSource } from './PluginAppIcon'

/** Publisher + trust-tier mark shared by Installed rows and Market cards. */
export const PluginTrustBadge: React.FC<{
  locale: Locale
  trust: string
  publisher?: string
}> = ({ locale, trust, publisher }) => {
  const tr = (k: I18nKey) => t(locale, k)
  const meta = trust === 'official'
    ? { cls: 'is-official', icon: <BadgeCheck size={13} aria-hidden="true" />, label: tr('pluginTrustOfficial') }
    : trust === 'verified'
      ? { cls: 'is-verified', icon: <ShieldCheck size={13} aria-hidden="true" />, label: tr('pluginTrustVerified') }
      : trust === 'dev'
        ? { cls: 'is-dev', icon: <Code2 size={13} aria-hidden="true" />, label: tr('pluginTrustDev') }
        : { cls: 'is-community', icon: <Users size={13} aria-hidden="true" />, label: tr('pluginTrustCommunity') }
  return (
    <Tip label={meta.label}>
      <span className={`plugin-trust ${meta.cls}`} tabIndex={0}>
        {meta.icon}
        <span className="plugin-trust-name">{publisher || meta.label}</span>
      </span>
    </Tip>
  )
}

/** Search input with leading magnifying glass, shared by Installed and Market. */
export const PluginSearchInput: React.FC<{
  value: string
  onChange: (value: string) => void
  placeholder: string
  wide?: boolean
}> = ({ value, onChange, placeholder, wide }) => (
  <div className={`plugin-search-wrap${wide ? ' is-wide' : ''}`}>
    <Search size={13} className="plugin-search-icon" aria-hidden="true" />
    <input
      type="search"
      className="input rg-p-input plugin-search"
      aria-label={placeholder}
      placeholder={placeholder}
      value={value}
      onChange={(e) => onChange(e.target.value)}
    />
  </div>
)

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
