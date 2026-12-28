import { AlertTriangle, CircleCheck, Disc, Download, FolderInput, HardDrive, Monitor, Play, Plus, RefreshCw, Save, ScanSearch, ShieldCheck, Square, Trash2, Usb, XCircle } from 'lucide-react'
import React, { useCallback, useEffect, useState } from 'react'
import '../i18n/domains/settings.gen'
import type { HostReport, LinuxRawDisk, LinuxVMImage, LinuxVMInfo, Locale, Task, VMCreateCheckReport } from '../types'
import { findRunningSaveTask } from '../lib/tasks'
import { Button, IconButton } from '../ui/controls'
import { api } from '../wails'
import { DistroIcon } from './DistroIcon'
import { LinuxVMDetail } from './LinuxVMDetail'
import { TaskProgressInline } from './TaskProgressInline'
import { LINUXVM_ID } from './Sidebar'

type LinuxVMPageFamily = 'ios' | 'windows' | 'linux'

const imageIconID = (image: LinuxVMImage): string => {
  if (image.id.includes('phoenix') || /phoenix|凤凰/i.test(image.name)) return 'phoenix'
  return image.family === 'windows' ? 'windows'
    : image.family === 'android' ? 'android'
    : image.family === 'ios' ? 'ios'
    : 'linux'
}

interface Props {
  locale: Locale
  onError: (title: string, e: unknown) => void
  onToast?: (title: string) => void
  /** When set (a Linux VM picked from the main VM list), show its detail page. */
  selectedName?: string
  driverID?: string
  host?: HostReport
  tasks?: Task[]
  /** Restrict this page to one guest family so iOS and Windows stay separate. */
  pageFamily?: LinuxVMPageFamily
  /** Sidebar id to return to when leaving the detail view. */
  pageId?: string
  onSelect?: (id: string) => void
}

/**
 * Unified embedded-QEMU VM page. Each sidebar entry (iOS / Windows / Linux)
 * renders this page with a fixed pageFamily, so images, VMs, creation and
 * storage are isolated per guest family while sharing the same UI machinery.
 */
export const LinuxVMPage: React.FC<Props> = ({
  locale, onError, onToast, selectedName, driverID, host, tasks = [],
  pageFamily = 'linux', pageId = LINUXVM_ID, onSelect,
}) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)
  const familyMatch = (family?: string) => pageFamily === 'ios' ? family === 'ios'
    : pageFamily === 'windows' ? family === 'windows'
    : family !== 'ios' && family !== 'windows'
  const familyTitle = pageFamily === 'ios' ? tr('iOS 虚拟机', 'iOS VMs')
    : pageFamily === 'windows' ? tr('Windows 虚拟机', 'Windows VMs')
    : tr('Linux 虚拟机', 'Linux VMs')
  const isIOSPage = pageFamily === 'ios'
  const [images, setImages] = useState<LinuxVMImage[]>([])
  const [vms, setVms] = useState<LinuxVMInfo[]>([])
  const [rawDisks, setRawDisks] = useState<LinuxRawDisk[]>([])
  const [busy, setBusy] = useState('')
  const [downloadTaskIDs, setDownloadTaskIDs] = useState<Record<string, string>>({})
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [checkReport, setCheckReport] = useState<VMCreateCheckReport | null>(null)
  const [vmName, setVmName] = useState('linux')
  const [imageID, setImageID] = useState('')
  const [isoPath, setIsoPath] = useState('')
  const [cpus, setCpus] = useState(2)
  const [memoryMiB, setMemoryMiB] = useState(2048)
  const [diskGB, setDiskGB] = useState(20)
  const [focusName, setFocusName] = useState('')
  // Physical-disk boot (a Linux system installed on an external drive).
  const [rawDiskPaths, setRawDiskPaths] = useState<string[]>([])
  const [rawVMName, setRawVMName] = useState('linux-usb')
  const [rawFirmware, setRawFirmware] = useState('')
  const [rawCPUs, setRawCPUs] = useState(2)
  const [rawMemoryMiB, setRawMemoryMiB] = useState(2048)
  const [identifying, setIdentifying] = useState('')

  const visibleImages = images.filter((i) => familyMatch(i.family))
  const visibleVMs = vms.filter((v) => familyMatch(v.guest_family))
  const focus = selectedName || focusName
  const focused = focus ? visibleVMs.find((v) => v.name === focus) : undefined
  const saveTask = findRunningSaveTask(tasks)
  const downloadTaskFor = (image: LinuxVMImage) => {
    const taskID = downloadTaskIDs[image.id]
    const byID = taskID ? tasks.find((x) => x.id === taskID && x.status === 'running') : undefined
    if (byID) return byID
    return tasks.find((x) => x.kind === 'linux-image-download' && x.status === 'running' &&
      (x.subject === image.name || x.step === `downloading ${image.name}`))
  }

  const load = useCallback(async () => {
    try {
      const [imageList, vmList, diskList] = await Promise.all([api.ListLinuxVMImages(), api.ListLinuxVMs(), api.ListLinuxRawDisks()])
      setImages(imageList ?? [])
      setVms(vmList ?? [])
      setRawDisks(diskList ?? [])
    } catch (e) {
      onError(tr('读取虚拟机数据失败', 'Failed to load VM data'), e)
    }
  }, [onError, zh])

  // Keep the running state (and live disk size / PID) fresh while the page is
  // open, so the detail page switches to live metrics as soon as a VM boots.
  const refreshVMs = useCallback(async () => {
    try {
      const vmList = (await api.ListLinuxVMs()) ?? []
      setVms((prev) => (JSON.stringify(prev) === JSON.stringify(vmList) ? prev : vmList))
    } catch {
      // keep the last snapshot; the main load() surfaces errors
    }
  }, [])

  useEffect(() => { void load() }, [load])

  useEffect(() => {
    const tick = () => {
      if (!document.hidden) void refreshVMs()
    }
    const timer = window.setInterval(tick, 2000)
    window.addEventListener('focus', tick)
    document.addEventListener('visibilitychange', tick)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener('focus', tick)
      document.removeEventListener('visibilitychange', tick)
    }
  }, [refreshVMs])

  // Pick a default VM name for the current system page that does not collide
  // with an existing VM, so clicking "Create & start" right away works.
  const suggestedVMName = (family: LinuxVMPageFamily, existing: LinuxVMInfo[]) => {
    const base = family === 'ios' ? 'ios' : family === 'windows' ? 'windows' : 'linux'
    const taken = new Set(existing.map((v) => v.name.toLowerCase()))
    if (!taken.has(base)) return base
    for (let i = 2; i < 100; i++) {
      const candidate = `${base}-${i}`
      if (!taken.has(candidate)) return candidate
    }
    return `${base}-${Date.now()}`
  }
  const autoNames = ['linux', 'windows', 'ios']
  useEffect(() => {
    setImageID('')
    setVmName(suggestedVMName(pageFamily, vms))
    setIsoPath('')
  }, [pageFamily])
  useEffect(() => {
    // Once VM data loads, avoid leaving the default name colliding with an
    // existing VM, but never overwrite a name the user typed.
    if (autoNames.includes(vmName) || /^(linux|windows|ios)-\d+$/.test(vmName)) {
      setVmName(suggestedVMName(pageFamily, vms))
    }
  }, [vms, pageFamily])

  useEffect(() => {
    if (imageID === '' && images.length > 0) {
      const candidates = images.filter((i) => familyMatch(i.family))
      const first = candidates.find((i) => i.cached) ?? candidates[0]
      if (first) setImageID(first.id)
    }
  }, [images, imageID, pageFamily])

  const downloadImage = async (image: LinuxVMImage) => {
    setBusy(`download:${image.id}`)
    setError('')
    setNotice('')
    try {
      const taskID = await api.DownloadLinuxVMImage(image.id)
      if (taskID) setDownloadTaskIDs((prev) => ({ ...prev, [image.id]: taskID }))
      onToast?.(tr(`已开始下载 ${image.name}`, `Downloading ${image.name}`))
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const saveImage = async (image: LinuxVMImage) => {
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
      const picked = await api.PickFile(
        isIOSPage
          ? tr('选择 iOS IPSW 固件', 'Select an iOS IPSW image')
          : tr('选择 Linux / Windows ISO 镜像', 'Select a Linux / Windows ISO image'),
        isIOSPage ? '*.ipsw' : '*.iso',
      )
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
    if (useLocal) {
      const lower = isoPath.toLowerCase()
      if (isIOSPage && !lower.endsWith('.ipsw')) {
        setError(tr('iOS 虚拟机请使用 .ipsw 固件镜像', 'iOS VMs require a .ipsw firmware image'))
        return
      }
      if (!isIOSPage && lower.endsWith('.ipsw')) {
        setError(tr('.ipsw 固件仅用于 iOS 虚拟机，请切换到 iOS 页面创建', '.ipsw firmware is for iOS VMs only; switch to the iOS page'))
        return
      }
    } else if (!visibleImages.some((i) => i.id === imageID && i.cached)) {
      setError(tr('请先下载一个当前系统的内置镜像，或选择一个本地镜像', 'Download a built-in image for this system or pick a local image first'))
      return
    }
    const name = vmName.trim()
    if (!name) {
      setError(tr('请填写虚拟机名称', 'Enter a VM name'))
      return
    }
    setBusy('create-vm')
    try {
      // Preflight first so any missing prerequisite produces an explicit
      // reason instead of an unresponsive create button.
      const report = await api.CheckVMCreate(name, useLocal ? 'local-iso' : imageID, useLocal ? isoPath : '', pageFamily, cpus, memoryMiB, diskGB)
      setCheckReport(report)
      const blocking = report?.checks.filter((c) => c.level === 'error') ?? []
      if (report && !report.can_create) {
        setError(blocking.map((c) => `${c.label}: ${c.message}`).join('；'))
        return
      }
      await api.CreateLinuxVMForFamily(name, useLocal ? 'local-iso' : imageID, useLocal ? isoPath : '', pageFamily, cpus, memoryMiB, diskGB)
      onToast?.(tr(`已创建虚拟机 ${name}`, `Created VM ${name}`))
      await api.StartLinuxVM(name)
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const runCheck = async () => {
    setBusy('check-vm')
    setError('')
    try {
      const report = await api.CheckVMCreate(vmName, isoPath ? 'local-iso' : imageID, isoPath, pageFamily, cpus, memoryMiB, diskGB)
      setCheckReport(report)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const identifyOS = async (diskPath: string) => {
    setError('')
    setNotice('')
    setIdentifying(diskPath)
    try {
      const res = await api.IdentifyLinuxDiskOS(diskPath)
      if (res?.os_id) {
        setNotice(tr(`已识别系统：${res.os_name || res.os_id}`, `Detected system: ${res.os_name || res.os_id}`))
      } else {
        setNotice(tr('未识别出该系统（可能是数据盘或非 Linux 系统）', 'No system detected (data disk or non-Linux)'))
      }
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setIdentifying('')
    }
  }

  const toggleDisk = (disk: LinuxRawDisk) => {
    if (disk.host_used) return
    setRawDiskPaths((prev) => {
      const on = prev.includes(disk.path)
      if (on) return prev.filter((p) => p !== disk.path)
      // Selecting a whole disk clears its partitions (they are covered by it).
      const parts = rawDisks.filter((p) => !p.is_disk && p.disk === disk.disk).map((p) => p.path)
      return [...prev.filter((p) => !parts.includes(p)), disk.path]
    })
  }

  const togglePart = (p: LinuxRawDisk) => {
    if (p.host_used) return
    setRawDiskPaths((prev) => {
      const on = prev.includes(p.path)
      if (on) return prev.filter((x) => x !== p.path)
      // Selecting a partition clears the whole-disk selection of its parent.
      const parent = `/dev/${p.disk}`
      return [...prev.filter((x) => x !== parent), p.path]
    })
  }

  const createRawVM = async () => {
    setError('')
    setNotice('')
    if (rawDiskPaths.length === 0) {
      setError(tr('请先在下方选择一个移动硬盘（整盘，或一个/多个分区）', 'Pick an external drive (whole disk, or one or more partitions) below first'))
      return
    }
    for (const path of rawDiskPaths) {
      const disk = rawDisks.find((d) => d.path === path)
      if (!disk) {
        setError(tr('所选设备已断开，请重新选择', 'The selected device is gone; pick it again'))
        return
      }
      if (disk.host_used) {
        setError(tr(`该设备承载宿主机系统的 ${disk.host_used}，不能直通`, `This device serves the host's ${disk.host_used} and cannot be passed through`))
        return
      }
    }
    const target = rawDiskPaths.join(', ')
    setBusy('create-raw')
    try {
      await api.CreateLinuxRawVM(rawVMName, rawDiskPaths, rawFirmware, rawCPUs, rawMemoryMiB)
      onToast?.(tr(`已创建 ${rawVMName}（直通 ${target}，数据写入物理磁盘）`, `Created ${rawVMName} (passthrough ${target}, writes go to the physical disk)`))
      try {
        await api.StartLinuxVM(rawVMName)
      } catch (startErr) {
        // The VM exists; surface the boot error below instead of failing the create.
        setError(startErr instanceof Error ? startErr.message : String(startErr))
      }
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const startVM = async (vm: LinuxVMInfo) => {    setBusy(`start:${vm.name}`)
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

  const setExtraISO = async (vm: LinuxVMInfo, isoPath: string) => {
    setBusy(`extra:${vm.name}`)
    setError('')
    setNotice('')
    try {
      await api.SetLinuxExtraISO(vm.name, isoPath)
      onToast?.(isoPath
        ? tr(`已为 ${vm.name} 挂载第二镜像`, `Attached second ISO to ${vm.name}`)
        : tr(`已弹出 ${vm.name} 的第二镜像`, `Ejected second ISO from ${vm.name}`))
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const pickExtraISO = async (vm: LinuxVMInfo) => {
    setError('')
    setNotice('')
    try {
      const picked = await api.PickFile(
        tr('选择第二镜像（PE 内安装系统用 ISO）', 'Select a second ISO image (for installing inside PE)'),
        '*.iso',
      )
      if (picked) await setExtraISO(vm, picked)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  const deleteVM = async (vm: LinuxVMInfo) => {
    setBusy(`delvm:${vm.name}`)
    setError('')
    setNotice('')
    try {
      await api.DeleteLinuxVM(vm.name)
      onToast?.(tr(`已删除虚拟机 ${vm.name}`, `Deleted VM ${vm.name}`))
      if (focusName === vm.name) setFocusName('')
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const moveVMFolder = async (vm: LinuxVMInfo) => {
    if (vm.running) {
      setError(tr('请先停止虚拟机再迁移位置', 'Stop the VM before moving it'))
      return
    }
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
      {!isIOSPage && (
        <IconButton
          small
          icon={<Disc size={14} aria-hidden="true" />}
          label={vm.extra_iso
            ? tr(`第二镜像：${vm.extra_iso.split('/').pop()}（点击弹出）`, `Second ISO: ${vm.extra_iso.split('/').pop()} (click to eject)`)
            : tr('添加第二镜像（PE 内安装系统）', 'Add second ISO (install inside PE)')}
          busy={busy === `extra:${vm.name}`}
          disabled={!!busy}
          onClick={() => void (vm.extra_iso ? setExtraISO(vm, '') : pickExtraISO(vm))}
        />
      )}
      <IconButton
        small
        icon={<FolderInput size={14} aria-hidden="true" />}
        label={vm.directory
          ? tr(`迁移虚拟机位置（当前：${vm.directory}）`, `Move VM folder (current: ${vm.directory})`)
          : tr('迁移虚拟机位置', 'Move VM folder')}
        busy={busy === `move:${vm.name}`}
        disabled={!!busy || vm.running}
        onClick={() => void moveVMFolder(vm)}
      />
      <Button variant="secondary" busy={busy === `delvm:${vm.name}`} icon={<Trash2 size={13} aria-hidden="true" />} onClick={() => void deleteVM(vm)}>
        {tr('删除', 'Delete')}
      </Button>
    </div>
  )

  if (focused) {
    const backToList = () => {
      if (selectedName) onSelect?.(pageId)
      else setFocusName('')
    }
    return (
      <LinuxVMDetail
        locale={locale}
        driverID={driverID ?? 'builtin.driver.reims-macos'}
        vm={focused}
        host={host}
        onToast={onToast}
        busy={busy}
        onBack={backToList}
        onRefresh={load}
        onStart={startVM}
        onStop={stopVM}
        onEject={ejectVM}
        onPickExtraISO={pickExtraISO}
        onSetExtraISO={setExtraISO}
        onDelete={async (vm) => {
          await deleteVM(vm)
          if (selectedName) onSelect?.(pageId)
        }}
      />
    )
  }

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title"><h1>{familyTitle}</h1></div>
        <div className="actions">
          <Button variant="secondary" icon={<RefreshCw size={13} aria-hidden="true" />} onClick={() => void load()}>
            {tr('刷新', 'Refresh')}
          </Button>
        </div>
      </header>

      <section className="section">
        <div className="section-title">{isIOSPage
          ? tr('内置 iOS 固件镜像', 'Built-in iOS firmware images')
          : pageFamily === 'windows'
            ? tr('内置 Windows 系统镜像', 'Built-in Windows images')
            : tr('内置系统镜像（Linux / Android）', 'Built-in system images (Linux / Android)')}</div>
        <div className="list">
          {visibleImages.length === 0 && (
            <div className="row"><div className="row-main"><div className="row-sub">{tr('暂无内置镜像', 'No built-in images')}</div></div></div>
          )}
          {visibleImages.map((image) => {
            const downloadTask = downloadTaskFor(image)
            return (
              <div className="row" key={image.id}>
                <div className="health-advice-left">
                  <DistroIcon id={imageIconID(image)} size={18} title={image.name} />
                  <div className="row-main">
                    <div className="row-title">{image.name}</div>
                    <div className="row-sub">{image.version} · {image.arch} · {image.size}</div>
                    {downloadTask && <TaskProgressInline task={downloadTask} iconSize={13} />}
                  </div>
                </div>
                <div className="row-right" style={{ display: 'flex', gap: 6 }}>
                  {image.cached
                    ? (
                      <>
                        <span className="health-check-val"><CircleCheck size={13} aria-hidden="true" /> {tr('已下载', 'downloaded')}</span>
                        <Button variant="secondary" busy={busy === `save:${image.id}`} icon={<Save size={13} aria-hidden="true" />} onClick={() => void saveImage(image)}>
                          {tr('另存为…', 'Save as…')}
                        </Button>
                        {busy === `save:${image.id}` && saveTask && <TaskProgressInline task={saveTask} as="span" iconSize={13} />}
                        <Button variant="secondary" busy={busy === `delimg:${image.id}`} icon={<Trash2 size={13} aria-hidden="true" />} onClick={() => void deleteImage(image)}>
                          {tr('删除', 'Remove')}
                        </Button>
                      </>
                    )
                    : (
                      <Button
                        variant="secondary"
                        busy={!!downloadTask || busy === `download:${image.id}`}
                        disabled={!!downloadTask}
                        icon={<Download size={13} aria-hidden="true" />}
                        onClick={() => void downloadImage(image)}
                      >
                        {downloadTask ? tr('下载中…', 'Downloading…') : tr('下载镜像', 'Download')}
                      </Button>
                    )}
                </div>
              </div>
            )
          })}
        </div>
      </section>

      <section className="section">
        <div className="section-title">{isIOSPage ? tr('本地 IPSW 固件', 'Local IPSW') : tr('本地 ISO', 'Local ISO')}</div>
        <div className="row">
          <div className="health-advice-left">
            <span className="health-advice-ic"><HardDrive size={14} aria-hidden="true" /></span>
            <div className="row-main">
              <div className="row-title">{isoPath ? isoPath.split('/').pop() : tr(isIOSPage ? '未选择本地 IPSW' : '未选择本地 ISO', isIOSPage ? 'No local IPSW selected' : 'No local ISO selected')}</div>
              <div className="row-sub">
                {isoPath || (isIOSPage
                  ? tr('可选：使用本机已有的 .ipsw 固件；选择后将优先于上方内置镜像。', 'Optional: use an existing local .ipsw firmware; it takes priority over the built-in image above.')
                  : tr('可选：使用本机已有的 Linux / Windows 安装或 PE 维护 ISO（.iso）；选择后将优先于上方内置镜像。', 'Optional: use an existing local Linux / Windows installer or PE ISO (.iso); it takes priority over the built-in image above.'))}
              </div>
            </div>
          </div>
          <div className="row-right" style={{ display: 'flex', gap: 6 }}>
            <Button variant="secondary" icon={<Plus size={13} aria-hidden="true" />} onClick={() => void pickISO()}>
              {tr(isIOSPage ? '选择本地 IPSW…' : '选择本地 ISO…', isIOSPage ? 'Pick local IPSW…' : 'Pick local ISO…')}
            </Button>
            {isoPath && (
              <Button variant="secondary" onClick={() => setIsoPath('')}>{tr('清除', 'Clear')}</Button>
            )}
          </div>
        </div>
      </section>

      <section className="section">
        <div className="section-title">{isIOSPage
          ? tr('新建 iOS 虚拟机', 'Create an iOS VM')
          : pageFamily === 'windows'
            ? tr('新建 Windows 虚拟机', 'Create a Windows VM')
            : tr('新建 Linux 虚拟机', 'Create a Linux VM')}</div>
        <div className="row">
          <div className="health-advice-left">
            <span className="health-advice-ic"><Plus size={14} aria-hidden="true" /></span>
            <div className="row-main">
              <div className="row-title">{isIOSPage
                ? tr('用 iOS 固件创建并启动', 'Create and start from iOS firmware')
                : tr('用镜像或本地 ISO 创建并启动', 'Create and start from an image or local ISO')}</div>
              <div className="row-sub">{isIOSPage
                ? tr('iOS 虚拟机使用 ARM64 固件，配置与磁盘独立存放在 ios 目录，不与 Windows 共用。', 'iOS VMs use ARM64 firmware and store their config and disk in a separate ios directory, isolated from Windows.')
                : pageFamily === 'windows'
                  ? tr('创建后以内嵌 QEMU/KVM 画面安装系统（内置 Windows 镜像自动配好 IDE 控制器与 UEFI）；配置与磁盘独立存放在 windows 目录。', 'The VM boots in the embedded QEMU/KVM display (built-in Windows images auto-configure IDE + UEFI); config and disk live in a separate windows directory.')
                  : tr('创建后以内嵌 QEMU/KVM 画面安装系统；装好后点「弹出镜像」，之后启动直接从磁盘进入。', 'The VM boots in the embedded QEMU/KVM display; after installing, click "Eject ISO" so later boots start from disk.')}</div>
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
            {isoPath && <option value="local-iso">{tr(isIOSPage ? '本地 IPSW：' : '本地 ISO：', isIOSPage ? 'Local IPSW: ' : 'Local ISO: ')}{isoPath.split('/').pop()}</option>}
            {visibleImages.map((image) => (
              <option key={image.id} value={image.id} disabled={!image.cached}>
                {image.name}{image.cached ? '' : tr('（未下载）', ' (not downloaded)')}
              </option>
            ))}
          </select>
          <input className="input rg-p-input" type="number" min={1} max={8} style={{ maxWidth: 90 }} value={cpus} aria-label={tr('vCPU', 'vCPU')} title={tr('vCPU 核心数', 'vCPU cores')} onChange={(e) => setCpus(Number(e.target.value) || 2)} />
          <input className="input rg-p-input" type="number" min={256} step={256} style={{ maxWidth: 110 }} value={memoryMiB} aria-label={tr('内存 (MiB)', 'Memory (MiB)')} title={tr('内存 (MiB)', 'Memory (MiB)')} onChange={(e) => setMemoryMiB(Number(e.target.value) || 2048)} />
          <input className="input rg-p-input" type="number" min={8} style={{ maxWidth: 100 }} value={diskGB} aria-label={tr('磁盘 (GB)', 'Disk (GB)')} title={tr('磁盘 (GB)', 'Disk (GB)')} onChange={(e) => setDiskGB(Number(e.target.value) || 20)} />
          <Button variant="secondary" busy={busy === 'check-vm'} icon={<ShieldCheck size={13} aria-hidden="true" />} onClick={() => void runCheck()}>
            {tr('创建前检验', 'Check prerequisites')}
          </Button>
          <Button variant="primary" busy={busy === 'create-vm'} icon={<Plus size={13} aria-hidden="true" />} onClick={() => void createVM()}>
            {tr('创建并启动', 'Create & start')}
          </Button>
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
        {!isoPath && !visibleImages.some((i) => i.cached) && (
          <div className="notice notice-warn" role="status">
            <span className="notice-main">
              <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
              <span>{tr(isIOSPage
                ? '还没有已下载的 iOS 固件；请先下载上方某个 iOS 镜像，或选择本地 IPSW。'
                : '还没有已下载的内置镜像；请先下载上方对应系统的镜像，或选择本地 ISO。',
              isIOSPage
                ? 'No downloaded iOS firmware yet; download an iOS image above or pick a local IPSW.'
                : 'No downloaded built-in image yet; download an image for this system above or pick a local ISO.')}</span>
            </span>
          </div>
        )}
      </section>

      {!isIOSPage && (
      <section className="section">
        <div className="section-title">{tr('从移动硬盘启动系统（Linux / Windows，数据永久写入）', 'Boot an OS from an external drive (Linux / Windows, persistent writes)')}</div>
        <div className="row">
          <div className="health-advice-left">
            <span className="health-advice-ic"><Usb size={14} aria-hidden="true" /></span>
            <div className="row-main">
              <div className="row-title">{tr('直通物理磁盘 / 分区', 'Physical disk / partition passthrough')}</div>
              <div className="row-sub">{tr('选择移动硬盘（整盘，推荐，用盘上的引导程序启动）或某个分区作为系统盘；虚拟机里所有写入直接落盘、永久保存。', 'Pick an external drive (whole disk, recommended, boots via its own bootloader) or one partition as the system disk; every write inside the VM lands on the physical disk and persists.')}</div>
            </div>
          </div>
          <div className="row-right" style={{ display: 'flex', gap: 6 }}>
            <Button variant="secondary" icon={<RefreshCw size={13} aria-hidden="true" />} busy={busy === 'raw-refresh'} onClick={() => { setBusy('raw-refresh'); void load().finally(() => setBusy('')) }}>
              {tr('重新扫描', 'Rescan')}
            </Button>
          </div>
        </div>

        <div className="rawdisk-grid">
          {rawDisks.filter((d) => d.is_disk).length === 0 && (
            <div className="row">
              <div className="row-main"><div className="row-sub">{tr('未发现可用的物理磁盘（连接移动硬盘后点「重新扫描」）', 'No usable physical disks found (plug in the drive and rescan)')}</div></div>
            </div>
          )}
          {rawDisks.filter((d) => d.is_disk).map((disk) => {
            const parts = rawDisks.filter((p) => !p.is_disk && p.disk === disk.disk)
            const selected = rawDiskPaths.includes(disk.path)
            const diskBusy = !selected && disk.host_used !== ''
            return (
              <div key={disk.path} className={'rawdisk-card' + (selected ? ' is-selected' : '') + (diskBusy ? ' is-busy' : '')}>
                <div className="rawdisk-card-head" onClick={() => !diskBusy && toggleDisk(disk)}>
                  {disk.os_id
                    ? <DistroIcon id={disk.os_id} size={24} title={disk.os_name} />
                    : <span className="rawdisk-card-ic"><HardDrive size={15} aria-hidden="true" /></span>}
                  <div className="rawdisk-card-main">
                    <div className="rawdisk-card-title">
                      {selected && <span className="rawdisk-check">✓</span>}
                      <span>{disk.name}</span>
                      <span className="rawdisk-dim">{disk.size}{disk.model ? ` · ${disk.model}` : ''}{disk.removable ? tr(' · 可移动', ' · removable') : ''}</span>
                      {disk.os_name && <span className="rawdisk-tag">{disk.os_name}</span>}
                      {disk.boot_hint === 'uefi' && <span className="rawdisk-tag">UEFI</span>}
                      {disk.boot_hint === 'bios' && <span className="rawdisk-tag">BIOS</span>}
                    </div>
                    <div className="rawdisk-card-sub">
                      {disk.host_used
                        ? <span className="rawdisk-badge warn">{tr(`⚠ 承载宿主机 ${disk.host_used}，不可直通`, `⚠ serves host ${disk.host_used}; not passable`)}</span>
                        : (disk.mounted
                            ? <><span className="rawdisk-badge">{tr('已挂载', 'mounted')}</span><span className="rawdisk-hint">{tr('启动前自动卸载', 'auto-unmounted before boot')}</span></>
                            : (<span className="rawdisk-badge ok">{tr('可直通', 'ready to pass through')}</span>))
                      }
                      {!disk.host_used && (
                        <span className={disk.writable ? 'rawdisk-badge ok' : 'rawdisk-badge warn'}>
                          {disk.writable ? tr('可读写', 'read/write OK') : tr('需授权读写', 'needs a write grant')}
                        </span>
                      )}
                    </div>
                  </div>
                  <Button variant={selected ? 'primary' : 'secondary'} disabled={diskBusy} onClick={(e) => { e.stopPropagation(); toggleDisk(disk) }}>
                    {selected ? tr('已选整盘', 'Whole disk selected') : tr('选整盘', 'Use whole disk')}
                  </Button>
                  {!disk.os_id && !disk.host_used && parts.some((p) => /^ext[234]$/.test(p.fstype || '')) && (
                    <Button
                      variant="secondary"
                      icon={<ScanSearch size={13} aria-hidden="true" />}
                      busy={identifying === disk.path}
                      title={tr('读取该盘系统信息（首次会弹出授权）', 'Read this drive\'s OS info (asks for permission the first time)')}
                      onClick={(e) => { e.stopPropagation(); void identifyOS(disk.path) }}
                    >
                      {tr('识别系统', 'Identify OS')}
                    </Button>
                  )}
                </div>
                {parts.length > 0 && (
                  <div className="rawdisk-parts">
                    {parts.map((p) => {
                      const sel = rawDiskPaths.includes(p.path)
                      const dis = !sel && p.host_used !== ''
                      return (
                        <div key={p.path} className={'rawdisk-part' + (sel ? ' is-selected' : '')}>
                          <div className="rawdisk-part-main" onClick={() => !dis && togglePart(p)}>
                            {p.os_id && <DistroIcon id={p.os_id} size={14} title={p.os_name} />}
                            <span className="rawdisk-part-name">{sel ? '✓ ' : ''}{p.name}</span>
                            <span className="rawdisk-part-meta">{p.size}{p.fstype ? ` · ${p.fstype}` : ''}{p.label ? ` · ${p.label}` : ''}{p.os_name ? ` · ${p.os_name}` : ''}</span>
                            <span className="rawdisk-part-tags">
                              {p.host_used
                                ? <span className="rawdisk-badge warn">{tr(`⚠ 承载宿主机 ${p.host_used}`, `⚠ serves host ${p.host_used}`)}</span>
                                : <span className="rawdisk-badge">{p.mounted ? tr('已挂载', 'mounted') : tr('未挂载', 'not mounted')}</span>
                              }
                              {!p.host_used && (
                                <span className={p.writable ? 'rawdisk-badge ok' : 'rawdisk-badge warn'}>
                                  {p.writable ? tr('可读写', 'writable') : tr('需授权', 'grant needed')}
                                </span>
                              )}
                            </span>
                          </div>
                          <Button variant={sel ? 'primary' : 'secondary'} disabled={dis} onClick={() => togglePart(p)}>
                            {sel ? tr('已选', 'Selected') : tr('选此分区', 'Use this partition')}
                          </Button>
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            )
          })}
        </div>

        <div className="rawdisk-create">
          <span className="rawdisk-create-label">{tr('新虚拟机', 'New VM')}</span>
          <input className="input rg-p-input" style={{ maxWidth: 160 }} value={rawVMName} aria-label={tr('虚拟机名称', 'VM name')} onChange={(e) => setRawVMName(e.target.value)} />
          <select
            className="input rg-p-input"
            style={{ maxWidth: 190 }}
            value={rawFirmware}
            aria-label={tr('引导固件', 'Boot firmware')}
            onChange={(e) => setRawFirmware(e.target.value)}
          >
            <option value="">{tr('自动（按分区表判断）', 'Auto (detect from partition table)')}</option>
            <option value="bios">BIOS（传统 MBR 引导）</option>
            <option value="uefi">UEFI（EFI 分区引导）</option>
          </select>
          <input className="input rg-p-input" type="number" min={1} max={8} style={{ maxWidth: 90 }} value={rawCPUs} aria-label={tr('vCPU', 'vCPU')} title={tr('vCPU 核心数', 'vCPU cores')} onChange={(e) => setRawCPUs(Number(e.target.value) || 2)} />
          <input className="input rg-p-input" type="number" min={512} step={256} style={{ maxWidth: 110 }} value={rawMemoryMiB} aria-label={tr('内存 (MiB)', 'Memory (MiB)')} title={tr('内存 (MiB)', 'Memory (MiB)')} onChange={(e) => setRawMemoryMiB(Number(e.target.value) || 2048)} />
          <Button variant="primary" busy={busy === 'create-raw'} icon={<Play size={13} aria-hidden="true" />} onClick={() => void createRawVM()}>
            {tr('创建并启动', 'Create & start')}
          </Button>
        </div>
        {rawDiskPaths.length > 0 && (
          <div className="notice notice-warn" role="status">
            <span className="notice-main">
              <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
              <span>{tr(`将直通 ${rawDiskPaths.join(', ')}：虚拟机内所有写入会立即落到这些物理磁盘上，启动前会自动卸载这些设备已挂载的分区。`, `Passthrough ${rawDiskPaths.join(', ')}: every write inside the VM lands on these physical disks immediately; mounted partitions of them are unmounted before boot.`)}</span>
            </span>
          </div>
        )}
      </section>
      )}

      <section className="section">
        <div className="section-title">{tr(`${familyTitle}列表`, `${familyTitle}`)}</div>
        <div className="list">
          {visibleVMs.length === 0 && (
            <div className="row">
              <div className="row-main"><div className="row-sub">{tr('还没有虚拟机', 'No VMs yet')}</div></div>
            </div>
          )}
          {visibleVMs.map((vm) => (
            <div className="row" key={vm.name}>
              <div className="health-advice-left">
                {vm.os_id
                  ? <DistroIcon id={vm.os_id} size={24} title={vm.os_name} />
                  : <span className="health-advice-ic">{vm.raw_disk ? <Usb size={14} aria-hidden="true" /> : <Monitor size={14} aria-hidden="true" />}</span>}
                <div className="row-main">
                  <div className="row-title">
                    {vm.name} · {vm.raw_disk
                      ? tr(`移动硬盘 ${(vm.raw_disks && vm.raw_disks.length > 1 ? vm.raw_disks.join(', ') : vm.raw_disk)}（直通）`, `external disk ${(vm.raw_disks && vm.raw_disks.length > 1 ? vm.raw_disks.join(', ') : vm.raw_disk)} (passthrough)`)
                      : (vm.os_name || (vm.image === 'local-iso' ? (vm.iso || 'local ISO') : vm.image))}
                  </div>
                  <div className="row-sub">
                    {vm.cpus} vCPU · {vm.memory_mib} MB ·{' '}
                    {vm.raw_disk
                      ? `${vm.raw_disk_size || ''} ${vm.raw_disk_model ? `· ${vm.raw_disk_model}` : ''}`
                      : `${vm.disk_gib} GB · ${vm.installed ? tr('安装镜像已弹出', 'installer ejected') : tr('安装镜像已挂载', 'installer attached')}`}
                    {' '}· {vm.running ? tr('运行中', 'running') : tr('已停止', 'stopped')}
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
