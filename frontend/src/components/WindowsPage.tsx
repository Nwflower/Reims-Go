import { AlertTriangle, CircleCheck, Download, FolderInput, HardDrive, Monitor, Play, Plus, RefreshCw, Save, ShieldCheck, Trash2, XCircle } from 'lucide-react'
import React, { useCallback, useEffect, useState } from 'react'
import '../i18n/domains/settings.gen'
import type { Locale, VMCreateCheckReport, WindowsDisk, WindowsImage, WindowsVMInfo } from '../types'
import { Button } from '../ui/controls'
import { api } from '../wails'

interface Props {
  locale: Locale
  onError: (title: string, e: unknown) => void
  onToast?: (title: string) => void
}

/**
 * Windows page: create ordinary Windows VMs from built-in official ISOs and
 * keep the physical NTFS system boot flow below.
 */
export const WindowsPage: React.FC<Props> = ({ locale, onError, onToast }) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)
  const [disks, setDisks] = useState<WindowsDisk[]>([])
  const [images, setImages] = useState<WindowsImage[]>([])
  const [vms, setVms] = useState<WindowsVMInfo[]>([])
  const [vmName, setVmName] = useState('win11')
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [checkReport, setCheckReport] = useState<VMCreateCheckReport | null>(null)

  const load = useCallback(async () => {
    try {
      const [list, imageList, vmList] = await Promise.all([
        api.ListWindowsDisks(), api.ListWindowsImages(), api.ListWindowsVMs(),
      ])
      setDisks(list ?? [])
      setImages(imageList ?? [])
      setVms(vmList ?? [])
    } catch (e) {
      onError(tr('读取 Windows 数据失败', 'Failed to load Windows data'), e)
    }
  }, [onError, zh])

  useEffect(() => { void load() }, [load])

  const boot = async (disk: WindowsDisk) => {
    setBusy(`boot:${disk.path}`)
    setError('')
    setNotice('')
    try {
      const res = await api.BootWindowsDisk(disk.path, disk.system_partition)
      const msg = res.message || tr('已启动', 'Boot started')
      setNotice(msg)
      onToast?.(msg)
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const downloadImage = async (image: WindowsImage) => {
    setBusy(`download:${image.id}`)
    setError('')
    setNotice('')
    try {
      await api.DownloadWindowsImage(image.id)
      onToast?.(tr(`已开始下载 ${image.name}`, `Downloading ${image.name}`))
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const saveImage = async (image: WindowsImage) => {
    setBusy(`save:${image.id}`)
    setError('')
    setNotice('')
    try {
      const dest = await api.SaveFile(tr('另存为本地 ISO', 'Save ISO as…'), image.filename || `${image.id}.iso`, '*.iso')
      if (!dest) return
      const saved = await api.SaveLinuxVMImageAs(image.id, dest)
      if (saved) {
        const msg = tr(`已另存为 ${saved}`, `Saved to ${saved}`)
        setNotice(msg)
        onToast?.(msg)
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const createVM = async () => {
    const image = images.find((i) => i.cached)
    if (!image) {
      setError(tr('请先下载一个 Windows 镜像', 'Download a Windows image first'))
      return
    }
    setBusy('create-vm')
    setError('')
    setNotice('')
    try {
      const report = await api.CheckVMCreate(vmName, image.id, '', 'windows', 4, 4096, 100)
      setCheckReport(report)
      const blocking = report?.checks.filter((c) => c.level === 'error') ?? []
      if (report && !report.can_create) {
        setError(blocking.map((c) => `${c.label}: ${c.message}`).join('；'))
        return
      }
      await api.CreateWindowsVM(vmName, image.id, 4, 4096, 100)
      onToast?.(tr(`已创建 Windows 虚拟机 ${vmName}`, `Created Windows VM ${vmName}`))
      await api.StartVM('builtin.driver.reims-macos', vmName)
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const runCheck = async () => {
    const image = images.find((i) => i.cached)
    setBusy('check-vm')
    setError('')
    try {
      const report = await api.CheckVMCreate(vmName, image?.id ?? '', '', 'windows', 4, 4096, 100)
      setCheckReport(report)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const moveVMFolder = async (vm: WindowsVMInfo) => {
    setBusy(`move:${vm.name}`)
    setError('')
    try {
      const dir = await api.PickDirectory(tr('选择虚拟机新位置', 'Choose new VM folder'))
      if (!dir) return
      await api.MoveVMDirectory(vm.name, dir)
      onToast?.(tr(`已迁移虚拟机 ${vm.name}`, `Moved VM ${vm.name}`))
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const ejectImage = async (vm: WindowsVMInfo) => {
    setBusy(`eject:${vm.name}`)
    setError('')
    try {
      await api.EjectWindowsImage(vm.name)
      onToast?.(tr(`已弹出 ${vm.name} 的安装镜像`, `Ejected installer from ${vm.name}`))
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const bootable = disks.filter((d) => d.can_boot)

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title"><h1>{tr('Windows 物理磁盘', 'Physical Windows disks')}</h1></div>
        <div className="actions">
          <Button variant="secondary" icon={<RefreshCw size={13} aria-hidden="true" />} onClick={() => void load()}>
            {tr('刷新', 'Refresh')}
          </Button>
        </div>
      </header>

      <section className="section">
        <div className="section-title">{tr('内置 Windows 镜像', 'Built-in Windows images')}</div>
        <div className="list">
          {images.length === 0 && (
            <div className="row"><div className="row-main"><div className="row-sub">{tr('暂无内置镜像', 'No built-in images')}</div></div></div>
          )}
          {images.map((image) => (
            <div className="row" key={image.id}>
              <div className="health-advice-left">
                <span className="health-advice-ic"><Download size={14} aria-hidden="true" /></span>
                <div className="row-main">
                  <div className="row-title">{image.name}</div>
                  <div className="row-sub">{image.version} · {image.arch} · {image.language} · {image.size}</div>
                </div>
              </div>
              <div className="row-right" style={{ display: 'flex', gap: 6 }}>
                {image.cached
                  ? (
                    <>
                      <span className="health-check-val"><CircleCheck size={13} aria-hidden="true" /> {tr('已下载', 'downloaded')}</span>
                      <Button variant="secondary" busy={busy === `save:${image.id}`} icon={<Save size={13} aria-hidden="true" />} onClick={() => void saveImage(image)}>{tr('另存为…', 'Save as…')}</Button>
                    </>
                  )
                  : <Button variant="secondary" busy={busy === `download:${image.id}`} icon={<Download size={13} aria-hidden="true" />} onClick={() => void downloadImage(image)}>{tr('下载镜像', 'Download')}</Button>}
              </div>
            </div>
          ))}
        </div>
      </section>

      <section className="section">
        <div className="section-title">{tr('新建 Windows 虚拟机', 'Create a Windows VM')}</div>
        <div className="row">
          <div className="health-advice-left">
            <span className="health-advice-ic"><Plus size={14} aria-hidden="true" /></span>
            <div className="row-main">
              <div className="row-title">{tr('从已下载镜像创建虚拟机', 'Create a VM from the downloaded image')}</div>
              <div className="row-sub">{tr('默认 4 vCPU、4 GB 内存、100 GB 磁盘；创建后会自动启动并安装。', 'Defaults: 4 vCPU, 4 GB RAM, 100 GB disk; the VM starts after creation.')}</div>
              <div className="row-sub">{tr('启动后会自动进入 FirPE 桌面（无需按任意键）。在 PE 里打开“Windows 安装器”或“此电脑”里的 Win11 镜像，运行 setup.exe 开始安装；遇到 TPM 提示可在 PE 内用注册表绕过。', 'It boots straight into the FirPE desktop (no “Press any key”). Inside PE, open the Windows Installer or the Win11 ISO and run setup.exe; TPM checks can be bypassed from the PE registry.')}</div>
            </div>
          </div>
          <div className="row-right" style={{ display: 'flex', gap: 6 }}>
            <input className="input rg-p-input" value={vmName} aria-label={tr('虚拟机名称', 'VM name')} onChange={(e) => setVmName(e.target.value)} />
            <Button variant="secondary" busy={busy === 'check-vm'} icon={<ShieldCheck size={13} aria-hidden="true" />} onClick={() => void runCheck()}>{tr('创建前检验', 'Check prerequisites')}</Button>
            <Button variant="primary" busy={busy === 'create-vm'} icon={<Plus size={13} aria-hidden="true" />} onClick={() => void createVM()}>{tr('创建并启动', 'Create & start')}</Button>
          </div>
        </div>
        {checkReport && (
          <div className={`notice ${checkReport.can_create ? 'notice-ok' : 'notice-error'}`} role="status">
            <span className="notice-main">
              {checkReport.can_create
                ? <CircleCheck size={15} className="notice-icon" aria-hidden="true" />
                : <XCircle size={15} className="notice-icon" aria-hidden="true" />}
              <span className="check-report">
                <span className="check-report-title">
                  {checkReport.can_create
                    ? tr('创建检验通过，可以创建虚拟机', 'Preflight passed — ready to create')
                    : tr('创建检验未通过，请先处理以下问题', 'Preflight failed — fix the issues below')}
                </span>
                {checkReport.checks.map((item) => (
                  <span className={`check-report-row ${item.level === 'error' ? 'check-error' : item.level === 'warn' ? 'check-warn' : 'check-ok'}`} key={item.key}>
                    {item.level === 'error' ? <XCircle size={12} aria-hidden="true" /> : item.level === 'warn' ? <AlertTriangle size={12} aria-hidden="true" /> : <CircleCheck size={12} aria-hidden="true" />}
                    <span><b>{item.label}</b>：{item.message}</span>
                  </span>
                ))}
              </span>
            </span>
          </div>
        )}
        {vms.length > 0 && (
          <div className="list">
            {vms.map((vm) => (
              <div className="row" key={vm.name}>
                <div className="health-advice-left">
                  <span className="health-advice-ic"><Monitor size={14} aria-hidden="true" /></span>
                  <div className="row-main">
                    <div className="row-title">{vm.name}</div>
                    <div className="row-sub">{vm.cpus} vCPU · {vm.memory_mib} MB · {vm.disk_gib} GB · {vm.installed ? tr('已弹出安装镜像', 'installer ejected') : tr('安装镜像仍挂载', 'installer attached')}</div>
                  </div>
                </div>
                <div className="row-right" style={{ display: 'flex', gap: 6 }}>
                  {!vm.installed && (
                    <Button variant="secondary" busy={busy === `eject:${vm.name}`} icon={<Trash2 size={13} aria-hidden="true" />} onClick={() => void ejectImage(vm)}>{tr('弹出镜像', 'Eject')}</Button>
                  )}
                  <Button variant="secondary" busy={busy === `move:${vm.name}`} icon={<FolderInput size={13} aria-hidden="true" />} onClick={() => void moveVMFolder(vm)}>{tr('迁移位置', 'Move')}</Button>
                </div>
              </div>
            ))}
          </div>
        )}
      </section>

      <div className="notice notice-warn" role="status">
        <span className="notice-main">
          <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
          <span>
            {tr(
              '启动时只直通 Windows 系统分区和 ESP，不直通整块磁盘；请不要在实体 Windows 正在运行时使用。首次启动可能需要授权一次分区读写。',
              'Booting passes through only the Windows system partition and its ESP, not the whole disk. Do not use it while Windows is running; first boot may require one-time partition authorization.',
            )}
          </span>
        </span>
      </div>

      {error && <div className="notice notice-error" role="alert"><span className="notice-main">{error}</span></div>}
      {notice && <div className="notice" role="status"><span className="notice-main"><CircleCheck size={15} className="notice-icon" aria-hidden="true" /> {notice}</span></div>}

      <section className="section">
        <div className="section-title">{tr('可启动的 Windows 安装', 'Bootable Windows installations')}</div>
        <div className="list">
          {bootable.length === 0 && (
            <div className="row">
              <div className="row-main">
                <div className="row-sub">{tr('未找到带 ESP 的 Windows/NTFS 系统盘', 'No Windows/NTFS system disk with an ESP was found')}</div>
              </div>
            </div>
          )}
          {bootable.map((d) => (
            <div className="row" key={d.path}>
              <div className="health-advice-left">
                <span className="health-advice-ic"><HardDrive size={14} aria-hidden="true" /></span>
                <div className="row-main">
                  <div className="row-title">{d.path} {d.system_label ? `· ${d.system_label}` : ''}</div>
                  <div className="row-sub">
                    {d.size} · {d.model || tr('未知磁盘', 'unknown disk')}
                    {' · '}{tr('系统分区', 'system')} {d.system_partition} ({d.system_size})
                    {' · '}{tr('ESP', 'ESP')} {d.efi_partition}
                  </div>
                </div>
              </div>
              <div className="row-right" style={{ display: 'flex', gap: 6 }}>
                <span className="health-check-val">
                  <CircleCheck size={13} aria-hidden="true" />
                  {d.writable ? tr('已授权读写', 'writable') : tr('启动时授权', 'authorize on boot')}
                </span>
                <Button
                  variant="primary"
                  busy={busy === `boot:${d.path}`}
                  icon={<Play size={13} aria-hidden="true" />}
                  onClick={() => void boot(d)}
                >
                  {tr('启动 Windows', 'Boot Windows')}
                </Button>
              </div>
            </div>
          ))}
        </div>
      </section>

      {disks.some((d) => !d.can_boot) && (
        <section className="section">
          <div className="section-title">{tr('已发现但不可直通', 'Detected but not passthrough-safe')}</div>
          <div className="list">
            {disks.filter((d) => !d.can_boot).map((d) => (
              <div className="row" key={d.path}>
                <div className="health-advice-left">
                  <span className="health-advice-ic"><Monitor size={14} aria-hidden="true" /></span>
                  <div className="row-main">
                    <div className="row-title">{d.path} {d.system_label ? `· ${d.system_label}` : ''}</div>
                    <div className="row-sub">{d.system_partition} · {d.reason || tr('不可启动', 'not bootable')}</div>
                  </div>
                </div>
              </div>
            ))}
          </div>
        </section>
      )}
    </div>
  )
}
