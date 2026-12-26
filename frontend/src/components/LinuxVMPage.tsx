import { AlertTriangle, CircleCheck, Download, FileText, HardDrive, Monitor, Play, Plus, RefreshCw, Square, Trash2 } from 'lucide-react'
import React, { useCallback, useEffect, useState } from 'react'
import '../i18n/domains/settings.gen'
import type { LinuxVMImage, LinuxVMInfo, Locale } from '../types'
import { Button } from '../ui/controls'
import { api } from '../wails'
import { LINUXVM_ID } from './Sidebar'

interface Props {
  locale: Locale
  onError: (title: string, e: unknown) => void
  onToast?: (title: string) => void
  /** When set (a Linux VM picked from the main VM list), show its detail page. */
  selectedName?: string
  driverID?: string
  onSelect?: (id: string) => void
}

function formatBytes(n?: number): string {
  if (!n || n <= 0) return '—'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i > 1 ? 2 : 0)} ${units[i]}`
}

function tailLines(text: string, max = 200): string {
  if (!text) return ''
  const lines = text.replace(/\s+$/, '').split('\n')
  return lines.length <= max ? lines.join('\n') : lines.slice(lines.length - max).join('\n')
}

/**
 * Linux VM page: create Linux guests from a built-in distro ISO (China
 * mirrors) or a user-picked local ISO and boot them with host QEMU/KVM.
 * Selecting a VM (or a VM picked in the main list) shows its detail view.
 */
export const LinuxVMPage: React.FC<Props> = ({ locale, onError, onToast, selectedName, driverID, onSelect }) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)
  const [images, setImages] = useState<LinuxVMImage[]>([])
  const [vms, setVms] = useState<LinuxVMInfo[]>([])
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [vmName, setVmName] = useState('linux')
  const [imageID, setImageID] = useState('')
  const [isoPath, setIsoPath] = useState('')
  const [cpus, setCpus] = useState(2)
  const [memoryMiB, setMemoryMiB] = useState(2048)
  const [diskGB, setDiskGB] = useState(20)
  const [focusName, setFocusName] = useState('')
  const [logKind, setLogKind] = useState<'qemu' | 'serial'>('qemu')
  const [logText, setLogText] = useState('')
  const [logBusy, setLogBusy] = useState(false)

  const focus = selectedName || focusName
  const focused = focus ? vms.find((v) => v.name === focus) : undefined
  const focusedName = focused?.name ?? ''

  const load = useCallback(async () => {
    try {
      const [imageList, vmList] = await Promise.all([api.ListLinuxVMImages(), api.ListLinuxVMs()])
      setImages(imageList ?? [])
      setVms(vmList ?? [])
    } catch (e) {
      onError(tr('读取 Linux 虚拟机数据失败', 'Failed to load Linux VM data'), e)
    }
  }, [onError, zh])

  useEffect(() => { void load() }, [load])

  useEffect(() => {
    if (imageID === '' && images.length > 0) {
      const first = images.find((i) => i.cached) ?? images[0]
      setImageID(first.id)
    }
  }, [images, imageID])

  const loadLog = useCallback(async () => {
    if (!focusedName) {
      setLogText('')
      return
    }
    setLogBusy(true)
    try {
      const text = await api.ReadVMLogs(driverID ?? 'builtin.driver.reims-macos', focusedName, logKind === 'serial')
      setLogText(text ?? '')
    } catch (e) {
      setLogText(e instanceof Error ? e.message : String(e))
    } finally {
      setLogBusy(false)
    }
  }, [focusedName, driverID, logKind])

  useEffect(() => {
    if (focusedName) void loadLog()
  }, [focusedName, loadLog, focused?.running])

  const downloadImage = async (image: LinuxVMImage) => {
    setBusy(`download:${image.id}`)
    setError('')
    setNotice('')
    try {
      await api.DownloadLinuxVMImage(image.id)
      onToast?.(tr(`已开始下载 ${image.name}`, `Downloading ${image.name}`))
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const deleteImage = async (image: LinuxVMImage) => {
    setBusy(`delimg:${image.id}`)
    setError('')
    setNotice('')
    try {
      await api.DeleteLinuxVMImage(image.id)
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const pickISO = async () => {
    setError('')
    setNotice('')
    try {
      const picked = await api.PickFile(tr('选择 Linux ISO 镜像', 'Select a Linux ISO image'), '*.iso')
      if (picked) {
        setIsoPath(picked)
        setImageID('local-iso')
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  const createVM = async () => {
    setError('')
    setNotice('')
    const useLocal = !!isoPath
    if (!useLocal && !imageID) {
      setError(tr('请先下载一个 Linux 镜像，或选择一个本地 ISO', 'Download a Linux image or pick a local ISO first'))
      return
    }
    setBusy('create-vm')
    try {
      await api.CreateLinuxVM(vmName, useLocal ? 'local-iso' : imageID, useLocal ? isoPath : '', cpus, memoryMiB, diskGB)
      onToast?.(tr(`已创建 Linux 虚拟机 ${vmName}`, `Created Linux VM ${vmName}`))
      await api.StartLinuxVM(vmName)
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const startVM = async (vm: LinuxVMInfo) => {
    setBusy(`start:${vm.name}`)
    setError('')
    setNotice('')
    try {
      await api.StartLinuxVM(vm.name)
      onToast?.(tr(`已启动 ${vm.name}`, `Started ${vm.name}`))
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const stopVM = async (vm: LinuxVMInfo) => {
    setBusy(`stop:${vm.name}`)
    setError('')
    setNotice('')
    try {
      await api.StopLinuxVM(vm.name)
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const ejectVM = async (vm: LinuxVMInfo) => {
    setBusy(`eject:${vm.name}`)
    setError('')
    setNotice('')
    try {
      await api.EjectLinuxISO(vm.name)
      onToast?.(tr(`已弹出 ${vm.name} 的安装镜像`, `Ejected installer from ${vm.name}`))
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const deleteVM = async (vm: LinuxVMInfo) => {
    setBusy(`delvm:${vm.name}`)
    setError('')
    setNotice('')
    try {
      await api.DeleteLinuxVM(vm.name)
      onToast?.(tr(`已删除 Linux 虚拟机 ${vm.name}`, `Deleted Linux VM ${vm.name}`))
      if (focusName === vm.name) setFocusName('')
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const rowActions = (vm: LinuxVMInfo) => (
    <div className="row-right" style={{ display: 'flex', gap: 6 }}>
      {vm.running
        ? (
          <Button variant="secondary" busy={busy === `stop:${vm.name}`} icon={<Square size={13} aria-hidden="true" />} onClick={() => void stopVM(vm)}>
            {tr('停止', 'Stop')}
          </Button>
        )
        : (
          <Button variant="primary" busy={busy === `start:${vm.name}`} icon={<Play size={13} aria-hidden="true" />} onClick={() => void startVM(vm)}>
            {tr('启动', 'Start')}
          </Button>
        )}
      {!vm.installed && (
        <Button variant="secondary" busy={busy === `eject:${vm.name}`} onClick={() => void ejectVM(vm)}>
          {tr('弹出镜像', 'Eject ISO')}
        </Button>
      )}
      <Button variant="secondary" busy={busy === `delvm:${vm.name}`} icon={<Trash2 size={13} aria-hidden="true" />} onClick={() => void deleteVM(vm)}>
        {tr('删除', 'Delete')}
      </Button>
    </div>
  )

  const detailRow = (label: string, value: React.ReactNode) => (
    <div className="row" key={label}>
      <div className="row-main">
        <div className="row-sub">{label}</div>
        <div className="row-title" style={{ wordBreak: 'break-all' }}>{value}</div>
      </div>
    </div>
  )

  let detailView: React.ReactNode = null
  if (focused) {
    const vm = focused
    const mediaName = vm.image_name || (vm.image === 'local-iso' ? (vm.iso ? vm.iso.split('/').pop() : 'local ISO') : vm.image)
    const backToList = () => {
      if (selectedName) onSelect?.(LINUXVM_ID)
      else setFocusName('')
    }
    detailView = (
      <div className="page">
        <header className="page-head">
          <div className="page-title">
            <h1>{vm.name}</h1>
            <span className="muted">· {tr('Linux 虚拟机', 'Linux VM')}</span>
          </div>
          <div className="actions" style={{ display: 'flex', gap: 6 }}>
            <Button variant="secondary" onClick={backToList}>{tr('返回列表', 'Back to list')}</Button>
            {vm.running
              ? (
                <Button variant="secondary" busy={busy === `stop:${vm.name}`} icon={<Square size={13} aria-hidden="true" />} onClick={() => void stopVM(vm)}>
                  {tr('停止', 'Stop')}
                </Button>
              )
              : (
                <Button variant="primary" busy={busy === `start:${vm.name}`} icon={<Play size={13} aria-hidden="true" />} onClick={() => void startVM(vm)}>
                  {tr('启动', 'Start')}
                </Button>
              )}
            {!vm.installed && (
              <Button variant="secondary" busy={busy === `eject:${vm.name}`} onClick={() => void ejectVM(vm)}>
                {tr('弹出镜像', 'Eject ISO')}
              </Button>
            )}
            <Button variant="secondary" busy={busy === `delvm:${vm.name}`} icon={<Trash2 size={13} aria-hidden="true" />} onClick={() => void deleteVM(vm)}>
              {tr('删除', 'Delete')}
            </Button>
          </div>
        </header>

        <section className="section">
          <div className="section-title">{tr('概况', 'Overview')}</div>
          <div className="list">
            {detailRow(tr('状态', 'State'), vm.running ? (
              <span><CircleCheck size={14} aria-hidden="true" /> {tr('运行中', 'Running')}{vm.pid ? ` · PID ${vm.pid}` : ''}</span>
            ) : tr('已停止', 'Stopped'))}
            {detailRow(tr('客户机系统', 'Guest OS'), 'Linux (x86_64)')}
            {detailRow(tr('虚拟化加速', 'Acceleration'), vm.accel || '—')}
            {detailRow(tr('创建时间', 'Created'), vm.created_at ? new Date(vm.created_at).toLocaleString() : '—')}
          </div>
        </section>

        <section className="section">
          <div className="section-title">{tr('硬件配置', 'Hardware')}</div>
          <div className="list">
            {detailRow(tr('vCPU', 'vCPUs'), String(vm.cpus))}
            {detailRow(tr('内存', 'Memory'), `${vm.memory_mib} MiB`)}
            {detailRow(tr('系统盘容量', 'Disk size'), `${vm.disk_gib} GB`)}
            {detailRow(tr('磁盘占用', 'Disk usage'), formatBytes(vm.disk_bytes))}
          </div>
        </section>

        <section className="section">
          <div className="section-title">{tr('安装介质', 'Install media')}</div>
          <div className="list">
            <div className="row">
              <div className="health-advice-left">
                <span className="health-advice-ic"><Monitor size={14} aria-hidden="true" /></span>
                <div className="row-main">
                  <div className="row-title">{mediaName}</div>
                  <div className="row-sub">
                    {vm.image === 'local-iso'
                      ? tr('本地 ISO 镜像', 'Local ISO image')
                      : tr(`内置镜像 · ${vm.image}`, `Built-in image · ${vm.image}`)}
                    {' · '}
                    {vm.installed
                      ? tr('已安装（安装镜像已弹出，之后从磁盘启动）', 'Installed (installer ejected, boots from disk)')
                      : tr('尚未安装（启动时从安装镜像引导）', 'Not installed yet (boots the installer)')}
                  </div>
                </div>
              </div>
            </div>
            {vm.iso && detailRow(tr('ISO 路径', 'ISO path'), vm.iso)}
          </div>
        </section>

        <section className="section">
          <div className="section-title">{tr('文件位置', 'Files')}</div>
          <div className="list">
            {vm.directory && detailRow(tr('虚拟机目录', 'VM directory'), vm.directory)}
            {detailRow(tr('磁盘文件', 'Disk image'), vm.disk_path || 'disk.qcow2')}
          </div>
        </section>

        <section className="section">
          <div className="section-title" style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <span>{tr('日志', 'Logs')}</span>
            <Button
              variant={logKind === 'qemu' ? 'primary' : 'secondary'}
              onClick={() => setLogKind('qemu')}
            >
              {tr('QEMU 日志', 'QEMU log')}
            </Button>
            <Button
              variant={logKind === 'serial' ? 'primary' : 'secondary'}
              onClick={() => setLogKind('serial')}
            >
              {tr('串口日志', 'Serial log')}
            </Button>
            <Button variant="secondary" busy={logBusy} icon={<RefreshCw size={13} aria-hidden="true" />} onClick={() => void loadLog()}>
              {tr('刷新', 'Refresh')}
            </Button>
          </div>
          {tailLines(logText)
            ? (
              <pre style={{ maxHeight: 320, overflow: 'auto', whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 12, margin: 0 }}>
                {tailLines(logText)}
              </pre>
            )
            : (
              <div className="row">
                <div className="row-main" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                  <FileText size={14} aria-hidden="true" />
                  <div className="row-sub">{tr('暂无日志输出', 'No log output yet')}</div>
                </div>
              </div>
            )}
        </section>

        {error && <div className="notice notice-error" role="alert"><span className="notice-main">{error}</span></div>}
      </div>
    )
  }

  return detailView ?? (
    <div className="page">
      <header className="page-head">
        <div className="page-title"><h1>{tr('Linux 虚拟机', 'Linux VMs')}</h1></div>
        <div className="actions">
          <Button variant="secondary" icon={<RefreshCw size={13} aria-hidden="true" />} onClick={() => void load()}>
            {tr('刷新', 'Refresh')}
          </Button>
        </div>
      </header>

      <section className="section">
        <div className="section-title">{tr('内置 Linux 镜像', 'Built-in Linux images')}</div>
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
                  <div className="row-sub">{image.version} · {image.arch} · {image.size}</div>
                </div>
              </div>
              <div className="row-right" style={{ display: 'flex', gap: 6 }}>
                {image.cached
                  ? (
                    <>
                      <span className="health-check-val"><CircleCheck size={13} aria-hidden="true" /> {tr('已下载', 'downloaded')}</span>
                      <Button variant="secondary" busy={busy === `delimg:${image.id}`} icon={<Trash2 size={13} aria-hidden="true" />} onClick={() => void deleteImage(image)}>
                        {tr('删除', 'Remove')}
                      </Button>
                    </>
                  )
                  : (
                    <Button variant="secondary" busy={busy === `download:${image.id}`} icon={<Download size={13} aria-hidden="true" />} onClick={() => void downloadImage(image)}>
                      {tr('下载镜像', 'Download')}
                    </Button>
                  )}
              </div>
            </div>
          ))}
        </div>
      </section>

      <section className="section">
        <div className="section-title">{tr('本地 ISO', 'Local ISO')}</div>
        <div className="row">
          <div className="health-advice-left">
            <span className="health-advice-ic"><HardDrive size={14} aria-hidden="true" /></span>
            <div className="row-main">
              <div className="row-title">{isoPath ? isoPath.split('/').pop() : tr('未选择本地 ISO', 'No local ISO selected')}</div>
              <div className="row-sub">
                {isoPath || tr('可选：使用本机已有的 Linux 安装 ISO（.iso）；选择后将优先于上方内置镜像。', 'Optional: use an existing local Linux installer ISO (.iso); it takes priority over the built-in image above.')}
              </div>
            </div>
          </div>
          <div className="row-right" style={{ display: 'flex', gap: 6 }}>
            <Button variant="secondary" icon={<Plus size={13} aria-hidden="true" />} onClick={() => void pickISO()}>
              {tr('选择本地 ISO…', 'Pick local ISO…')}
            </Button>
            {isoPath && (
              <Button variant="secondary" onClick={() => setIsoPath('')}>{tr('清除', 'Clear')}</Button>
            )}
          </div>
        </div>
      </section>

      <section className="section">
        <div className="section-title">{tr('新建 Linux 虚拟机', 'Create a Linux VM')}</div>
        <div className="row">
          <div className="health-advice-left">
            <span className="health-advice-ic"><Plus size={14} aria-hidden="true" /></span>
            <div className="row-main">
              <div className="row-title">{tr('用镜像或本地 ISO 创建并启动', 'Create and start from an image or local ISO')}</div>
              <div className="row-sub">{tr('创建后以 QEMU/KVM 打开 GTK 窗口安装系统；装好后点「弹出镜像」，之后启动直接从磁盘进入。', 'The VM opens in a QEMU/KVM GTK window; after installing, click "Eject ISO" so later boots start from disk.')}</div>
            </div>
          </div>
        </div>
        <div className="row" style={{ display: 'flex', gap: 8, flexWrap: 'wrap', alignItems: 'center' }}>
          <input className="input rg-p-input" style={{ maxWidth: 160 }} value={vmName} aria-label={tr('虚拟机名称', 'VM name')} onChange={(e) => setVmName(e.target.value)} />
          <select
            className="input rg-p-input"
            style={{ maxWidth: 260 }}
            value={isoPath ? 'local-iso' : imageID}
            aria-label={tr('安装镜像', 'Install image')}
            onChange={(e) => {
              const v = e.target.value
              if (v === 'local-iso') return
              setIsoPath('')
              setImageID(v)
            }}
          >
            {isoPath && <option value="local-iso">{tr('本地 ISO：', 'Local ISO: ')}{isoPath.split('/').pop()}</option>}
            {images.map((image) => (
              <option key={image.id} value={image.id} disabled={!image.cached}>
                {image.name}{image.cached ? '' : tr('（未下载）', ' (not downloaded)')}
              </option>
            ))}
          </select>
          <input className="input rg-p-input" type="number" min={1} max={8} style={{ maxWidth: 90 }} value={cpus} aria-label={tr('vCPU', 'vCPU')} title={tr('vCPU 核心数', 'vCPU cores')} onChange={(e) => setCpus(Number(e.target.value) || 2)} />
          <input className="input rg-p-input" type="number" min={256} step={256} style={{ maxWidth: 110 }} value={memoryMiB} aria-label={tr('内存 (MiB)', 'Memory (MiB)')} title={tr('内存 (MiB)', 'Memory (MiB)')} onChange={(e) => setMemoryMiB(Number(e.target.value) || 2048)} />
          <input className="input rg-p-input" type="number" min={8} style={{ maxWidth: 100 }} value={diskGB} aria-label={tr('磁盘 (GB)', 'Disk (GB)')} title={tr('磁盘 (GB)', 'Disk (GB)')} onChange={(e) => setDiskGB(Number(e.target.value) || 20)} />
          <Button variant="primary" busy={busy === 'create-vm'} icon={<Plus size={13} aria-hidden="true" />} onClick={() => void createVM()}>
            {tr('创建并启动', 'Create & start')}
          </Button>
        </div>
        {!isoPath && !images.some((i) => i.cached) && (
          <div className="notice notice-warn" role="status">
            <span className="notice-main">
              <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
              <span>{tr('还没有已下载的内置镜像；请先下载上方某个镜像，或选择本地 ISO。', 'No downloaded built-in image yet; download one above or pick a local ISO.')}</span>
            </span>
          </div>
        )}
      </section>

      <section className="section">
        <div className="section-title">{tr('Linux 虚拟机列表', 'Linux virtual machines')}</div>
        <div className="list">
          {vms.length === 0 && (
            <div className="row">
              <div className="row-main"><div className="row-sub">{tr('还没有 Linux 虚拟机', 'No Linux VMs yet')}</div></div>
            </div>
          )}
          {vms.map((vm) => (
            <div className="row" key={vm.name}>
              <div className="health-advice-left">
                <span className="health-advice-ic"><Monitor size={14} aria-hidden="true" /></span>
                <div className="row-main">
                  <div className="row-title">{vm.name} · {vm.image === 'local-iso' ? (vm.iso || 'local ISO') : vm.image}</div>
                  <div className="row-sub">
                    {vm.cpus} vCPU · {vm.memory_mib} MB · {vm.disk_gib} GB · {vm.installed ? tr('安装镜像已弹出', 'installer ejected') : tr('安装镜像已挂载', 'installer attached')} · {vm.running ? tr('运行中', 'running') : tr('已停止', 'stopped')}
                  </div>
                </div>
              </div>
              <div className="row-right" style={{ display: 'flex', gap: 6 }}>
                <Button variant="secondary" onClick={() => setFocusName(vm.name)}>
                  {tr('详情', 'Details')}
                </Button>
                {rowActions(vm)}
              </div>
            </div>
          ))}
        </div>
      </section>

      {error && <div className="notice notice-error" role="alert"><span className="notice-main">{error}</span></div>}
      {notice && <div className="notice" role="status"><span className="notice-main"><CircleCheck size={15} className="notice-icon" aria-hidden="true" /> {notice}</span></div>}
    </div>
  )
}
