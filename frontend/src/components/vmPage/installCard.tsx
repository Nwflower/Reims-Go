import { Check, Copy, Disc, Keyboard } from 'lucide-react'
import React, { useState } from 'react'
import { I18nKey, t } from '../../i18n'
import { isOfflineInstallerPath } from '../../lib/autoInstallDraft'
import { Locale, VMAction, VMBusyAction, VMDetail } from '../../types'
import { Button, IconButton } from '../../ui/controls'

// Runs from reims-go's pre-extracted HFS+ helper disk (REIMSHELP), bypassing
// macOS Recovery's `installer -target` fallback to read-only `/` and missing `pkgutil`.
const OFFLINE_INSTALL_CMD = 'sh /Volumes/REIMSHELP/install.sh'

interface Props {
  locale: Locale
  name: string
  detail: VMDetail
  running: boolean
  /** Whether the VM window shows the install guide, so the card only says how to start. */
  installGuideEnabled: boolean
  busyAction?: VMBusyAction
  onAction: (action: VMAction) => void
  onCopy: (text: string) => void
  onTypeText: (text: string) => void
}

/** How to finish installing macOS. Its step checkboxes are kept per VM in localStorage. */
export const InstallCard: React.FC<Props> = ({ locale, name, detail, running, installGuideEnabled, busyAction, onAction, onCopy, onTypeText }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const busy = busyAction !== undefined
  const guideKey = `reims-go-guide:${name}`
  const [doneSteps, setDoneSteps] = useState<number[]>(() => {
    try {
      return JSON.parse(localStorage.getItem(guideKey) ?? '[]')
    } catch {
      return []
    }
  })
  const toggleGuideStep = (step: number) => {
    setDoneSteps((prev) => {
      const next = prev.includes(step) ? prev.filter((x) => x !== step) : [...prev, step]
      try { localStorage.setItem(guideKey, JSON.stringify(next)) } catch (e) { console.warn('[vm] persist guide progress failed:', e) }
      return next
    })
  }

  const hasInstaller = detail.has_installer
  const isOffline = hasInstaller && isOfflineInstallerPath(detail.installer_path)
  const badgeKey: I18nKey = !hasInstaller
    ? 'guideKindBuiltIn'
    : isOffline
      ? 'guideKindOffline'
      : 'guideKindOnline'
  if (installGuideEnabled) {
    return (
      <section className="card rg-p-card" aria-labelledby="guide-title">
        <h2 className="card-title" id="guide-title">
          {tr('guideTitle')}{' '}
          <span className="badge rg-p-badge">{tr(badgeKey)}</span>
        </h2>
        <p className="card-desc">{tr('guideStartHint')}</p>
        <div className="card-foot">
          {!hasInstaller && (
            <Button
              icon={<Disc size={14} aria-hidden="true" />}
              busy={busyAction === 'attachInstaller'}
              disabled={busy}
              onClick={() => onAction('attachInstaller')}
            >
              {tr('attachInstaller')}
            </Button>
          )}
          <Button busy={busyAction === 'finishInstall'} disabled={busy} onClick={() => onAction('finishInstall')}>
            {tr('finishInstall')}
          </Button>
        </div>
      </section>
    )
  }
  const finish = (
    <Button
      variant={running ? 'primary' : 'secondary'}
      busy={busyAction === 'finishInstall'}
      disabled={busy}
      onClick={() => onAction('finishInstall')}
    >
      {tr('finishInstall')}
    </Button>
  )
  // Each step's number is a checkbox the user ticks off (kept per VM).
  const step = (n: number, body: React.ReactNode) => {
    const done = doneSteps.includes(n)
    return (
      <li className={`guide-step${done ? ' is-done' : ''}`}>
        <button
          type="button"
          className={`guide-step-btn${done ? ' done' : ''}`}
          aria-pressed={done}
          onClick={() => toggleGuideStep(n)}
        >
          {done ? <Check size={12} aria-hidden="true" /> : n}
        </button>
        <span className="guide-step-body">{body}</span>
      </li>
    )
  }
  return (
    <section className="card rg-p-card" aria-labelledby="guide-title">
      <h2 className="card-title" id="guide-title">
        {tr('guideTitle')}{' '}
        <span className={`badge rg-p-badge ${isOffline ? 'badge-ok' : ''}`}>{tr(badgeKey)}</span>
      </h2>
      {!hasInstaller ? (
        <>
          <ol className="guide-steps">
            {step(1, tr('guideBuiltIn1'))}
            {step(2, tr('guideBuiltIn2'))}
            {step(3, tr('guideBuiltIn3'))}
          </ol>
          <div className="card-foot">
            <Button
              icon={<Disc size={14} aria-hidden="true" />}
              busy={busyAction === 'attachInstaller'}
              disabled={busy}
              onClick={() => onAction('attachInstaller')}
            >
              {tr('attachInstaller')}
            </Button>
            {finish}
          </div>
        </>
      ) : isOffline ? (
        <>
          <ol className="guide-steps">
            {step(1, tr('guideOffline1'))}
            {step(2, (
              <>
                {tr('guideOffline2')}
                <div className="cmd-line guide-cmd">
                  <code>{OFFLINE_INSTALL_CMD}</code>
                  <IconButton small label={tr('copy')} icon={<Copy size={14} />} onClick={() => onCopy(OFFLINE_INSTALL_CMD)} />
                  {running && (
                    <IconButton small label={tr('typeIntoVM')} icon={<Keyboard size={14} />} busy={busyAction === 'type'} disabled={busy} onClick={() => onTypeText(OFFLINE_INSTALL_CMD)} />
                  )}
                </div>
              </>
            ))}
            {step(3, tr('guideOffline3'))}
          </ol>
          <div className="card-foot">{finish}</div>
        </>
      ) : (
        <>
          <ol className="guide-steps">
            {step(1, tr('guideStep1'))}
            {step(2, tr('guideStep2'))}
            {step(3, tr('guideStep3'))}
          </ol>
          <div className="card-foot">{finish}</div>
        </>
      )}
    </section>
  )
}
