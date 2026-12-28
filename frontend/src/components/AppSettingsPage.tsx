import React, { useEffect, useState } from 'react'
import '../i18n/domains/plugins.gen'
import '../i18n/domains/settings.gen'
import { getLocaleOptions, I18nKey, t } from '../i18n'
import { findOptimization, optBadgeClass, optStatusLabel } from '../lib/optimizations'
import type { ThemeMode } from '../lib/useAppearance'
import { hostCapabilities } from '../lib/hostCapabilities'
import { vmRefKey } from '../lib/vmRef'
import { AppState, Locale, ResolvedLocalePack, Task } from '../types'
import { Button } from '../ui/controls'
import { ConfirmDialog } from '../ui/dialog'
import { PopupSelect, Segmented, Switch } from '../ui/settings'
import { api } from '../wails'
import { HotkeySettingRow } from './appSettings/HotkeySettingRow'
import { HypervisorSettingsSection } from './appSettings/HypervisorSettingsSection'
import { NetworkSettingsSection } from './appSettings/NetworkSettingsSection'

type SettingsTab = 'general' | 'network' | 'advanced' | 'about'

interface Props {
  state: AppState
  locale: Locale
  locales?: ResolvedLocalePack[]
  tasks?: Task[]
  themeMode: ThemeMode
  canLight?: boolean
  canDark?: boolean
  /** Plugin views declared for this page. */
  pluginViews?: { id: string; title: string; badge?: string; onOpen: () => void }[]
  initialTab?: SettingsTab
  aboutContent?: React.ReactNode
  updateDot?: boolean
  onThemeMode: (mode: ThemeMode) => void
  onSetLocale: (l: Locale) => void
  onRefresh: () => void
  onToast?: (title: string) => void
  onError: (title: string, e: unknown) => void
  onOpenPlugins?: () => void
  onOpenTroubleshoot?: () => void
  onOpenHost?: () => void
}

export const AppSettingsPage: React.FC<Props> = ({
  state,
  locale,
  locales,
  tasks,
  themeMode,
  canLight = true,
  canDark = true,
  pluginViews = [],
  initialTab = 'general',
  aboutContent,
  updateDot = false,
  onThemeMode,
  onSetLocale,
  onRefresh,
  onToast,
  onError,
  onOpenPlugins,
  onOpenTroubleshoot,
  onOpenHost,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { host, config, optimizations } = state

  const [activeTab, setActiveTab] = useState<SettingsTab>(initialTab)
  useEffect(() => {
    setActiveTab(initialTab)
  }, [initialTab])
  const [hotkeyBusy, setHotkeyBusy] = useState(false)
  const [migrationTarget, setMigrationTarget] = useState('')
  const [dataRootAction, setDataRootAction] = useState<'' | 'choose' | 'migrate'>('')
  const [vmsDir, setVmsDir] = useState<{ root: string; custom: string } | null>(null)
  const [vmsDirAction, setVmsDirAction] = useState('')
  const [vmsDirMigrate, setVmsDirMigrate] = useState(true)
  const [vmsDirTarget, setVmsDirTarget] = useState('')

  useEffect(() => {
    let alive = true
    api.GetVMsDir().then((res) => {
      if (alive && res) setVmsDir({ root: res[0], custom: res[1] })
    }).catch(() => {})
    return () => { alive = false }
  }, [config.data_root])

  const caps = hostCapabilities(host)
  const pcoreOpt = findOptimization(optimizations, 'pcore_pin')
  const missingFontScript = state.missing_font_hint || ''
  const migrating = dataRootAction === 'migrate'
    || Boolean(tasks?.some((task) => task.kind === 'data-root-migrate' && task.status === 'running'))
  const blockingVM = state.vms?.find((vm) => vm.state !== 'stopped' || state.transitions?.[vmRefKey(vm)])

  const guard = (fn: () => Promise<unknown>) => async () => {
    try {
      await fn()
      onRefresh()
    } catch (e) {
      onError(tr('failGeneric'), e)
    }
  }

  const pickDataRoot = (action: 'choose' | 'migrate') => guard(async () => {
    setDataRootAction(action)
    try {
      const dir = await api.PickDirectory(tr(action === 'choose' ? 'dataRootSwitchAction' : 'dataRootMigrationPick'))
      if (!dir) return
      if (action === 'migrate') setMigrationTarget(dir)
      else await api.SetDataRoot(dir)
    } finally {
      setDataRootAction('')
    }
  })

  const migrateDataRoot = async () => {
    setDataRootAction('migrate')
    setMigrationTarget('')
    try {
      await api.MigrateDataRoot(migrationTarget)
      onToast?.(tr('dataRootMigrationDone'))
    } catch (e) {
      onError(tr('dataRootMigrationTitle'), e)
    } finally {
      setDataRootAction('')
      onRefresh()
    }
  }

  const vmsTr = (zh: string, en: string) => (locale === 'zh-CN' ? zh : en)
  const pickVMsDir = () => guard(async () => {
    setVmsDirAction('pick')
    try {
      const dir = await api.PickDirectory(vmsTr('选择虚拟机存放目录', 'Choose VM folder'))
      if (dir) setVmsDirTarget(dir)
    } finally {
      setVmsDirAction('')
    }
  })

  const applyVMsDir = () => guard(async () => {
    setVmsDirAction('apply')
    try {
      await api.SetVMsDir(vmsDirTarget, vmsDirMigrate)
      const res = await api.GetVMsDir()
      if (res) setVmsDir({ root: res[0], custom: res[1] })
      setVmsDirTarget('')
      onToast?.(vmsTr('虚拟机存放位置已更新', 'VM folder updated'))
    } finally {
      setVmsDirAction('')
      onRefresh()
    }
  })

  const resetVMsDir = () => guard(async () => {
    setVmsDirAction('reset')
    try {
      await api.SetVMsDir('', false)
      const res = await api.GetVMsDir()
      if (res) setVmsDir({ root: res[0], custom: res[1] })
      onToast?.(vmsTr('虚拟机存放位置已恢复默认', 'VM folder reset to default'))
    } finally {
      setVmsDirAction('')
      onRefresh()
    }
  })

  return (
    <div className="page rg-p-settings">
      <header className="page-head settings-page-head">
        <div className="page-title"><h1>{tr('sidebarSettings')}</h1></div>
        <div className="actions">
          <Segmented<SettingsTab>
            label={tr('sidebarSettings')}
            value={activeTab}
            onChange={setActiveTab}
            options={[
              { value: 'general', label: tr('settingsGeneral') },
              { value: 'network', label: tr('catNetwork') },
              { value: 'advanced', label: tr('catAdvanced') },
              ...(aboutContent ? [{ value: 'about' as const, label: updateDot ? `${tr('settingsTabAbout')} •` : tr('settingsTabAbout') }] : []),
            ]}
          />
        </div>
      </header>

      {activeTab === 'general' && (
        <>
          <section className="section">
            <div className="section-title">
              <span>{tr('settingsAppearance')}</span>
              {onOpenPlugins && (
                <Button variant="ghost" onClick={onOpenPlugins}>{tr('pluginThemeSection')}</Button>
              )}
            </div>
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

          <section className="section">
            <div className="section-title">{tr('settingsWindowHotkeySection')}</div>
            <div className="list">
              {caps.tray && <div className="row">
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
              </div>}
              {caps.fullscreen_hotkey && <HotkeySettingRow
                config={config}
                locale={locale}
                onBusyChange={setHotkeyBusy}
                onRefresh={onRefresh}
                onError={onError}
              />}
              <div className="row">
                <div className="row-main">
                  <div className="row-title">{tr('agentTakeoverPauseTitle')}</div>
                  <div className="row-sub">{tr('agentTakeoverPauseDesc')}</div>
                </div>
                <div className="row-right">
                  <PopupSelect<string>
                    label={tr('agentTakeoverPauseTitle')}
                    value={String(config.agent_takeover_pause_sec ?? 3)}
                    onChange={(v) => guard(() => api.SetAgentTakeoverPauseSec(Number(v)))()}
                    options={[
                      { value: '0', label: tr('agentTakeoverPauseManual') },
                      { value: '3', label: tr('agentTakeoverPauseSeconds', { seconds: 3 }) },
                      { value: '5', label: tr('agentTakeoverPauseSeconds', { seconds: 5 }) },
                      { value: '10', label: tr('agentTakeoverPauseSeconds', { seconds: 10 }) },
                      { value: '30', label: tr('agentTakeoverPauseSeconds', { seconds: 30 }) },
                    ]}
                  />
                </div>
              </div>
            </div>
          </section>

          <section className="section">
            <div className="section-title">{tr('hostDataRoot')}</div>
            <div className="list">
              <div className="row data-root-row">
                <div className="row-main">
                  <div className="row-title">{tr('hostDataRoot')}</div>
                  <div className="row-sub mono path-text" title={config.data_root}>{config.data_root}</div>
                  <div className="row-sub" id="data-root-actions-hint">{tr('dataRootMigrationSub')}</div>
                  {blockingVM && (
                    <div className="row-sub warn-text">{tr('dataRootMigrationStop', { name: blockingVM.name })}</div>
                  )}
                </div>
                <div className="row-right data-root-actions">
                  <Button
                    busy={dataRootAction === 'choose'}
                    disabled={hotkeyBusy || migrating || !!dataRootAction}
                    aria-describedby="data-root-actions-hint"
                    onClick={pickDataRoot('choose')}
                  >
                    {tr('dataRootSwitchAction')}
                  </Button>
                  <Button
                    busy={migrating}
                    disabled={hotkeyBusy || !!dataRootAction || !!blockingVM || migrating}
                    aria-describedby="data-root-actions-hint"
                    onClick={pickDataRoot('migrate')}
                  >
                    {tr('dataRootMigrationAction')}
                  </Button>
                </div>
              </div>
            </div>
          </section>

          <section className="section">
            <div className="section-title">{vmsTr('虚拟机存放位置', 'VM storage location')}</div>
            <div className="list">
              <div className="row data-root-row">
                <div className="row-main">
                  <div className="row-title">{vmsTr('新建虚拟机目录', 'New VM directory')}</div>
                  <div className="row-sub mono path-text" title={vmsDir?.root}>{vmsDir?.root || vmsTr('读取中…', 'Loading…')}</div>
                  <div className="row-sub">{vmsTr('Linux / Windows / Android / iOS 虚拟机都创建在此位置；已创建的虚拟机也可单独迁移。', 'Linux / Windows / Android / iOS VMs are created here; existing VMs can also be moved individually.')}</div>
                  {vmsDirTarget && (
                    <div className="row-sub mono path-text" title={vmsDirTarget}>{vmsTr('目标：', 'Target: ')}{vmsDirTarget}</div>
                  )}
                </div>
                <div className="row-right data-root-actions">
                  <Button busy={vmsDirAction === 'pick'} disabled={!!vmsDirAction} onClick={pickVMsDir}>
                    {vmsTr('选择目录…', 'Choose…')}
                  </Button>
                  {vmsDir?.custom && (
                    <Button variant="secondary" busy={vmsDirAction === 'reset'} disabled={!!vmsDirAction} onClick={resetVMsDir}>
                      {vmsTr('恢复默认', 'Reset')}
                    </Button>
                  )}
                </div>
              </div>
              {vmsDirTarget && (
                <div className="row">
                  <div className="row-main">
                    <label className="row-title" style={{ display: 'flex', gap: 8, alignItems: 'center', cursor: 'pointer' }}>
                      <input type="checkbox" checked={vmsDirMigrate} onChange={(e) => setVmsDirMigrate(e.target.checked)} />
                      {vmsTr('同时迁移所有已创建的虚拟机到新位置', 'Also move all existing VMs to the new location')}
                    </label>
                    <div className="row-sub">{vmsTr('迁移前会自动检查虚拟机已关机；运行中的虚拟机需先停止。', 'Running VMs are checked before moving; stop them first.')}</div>
                  </div>
                  <div className="row-right data-root-actions">
                    <Button variant="secondary" disabled={!!vmsDirAction} onClick={() => setVmsDirTarget('')}>{tr('cancel')}</Button>
                    <Button variant="primary" busy={vmsDirAction === 'apply'} disabled={!!vmsDirAction} onClick={applyVMsDir}>
                      {vmsTr('应用位置', 'Apply location')}
                    </Button>
                  </div>
                </div>
              )}
            </div>
          </section>
        </>
      )}

      {activeTab === 'network' && (
        <NetworkSettingsSection
          config={config}
          locale={locale}
          onRefresh={onRefresh}
          onError={onError}
        />
      )}

      {activeTab === 'advanced' && (
        <>
          {caps.performance_cores && <section className="section">
            <div className="section-title">{tr('groupPerformance')}</div>
            <div className="list">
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
            </div>
          </section>}

          {caps.hypervisor_boot && <HypervisorSettingsSection
            state={state}
            locale={locale}
            tasks={tasks}
            onOpenHost={onOpenHost}
            onRefresh={onRefresh}
            onToast={onToast}
            onError={onError}
          />}

          {pluginViews.length > 0 && (
            <section className="section">
              <div className="section-title">{tr('sidebarPlugins')}</div>
              <div className="list">
                {pluginViews.map((view) => (
                  <div className="row" key={view.id}>
                    <div className="row-main">
                      <div className="row-title">
                        {view.title}
                        {view.badge && <span className="badge rg-p-badge badge-idle">{view.badge}</span>}
                      </div>
                    </div>
                    <div className="row-right">
                      <Button aria-label={`${tr('open')} ${view.title}`} onClick={view.onOpen}>{tr('open')}</Button>
                    </div>
                  </div>
                ))}
              </div>
            </section>
          )}

          {onOpenTroubleshoot && (
            <section className="section">
              <div className="section-title">{tr('sidebarSystem')}</div>
              <div className="list">
                <div className="row">
                  <div className="row-main">
                    <div className="row-title">{tr('troubleshootTitle')}</div>
                    <div className="row-sub">{tr('settingsTroubleshootSub')}</div>
                  </div>
                  <div className="row-right">
                    <Button variant="secondary" onClick={onOpenTroubleshoot}>{tr('open')}</Button>
                  </div>
                </div>
              </div>
            </section>
          )}
        </>
      )}

      {activeTab === 'about' && aboutContent}

      {migrationTarget && (
        <ConfirmDialog
          title={tr('dataRootMigrationTitle')}
          description={tr('dataRootMigrationConfirm')}
          cancelLabel={tr('cancel')}
          confirmLabel={tr('dataRootMigrationAction')}
          tone="neutral"
          onCancel={() => setMigrationTarget('')}
          onConfirm={() => void migrateDataRoot()}
        >
          <p className="dialog-desc mono selectable">{migrationTarget}</p>
        </ConfirmDialog>
      )}
    </div>
  )
}
