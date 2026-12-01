import React from 'react'
import { PowerOff } from 'lucide-react'
import '../i18n/domains/settings.gen'
import { getLocaleOptions, I18nKey, t } from '../i18n'
import { findOptimization, optBadgeClass, optStatusLabel } from '../lib/optimizations'
import { AppState, Locale, ResolvedLocalePack } from '../types'
import { Button } from '../ui/controls'
import { PopupSelect, Segmented, Switch } from '../ui/settings'
import { api } from '../wails'

export type ThemeMode = 'light' | 'dark' | 'system'

interface Props {
  state: AppState
  locale: Locale
  locales?: ResolvedLocalePack[]
  themeMode: ThemeMode
  canLight?: boolean
  canDark?: boolean
  onThemeMode: (mode: ThemeMode) => void
  onSetLocale: (l: Locale) => void
  onRefresh: () => void
  onError: (title: string, e: unknown) => void
}

export const AppSettingsPage: React.FC<Props> = ({
  state, locale, locales, themeMode, canLight = true, canDark = true, onThemeMode, onSetLocale, onRefresh, onError,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { host, config, optimizations } = state
  const quitMode = state.quit_mode

  const pcoreOpt = findOptimization(optimizations, 'pcore_pin')
  const missingFontScript = state.missing_font_hint || ''
  const memSpecLabel = host.memory_spec?.speed_mhz
    ? `${host.memory_spec.speed_mhz} MHz${host.memory_spec.type_name ? ` ${host.memory_spec.type_name}` : ''}`
    : ''

  const guard = (fn: () => Promise<unknown>) => async () => {
    try {
      await fn()
      onRefresh()
    } catch (e) {
      onError(tr('failGeneric'), e)
    }
  }

  const pickDataRoot = guard(async () => {
    const dir = await api.PickDirectory(tr('hostDataRoot'))
    if (dir) await api.SetDataRoot(dir)
  })

  const forceQuit = async () => {
    try {
      await api.ForceQuitApp()
    } catch (e) {
      onError(tr('quitFailed'), e)
    }
  }

  return (
    <div className="page rg-p-settings">
      <header className="page-head">
        <div className="page-title"><h1>{tr('sidebarSettings')}</h1></div>
      </header>

      <section className="section">
        <div className="section-title">{tr('settingsGeneral')}</div>
        <div className="list">
          <div className="row">
            <div className="row-main">
              <div className="row-title">{tr('hostDataRoot')}</div>
              <div className="row-sub mono">{config.data_root}</div>
            </div>
            <div className="row-right"><Button onClick={pickDataRoot}>{tr('choose')}</Button></div>
          </div>
          <div className="row">
            <div className="row-main">
              <div className="row-title">
                {tr('autoPinPCores')}
                <span className={`badge rg-p-badge ${optBadgeClass(pcoreOpt?.status)}`}>
                  {optStatusLabel(locale, pcoreOpt?.status)}
                </span>
              </div>
              <div className="row-sub">
                {pcoreOpt?.supported
                  ? tr('optPCoreSub', { detail: pcoreOpt.detail ?? `${host.p_core_count}P+${host.e_core_count}E` })
                  : tr('optPCoreUnavailable')}
              </div>
            </div>
            <div className="row-right">
              <Switch
                label={tr('autoPinPCores')}
                disabled={!pcoreOpt?.supported}
                checked={!!pcoreOpt?.supported && config.auto_pin_pcores}
                onChange={(checked) => guard(() => api.SetAutoPinPCores(checked))()}
              />
            </div>
          </div>
          <div className="row">
            <div className="row-main">
              <div className="row-title">{tr('syncHostMemorySMBIOS')}</div>
              <div className="row-sub">
                {memSpecLabel
                  ? tr('syncHostMemorySMBIOSSub', { spec: memSpecLabel })
                  : tr('syncHostMemorySMBIOSUnavailable')}
              </div>
            </div>
            <div className="row-right">
              <Switch
                label={tr('syncHostMemorySMBIOS')}
                disabled={!memSpecLabel}
                checked={!!memSpecLabel && !!config.sync_host_memory_smbios}
                onChange={(checked) => guard(() => api.SetSyncHostMemorySMBIOS(checked))()}
              />
            </div>
          </div>
          <div className="row">
            <div className="row-main">
              <div className="row-title">{tr('minimizeToTray')}</div>
              <div className="row-sub">{tr('minimizeToTraySub')}</div>
            </div>
            <div className="row-right">
              <Switch
                label={tr('minimizeToTray')}
                checked={config.minimize_to_tray !== false}
                onChange={(checked) => guard(() => api.SetMinimizeToTray(checked))()}
              />
            </div>
          </div>
          <div className="row">
            <div className="row-main">
              <div className="row-title">{tr('forceQuitAppTitle')}</div>
              <div className="row-sub">{tr('forceQuitAppSub')}</div>
            </div>
            <div className="row-right">
              <Button variant="danger" onClick={forceQuit} busy={quitMode === 'force'} icon={<PowerOff size={14} aria-hidden="true" />}>
                {tr(quitMode === 'force' ? 'forceQuitInProgress' : 'forceQuitAppButton')}
              </Button>
            </div>
          </div>
        </div>
      </section>

      <section className="section">
        <div className="section-title">{tr('settingsAppearance')}</div>
        <div className="list">
          <div className="row">
            <div className="row-main">
              <div className="row-title">{tr('themeLabel')}</div>
              {(!canDark || !canLight) && (
                <div className="row-sub">{tr(!canDark ? 'themePluginDarkDisabled' : 'themePluginLightDisabled')}</div>
              )}
            </div>
            <div className="row-right">
              <Segmented
                label={tr('themeLabel')}
                value={themeMode}
                onChange={onThemeMode}
                options={[
                  { value: 'light', label: tr('themeLight'), disabled: !canLight },
                  { value: 'dark', label: tr('themeDark'), disabled: !canDark },
                  { value: 'system', label: tr('themeSystem'), disabled: !canLight || !canDark },
                ]}
              />
            </div>
          </div>
          <div className="row">
            <div className="row-main">
              <div className="row-title">{tr('language')}</div>
              <div className="row-sub">{tr('languageSub')}</div>
              {missingFontScript && (
                <div className="row-sub warn-text">{tr('fontMissingFoDHint', { script: missingFontScript })}</div>
              )}
            </div>
            <div className="row-right">
              <PopupSelect
                label={tr('language')}
                value={config.locale || 'auto'}
                onChange={onSetLocale}
                options={getLocaleOptions(locales, locale, state.detected_locale)}
              />
            </div>
          </div>
        </div>
      </section>
    </div>
  )
}
