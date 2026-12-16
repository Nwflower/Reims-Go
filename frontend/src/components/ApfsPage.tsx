import { AlertTriangle, CircleCheck, HardDrive, RefreshCw, FolderOpen, Play, Power, Unplug } from 'lucide-react'
import React, { useCallback, useEffect, useState } from 'react'
import '../i18n/domains/settings.gen'
import type { ApfsPartition, Locale } from '../types'
import { Button } from '../ui/controls'
import { api } from '../wails'

interface Props {
  locale: Locale
  onError: (title: string, e: unknown) => void
  onToast?: (title: string) => void
}

/**
 * APFS partitions page: mount physical APFS containers read-only, browse them,
 * or boot the macOS system installed inside one.
 */
export const ApfsPage: React.FC<Props> = ({ locale, onError, onToast }) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)
  const [partitions, setPartitions] = useState<ApfsPartition[]>([])
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  const load = useCallback(async () => {
    try {
      const list = await api.ListApfsPartitions()
      setPartitions(list ?? [])
    } catch (e) {
      onError(tr('读取分区失败', 'Failed to list partitions'), e)
    }
  }, [onError, zh])

  useEffect(() => { void load() }, [load])

  const run = async (key: string, action: () => Promise<string>) => {
    setBusy(key)
    setError('')
    setNotice('')
    try {
      const msg = await action()
      setNotice(msg)
      onToast?.(msg)
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const mount = (p: ApfsPartition) =>
    run(`mount:${p.path}`, async () => {
      const res = await api.MountApfsPartition(p.path, p.fstype)
      return res.message || tr('已挂载', 'Mounted')
    })

  const unmount = (p: ApfsPartition) =>
    run(`umount:${p.path}`, async () => {
      const res = await api.UnmountApfsPartition(p.path)
      return res.message || tr('已卸载', 'Unmounted')
    })

  const openFolder = (p: ApfsPartition) =>
    run(`open:${p.path}`, async () => {
      await api.OpenApfsPartitionFolder(p.path)
      return tr('已在文件管理器中打开', 'Opened in file manager')
    })

  const boot = (p: ApfsPartition) =>
    run(`boot:${p.path}`, async () => {
      // Use the VM's own OpenCore; building from an EFI partition is not required.
      const res = await api.BootApfsPartition(p.path, '', false)
      return res.message || tr('已启动', 'Boot started')
    })

  const apfsParts = partitions.filter((p) => p.is_apfs)

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title"><h1>{tr('APFS 分区', 'APFS partitions')}</h1></div>
        <div className="actions">
          <Button variant="secondary" icon={<RefreshCw size={13} aria-hidden="true" />} onClick={() => void load()}>
            {tr('刷新', 'Refresh')}
          </Button>
        </div>
      </header>

      <div className="notice notice-warn" role="status">
        <span className="notice-main">
          <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
          <span>{tr('启动实体内 APFS 系统会以读写方式直通该分区，请勿在实体 macOS 正在运行时使用。', 'Booting a physical APFS install passes the partition through read-write; do not use it while the physical macOS is running.')}</span>
        </span>
      </div>

      {error && <div className="notice notice-error" role="alert"><span className="notice-main">{error}</span></div>}
      {notice && <div className="notice" role="status"><span className="notice-main"><CircleCheck size={15} className="notice-icon" aria-hidden="true" /> {notice}</span></div>}

      <section className="section">
        <div className="section-title">{tr('APFS 分区', 'APFS partitions')}</div>
        <div className="list">
          {apfsParts.length === 0 && (
            <div className="row"><div className="row-main"><div className="row-sub">{tr('未找到 APFS 分区', 'No APFS partitions found')}</div></div></div>
          )}
          {apfsParts.map((p) => (
            <div className="row" key={p.path}>
              <div className="health-advice-left">
                <span className="health-advice-ic"><HardDrive size={14} aria-hidden="true" /></span>
                <div className="row-main">
                  <div className="row-title">{p.path} {p.label ? `· ${p.label}` : ''}</div>
                  <div className="row-sub">
                    {p.size} · {p.fstype} · {p.mountpoint || tr('未挂载', 'not mounted')}
                    {p.mounted_by_gui ? ` · ${tr('GUI 已挂载', 'mounted by GUI')}` : ''}
                  </div>
                </div>
              </div>
              <div className="row-right" style={{ display: 'flex', gap: 6 }}>
                {!p.mounted_by_gui && !p.mountpoint && (
                  <Button variant="secondary" busy={busy === `mount:${p.path}`} icon={<Unplug size={13} aria-hidden="true" />} onClick={() => void mount(p)}>
                    {tr('只读挂载', 'Mount RO')}
                  </Button>
                )}
                {(p.mounted_by_gui || p.mountpoint) && (
                  <Button variant="ghost" busy={busy === `open:${p.path}`} icon={<FolderOpen size={13} aria-hidden="true" />} onClick={() => void openFolder(p)}>
                    {tr('打开', 'Open')}
                  </Button>
                )}
                {(p.mounted_by_gui || p.mountpoint) && (
                  <Button variant="ghost" busy={busy === `umount:${p.path}`} icon={<Power size={13} aria-hidden="true" />} onClick={() => void unmount(p)}>
                    {tr('卸载', 'Unmount')}
                  </Button>
                )}
                <Button variant="primary" busy={busy === `boot:${p.path}`} icon={<Play size={13} aria-hidden="true" />} onClick={() => void boot(p)}>
                  {tr('启动系统', 'Boot')}
                </Button>
              </div>
            </div>
          ))}
        </div>
      </section>

      {partitions.some((p) => p.is_efi) && (
        <section className="section">
          <div className="section-title">{tr('EFI 系统分区', 'EFI system partitions')}</div>
          <div className="list">
            {partitions.filter((p) => p.is_efi).map((p) => (
              <div className="row" key={p.path}>
                <div className="row-main">
                  <div className="row-title">{p.path} {p.label ? `· ${p.label}` : ''}</div>
                  <div className="row-sub">
                    {p.size} · {p.fstype}{p.has_opencore ? ` · ${tr('含 OpenCore', 'has OpenCore')}` : ''}
                  </div>
                </div>
                <div className="row-right">
                  <span className={`health-check-val${p.has_opencore ? '' : ' warn-text'}`}>
                    {p.has_opencore ? <CircleCheck size={13} aria-hidden="true" /> : <AlertTriangle size={13} aria-hidden="true" />}
                    {p.has_opencore ? tr('可作启动 EFI', 'bootable EFI') : tr('无 OpenCore', 'no OpenCore')}
                  </span>
                </div>
              </div>
            ))}
          </div>
        </section>
      )}
    </div>
  )
}
