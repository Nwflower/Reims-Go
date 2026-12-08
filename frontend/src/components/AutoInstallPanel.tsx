import { Copy, Pause, Play, RotateCw, Square } from 'lucide-react'
import React, { useEffect, useState } from 'react'
import { I18nKey, t } from '../i18n'
import { AutoInstallDraftFields, defaultAutoInstallDraft, getAutoInstallFieldErrors, validateAutoInstallCredentials } from '../lib/autoInstallDraft'
import { AutoInstallerProviderView, AutoInstallStartRequest, AutoInstallStatus, Locale } from '../types'
import { Button } from '../ui/controls'
import { Segmented, SetGroup, SetRow, Switch } from '../ui/settings'
import { api } from '../wails'
import { AppleSLAConfirmDialog } from './AppleSLAConfirmDialog'

interface OCRRowProps {
  locale: Locale
  provider?: AutoInstallerProviderView
  guestLang: string
  onError?: (title: string, err: unknown) => void
}

export const AutoInstallOCRStatusRow: React.FC<OCRRowProps> = ({
  locale, provider, guestLang, onError,
}) => {
  const tr = (k: I18nKey, vars?: Record<string, string | number>) => t(locale, k, vars)
  const [ocrStatus, setOcrStatus] = useState<{ ready: boolean; backend: string; canDownload: boolean } | null>(null)
  const [downloadingOCR, setDownloadingOCR] = useState(false)

  useEffect(() => {
    if (!provider) {
      setOcrStatus(null)
      return
    }
    let alive = true
    api.PreflightAutoInstall(provider.plugin_id, '', '', guestLang || 'zh-Hans:0')
      .then((res) => {
        if (!alive) return
        const ocr = (res?.ocr ?? {}) as { active_backend?: string; needs_rapidocr_download?: boolean; needs_rapidocr_import?: boolean }
        const ready = typeof res?.ready === 'boolean'
          ? res.ready
          : (ocr.active_backend !== 'missing' && !ocr.needs_rapidocr_download && !ocr.needs_rapidocr_import)
        setOcrStatus({
          ready,
          backend: ocr.active_backend || 'winocr',
          canDownload: res?.can_download_ocr === true,
        })
      })
      .catch((err) => {
        if (alive) console.warn('[autoinstall] preflight probe failed:', err)
      })
    return () => { alive = false }
  }, [provider?.plugin_id, guestLang])

  const downloadOCR = async () => {
    if (!provider) return
    setDownloadingOCR(true)
    try {
      await api.DownloadAutoInstallOCR(provider.plugin_id, '')
      const res = await api.PreflightAutoInstall(provider.plugin_id, '', '', guestLang || 'zh-Hans:0')
      const ocr = (res?.ocr ?? {}) as { active_backend?: string; needs_rapidocr_download?: boolean; needs_rapidocr_import?: boolean }
      const ready = typeof res?.ready === 'boolean'
        ? res.ready
        : (ocr.active_backend !== 'missing' && !ocr.needs_rapidocr_download && !ocr.needs_rapidocr_import)
      setOcrStatus({
        ready,
        backend: ocr.active_backend || 'rapidocr',
        canDownload: res?.can_download_ocr === true,
      })
    } catch (err) {
      if (onError) onError(tr('autoInstallDownloadOCR'), err)
      else console.warn('[autoinstall] download OCR failed:', err)
    } finally {
      setDownloadingOCR(false)
    }
  }

  if (!provider || !ocrStatus) return null
  return (
    <SetRow
      title={
        ocrStatus.ready
          ? tr('autoInstallOCRReady', { backend: ocrStatus.backend })
          : tr(ocrStatus.canDownload ? 'autoInstallOCRMissing' : 'autoInstallOCRMissingInstallPack')
      }
      control={!ocrStatus.ready && ocrStatus.canDownload ? (
        <Button disabled={downloadingOCR} onClick={() => void downloadOCR()}>
          {tr('autoInstallDownloadOCR')}
        </Button>
      ) : undefined}
    />
  )
}

interface FieldsProps {
  locale: Locale
  provider?: AutoInstallerProviderView
  showPluginFields?: boolean
  showOCRRow?: boolean
  showGuestToolsOption?: boolean
  guestLang: string
  draft: AutoInstallDraftFields
  onChange: (next: AutoInstallDraftFields) => void
  onError?: (title: string, err: unknown) => void
}

export const AutoInstallPreflightFields: React.FC<FieldsProps> = ({
  locale, provider, showPluginFields = true, showOCRRow = true, showGuestToolsOption = false, guestLang, draft, onChange, onError,
}) => {
  const tr = (k: I18nKey, vars?: Record<string, string | number>) => t(locale, k, vars)
  const pluginActive = !!provider && showPluginFields
  const set = (patch: Partial<AutoInstallDraftFields>) => onChange({ ...draft, ...patch })
  const fieldErrors = getAutoInstallFieldErrors(draft)

  return (
    <>
      {pluginActive && showOCRRow && (
        <AutoInstallOCRStatusRow locale={locale} provider={provider} guestLang={guestLang} onError={onError} />
      )}
      <SetRow
        title={tr('autoInstallFullName')}
        error={fieldErrors.fullName ? tr(fieldErrors.fullName) : undefined}
        control={
          <input
            className="input rg-p-input"
            aria-label={tr('autoInstallFullName')}
            value={draft.fullName}
            onChange={(e) => set({ fullName: e.target.value })}
            spellCheck={false}
          />
        }
      />
      <SetRow
        title={tr('autoInstallAccountName')}
        error={fieldErrors.accountName ? tr(fieldErrors.accountName) : undefined}
        control={
          <input
            className="input rg-p-input"
            aria-label={tr('autoInstallAccountName')}
            value={draft.accountName}
            onChange={(e) => set({ accountName: e.target.value.toLowerCase() })}
            spellCheck={false}
          />
        }
      />
      <SetRow
        title={tr('autoInstallPassword')}
        error={fieldErrors.password ? tr(fieldErrors.password) : undefined}
        control={
          <input
            type="password"
            className="input rg-p-input"
            aria-label={tr('autoInstallPassword')}
            value={draft.password}
            onChange={(e) => set({ password: e.target.value })}
            autoComplete="new-password"
          />
        }
      />
      <SetRow
        title={tr('autoInstallAppearance')}
        control={
          <Segmented
            label={tr('autoInstallAppearance')}
            value={draft.appearance}
            onChange={(appearance) => set({ appearance })}
            options={[
              { value: 'auto' as const, label: tr('autoInstallAppearanceAuto') },
              { value: 'light' as const, label: tr('autoInstallAppearanceLight') },
              { value: 'dark' as const, label: tr('autoInstallAppearanceDark') },
            ]}
          />
        }
      />
      {showGuestToolsOption && (
        <SetRow
          title={tr('provisionInstallGuestTools')}
          control={
            <Switch
              label={tr('provisionInstallGuestTools')}
              checked={draft.installGuestTools}
              onChange={(installGuestTools) => set({ installGuestTools })}
            />
          }
        />
      )}
      {pluginActive && (
        <SetRow
          title={tr('autoInstallSaveUnlock')}
          desc={tr('autoInstallFileVaultNote')}
          control={
            <Switch
              label={tr('autoInstallSaveUnlock')}
              checked={draft.saveUnlockCredential}
              onChange={(saveUnlockCredential) => set({ saveUnlockCredential })}
            />
          }
        />
      )}
    </>
  )
}

interface VMCardProps {
  locale: Locale
  provider: AutoInstallerProviderView
  driverID: string
  vmName: string
  guestLang: string
  sessionRefreshKey?: string
  onCopy: (text: string) => void
  onError: (title: string, err: unknown) => void
  onToast: (title: string) => void
}

export const VMAutoInstallPanel: React.FC<VMCardProps> = ({
  locale, provider, driverID, vmName, guestLang, sessionRefreshKey = '', onCopy, onError, onToast,
}) => {
  const tr = (k: I18nKey, vars?: Record<string, string | number>) => t(locale, k, vars)
  const [status, setStatus] = useState<AutoInstallStatus | null>(null)
  const [expanded, setExpanded] = useState(false)
  const [busy, setBusy] = useState(false)
  const [slaConfirmOpen, setSlaConfirmOpen] = useState(false)
  const [draft, setDraft] = useState<AutoInstallDraftFields>(() => defaultAutoInstallDraft())

  const refreshStatus = async (isAlive?: () => boolean) => {
    try {
      const st = await api.GetAutoInstallStatus(provider.plugin_id, driverID, vmName)
      if (isAlive && !isAlive()) return
      setStatus(st)
    } catch (err) {
      if (!isAlive || isAlive()) console.warn('[autoinstall] status refresh failed:', err)
    }
  }

  useEffect(() => {
    setStatus(null)
    setSlaConfirmOpen(false)
  }, [provider.plugin_id, driverID, vmName])

  const active = status?.status === 'running' || status?.status === 'paused_for_user'
  const paused = status?.status === 'paused_for_user'

  useEffect(() => {
    let alive = true
    const check = () => alive
    void refreshStatus(check)
    return () => {
      alive = false
    }
  }, [provider.plugin_id, driverID, vmName, sessionRefreshKey])

  useEffect(() => {
    if (!active) return
    let alive = true
    const check = () => alive
    const id = window.setInterval(() => { void refreshStatus(check) }, 4000)
    return () => {
      alive = false
      window.clearInterval(id)
    }
  }, [active, provider.plugin_id, driverID, vmName])

  const credentialsValid = validateAutoInstallCredentials(draft)

  const requestStart = () => {
    if (busy) return
    if (!credentialsValid) {
      if (!expanded) setExpanded(true)
      return
    }
    setSlaConfirmOpen(true)
  }

  const confirmStart = async () => {
    setSlaConfirmOpen(false)
    if (busy || !credentialsValid) return
    setBusy(true)
    try {
      const fullMode = draft.enabled
      const req: AutoInstallStartRequest = {
        plugin_id: provider.plugin_id,
        driver_id: driverID,
        vm_name: vmName,
        mode: fullMode ? 'full' : 'recovery_only',
        guest_lang: guestLang || 'zh-Hans:0',
        full_name: fullMode ? draft.fullName.trim() : '',
        account_name: fullMode ? draft.accountName.trim().toLowerCase() : '',
        password: fullMode ? draft.password : '',
        appearance: fullMode ? draft.appearance : undefined,
        sla_accepted: true,
        save_unlock_credential: fullMode && draft.saveUnlockCredential,
        start_vm_if_stopped: true,
      }
      await api.StartAutoInstall(req)
      setDraft((d) => ({ ...d, password: '' }))
      setExpanded(false)
      await refreshStatus()
    } catch (err) {
      onError(tr('autoInstallStart'), err)
    } finally {
      setBusy(false)
    }
  }

  const pause = async () => {
    setBusy(true)
    try {
      await api.PauseAgentSession(driverID, vmName)
      await refreshStatus()
    } catch (err) {
      onError(tr('autoInstallPause'), err)
    } finally {
      setBusy(false)
    }
  }

  const resume = async () => {
    setBusy(true)
    try {
      await api.ResumeAutoInstall(provider.plugin_id, driverID, vmName)
      await refreshStatus()
    } catch (err) {
      onError(tr('autoInstallResume'), err)
    } finally {
      setBusy(false)
    }
  }

  const stop = async () => {
    setBusy(true)
    try {
      await api.StopAutoInstall(provider.plugin_id, driverID, vmName)
      await refreshStatus()
    } catch (err) {
      onError(tr('autoInstallStop'), err)
    } finally {
      setBusy(false)
    }
  }

  const copySummary = async () => {
    try {
      const sum = await api.GetAutoInstallDiagnosticSummary(provider.plugin_id, driverID, vmName)
      onCopy(JSON.stringify(sum, null, 2))
      onToast(tr('autoInstallSummaryCopied'))
    } catch (err) {
      onError(tr('autoInstallCopySummary'), err)
    }
  }

  const statusText =
    status?.status === 'running' ? tr('autoInstallStatusRunning')
    : status?.status === 'paused_for_user' ? tr('autoInstallStatusPaused')
    : status?.status === 'completed' ? tr('autoInstallStatusCompleted')
    : status?.status === 'failed' ? tr('autoInstallStatusFailed')
    : tr('autoInstallDesc')

  return (
    <SetGroup title={provider.title || tr('autoInstallTitle')}>
      <SetRow
        title={status?.message || statusText}
        desc={status?.stage_label || status?.stage || tr('autoInstallDesc')}
        control={
          <div className="hstack">
            {active && !paused && (
              <Button icon={<Pause size={14} />} disabled={busy} onClick={() => void pause()}>
                {tr('autoInstallPause')}
              </Button>
            )}
            {paused && (
              <Button variant="primary" icon={<RotateCw size={14} />} disabled={busy} onClick={() => void resume()}>
                {tr('autoInstallResume')}
              </Button>
            )}
            {active && (
              <Button variant="danger" icon={<Square size={14} />} disabled={busy} onClick={() => void stop()}>
                {tr('autoInstallStop')}
              </Button>
            )}
            {(paused || status?.unknown_page_summary) && (
              <Button icon={<Copy size={14} />} onClick={() => void copySummary()}>
                {tr('autoInstallCopySummary')}
              </Button>
            )}
            {!active && (
              <>
                <Button variant="ghost" disabled={busy} onClick={() => setExpanded((v) => !v)}>
                  {tr(expanded ? 'autoInstallHideOptions' : 'autoInstallOptions')}
                </Button>
                {!expanded && (
                  <Button variant="primary" icon={<Play size={14} />} disabled={busy} onClick={requestStart}>
                    {tr('autoInstallStart')}
                  </Button>
                )}
              </>
            )}
          </div>
        }
      />
      {!active && expanded && (
        <>
          <AutoInstallOCRStatusRow locale={locale} provider={provider} guestLang={guestLang} onError={onError} />
          <SetRow
            title={tr('autoInstallIncludeAccountToggle')}
            desc={tr('autoInstallRecoveryOnlyHint')}
            control={
              <Switch
                label={tr('autoInstallIncludeAccountToggle')}
                checked={draft.enabled}
                onChange={(enabled) => setDraft((d) => ({ ...d, enabled }))}
              />
            }
          />
          {draft.enabled && (
            <AutoInstallPreflightFields
              locale={locale}
              provider={provider}
              showOCRRow={false}
              guestLang={guestLang}
              draft={draft}
              onChange={setDraft}
              onError={onError}
            />
          )}
          <SetRow
            title=""
            control={
              <Button variant="primary" disabled={busy || !credentialsValid} onClick={requestStart}>
                {tr('autoInstallStart')}
              </Button>
            }
          />
        </>
      )}
      {slaConfirmOpen && (
        <AppleSLAConfirmDialog
          locale={locale}
          confirmLabel={tr('appleSLAConfirmStart')}
          onCancel={() => setSlaConfirmOpen(false)}
          onConfirm={() => { void confirmStart() }}
          onError={onError}
        />
      )}
    </SetGroup>
  )
}
