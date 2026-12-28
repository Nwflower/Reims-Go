import * as Menu from '@radix-ui/react-dropdown-menu'
import {
  ArrowLeft, Camera, ChevronRight, Copy, Cpu, Disc, FileText, FolderOpen, HardDrive, Maximize2, MemoryStick, Minimize2, Monitor,
  Play, Plus, Power, RefreshCw, RotateCw, SlidersHorizontal, Square, Trash2, Wand2,
} from 'lucide-react'
import React, { useCallback, useEffect, useRef, useState } from 'react'
import { formatBytes, formatUptime, memorySafeLimitGB } from '../lib/format'
import { useNativeEmbed } from '../lib/nativeEmbed'
import { useVMStats } from '../lib/vmStats'
import type { HostReport, LinuxVMInfo, LinuxVMNetworkSettings, Locale, SetOpts } from '../types'
import { Button, IconButton, StatusShape, statusKind, Tip } from '../ui/controls'
import { ActionMenu } from '../ui/menu'
import { PopupSelect, Segmented } from '../ui/settings'
import { api } from '../wails'
import { DistroIcon } from './DistroIcon'
import { LinuxAdvancedSettingsModal } from './LinuxAdvancedSettingsModal'
import { GuestArt } from './GuestIcon'
import { LinuxVNCView } from './LinuxVNCView'
import { useVMThumbnail, VMScreen } from './vmPage/screen'

interface Props {
  locale: Locale
  driverID: string
  vm: LinuxVMInfo
  host?: HostReport
  busy: string
  onBack: () => void
  onRefresh: () => void | Promise<void>
  onStart: (vm: LinuxVMInfo) => void | Promise<void>
  onStop: (vm: LinuxVMInfo) => void | Promise<void>
  onEject: (vm: LinuxVMInfo) => void | Promise<void>
  onPickExtraISO: (vm: LinuxVMInfo) => void | Promise<void>
  onSetExtraISO: (vm: LinuxVMInfo, isoPath: string) => void | Promise<void>
  onDelete: (vm: LinuxVMInfo) => void | Promise<void>
  onToast?: (title: string) => void
}

type LinuxInspectorTab = 'config' | 'activity' | 'details'

const RESOLUTION_PRESETS = [
  '1024x768', '1280x720', '1280x800', '1366x768', '1600x900',
  '1920x1080', '1920x1200', '2560x1440', '2560x1600', '3840x2160',
]
const DISPLAY_COUNTS = ['1', '2', '3', '4']
const DISK_CONTROLLER_OPTIONS = [
  { value: 'virtio' },
  { value: 'ide' },
]

function memoryLabel(mib: number): string {
  if (mib >= 1024 && mib % 1024 === 0) return `${mib / 1024} GB`
  if (mib > 1024) return `${(mib / 1024).toFixed(1)} GB`
  return `${mib} MB`
}

function resLabel(raw: string): string {
  return raw.replace('x', '×')
}

/**
 * Workbench-style detail page for a Linux VM, matching the macOS VM page:
 * Studio Display preview + live screen thumbnails, four live metric cards,
 * network/media panels and the right-side inspector with editable settings.
 */
export const LinuxVMDetail: React.FC<Props> = ({
  locale, driverID, vm, host, busy, onBack, onRefresh, onStart, onStop, onEject, onPickExtraISO, onSetExtraISO, onDelete, onToast,
}) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)
  // Windows guests run on driver-free QEMU hardware (IDE + e1000 + std VGA +
  // UHCI USB tablet) because Windows install media carries no virtio drivers.
  const isWindowsGuest = vm.guest_family === 'windows' ||
    /windows|winxp|win7|win10|win11|firpe/i.test(`${vm.name} ${vm.image} ${vm.iso ?? ''}`)
  const isIOSGuest = vm.guest_family === 'ios'
  const guestFamily = isWindowsGuest ? 'windows' : 'linux'
  const guestOSLabel = isWindowsGuest ? 'Windows (x86_64)' : 'Linux (x86_64)'
  const driverLabel = isWindowsGuest
    ? tr('Windows (QEMU/KVM · 免驱硬件)', 'Windows (QEMU/KVM · driver-free hardware)')
    : 'Linux (QEMU/KVM)'
  const [tab, setTab] = useState<LinuxInspectorTab>('config')
  const [drawerOpen, setDrawerOpen] = useState(false)
  const [advancedOpen, setAdvancedOpen] = useState(false)
  const [logKind, setLogKind] = useState<'qemu' | 'serial'>('qemu')
  const [logText, setLogText] = useState('')
  const [logBusy, setLogBusy] = useState(false)
  const [actionBusy, setActionBusy] = useState('')

  // Live telemetry + screen thumbnails (same hooks the macOS page uses).
  // Linux VMs sample in-process, so poll at 100ms for smooth live gauges.
  const stats = useVMStats(driverID, vm.name, vm.running, 100)
  const thumb = useVMThumbnail(driverID, vm.name, vm.running, true)
  // Native window embedding: reparent QEMU's GTK window into the preview glass
  // (Linux X11). Falls back to the noVNC websocket only when embedding fails.
  const screenRef = useRef<HTMLDivElement | null>(null)
  const [frameZoom, setFrameZoom] = useState(false)
  const nativeEmbed = useNativeEmbed({
    driverID,
    name: vm.name,
    running: vm.running && vm.native_window !== false,
    zoomed: frameZoom,
    targetRef: screenRef,
  })

  // Staged compute/display settings.
  const baseCpus = vm.cpus
  const baseMemGB = Math.max(1, Math.round(vm.memory_mib / 1024))
  const baseRes = vm.resolution || '1280x720'
  const baseDisplays = vm.displays && vm.displays >= 1 && vm.displays <= 4 ? vm.displays : 1
  const baseDiskController = vm.disk_controller === 'ide' ? 'ide' : 'virtio'
  const baseCompatProfile = vm.compat_profile === 'winxp' ? 'winxp' : 'standard'
  const [cpus, setCpus] = useState(baseCpus)
  const [memGB, setMemGB] = useState(baseMemGB)
  const [resolution, setResolution] = useState(baseRes)
  const [displays, setDisplays] = useState(baseDisplays)
  const [diskController, setDiskController] = useState(baseDiskController)
  const [compatProfile, setCompatProfile] = useState(baseCompatProfile)
  const [saving, setSaving] = useState(false)
  const [cfgError, setCfgError] = useState('')
  const [savedHint, setSavedHint] = useState('')

  const state = vm.running ? 'running' : 'stopped'
  const mediaName = vm.image_name || (vm.image === 'local-iso' ? (vm.iso ? vm.iso.split('/').pop() : 'local ISO') : vm.image)

  useEffect(() => {
    setDrawerOpen(false)
    setAdvancedOpen(false)
    setCfgError('')
    setSavedHint('')
  }, [vm.name])

  useEffect(() => {
    setCpus(baseCpus)
    setMemGB(baseMemGB)
    setResolution(baseRes)
    setDisplays(baseDisplays)
    setDiskController(baseDiskController)
    setCompatProfile(baseCompatProfile)
  }, [vm.name, baseCpus, baseMemGB, baseRes, baseDisplays, baseDiskController, baseCompatProfile])

  const maxCPUs = Math.max(baseCpus, Math.min(8, host?.logical_cpus || 8))
  const maxMemGB = Math.max(baseMemGB, Math.min(128, Math.max(16, host ? memorySafeLimitGB(host) || 32 : 32)))
  const cpuDirty = cpus !== baseCpus
  const memDirty = memGB !== baseMemGB
  const resDirty = resolution !== baseRes
  const dispDirty = displays !== baseDisplays
  const ctrlDirty = diskController !== baseDiskController
  const compatDirty = compatProfile !== baseCompatProfile
  const dirtyCount = Number(cpuDirty) + Number(memDirty) + Number(resDirty) + Number(dispDirty) + Number(ctrlDirty) + Number(compatDirty)
  const cpuPct = maxCPUs > 1 ? ((cpus - 1) / (maxCPUs - 1)) * 100 : 100
  const memPct = maxMemGB > 1 ? ((memGB - 1) / (maxMemGB - 1)) * 100 : 100

  const resOptions = (() => {
    const list = RESOLUTION_PRESETS.map((v) => ({ value: v, label: resLabel(v) }))
    if (!RESOLUTION_PRESETS.includes(resolution)) {
      list.unshift({ value: resolution, label: resLabel(resolution) })
    }
    return list
  })()

  const resetStaged = () => {
    setCpus(baseCpus)
    setMemGB(baseMemGB)
    setResolution(baseRes)
    setDisplays(baseDisplays)
    setDiskController(baseDiskController)
    setCompatProfile(baseCompatProfile)
    setCfgError('')
  }

  const commitStaged = async (restart: boolean) => {
    if (!dirtyCount || saving) return
    setSaving(true)
    setCfgError('')
    setSavedHint('')
    try {
      const opts = {
        name: vm.name,
        ...(cpuDirty ? { cpus } : {}),
        ...(memDirty ? { memory: `${memGB}G` } : {}),
        ...(resDirty ? { resolution } : {}),
        ...(dispDirty ? { displays } : {}),
        ...(ctrlDirty ? { disk_controller: diskController } : {}),
        ...(compatDirty ? { compat_profile: compatProfile } : {}),
      } as SetOpts
      const issues = await api.ValidateSet(opts)
      if (issues && issues.length > 0) {
        setCfgError(issues[0].message)
        return
      }
      await api.ApplyVMSettings(opts)
      if (restart && vm.running) {
        await api.StopLinuxVM(vm.name)
        await api.StartLinuxVM(vm.name)
      } else if (vm.running) {
        setSavedHint(tr('已保存，重启虚拟机后生效', 'Saved; takes effect after the VM restarts'))
      }
      await onRefresh()
    } catch (e) {
      setCfgError(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  // Network settings (separate transaction, like the macOS inspector).
  const [netInfo, setNetInfo] = useState<LinuxVMNetworkSettings | null>(null)
  const [netMode, setNetMode] = useState<'nat' | 'off' | 'bridge'>('nat')
  const [netBridge, setNetBridge] = useState('')
  const [netBusy, setNetBusy] = useState(false)
  const [netError, setNetError] = useState('')
  const [netHint, setNetHint] = useState('')

  useEffect(() => {
    let live = true
    setNetError('')
    setNetHint('')
    api.GetLinuxVMNetwork(vm.name)
      .then((res) => {
        if (!live || !res) return
        setNetInfo(res)
        setNetMode(res.mode === 'bridge' ? 'bridge' : res.mode === 'off' ? 'off' : 'nat')
        setNetBridge(res.bridge || '')
      })
      .catch((e) => {
        if (live) setNetError(e instanceof Error ? e.message : String(e))
      })
    return () => { live = false }
  }, [vm.name])

  const baseNetMode = netInfo?.mode ?? vm.network_mode ?? 'nat'
  const baseNetBridge = netInfo?.bridge ?? vm.bridge ?? ''
  const netDirty = netInfo !== null && (
    netMode !== baseNetMode || (netMode === 'bridge' && netBridge !== baseNetBridge)
  )
  const bridgeOptions = (netInfo?.bridges ?? []).map((b) => ({ value: b, label: b }))

  const resetNet = () => {
    setNetMode(baseNetMode === 'bridge' ? 'bridge' : baseNetMode === 'off' ? 'off' : 'nat')
    setNetBridge(baseNetBridge)
    setNetError('')
  }

  const applyNetwork = async (restart: boolean) => {
    if (netBusy || !netDirty) return
    if (netMode === 'bridge' && !netBridge) {
      setNetError(tr('请选择宿主机网桥', 'Pick a host bridge'))
      return
    }
    setNetBusy(true)
    setNetError('')
    setNetHint('')
    try {
      const res = await api.ApplyLinuxVMNetwork(vm.name, netMode, netMode === 'bridge' ? netBridge : '')
      setNetInfo(res)
      if (restart && vm.running) {
        await api.StopLinuxVM(vm.name)
        await api.StartLinuxVM(vm.name)
      } else if (vm.running) {
        setNetHint(tr('网络修改已保存，重启虚拟机后生效', 'Network saved; takes effect after restart'))
      }
      await onRefresh()
    } catch (e) {
      setNetError(e instanceof Error ? e.message : String(e))
    } finally {
      setNetBusy(false)
    }
  }

  // Extra actions from the more menu / header.
  const runAction = async (key: string, fn: () => Promise<void>) => {
    if (actionBusy || busy) return
    setActionBusy(key)
    try {
      await fn()
      await onRefresh()
    } catch (e) {
      onToast?.((e instanceof Error ? e.message : String(e)).slice(0, 180))
    } finally {
      setActionBusy('')
    }
  }

  const copyScreenshot = () => runAction('screenshot', async () => {
    await api.CopyVMScreenshot(driverID, vm.name)
    onToast?.(tr('虚拟机截图已复制到剪贴板', 'VM screenshot copied to clipboard'))
  })
  const openFolder = () => runAction('folder', async () => {
    await api.OpenVMFolder(vm.name)
  })
  const restartVM = () => runAction('restart', async () => {
    await api.RestartVM(driverID, vm.name)
    onToast?.(tr(`已重启 ${vm.name}`, `Restarted ${vm.name}`))
  })
  const skipOOBE = () => {
    if (actionBusy || busy) return
    const ok = typeof window !== 'undefined'
      ? window.confirm(tr(
        '将写入自动应答文件以跳过 Windows 首次启动设置（OOBE），并自动创建本地管理员账户 reims（空密码）。虚拟机会先停止再重启，继续？',
        'This writes an answer file to skip Windows first-run setup (OOBE) and creates a local administrator reims (empty password). The VM will be stopped and restarted. Continue?',
      ))
      : true
    if (!ok) return
    void runAction('skipOOBE', async () => {
      await api.SkipWindowsOOBE(vm.name)
      onToast?.(tr('已跳过 OOBE，重启后直接进入桌面（本地账户 reims）', 'OOBE skipped; restarting directly to desktop (local account reims)'))
    })
  }
  const forceStopVM = () => {
    if (actionBusy || busy) return
    const ok = typeof window !== 'undefined'
      ? window.confirm(tr('强制停止将立即终止虚拟机进程，未保存的数据可能丢失。继续？', 'Force stop kills the VM process immediately; unsaved guest data may be lost. Continue?'))
      : true
    if (!ok) return
    void runAction('forceStop', async () => {
      await api.StopVM(driverID, vm.name, true)
      onToast?.(tr(`已强制停止 ${vm.name}`, `Force stopped ${vm.name}`))
    })
  }

  const loadLog = useCallback(async () => {
    setLogBusy(true)
    try {
      const text = await api.ReadVMLogs(driverID, vm.name, logKind === 'serial')
      setLogText(text ?? '')
    } catch (e) {
      setLogText(e instanceof Error ? e.message : String(e))
    } finally {
      setLogBusy(false)
    }
  }, [driverID, vm.name, logKind])

  useEffect(() => {
    if (tab === 'activity') void loadLog()
  }, [tab, loadLog, vm.running])

  const copyLog = async () => {
    const text = logText.trimEnd()
    if (!text) return
    try {
      await navigator.clipboard.writeText(text)
      onToast?.(tr('日志已复制到剪贴板', 'Log copied to clipboard'))
    } catch (e) {
      onToast?.((e instanceof Error ? e.message : String(e)).slice(0, 160))
    }
  }

  // Live metrics (fall back to static config when stats are unavailable).
  const diskUsed = vm.disk_bytes ?? 0
  const diskTotal = vm.disk_gib * 1024 ** 3
  // Treat the sample's own running flag as authoritative too, so live cards
  // appear even if the list snapshot is a moment stale.
  const live = (vm.running || !!stats?.running) && !!stats
  const cpuPctLive = live ? Math.max(0, Math.min(100, stats!.cpu_percent || 0)) : undefined
  const rss = live ? stats!.memory_rss_bytes : 0
  const memPctLive = live && rss > 0 ? Math.min(100, (rss / (vm.memory_mib * 1024 ** 2)) * 100) : undefined
  const diskActual = stats && stats.disk_actual_bytes > 0 ? stats.disk_actual_bytes : diskUsed
  const diskVirtual = stats && stats.disk_virtual_bytes > 0 ? stats.disk_virtual_bytes : diskTotal
  const diskPct = diskVirtual > 0 ? Math.min(100, (diskActual / diskVirtual) * 100) : 0
  const memText = memoryLabel(vm.memory_mib)
  const uptime = vm.running && stats && stats.uptime_seconds > 0 ? formatUptime(stats.uptime_seconds, locale) : ''

  const cards: Array<{ key: string; icon: React.ReactNode; label: string; value: string; secondary?: string; pct?: number; idle?: boolean; tip?: string }> = [
    {
      key: 'cpu',
      icon: <Cpu size={13} aria-hidden="true" />,
      label: tr('处理器', 'CPU'),
      value: tr(`${vm.cpus} 核`, `${vm.cpus} cores`),
      secondary: live && cpuPctLive !== undefined ? `${Math.round(cpuPctLive)}%` : undefined,
      pct: cpuPctLive,
      idle: !live || !cpuPctLive,
      tip: live ? tr(`实时 CPU 占用 ${Math.round(cpuPctLive || 0)}%（${vm.cpus} 核）`, `Live CPU usage ${Math.round(cpuPctLive || 0)}% (${vm.cpus} cores)`) : undefined,
    },
    {
      key: 'mem',
      icon: <MemoryStick size={13} aria-hidden="true" />,
      label: tr('内存', 'Memory'),
      value: memText,
      secondary: live && memPctLive !== undefined ? `${Math.round(memPctLive)}%` : undefined,
      pct: memPctLive,
      idle: !live || !memPctLive,
      tip: live && memPctLive !== undefined ? tr(`实时内存占用 ${formatBytes(rss, locale)} / ${memText}`, `Live memory usage ${formatBytes(rss, locale)} / ${memText}`) : undefined,
    },
    {
      key: 'disk',
      icon: <HardDrive size={13} aria-hidden="true" />,
      label: tr('存储', 'Storage'),
      value: diskActual > 0 ? formatBytes(diskActual, locale) : '—',
      secondary: `/ ${formatBytes(diskVirtual, locale)}`,
      pct: diskPct,
      tip: tr(`磁盘实际占用 ${formatBytes(diskActual, locale)} / 容量 ${formatBytes(diskVirtual, locale)}`, `Disk usage ${formatBytes(diskActual, locale)} / ${formatBytes(diskVirtual, locale)}`),
    },
    {
      key: 'gfx',
      icon: <Monitor size={13} aria-hidden="true" />,
      label: tr('图形', 'Graphics'),
      value: 'VGA',
      secondary: resLabel(baseRes),
      idle: true,
    },
  ]

  const kv = (label: string, value: React.ReactNode) => (
    <>
      <dt>{label}</dt>
      <dd>{value}</dd>
    </>
  )

  const stateText = vm.running
    ? tr(`运行中${vm.pid ? ` (PID ${vm.pid})` : ''}`, `Running${vm.pid ? ` (PID ${vm.pid})` : ''}`)
    : tr('已停止', 'Stopped')
  const networkLabel = (() => {
    const mode = vm.network_mode || 'nat'
    if (mode === 'off') return tr('关闭', 'Off')
    if (mode === 'bridge') return tr(`桥接 ${vm.bridge || ''}`.trim(), `Bridge ${vm.bridge || ''}`.trim())
    return 'NAT'
  })()

  return (
    <div
      className="vm-workbench vm-page rg-p-vm-page"
      data-vm-state={state}
      data-driver={driverID}
      data-guest-family={guestFamily}
    >
      <div className="vm-stage">
        <header className="vm-stage-header rg-p-vm-header" aria-labelledby="vm-name">
          <div className="vm-stage-title-group">
            <span className="vm-stage-icon-btn" aria-hidden="true">
              {vm.os_id
                ? <DistroIcon id={vm.os_id} size={28} title={vm.os_name} />
                : <GuestArt family={guestFamily} shape="tile" />}
            </span>
            <h1 className="vm-stage-name" id="vm-name"><span>{vm.name}</span></h1>
            <div className={`vm-stage-pill${vm.running ? ' is-running' : ''}`} role="status">
              <StatusShape kind={statusKind(state)} />
              <span>{vm.running ? tr('运行中', 'Running') : tr('已停止', 'Stopped')}</span>
              {uptime && <span className="vm-stage-uptime"> · {uptime}</span>}
            </div>
          </div>
          <div className="vm-stage-actions rg-p-vm-actions">
            <Button variant="ghost" icon={<ArrowLeft size={13} aria-hidden="true" />} onClick={onBack}>
              {tr('返回', 'Back')}
            </Button>
            {vm.running
              ? (
                <Button
                  variant="secondary"
                  icon={<Square size={13} aria-hidden="true" />}
                  busy={busy === `stop:${vm.name}`}
                  disabled={!!busy}
                  onClick={() => void onStop(vm)}
                >
                  {tr('停止', 'Stop')}
                </Button>
              )
              : (
                <Button
                  variant="primary"
                  icon={<Play size={13} aria-hidden="true" />}
                  busy={busy === `start:${vm.name}`}
                  disabled={!!busy}
                  onClick={() => void onStart(vm)}
                >
                  {tr('启动', 'Start')}
                </Button>
              )}
            {vm.running && (
              <Button
                variant="secondary"
                icon={<RotateCw size={13} aria-hidden="true" />}
                busy={actionBusy === 'restart'}
                disabled={!!busy || !!actionBusy}
                onClick={() => void restartVM()}
              >
                {tr('重启', 'Restart')}
              </Button>
            )}
            {!vm.installed && (
              <Button
                variant="secondary"
                icon={<Disc size={13} aria-hidden="true" />}
                busy={busy === `eject:${vm.name}`}
                disabled={!!busy}
                onClick={() => void onEject(vm)}
              >
                {tr('弹出镜像', 'Eject ISO')}
              </Button>
            )}
            {!isIOSGuest && (
              vm.extra_iso
                ? (
                  <ActionMenu locale={locale} label={tr('第二镜像', '2nd ISO')}>
                    <Menu.Item className="menu-item rg-p-menu-item" disabled={!!busy} onSelect={() => void onPickExtraISO(vm)}>
                      <Disc size={14} aria-hidden="true" /> {tr('更换第二镜像', 'Replace 2nd ISO')}
                    </Menu.Item>
                    <Menu.Item className="menu-item rg-p-menu-item" disabled={!!busy} onSelect={() => void onSetExtraISO(vm, '')}>
                      <Trash2 size={14} aria-hidden="true" /> {tr('弹出第二镜像', 'Eject 2nd ISO')}
                    </Menu.Item>
                  </ActionMenu>
                )
                : (
                  <Button
                    variant="secondary"
                    icon={<Plus size={13} aria-hidden="true" />}
                    busy={busy === `extra:${vm.name}`}
                    disabled={!!busy}
                    onClick={() => void onPickExtraISO(vm)}
                  >
                    {tr('添加第二镜像', 'Add 2nd ISO')}
                  </Button>
                )
            )}
            <ActionMenu locale={locale} label={tr('更多', 'More')}>
              <Menu.Item className="menu-item rg-p-menu-item" disabled={!!busy || !!actionBusy} onSelect={() => void openFolder()}>
                <FolderOpen size={14} aria-hidden="true" /> {tr('打开目录', 'Open folder')}
              </Menu.Item>
              {vm.running && (
                <Menu.Item className="menu-item rg-p-menu-item" disabled={!!busy || !!actionBusy} onSelect={() => void copyScreenshot()}>
                  <Camera size={14} aria-hidden="true" /> {tr('复制截图', 'Copy screenshot')}
                </Menu.Item>
              )}
              {isWindowsGuest && (
                <Menu.Item className="menu-item rg-p-menu-item" disabled={!!busy || !!actionBusy} onSelect={skipOOBE}>
                  <Wand2 size={14} aria-hidden="true" /> {tr('跳过 OOBE', 'Skip OOBE')}
                </Menu.Item>
              )}
              {vm.running && (
                <Menu.Item className="menu-item rg-p-menu-item" disabled={!!busy || !!actionBusy} onSelect={forceStopVM}>
                  <Power size={14} aria-hidden="true" /> {tr('强制停止', 'Force stop')}
                </Menu.Item>
              )}
              <Menu.Separator className="menu-sep" />
              <Menu.Item className="menu-item rg-p-menu-item" disabled={!!busy} onSelect={() => void onDelete(vm)}>
                <Trash2 size={14} aria-hidden="true" /> {tr('删除虚拟机', 'Delete VM')}
              </Menu.Item>
            </ActionMenu>
            <IconButton
              className="vm-insp-toggle-btn"
              label={tr('配置与详情', 'Configuration & details')}
              icon={<SlidersHorizontal size={14} aria-hidden="true" />}
              onClick={() => setDrawerOpen((o) => !o)}
            />
          </div>
        </header>

        <div className="vm-stage-ambient">
          <div className="rg-p-vm-preview vm-stage-preview-wrap">
            <VMScreen
              thumb={thumb}
              art={<GuestArt family={guestFamily} shape="screen" className="vm-screen-art" />}
              screenRef={screenRef}
              embed={!nativeEmbed && vm.running && vm.vnc_ws_port ? <LinuxVNCView locale={locale} wsPort={vm.vnc_ws_port} onScreenshot={vm.running && !busy ? () => void copyScreenshot() : undefined} /> : undefined}
              running={vm.running}
              startLabel={tr('启动', 'Start')}
              showLabel={tr('显示窗口', 'Show window')}
              shotLabel={tr('复制截图', 'Copy screenshot')}
              onStart={!busy && !vm.running ? () => void onStart(vm) : undefined}
              onScreenshot={vm.running && !busy && !nativeEmbed ? () => void copyScreenshot() : undefined}
            />
            {nativeEmbed && vm.running && !frameZoom && (
              <div className="vm-embed-controls">
                {!busy && (
                  <Tip label={tr('复制截图', 'Copy screenshot')} side="top">
                    <button type="button" className="vm-canvas-hover-btn" aria-label={tr('复制截图', 'Copy screenshot')} onClick={() => void copyScreenshot()}>
                      <Camera size={13} aria-hidden="true" />
                    </button>
                  </Tip>
                )}
                <Tip label={tr('放大画面', 'Enlarge display')} side="top">
                  <button type="button" className="vm-canvas-hover-btn" aria-label={tr('放大画面', 'Enlarge display')} onClick={() => setFrameZoom(true)}>
                    <Maximize2 size={13} aria-hidden="true" />
                  </button>
                </Tip>
              </div>
            )}
            {nativeEmbed && vm.running && frameZoom && (
              <div className="vm-embed-zoombar">
                {!busy && (
                  <button type="button" className="vm-embed-zoombar-btn" onClick={() => void copyScreenshot()}>
                    <Camera size={15} aria-hidden="true" /> {tr('复制截图', 'Copy screenshot')}
                  </button>
                )}
                <button type="button" className="vm-embed-zoombar-btn" onClick={() => setFrameZoom(false)}>
                  <Minimize2 size={15} aria-hidden="true" /> {tr('还原', 'Restore')}
                </button>
              </div>
            )}
          </div>
        </div>

        <div
          className={`vm-metrics rg-p-vm-summary${vm.running ? ' is-live' : ''}`}
          data-count={cards.length}
          style={{ '--metric-cols': cards.length } as React.CSSProperties}
          role="list"
          data-rg-slot="vm.card"
        >
          {cards.map((card) => (
            <div className="vm-metric-card" role="listitem" key={card.key} title={card.tip}>
              <span className="vm-metric-top">
                <span className="vm-metric-icon">{card.icon}</span>
                <span className="vm-metric-label">{card.label}</span>
              </span>
              <span className="vm-metric-mid">
                <span className="vm-metric-val tnum">{card.value}</span>
                {card.secondary && <span className="vm-metric-sub mono tnum">{card.secondary}</span>}
              </span>
              <span
                className="vm-metric-bar"
                data-idle={card.pct === undefined || card.idle || undefined}
                aria-hidden="true"
              >
                {card.pct !== undefined && (
                  <span
                    className="vm-metric-fill"
                    style={{ transform: `scaleX(${card.idle ? 0 : Math.max(0.05, card.pct / 100)})` }}
                  />
                )}
              </span>
            </div>
          ))}
        </div>

        <section className="vm-stage-conn" aria-label={tr('Linux 虚拟机信息', 'Linux VM information')}>
          <div className="conn-list">
            <div className="conn-row">
              <div className="conn-main">
                <span className="conn-title">{tr('安装介质', 'Install media')}</span>
                <span className="conn-meta mono" title={mediaName}>{mediaName}</span>
              </div>
              <div className="conn-ctrl">
                <span className={`conn-status is-${vm.installed ? 'ok' : 'idle'}`}>
                  <span className="conn-status-dot" aria-hidden="true" />
                  {vm.installed ? tr('已安装 · 从磁盘启动', 'Installed · boots from disk') : tr('待安装 · 从 ISO 引导', 'Not installed · boots the ISO')}
                </span>
              </div>
            </div>
            {vm.iso && (
              <div className="conn-row conn-sub">
                <span className="conn-meta mono" title={vm.iso}>{vm.iso}</span>
              </div>
            )}
            <div className="conn-row">
              <div className="conn-main">
                <span className="conn-title">{tr('第二镜像', 'Second ISO')}</span>
                <span className="conn-meta mono" title={vm.extra_iso || ''}>{vm.extra_iso ? vm.extra_iso.split('/').pop() : tr('未挂载', 'None')}</span>
              </div>
              <div className="conn-ctrl">
                <span className={`conn-status is-${vm.extra_iso ? 'ok' : 'idle'}`}>
                  <span className="conn-status-dot" aria-hidden="true" />
                  {vm.extra_iso
                    ? tr('已挂载 · 重启生效', 'Attached · applies on next start')
                    : tr('PE 内装系统可添加', 'Add one to install inside PE')}
                </span>
              </div>
            </div>
            {vm.extra_iso && (
              <div className="conn-row conn-sub">
                <span className="conn-meta mono" title={vm.extra_iso}>{vm.extra_iso}</span>
              </div>
            )}
            <div className="conn-row">
              <div className="conn-main">
                <span className="conn-title">{tr('网络', 'Network')}</span>
                <span className="conn-meta">{networkLabel}</span>
              </div>
              <div className="conn-ctrl">
                <span className="conn-status is-idle">
                  <span className="conn-status-dot" aria-hidden="true" />
                  {tr('VirtIO 网卡', 'VirtIO NIC')}
                </span>
              </div>
            </div>
          </div>
        </section>
      </div>

      {drawerOpen && <div className="insp-drawer-scrim" aria-hidden="true" onClick={() => setDrawerOpen(false)} />}
      <aside
        className={`vm-inspector${drawerOpen ? ' is-drawer-open' : ''}`}
        aria-label={tr('配置与详情', 'Configuration & details')}
      >
        <div className="insp-drawer-head">
          <span className="insp-drawer-title">{tr('配置与详情', 'Configuration & details')}</span>
          <IconButton small label={tr('关闭', 'Close')} icon={<span aria-hidden="true">×</span>} onClick={() => setDrawerOpen(false)} />
        </div>
        <div className="insp-tabs-wrap">
          <Segmented
            label={tr('配置与详情', 'Configuration & details')}
            wide
            value={tab}
            options={[
              { value: 'config', label: tr('配置', 'Config') },
              { value: 'activity', label: tr('活动', 'Activity') },
              { value: 'details', label: tr('详情', 'Details') },
            ]}
            onChange={(v) => setTab(v as LinuxInspectorTab)}
          />
        </div>
        <div className="insp-scroll">
          {tab === 'config' && (
            <div className="insp-config-stack">
              <section className="insp-group">
                <div className="insp-group-title">{tr('计算与显示', 'Compute & display')}</div>
                <div className="insp-card">
                  <div className="insp-field-block" data-insp-field="cpu">
                    <div className="insp-field-top">
                      <span className="insp-field-label">{tr('虚拟处理器', 'Virtual CPU')}</span>
                      {cpuDirty ? (
                        <span className="insp-field-diff">
                          <span className="muted">{baseCpus} →</span>{' '}
                          <span className="accent-val">{tr(`${cpus} 核`, `${cpus} cores`)}</span>
                        </span>
                      ) : (
                        <span className="insp-field-val">{tr(`${cpus} 核`, `${cpus} cores`)}</span>
                      )}
                    </div>
                    <div className="insp-slider-wrap">
                      <input
                        type="range"
                        className="insp-slider"
                        min={1}
                        max={maxCPUs}
                        step={1}
                        value={cpus}
                        disabled={saving}
                        aria-label={tr('虚拟处理器', 'Virtual CPU')}
                        style={{ '--slider-pct': `${cpuPct}%` } as React.CSSProperties}
                        onChange={(e) => {
                          setSavedHint('')
                          setCfgError('')
                          setCpus(Number(e.target.value))
                        }}
                      />
                    </div>
                  </div>
                  <div className="insp-field-block has-sep" data-insp-field="mem">
                    <div className="insp-field-top">
                      <span className="insp-field-label">{tr('分配内存', 'Memory')}</span>
                      {memDirty ? (
                        <span className="insp-field-diff">
                          <span className="muted">{baseMemGB} GB →</span>{' '}
                          <span className="accent-val">{memGB} GB</span>
                        </span>
                      ) : (
                        <span className="insp-field-val">{memGB} GB</span>
                      )}
                    </div>
                    <div className="insp-slider-wrap">
                      <input
                        type="range"
                        className="insp-slider"
                        min={1}
                        max={maxMemGB}
                        step={1}
                        value={memGB}
                        disabled={saving}
                        aria-label={tr('分配内存', 'Memory')}
                        style={{ '--slider-pct': `${memPct}%` } as React.CSSProperties}
                        onChange={(e) => {
                          setSavedHint('')
                          setCfgError('')
                          setMemGB(Number(e.target.value))
                        }}
                      />
                    </div>
                  </div>
                  <div className="insp-row has-sep" data-insp-field="gfx">
                    <span className="insp-field-label">{tr('清晰度', 'Resolution')}</span>
                    <PopupSelect
                      label={tr('清晰度', 'Resolution')}
                      value={resolution}
                      options={resOptions}
                      disabled={saving}
                      onChange={(v) => {
                        setSavedHint('')
                        setCfgError('')
                        setResolution(v)
                      }}
                    />
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('显示器数量', 'Displays')}</span>
                    <Segmented
                      label={tr('显示器数量', 'Displays')}
                      value={String(displays)}
                      options={DISPLAY_COUNTS.map((o) => ({ value: o, label: o, disabled: saving }))}
                      onChange={(v) => {
                        setSavedHint('')
                        setCfgError('')
                        setDisplays(Math.max(1, Math.min(4, Number(v))))
                      }}
                    />
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('图形设备', 'Graphics device')}</span>
                    <span className="insp-field-val">{tr('标准 VGA', 'Standard VGA')}</span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('磁盘控制器', 'Disk controller')}</span>
                    <Segmented
                      label={tr('磁盘控制器', 'Disk controller')}
                      value={diskController}
                      options={DISK_CONTROLLER_OPTIONS.map((o) => ({
                        value: o.value,
                        label: o.value === 'ide' ? tr('IDE', 'IDE') : tr('Virtio', 'Virtio'),
                        disabled: saving,
                      }))}
                      onChange={(v) => {
                        setSavedHint('')
                        setCfgError('')
                        setDiskController(v)
                      }}
                    />
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('硬件档位', 'Hardware profile')}</span>
                    <Segmented
                      label={tr('硬件档位', 'Hardware profile')}
                      value={compatProfile}
                      options={[
                        { value: 'standard', label: tr('标准', 'Standard'), disabled: saving },
                        { value: 'winxp', label: tr('Windows XP', 'Windows XP'), disabled: saving },
                      ]}
                      onChange={(v) => {
                        setSavedHint('')
                        setCfgError('')
                        setCompatProfile(v)
                        if (v === 'winxp') setDiskController('ide')
                      }}
                    />
                  </div>
                  {compatProfile === 'winxp' && (
                    <div className="insp-field-hint">
                      {tr('XP 档位使用 i440FX 主板、单核 32 位 CPU、IDE 与 e1000 网卡，避开 Windows XP 无法解析的 ACPI 表。', 'XP profile uses i440FX, a single-core 32-bit CPU, IDE and e1000 to avoid ACPI tables Windows XP cannot parse.')}
                    </div>
                  )}
                  {dirtyCount > 0 && (
                    <div className="insp-commit-bar" role="status">
                      <span className="insp-commit-summary">{tr(`${dirtyCount} 项未保存`, `${dirtyCount} unsaved`)}</span>
                      <div className="insp-commit-actions">
                        <Button variant="ghost" disabled={saving} onClick={resetStaged}>{tr('撤销', 'Undo')}</Button>
                        <Button variant="secondary" busy={saving} disabled={!dirtyCount} onClick={() => void commitStaged(false)}>
                          {tr('保存', 'Save')}
                        </Button>
                        {vm.running && (
                          <Button variant="primary" busy={saving} disabled={!dirtyCount} onClick={() => void commitStaged(true)}>
                            {tr('保存并重启', 'Save & restart')}
                          </Button>
                        )}
                      </div>
                    </div>
                  )}
                </div>
                {vm.running && (
                  <div className="insp-field-hint">
                    {tr('修改硬件配置需要重启虚拟机后生效。', 'Hardware changes take effect after the VM restarts.')}
                  </div>
                )}
                {cfgError && <div className="notice notice-error" role="alert"><span className="notice-main">{cfgError}</span></div>}
                {savedHint && <div className="notice notice-info" role="status"><span className="notice-main">{savedHint}</span></div>}
              </section>

              <section className="insp-group">
                <div className="insp-group-title">{tr('网络', 'Network')}</div>
                <div className="insp-card">
                  <div className="insp-row">
                    <span className="insp-field-label">{tr('网络模式', 'Network mode')}</span>
                    <Segmented
                      label={tr('网络模式', 'Network mode')}
                      value={netMode}
                      options={[
                        { value: 'off', label: tr('关闭', 'Off'), disabled: netBusy },
                        { value: 'nat', label: 'NAT', disabled: netBusy },
                        { value: 'bridge', label: tr('桥接', 'Bridge'), disabled: netBusy },
                      ]}
                      onChange={(v) => {
                        setNetHint('')
                        setNetError('')
                        setNetMode(v as 'nat' | 'off' | 'bridge')
                      }}
                    />
                  </div>
                  {netMode === 'bridge' && (
                    <div className="insp-row has-sep">
                      <span className="insp-field-label">{tr('宿主机网桥', 'Host bridge')}</span>
                      {bridgeOptions.length > 0 ? (
                        <PopupSelect
                          label={tr('宿主机网桥', 'Host bridge')}
                          value={netBridge}
                          options={bridgeOptions}
                          disabled={netBusy}
                          onChange={(v) => {
                            setNetHint('')
                            setNetError('')
                            setNetBridge(v)
                          }}
                        />
                      ) : (
                        <span className="insp-field-hint">{tr('宿主机没有可用网桥（如 br0）', 'No host bridge available (e.g. br0)')}</span>
                      )}
                    </div>
                  )}
                  {netDirty && (
                    <div className="insp-net-bar" role="status">
                      <span className="insp-net-warn">
                        {vm.running
                          ? tr('网络修改需要重启虚拟机后生效', 'Network change takes effect after restart')
                          : tr('网络修改将在下次启动生效', 'Takes effect at next start')}
                      </span>
                      <div className="insp-commit-actions">
                        <Button variant="ghost" disabled={netBusy} onClick={resetNet}>{tr('取消', 'Cancel')}</Button>
                        <Button variant="primary" busy={netBusy} onClick={() => void applyNetwork(false)}>{tr('应用', 'Apply')}</Button>
                        {vm.running && (
                          <Button variant="secondary" busy={netBusy} onClick={() => void applyNetwork(true)}>
                            {tr('应用并重启', 'Apply & restart')}
                          </Button>
                        )}
                      </div>
                    </div>
                  )}
                  {netMode === 'bridge' && (
                    <div className="insp-field-hint">
                      {tr('桥接使用 QEMU bridge 网络，需要 qemu-bridge-helper 权限；无法使用时请选择 NAT。', 'Bridge uses QEMU bridge networking and needs qemu-bridge-helper privileges; use NAT if unavailable.')}
                    </div>
                  )}
                  {netError && <div className="notice notice-error" role="alert"><span className="notice-main">{netError}</span></div>}
                  {netHint && <div className="notice notice-info" role="status"><span className="notice-main">{netHint}</span></div>}
                </div>
              </section>

              <section className="insp-group">
                <div className="insp-group-title">{tr('存储与系统', 'Storage & system')}</div>
                <div className="insp-card">
                  <div className="insp-row">
                    <span className="insp-field-label">{tr('系统盘', 'System disk')}</span>
                    <span className="insp-field-val">
                      {formatBytes(diskActual, locale)} / {formatBytes(diskTotal, locale)}
                    </span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('虚拟化加速', 'Acceleration')}</span>
                    <span className="insp-field-val">{vm.accel || '—'}</span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('客户机系统', 'Guest OS')}</span>
                    <span className="insp-field-val">{guestOSLabel}</span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('安装介质', 'Install media')}</span>
                    <span className="insp-field-val">{mediaName}</span>
                  </div>
                </div>
              </section>

              <section className="insp-group">
                <div className="insp-group-title">{tr('实时状态', 'Live state')}</div>
                <div className="insp-card">
                  <div className="insp-row">
                    <span className="insp-field-label">{tr('状态', 'State')}</span>
                    <span className="insp-field-val">{stateText}</span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('运行时间', 'Uptime')}</span>
                    <span className="insp-field-val">{uptime || '—'}</span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('创建时间', 'Created')}</span>
                    <span className="insp-field-val">{vm.created_at ? new Date(vm.created_at).toLocaleString() : '—'}</span>
                  </div>
                </div>
              </section>
              <button type="button" className="insp-advanced-entry" onClick={() => setAdvancedOpen(true)}>
                <span className="insp-advanced-left">
                  <SlidersHorizontal size={14} aria-hidden="true" />
                  <span>{tr('高级设置', 'Advanced settings')}</span>
                </span>
                <ChevronRight size={14} aria-hidden="true" />
              </button>
            </div>
          )}

          {tab === 'activity' && (
            <div className="insp-activity-stack">
              <section className="insp-group">
                <div className="insp-group-title">{tr('虚拟机日志', 'VM logs')}</div>
                <div className="insp-card">
                  <div className="insp-row" style={{ gap: 6, flexWrap: 'wrap' }}>
                    <Button variant={logKind === 'qemu' ? 'primary' : 'secondary'} onClick={() => setLogKind('qemu')}>
                      {tr('QEMU 日志', 'QEMU log')}
                    </Button>
                    <Button variant={logKind === 'serial' ? 'primary' : 'secondary'} onClick={() => setLogKind('serial')}>
                      {tr('串口日志', 'Serial log')}
                    </Button>
                    <Button variant="secondary" busy={logBusy} icon={<RefreshCw size={13} aria-hidden="true" />} onClick={() => void loadLog()}>
                      {tr('刷新', 'Refresh')}
                    </Button>
                    <Button variant="secondary" disabled={!logText.trim()} icon={<Copy size={13} aria-hidden="true" />} onClick={() => void copyLog()}>
                      {tr('复制完整日志', 'Copy full log')}
                    </Button>
                  </div>
                </div>
                {logText.trim()
                  ? (
                    <pre style={{ maxHeight: 420, overflow: 'auto', whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 12, margin: 0 }}>
                      {logText.trimEnd()}
                    </pre>
                  )
                  : (
                    <div className="insp-card">
                      <div className="insp-row">
                        <span className="insp-field-label" style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                          <FileText size={13} aria-hidden="true" /> {tr('暂无日志输出', 'No log output yet')}
                        </span>
                      </div>
                    </div>
                  )}
              </section>
            </div>
          )}

          {tab === 'details' && (
            <div className="insp-pane-stack">
              <details className="tech" open>
                <summary>{tr('技术信息', 'Technical info')}</summary>
                <div className="tech-body">
                  <dl className="kv-list">
                    {kv(tr('虚拟机名称', 'VM name'), <span className="mono">{vm.name}</span>)}
                    {kv(tr('驱动', 'Driver'), driverLabel)}
                    {kv(tr('客户机系统', 'Guest OS'), guestOSLabel)}
                    {kv(tr('安装镜像', 'Install image'), mediaName)}
                    {kv(tr('安装镜像路径', 'ISO path'), <span className="mono">{vm.iso || '—'}</span>)}
                    {kv(tr('第二镜像', 'Second ISO'), <span className="mono">{vm.extra_iso || '—'}</span>)}
                    {vm.raw_disk
                      ? <>{kv(tr('物理系统盘（直通）', 'Physical system disk (passthrough)'), <span className="mono">{(vm.raw_disks && vm.raw_disks.length > 1 ? vm.raw_disks.join(', ') : vm.raw_disk)}</span>)}
                          {kv(tr('设备', 'Device'), `${vm.raw_disk_model ? vm.raw_disk_model + ' · ' : ''}${vm.raw_disk_size || '—'}`)}
                          {kv(tr('固件', 'Firmware'), vm.firmware ? vm.firmware.toUpperCase() : tr('自动', 'Auto'))}
                          {kv(tr('数据写入', 'Data writes'), tr('永久写入物理盘', 'Persistent, written to the physical disk'))}</>
                      : <>{kv(tr('系统盘', 'System disk'), <span className="mono">{vm.disk_path || 'disk.qcow2'}</span>)}
                          {kv(tr('磁盘占用', 'Disk usage'), `${formatBytes(diskActual, locale)} / ${formatBytes(diskTotal, locale)}`)}</>}
                    {kv(tr('虚拟机目录', 'VM directory'), <span className="mono">{vm.directory || '—'}</span>)}
                    {kv(tr('处理器', 'CPU'), tr(`${vm.cpus} 核`, `${vm.cpus} cores`))}
                    {kv(tr('内存', 'Memory'), memText)}
                    {kv(tr('清晰度', 'Resolution'), resLabel(baseRes))}
                    {kv(tr('显示器数量', 'Displays'), String(baseDisplays))}
                    {kv(tr('网络', 'Network'), networkLabel)}
                    {kv(tr('虚拟化加速', 'Acceleration'), vm.accel || '—')}
                    {kv(tr('进程 PID', 'Process PID'), vm.pid ? String(vm.pid) : '—')}
                    {kv(tr('创建时间', 'Created'), vm.created_at || '—')}
                  </dl>
                </div>
              </details>
            </div>
          )}
        </div>
      </aside>
      {advancedOpen && (
        <LinuxAdvancedSettingsModal
          locale={locale}
          vm={vm}
          host={host}
          running={vm.running}
          onClose={() => setAdvancedOpen(false)}
          onSaved={async () => {
            setAdvancedOpen(false)
            await onRefresh()
          }}
        />
      )}
    </div>
  )
}
