import { Activity, CircleCheck, Cpu, Layers3, Terminal } from 'lucide-react'
import React, { useEffect, useState } from 'react'
import type { LinuxHostStatus, Locale } from '../types'
import { Button } from '../ui/controls'
import { api } from '../wails'

interface Props {
  locale: Locale
  onError: (title: string, e: unknown) => void
}

/** Linux-specific readiness panel: the actual prerequisites used by KVM + reims-vgpu. */
export const LinuxHostSection: React.FC<Props> = ({ locale, onError }) => {
  const [status, setStatus] = useState<LinuxHostStatus | null>(null)
  const [doctor, setDoctor] = useState('')
  const [running, setRunning] = useState(false)
  const zh = locale === 'zh-CN'

  useEffect(() => {
    let live = true
    api.GetLinuxHostStatus()
      .then((s) => { if (live) setStatus(s) })
      .catch((e) => onError(zh ? '读取 Linux 主机状态失败' : 'Failed to read Linux host status', e))
    return () => { live = false }
  }, [locale])

  if (!status?.is_linux) return null

  const rows = [
    { id: 'kvm', icon: <Cpu size={14} aria-hidden="true" />, label: '/dev/kvm', ok: status.kvm, value: status.kvm ? (zh ? '可用' : 'present') : (zh ? '缺失' : 'missing') },
    { id: 'udmabuf', icon: <Layers3 size={14} aria-hidden="true" />, label: '/dev/udmabuf', ok: status.udmabuf, value: status.udmabuf ? (zh ? '可用' : 'present') : (zh ? '缺失' : 'missing') },
    { id: 'tun', icon: <Activity size={14} aria-hidden="true" />, label: '/dev/net/tun', ok: status.tun, value: status.tun ? (zh ? '可用' : 'present') : (zh ? '缺失' : 'missing') },
    {
      id: 'mmap', icon: <Layers3 size={14} aria-hidden="true" />, label: 'vm.max_map_count',
      ok: status.max_map_count >= 2097152,
      value: status.max_map_count > 0 ? String(status.max_map_count) : (zh ? '未知' : 'unknown'),
    },
    {
      id: 'vulkan', icon: <Layers3 size={14} aria-hidden="true" />, label: zh ? 'Vulkan ICD' : 'Vulkan ICDs',
      ok: status.vulkan_icds.length > 0,
      value: status.vulkan_icds.length > 0 ? String(status.vulkan_icds.length) : (zh ? '未找到' : 'none'),
    },
  ]

  const runDoctor = async () => {
    setRunning(true)
    setDoctor('')
    try {
      setDoctor(await api.RunLinuxDoctor())
    } catch (e) {
      onError(zh ? '主机自检失败' : 'Host self-check failed', e)
    } finally {
      setRunning(false)
    }
  }

  return (
    <section className="section">
      <div className="section-title">
        <span>{zh ? 'Linux 虚拟化环境' : 'Linux virtualization'}</span>
        <Button
          variant="secondary"
          icon={<Terminal size={13} aria-hidden="true" />}
          busy={running}
          disabled={!status.doctor_available}
          onClick={() => void runDoctor()}
        >
          {zh ? '运行主机自检' : 'Run host self-check'}
        </Button>
      </div>
      <div className="list">
        {rows.map((row) => (
          <div className="row health-advice-row" key={row.id}>
            <div className="health-advice-left">
              <span className="health-advice-ic" aria-hidden="true">{row.icon}</span>
              <div className="row-main">
                <div className="row-title">{row.label}</div>
              </div>
            </div>
            <div className="row-right">
              <span className={`health-check-val${row.ok ? '' : ' warn-text'}`}>
                {row.ok ? <CircleCheck size={13} aria-hidden="true" /> : null} {row.value}
              </span>
            </div>
          </div>
        ))}
      </div>
      {status.qemu_path && (
        <div className="runtime-sub-head"><span>QEMU: {status.qemu_path}</span></div>
      )}
      {doctor && (
        <pre className="log-pre" style={{ maxHeight: 280, overflow: 'auto', whiteSpace: 'pre-wrap' }}>{doctor}</pre>
      )}
    </section>
  )
}
