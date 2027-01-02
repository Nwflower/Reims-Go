import { AlertCircle, AlertTriangle, Archive, Copy, FolderOpen, Info } from 'lucide-react'
import React from 'react'
import { I18nKey, t } from '../i18n'
import { formatBytes } from '../lib/format'
import { DiagnosticFinding, DiagnosticsExportResult, Locale } from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { HostIcon } from '../ui/themeVisuals'

interface Props {
  locale: Locale
  result: DiagnosticsExportResult
  copyingFile?: boolean
  revealingFile?: boolean
  onCopyFile: () => void
  onRevealFile: () => void
  onCopySummary: () => void
  onClose: () => void
}

const FINDING_COPY: Record<DiagnosticFinding['code'], { title: I18nKey; desc: I18nKey }> = {
  guest_graphics_disabled: { title: 'guestGraphicsDisabled', desc: 'guestGraphicsRemedy' },
  gpu_device_lost: { title: 'diagFindingGpuDeviceLostTitle', desc: 'diagFindingGpuDeviceLostDesc' },
  gpu_vulkan_floor: { title: 'diagFindingGpuVulkanFloorTitle', desc: 'diagFindingGpuVulkanFloorDesc' },
  whpx_unavailable: { title: 'diagFindingWhpxUnavailableTitle', desc: 'diagFindingWhpxUnavailableDesc' },
  kvm_unavailable: { title: 'diagFindingKvmTitle', desc: 'diagFindingKvmDesc' },
  nivfold_unavailable: { title: 'diagFindingNivfoldTitle', desc: 'diagFindingNivfoldDesc' },
  low_memory: { title: 'diagFindingLowMemoryTitle', desc: 'diagFindingLowMemoryDesc' },
  low_disk: { title: 'diagFindingLowDiskTitle', desc: 'diagFindingLowDiskDesc' },
}

export const DiagnosticsExportDialog: React.FC<Props> = ({
  locale,
  result,
  copyingFile = false,
  revealingFile = false,
  onCopyFile,
  onRevealFile,
  onCopySummary,
  onClose,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const findings = result.findings ?? []
  const includedFiles = result.included_files ?? []
  const sizeText = result.size_bytes > 0 ? formatBytes(result.size_bytes, locale) : ''
  const subtitle = [result.file_name, sizeText].filter(Boolean).join(' · ')
  const busy = copyingFile || revealingFile

  return (
    <Modal
      className="md"
      title={tr('diagDialogTitle')}
      subtitle={subtitle}
      closeLabel={tr('close')}
      onClose={onClose}
    >
      <div className="dialog-body">
        <div className="diag-findings">
          {findings.length > 0 ? (
            findings.map((finding, idx) => {
              const isError = finding.severity === 'error'
              const copyKeys = FINDING_COPY[finding.code]
              const title = copyKeys ? tr(copyKeys.title) : finding.code
              const desc = copyKeys ? tr(copyKeys.desc) : ''
              return (
                <div
                  key={`${finding.code}-${idx}`}
                  className={`notice ${isError ? 'notice-error' : 'notice-warn'} diag-finding`}
                  role={isError ? 'alert' : 'status'}
                >
                  <div className="notice-main">
                    <span className="notice-icon" aria-hidden="true">
                      <HostIcon name={isError ? 'error' : 'warning'}>
                        {isError ? <AlertCircle size={15} /> : <AlertTriangle size={15} />}
                      </HostIcon>
                    </span>
                    <div className="notice-text">
                      <div className="notice-title">{title}</div>
                      {desc && <div className="notice-sub">{desc}</div>}
                      {finding.detail && (
                        <details className="network-error-details diag-finding-details">
                          <summary>{tr('errRawDetailsToggle')}</summary>
                          <pre className="selectable">{finding.detail}</pre>
                        </details>
                      )}
                    </div>
                  </div>
                </div>
              )
            })
          ) : (
            <div className="notice notice-info" role="status">
              <div className="notice-main">
                <span className="notice-icon" aria-hidden="true">
                  <HostIcon name="info"><Info size={15} /></HostIcon>
                </span>
                <div className="notice-text">
                  <div className="notice-title">{tr('diagNoFindingsTitle')}</div>
                  <div className="notice-sub">{tr('diagNoFindingsDesc')}</div>
                </div>
              </div>
            </div>
          )}
        </div>

        <section className="diag-card" aria-label={tr('diagChecklistTitle')}>
          <div className="diag-card-title">{tr('diagChecklistTitle')}</div>
          <ul className="diag-checklist">
            <li>{tr('diagChecklistZip')}</li>
            <li>{tr('diagChecklistSteps')}</li>
          </ul>
          {includedFiles.length > 0 && (
            <div className="diag-files-section">
              <div className="diag-files-label">{tr('diagIncludedFiles')}</div>
              <div className="diag-files">
                {includedFiles.map((file) => (
                  <span key={file} className="diag-file-pill selectable">{file}</span>
                ))}
              </div>
            </div>
          )}
        </section>

        {result.summary_text && (
          <details className="diag-summary-details">
            <summary>{tr('diagSummaryToggle')}</summary>
            <pre className="diag-summary-pre selectable">{result.summary_text}</pre>
          </details>
        )}
      </div>

      <div className="dialog-foot">
        <div className="diag-foot-secondary">
          <Button
            icon={<Copy size={14} aria-hidden="true" />}
            disabled={!result.summary_text || busy}
            onClick={onCopySummary}
          >
            {tr('diagCopySummary')}
          </Button>
          {result.can_copy_file && (
            <Button
              icon={<FolderOpen size={14} aria-hidden="true" />}
              busy={revealingFile}
              disabled={copyingFile}
              onClick={onRevealFile}
            >
              {tr('diagRevealFile')}
            </Button>
          )}
        </div>
        {result.can_copy_file ? (
          <Button
            variant="primary"
            icon={<Archive size={14} aria-hidden="true" />}
            busy={copyingFile}
            disabled={revealingFile}
            onClick={onCopyFile}
          >
            {tr('diagCopyArchive')}
          </Button>
        ) : (
          <Button
            variant="primary"
            icon={<FolderOpen size={14} aria-hidden="true" />}
            busy={revealingFile}
            onClick={onRevealFile}
          >
            {tr('diagRevealFile')}
          </Button>
        )}
      </div>
    </Modal>
  )
}
