import { ChevronRight, Copy } from 'lucide-react'
import React from 'react'
import { I18nKey, t } from '../../i18n'
import { formatResolutionLabel } from '../../lib/format'
import { Locale, VMDetail, VMInfo } from '../../types'
import { IconButton } from '../../ui/controls'

interface Props {
  locale: Locale
  name: string
  driverID: string
  detail: VMDetail | null
  vmInfo?: VMInfo | null
  onCopy: (text: string) => void
}

/** The raw values upstream tools use for the VM, folded by default. */
export const TechInfo: React.FC<Props> = ({ locale, name, driverID, detail, vmInfo, onCopy }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const resolutionValue = detail
    ? (detail.graphics !== 'vmware-svga' && detail.auto_resolution ? formatResolutionLabel(detail.resolution, true, tr) : detail.resolution)
    : ''
  const copyTechSummary = () => {
    if (!detail) {
      if (!vmInfo) return
      onCopy([
        `${tr('fieldVMName')}: ${name}`,
        `${tr('fieldDriver')}: ${vmInfo.driver_name || driverID}`,
        ...(vmInfo.disk_path ? [`${tr('fieldDisk')}: ${vmInfo.disk_path}`] : []),
        ...(vmInfo.directory ? [`${tr('fieldDir')}: ${vmInfo.directory}`] : []),
      ].join('\n'))
      return
    }
    const rows = [
      `${tr('fieldKind')}: ${detail.kind || '—'}`,
      `${tr('fieldCPUModel')}: ${detail.cpu_model || 'auto'}`,
      `${tr('fieldGraphicsBackend')}: ${detail.graphics}`,
      ...(detail.gpu && detail.gpu !== 'auto' ? [`${tr('fieldICD')}: ${detail.gpu}`] : []),
      `${tr('resolution')}: ${detail.displays} × ${resolutionValue}`,
      `${tr('fieldController')}: ${detail.disk_controller}`,
      `${tr('fieldDisk')}: ${detail.disk}`,
      `${tr('fieldNetwork')}: ${detail.network_summary || tr('off')}`,
      `${tr('fieldAudio')}: ${detail.audio_raw || tr('off')}`,
      ...(detail.guest_lang ? [`${tr('guestLang')}: ${detail.guest_lang}`] : []),
      `${tr('fieldDir')}: ${detail.directory}`,
    ]
    onCopy(rows.join('\n'))
  }

  if (!detail) {
    if (!vmInfo) return null
    return (
      <details key="driver" className="tech">
        <summary><ChevronRight size={14} aria-hidden="true" /> {tr('techInfo')}</summary>
        <div className="tech-body">
          <IconButton small className="tech-copy" label={tr('copyTechInfo')} icon={<Copy size={14} />} onClick={copyTechSummary} />
          <dl className="kv-list">
            <dt>{tr('fieldVMName')}</dt><dd className="mono">{name}</dd>
            <dt>{tr('fieldDriver')}</dt><dd>{vmInfo.driver_name || driverID}</dd>
            {vmInfo.disk_path && (<><dt>{tr('fieldDisk')}</dt><dd className="mono">{vmInfo.disk_path}</dd></>)}
            {vmInfo.directory && (<><dt>{tr('fieldDir')}</dt><dd className="mono">{vmInfo.directory}</dd></>)}
          </dl>
        </div>
      </details>
    )
  }
  return (
    <details className="tech">
      <summary><ChevronRight size={14} aria-hidden="true" /> {tr('techInfo')}</summary>
      <div className="tech-body">
        <IconButton small className="tech-copy" label={tr('copyTechInfo')} icon={<Copy size={14} />} onClick={copyTechSummary} />
        <dl className="kv-list">
          <dt>{tr('fieldVMName')}</dt><dd className="mono">{name}</dd>
          <dt>{tr('fieldKind')}</dt><dd>{detail.kind || '—'}</dd>
          <dt>{tr('fieldCPUModel')}</dt><dd className="mono">{detail.cpu_model || 'auto'}</dd>
          <dt>{tr('fieldGraphicsBackend')}</dt><dd>{detail.graphics}</dd>
          {detail.gpu && detail.gpu !== 'auto' && (<><dt>{tr('fieldICD')}</dt><dd className="mono">{detail.gpu}</dd></>)}
          <dt>{tr('resolution')}</dt><dd>{detail.displays} × {resolutionValue}</dd>
          <dt>{tr('fieldController')}</dt><dd>{detail.disk_controller}</dd>
          <dt>{tr('fieldDisk')}</dt><dd className="mono">{detail.disk}</dd>
          <dt>{tr('fieldNetwork')}</dt><dd className="mono">{detail.network_summary || tr('off')}</dd>
          <dt>{tr('fieldAudio')}</dt><dd>{detail.audio_raw || tr('off')}</dd>
          {detail.guest_lang && (<><dt>{tr('guestLang')}</dt><dd className="mono">{detail.guest_lang}</dd></>)}
          <dt>{tr('fieldDir')}</dt><dd className="mono">{detail.directory}</dd>
        </dl>
      </div>
    </details>
  )
}
