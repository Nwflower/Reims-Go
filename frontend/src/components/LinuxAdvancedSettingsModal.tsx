import { Cpu, HardDrive, Info, Keyboard, Monitor, Wrench } from 'lucide-react'
import React, { useEffect, useMemo, useState } from 'react'
import { findGPU, gpuCompatHint, gpuOptionValue, memorySafeLimitGB, shortGPUName } from '../lib/format'
import type { HostReport, LinuxVMInfo, LinuxVMNetworkSettings, Locale, SetOpts } from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { OptionCards, PopupSelect, Segmented, Switch } from '../ui/settings'
import { api } from '../wails'
import { DistroIcon } from './DistroIcon'

type Cat = 'general' | 'compute' | 'display' | 'storage' | 'input' | 'advanced'

const RESOLUTION_PRESETS = [
  '1024x768', '1280x720', '1280x800', '1366x768', '1600x900',
  '1920x1080', '1920x1200', '2560x1440', '2560x1600', '3840x2160',
]
const DISPLAY_COUNTS = ['1', '2', '3', '4']
const GRAPHICS_OPTIONS = [
  { value: 'reims-vgpu', zh: 'Reims vGPU', en: 'Reims vGPU' },
  { value: 'vmware-svga', zh: 'VMware SVGA', en: 'VMware SVGA' },
  { value: 'vga', zh: '标准 VGA', en: 'Standard VGA' },
  { value: 'qxl-vga', zh: 'QXL', en: 'QXL' },
  { value: 'virtio-vga', zh: 'Virtio VGA', en: 'Virtio VGA' },
  { value: 'cirrus-vga', zh: 'Cirrus VGA', en: 'Cirrus VGA' },
]
/** Segmented choice shown at the top of the graphics pane, matching macOS VM settings. */
const VGPU_BACKEND_OPTIONS = [
  { value: 'reims-vgpu', zh: 'Reims vGPU', en: 'Reims vGPU' },
  { value: 'vmware-svga', zh: 'VMware SVGA', en: 'VMware SVGA' },
]
const CACHE_OPTIONS = [
  { value: 'default', zh: '默认', en: 'Default' },
  { value: 'none', zh: '无缓存', en: 'None' },
  { value: 'writeback', zh: '回写', en: 'Writeback' },
  { value: 'unsafe', zh: '不安全', en: 'Unsafe' },
]

interface Props {
  locale: Locale
  vm: LinuxVMInfo
  host?: HostReport
  running: boolean
  onClose: () => void
  onSaved: (restarted: boolean) => void | Promise<void>
}

/**
 * Advanced settings dialog for Linux-driver VMs, matching the macOS VM
 * SettingsModal shell (left category rail + right pane + footer) and exposing
 * only options the Linux QEMU backend actually honors.
 */
export const LinuxAdvancedSettingsModal: React.FC<Props> = ({
  locale, vm, host, running, onClose, onSaved,
}) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)

  const CATS: { id: Cat; zh: string; en: string; icon: typeof Info; badge: string }[] = [
    { id: 'general', zh: '通用', en: 'General', icon: Info, badge: 'nav-icon-cat-general' },
    { id: 'compute', zh: '处理器与内存', en: 'Processor & memory', icon: Cpu, badge: 'nav-icon-cat-compute' },
    { id: 'display', zh: '图形与显示器', en: 'Graphics & display', icon: Monitor, badge: 'nav-icon-cat-display' },
    { id: 'storage', zh: '存储与网络', en: 'Storage & network', icon: HardDrive, badge: 'nav-icon-cat-storage' },
    { id: 'input', zh: '输入与音频', en: 'Input & audio', icon: Keyboard, badge: 'nav-icon-cat-input' },
    { id: 'advanced', zh: '高级', en: 'Advanced', icon: Wrench, badge: 'nav-icon-cat-advanced' },
  ]

  const baseCpus = vm.cpus || 2
  const baseMemGB = Math.max(1, Math.round((vm.memory_mib || 2048) / 1024))
  const baseRes = vm.resolution || '1280x720'
  const baseDisplays = vm.displays && vm.displays >= 1 && vm.displays <= 4 ? vm.displays : 1
  const baseDiskController = vm.disk_controller === 'ide' ? 'ide' : 'virtio'
  const baseCompatProfile = vm.compat_profile === 'winxp' ? 'winxp' : 'standard'
  const baseGraphics = GRAPHICS_OPTIONS.some((o) => o.value === vm.graphics) ? vm.graphics! : 'vga'
  const baseGPU = vm.gpu || 'auto'
  const baseDiskCache = CACHE_OPTIONS.some((o) => o.value === vm.disk_cache) ? vm.disk_cache! : 'default'
  const baseAudio = !!vm.audio
  const baseExtraArgs = vm.extra_args || ''
  const isRawDiskVM = !!(vm.raw_disks?.length || vm.raw_disk)

  const [cat, setCat] = useState<Cat>('compute')
  const [cpus, setCpus] = useState(baseCpus)
  const [memGB, setMemGB] = useState(baseMemGB)
  const [resolution, setResolution] = useState(baseRes)
  const [displays, setDisplays] = useState(baseDisplays)
  const [diskController, setDiskController] = useState(baseDiskController)
  const [compatProfile, setCompatProfile] = useState(baseCompatProfile)
  const [graphics, setGraphics] = useState(baseGraphics)
  const [gpu, setGPU] = useState(baseGPU)
  const [diskCache, setDiskCache] = useState(baseDiskCache)
  const [audio, setAudio] = useState(baseAudio)
  const [extraArgs, setExtraArgs] = useState(baseExtraArgs)
  const [netInfo, setNetInfo] = useState<LinuxVMNetworkSettings | null>(null)
  const [netMode, setNetMode] = useState<'nat' | 'off' | 'bridge'>(
    vm.network_mode === 'bridge' ? 'bridge' : vm.network_mode === 'off' ? 'off' : 'nat',
  )
  const [netBridge, setNetBridge] = useState(vm.bridge || '')
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')

  useEffect(() => {
    let live = true
    api.GetLinuxVMNetwork(vm.name)
      .then((res) => {
        if (!live || !res) return
        setNetInfo(res)
        setNetMode(res.mode === 'bridge' ? 'bridge' : res.mode === 'off' ? 'off' : 'nat')
        setNetBridge(res.bridge || '')
      })
      .catch(() => { /* keep the values already on the VM info */ })
    return () => { live = false }
  }, [vm.name])

  const maxCPUs = Math.max(baseCpus, Math.min(8, host?.logical_cpus || 8))
  const maxMemGB = Math.max(baseMemGB, Math.min(128, Math.max(16, host ? memorySafeLimitGB(host) || 32 : 32)))

  // XP profile forces standard VGA; don't offer a graphics selection that
  // would be ignored at boot.
  const effectiveGraphics = compatProfile === 'winxp' ? 'vga' : graphics
  const vgpuActive = effectiveGraphics === 'reims-vgpu'
  const cpuDirty = cpus !== baseCpus
  const memDirty = memGB !== baseMemGB
  const resDirty = resolution !== baseRes
  const dispDirty = displays !== baseDisplays
  const ctrlDirty = diskController !== baseDiskController
  const compatDirty = compatProfile !== baseCompatProfile
  const gfxDirty = effectiveGraphics !== baseGraphics
  const gpuDirty = gpu !== baseGPU
  const cacheDirty = !isRawDiskVM && diskCache !== baseDiskCache
  const audioDirty = audio !== baseAudio
  const argsDirty = extraArgs.trim() !== baseExtraArgs.trim()
  const baseNetMode = netInfo?.mode ?? vm.network_mode ?? 'nat'
  const baseNetBridge = netInfo?.bridge ?? vm.bridge ?? ''
  const netDirty = netInfo !== null && (
    netMode !== baseNetMode || (netMode === 'bridge' && netBridge !== baseNetBridge)
  )
  const changedCount = Number(cpuDirty) + Number(memDirty) + Number(resDirty) + Number(dispDirty)
    + Number(ctrlDirty) + Number(compatDirty) + Number(gfxDirty) + Number(gpuDirty) + Number(cacheDirty)
    + Number(audioDirty) + Number(argsDirty) + Number(netDirty)

  const normPath = (s: string | undefined) => (s ?? '').replace(/\//g, '\\').toLowerCase()
  const realGPUs = (host?.gpus ?? []).filter((g) => g.kind !== 'virtual')
  const gpuOptions: { value: string; title: string; sub?: string }[] = [
    {
      value: 'auto',
      title: zh ? '自动' : 'Auto',
      sub: host?.recommended_gpu
        ? (zh ? `将使用 ${shortGPUName(host.recommended_gpu.name)}` : `will use ${shortGPUName(host.recommended_gpu.name)}`)
        : undefined,
    },
    ...realGPUs.map((g) => ({
      value: gpuOptionValue(g, realGPUs),
      title: shortGPUName(g.name),
      sub: [
        g.kind === 'discrete' ? (zh ? '独立显卡' : 'Discrete') : g.kind === 'integrated' ? (zh ? '集成显卡' : 'Integrated') : '',
        g.compat === 'unsupported' ? (zh ? '不支持' : 'Unsupported') : g.compat === 'warn' ? (zh ? '可能有兼容问题' : 'Compatibility warning') : '',
      ].filter(Boolean).join(' · ') || undefined,
    })),
  ]
  if (gpu && gpu !== 'auto' && !gpuOptions.some((o) => normPath(o.value) === normPath(gpu))) {
    gpuOptions.push({ value: gpu, title: gpu.split(/[\\/]/).pop() || gpu, sub: zh ? '自定义 ICD' : 'Custom ICD' })
  }
  const selectedGPU = host ? findGPU(host, gpu) : undefined
  const selectedGPUHint = host ? gpuCompatHint(locale, selectedGPU) : ''

  const resOptions = useMemo(() => {
    const list = RESOLUTION_PRESETS.map((v) => ({ value: v, label: v.replace('x', '×') }))
    if (!RESOLUTION_PRESETS.includes(resolution)) {
      list.unshift({ value: resolution, label: resolution.replace('x', '×') })
    }
    return list
  }, [resolution])
  const bridgeOptions = (netInfo?.bridges ?? []).map((b) => ({ value: b, label: b }))
  const graphicsOptions = GRAPHICS_OPTIONS.map((o) => ({ value: o.value, label: zh ? o.zh : o.en }))
  const cacheOptions = CACHE_OPTIONS.map((o) => ({ value: o.value, label: zh ? o.zh : o.en }))

  const resetAll = () => {
    setCpus(baseCpus)
    setMemGB(baseMemGB)
    setResolution(baseRes)
    setDisplays(baseDisplays)
    setDiskController(baseDiskController)
    setCompatProfile(baseCompatProfile)
    setGraphics(baseGraphics)
    setGPU(baseGPU)
    setDiskCache(baseDiskCache)
    setAudio(baseAudio)
    setExtraArgs(baseExtraArgs)
    setNetMode(baseNetMode === 'bridge' ? 'bridge' : baseNetMode === 'off' ? 'off' : 'nat')
    setNetBridge(baseNetBridge)
    setErr('')
  }

  const save = async (restart: boolean) => {
    if (saving || changedCount === 0) return
    setSaving(true)
    setErr('')
    try {
      const opts: SetOpts = { name: vm.name }
      if (cpuDirty) opts.cpus = cpus
      if (memDirty) opts.memory = `${memGB}G`
      if (resDirty) opts.resolution = resolution
      if (dispDirty) opts.displays = displays
      if (ctrlDirty) opts.disk_controller = diskController
      if (compatDirty) opts.compat_profile = compatProfile
      if (gfxDirty) opts.graphics = effectiveGraphics
      if (gpuDirty) opts.gpu = gpu
      if (cacheDirty) opts.disk_cache = diskCache
      if (audioDirty) opts.audio = audio
      if (argsDirty) opts.extra_args = extraArgs.trim()
      if (Object.keys(opts).length > 1) {
        const issues = await api.ValidateSet(opts)
        if (issues && issues.length > 0) {
          setErr(issues[0].message)
          return
        }
        await api.ApplyVMSettings(opts)
      }
      if (netDirty) {
        if (netMode === 'bridge' && !netBridge) {
          setErr(tr('请选择宿主机网桥', 'Pick a host bridge'))
          return
        }
        const updated = await api.ApplyLinuxVMNetwork(vm.name, netMode, netMode === 'bridge' ? netBridge : '')
        setNetInfo(updated)
      }
      const restarted = restart && running
      if (restarted) {
        await api.StopLinuxVM(vm.name)
        await api.StartLinuxVM(vm.name)
      }
      await onSaved(restarted)
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  const catChanged = (id: Cat) => {
    switch (id) {
      case 'compute': return Number(cpuDirty) + Number(memDirty)
      case 'display': return Number(resDirty) + Number(dispDirty) + Number(gfxDirty) + Number(gpuDirty)
      case 'storage': return Number(ctrlDirty) + Number(compatDirty) + Number(cacheDirty) + Number(netDirty)
      case 'input': return Number(audioDirty)
      case 'advanced': return Number(argsDirty)
      default: return 0
    }
  }

  const pages: Record<Cat, React.ReactNode> = {
    general: (
      <div className="insp-config-stack">
        <section className="insp-group">
          <div className="insp-card">
            <div className="insp-row">
              <span className="insp-field-label">{tr('虚拟机名称', 'VM name')}</span>
              <span className="insp-field-val mono">{vm.name}</span>
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('客户机系统', 'Guest OS')}</span>
              <span className="insp-field-val" style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                <DistroIcon id={vm.os_id || 'linux'} size={16} />
                {vm.os_name || 'Linux (x86_64)'}
              </span>
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('虚拟化加速', 'Acceleration')}</span>
              <span className="insp-field-val">{vm.accel || '—'}</span>
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('固件', 'Firmware')}</span>
              <span className="insp-field-val">{vm.firmware ? vm.firmware.toUpperCase() : tr('自动', 'Auto')}</span>
            </div>
            {(vm.raw_disks?.length || vm.raw_disk) && (
              <div className="insp-row has-sep">
                <span className="insp-field-label">{tr('直通设备', 'Passthrough devices')}</span>
                <span className="insp-field-val mono" style={{ wordBreak: 'break-all' }}>
                  {(vm.raw_disks && vm.raw_disks.length > 0 ? vm.raw_disks : [vm.raw_disk]).join(', ')}
                </span>
              </div>
            )}
          </div>
        </section>
      </div>
    ),
    compute: (
      <div className="insp-config-stack">
        <section className="insp-group">
          <div className="insp-card">
            <div className="insp-field-block" data-insp-field="cpu">
              <div className="insp-field-top">
                <span className="insp-field-label">{tr('虚拟处理器', 'Virtual CPU')}</span>
                <span className="insp-field-val">{tr(`${cpus} 核`, `${cpus} cores`)}</span>
              </div>
              <div className="insp-slider-wrap">
                <input className="insp-slider" type="range" min={1} max={maxCPUs} step={1} value={cpus} disabled={saving}
                  onChange={(e) => setCpus(Number(e.target.value))} />
              </div>
              {compatProfile === 'winxp' && (
                <div className="insp-field-hint">
                  {tr('Windows XP 档位启动时固定使用 1 核，此处设置仅在切回标准档位后生效。', 'The Windows XP profile boots with 1 core; this value applies only in the standard profile.')}
                </div>
              )}
            </div>
            <div className="insp-field-block has-sep" data-insp-field="mem">
              <div className="insp-field-top">
                <span className="insp-field-label">{tr('分配内存', 'Memory')}</span>
                <span className="insp-field-val">{memGB} GB</span>
              </div>
              <div className="insp-slider-wrap">
                <input className="insp-slider" type="range" min={1} max={maxMemGB} step={1} value={memGB} disabled={saving}
                  onChange={(e) => setMemGB(Number(e.target.value))} />
              </div>
            </div>
          </div>
        </section>
      </div>
    ),
    display: (
      <div className="insp-config-stack">
        <section className="insp-group">
          <div className="insp-group-title">{tr('图形', 'Graphics')}</div>
          <div className="insp-card">
            <div className="insp-row">
              <div className="row-main">
                <div className="insp-field-label">{tr('虚拟显卡', 'Virtual graphics')}</div>
                <div className="insp-field-hint">
                  {vgpuActive
                    ? tr('用宿主主显卡加速 Metal，推荐', 'Accelerate Metal with the host GPU, recommended')
                    : tr('VMware SVGA 兼容模式，无 GPU 加速', 'VMware SVGA compatibility mode, no GPU acceleration')}
                </div>
              </div>
              {compatProfile === 'winxp'
                ? <span className="insp-field-val">{tr('标准 VGA（XP 档位）', 'Standard VGA (XP profile)')}</span>
                : <Segmented label={tr('虚拟显卡', 'Virtual graphics')} value={VGPU_BACKEND_OPTIONS.some((o) => o.value === graphics) ? graphics : 'vga'}
                    options={VGPU_BACKEND_OPTIONS.map((o) => ({ value: o.value, label: zh ? o.zh : o.en, disabled: saving }))}
                    onChange={setGraphics} />}
            </div>
            <div className="insp-row has-sep" style={{ display: 'block' }}>
              <div className="insp-field-label" style={{ marginBottom: 8 }}>{tr('显卡', 'GPU')}</div>
              <OptionCards
                label={tr('显卡', 'GPU')}
                value={gpuOptions.find((o) => normPath(o.value) === normPath(gpu))?.value}
                onChange={setGPU}
                options={gpuOptions.map((o) => ({ value: o.value, title: o.title, sub: o.sub, disabled: saving || !vgpuActive }))}
              />
              {selectedGPUHint && vgpuActive && (
                <div className="insp-field-hint" style={{ marginTop: 8 }}>{selectedGPUHint}</div>
              )}
            </div>
          </div>
          <div className="insp-field-hint">
            {tr('Linux / Android 客户机没有 ReimsGraphics 驱动，Reims vGPU 模式会保留标准 VGA 显示并把所选显卡 ICD 传给宿主机 Vulkan（下次启动生效）。', 'Linux / Android guests have no ReimsGraphics driver: Reims vGPU keeps standard VGA display and passes the selected GPU ICD to the host Vulkan runtime (takes effect on next start).')}
          </div>
        </section>
        <section className="insp-group">
          <div className="insp-group-title">{tr('显示器', 'Display')}</div>
          <div className="insp-card">
            <div className="insp-row">
              <span className="insp-field-label">{tr('清晰度', 'Resolution')}</span>
              <PopupSelect label={tr('清晰度', 'Resolution')} value={resolution} options={resOptions}
                disabled={saving} onChange={setResolution} />
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('显示器数量', 'Displays')}</span>
              <Segmented label={tr('显示器数量', 'Displays')} value={String(displays)}
                options={DISPLAY_COUNTS.map((o) => ({ value: o, label: o, disabled: saving }))}
                onChange={(v) => setDisplays(Math.max(1, Math.min(4, Number(v))))} />
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('其他图形设备', 'Other graphics device')}</span>
              {compatProfile === 'winxp'
                ? <span className="insp-field-val">{tr('标准 VGA（XP 档位）', 'Standard VGA (XP profile)')}</span>
                : <PopupSelect label={tr('其他图形设备', 'Other graphics device')} value={graphics}
                    options={graphicsOptions} disabled={saving} onChange={setGraphics} />}
            </div>
          </div>
          <div className="insp-field-hint">
            {tr('标准 VGA 兼容性最好；VMware SVGA / QXL / virtio-vga 需要客户机内已有对应驱动，否则可能黑屏。', 'Standard VGA is the safest choice; VMware SVGA / QXL / virtio-vga require matching guest drivers or the display may stay blank.')}
          </div>
        </section>
      </div>
    ),
    storage: (
      <div className="insp-config-stack">
        <section className="insp-group">
          <div className="insp-group-title">{tr('磁盘与硬件档位', 'Disk & hardware profile')}</div>
          <div className="insp-card">
            <div className="insp-row">
              <span className="insp-field-label">{tr('磁盘控制器', 'Disk controller')}</span>
              <Segmented label={tr('磁盘控制器', 'Disk controller')} value={diskController}
                options={[
                  { value: 'virtio', label: 'Virtio', disabled: saving },
                  { value: 'ide', label: 'IDE', disabled: saving },
                ]}
                onChange={setDiskController} />
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('硬件档位', 'Hardware profile')}</span>
              <Segmented label={tr('硬件档位', 'Hardware profile')} value={compatProfile}
                options={[
                  { value: 'standard', label: tr('标准', 'Standard'), disabled: saving },
                  { value: 'winxp', label: 'Windows XP', disabled: saving },
                ]}
                onChange={(v) => {
                  setCompatProfile(v)
                  if (v === 'winxp') setDiskController('ide')
                }} />
            </div>
            {compatProfile === 'winxp' && (
              <div className="insp-field-hint">
                {tr('XP 档位使用 i440FX 主板、单核 32 位 CPU、标准 VGA、IDE 与 e1000 网卡，避开 Windows XP 无法解析的 ACPI 表。', 'XP profile uses i440FX, a single-core 32-bit CPU, standard VGA, IDE and e1000 to avoid ACPI tables Windows XP cannot parse.')}
              </div>
            )}
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('磁盘缓存', 'Disk cache')}</span>
              {isRawDiskVM
                ? <span className="insp-field-val">{tr('无缓存（直通盘）', 'None (passthrough)')}</span>
                : <Segmented label={tr('磁盘缓存', 'Disk cache')} value={diskCache}
                    options={cacheOptions.map((o) => ({ ...o, disabled: saving }))}
                    onChange={setDiskCache} />}
            </div>
            {isRawDiskVM && (
              <div className="insp-field-hint">
                {tr('物理盘直通强制使用无缓存（cache=none），避免宿主机页缓存与直通写入不一致。', 'Physical-disk passthrough always uses cache=none to avoid host page-cache inconsistency.')}
              </div>
            )}
          </div>
        </section>
        <section className="insp-group">
          <div className="insp-group-title">{tr('网络', 'Network')}</div>
          <div className="insp-card">
            <div className="insp-row">
              <span className="insp-field-label">{tr('网络模式', 'Network mode')}</span>
              <Segmented label={tr('网络模式', 'Network mode')} value={netMode}
                options={[
                  { value: 'off', label: tr('关闭', 'Off'), disabled: saving },
                  { value: 'nat', label: 'NAT', disabled: saving },
                  { value: 'bridge', label: tr('桥接', 'Bridge'), disabled: saving },
                ]}
                onChange={(v) => setNetMode(v as 'nat' | 'off' | 'bridge')} />
            </div>
            {netMode === 'bridge' && (
              <div className="insp-row has-sep">
                <span className="insp-field-label">{tr('宿主机网桥', 'Host bridge')}</span>
                {bridgeOptions.length > 0
                  ? <PopupSelect label={tr('宿主机网桥', 'Host bridge')} value={netBridge}
                      options={bridgeOptions} disabled={saving} onChange={setNetBridge} />
                  : <span className="insp-field-hint">{tr('宿主机没有可用网桥（如 br0）', 'No host bridge available (e.g. br0)')}</span>}
              </div>
            )}
            {netMode === 'bridge' && (
              <div className="insp-field-hint">
                {tr('桥接使用 QEMU bridge 网络，需要 qemu-bridge-helper 权限；无法使用时请选择 NAT。', 'Bridge uses QEMU bridge networking and needs qemu-bridge-helper privileges; use NAT if unavailable.')}
              </div>
            )}
          </div>
        </section>
      </div>
    ),
    input: (
      <div className="insp-config-stack">
        <section className="insp-group">
          <div className="insp-card">
            <div className="insp-row">
              <div>
                <div className="insp-field-label">{tr('音频设备', 'Audio device')}</div>
                <div className="insp-field-hint">
                  {tr('通过宿主机 PulseAudio 输出声音；标准档位使用 Intel HDA，XP 档位使用 AC97。', 'Sound via host PulseAudio: Intel HDA in the standard profile, AC97 in the XP profile.')}
                </div>
              </div>
              <Switch checked={audio} onChange={setAudio}
                label={tr('启用音频', 'Enable audio')} disabled={saving} />
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('输入设备', 'Input devices')}</span>
              <span className="insp-field-val">
                {compatProfile === 'winxp' ? tr('PS/2 键盘与鼠标', 'PS/2 keyboard & mouse') : tr('USB 键盘与平板', 'USB keyboard & tablet')}
              </span>
            </div>
          </div>
        </section>
      </div>
    ),
    advanced: (
      <div className="insp-config-stack">
        <section className="insp-group">
          <div className="insp-group-title">{tr('额外 QEMU 参数', 'Extra QEMU arguments')}</div>
          <div className="insp-card">
            <textarea
              className="input textarea mono"
              style={{ marginTop: 10 }}
              value={extraArgs}
              disabled={saving}
              placeholder={tr('例如：-device usb-ehci,id=ehci', 'e.g. -device usb-ehci,id=ehci')}
              onChange={(e) => setExtraArgs(e.target.value)}
              rows={3}
              aria-label={tr('额外 QEMU 参数', 'Extra QEMU arguments')}
            />
            <div className="insp-field-hint">
              {tr('参数会在 QEMU 启动命令末尾追加，请谨慎填写以避免与托管参数冲突。', 'Arguments are appended to the QEMU command line; take care not to conflict with managed options.')}
            </div>
          </div>
        </section>
        <section className="insp-group">
          <div className="insp-card">
            <div className="insp-row">
              <span className="insp-field-label">{tr('安装介质', 'Install media')}</span>
              <span className="insp-field-val mono" style={{ wordBreak: 'break-all' }}>{vm.iso || '—'}</span>
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('系统盘', 'System disk')}</span>
              <span className="insp-field-val mono" style={{ wordBreak: 'break-all' }}>{vm.disk_path || 'disk.qcow2'}</span>
            </div>
            <div className="insp-row has-sep">
              <span className="insp-field-label">{tr('虚拟机目录', 'VM directory')}</span>
              <span className="insp-field-val mono" style={{ wordBreak: 'break-all' }}>{vm.directory || '—'}</span>
            </div>
          </div>
        </section>
        <div className="insp-field-hint">
          {tr('修改硬件与网络配置需要重启虚拟机后生效；若需要弹出安装 ISO，请在虚拟机详情页操作。', 'Hardware and network changes take effect after restarting the VM; eject the install ISO from the VM detail page.')}
        </div>
      </div>
    ),
  }

  const activeCat = CATS.find((c) => c.id === cat)!
  const scopeLabel = running
    ? tr('下次启动生效（可选择立即重启）', 'Takes effect on next start (or restart now)')
    : tr('下次启动生效', 'Takes effect on next start')

  return (
    <Modal
      className="settings-dialog"
      title={tr(`${vm.name} 设置`, `${vm.name} settings`)}
      subtitle={`${tr('高级设置', 'Advanced settings')} · ${tr(running ? '运行中' : '已停止', running ? 'Running' : 'Stopped')}`}
      closeLabel={tr('关闭', 'Close')}
      dismissable={!saving}
      onClose={onClose}
    >
      <div className="settings-split">
        <nav className="settings-nav" aria-label={tr('设置分类', 'Settings categories')}>
          {CATS.map((c) => {
            const Icon = c.icon
            const n = catChanged(c.id)
            return (
              <button key={c.id} type="button" className="nav-item rg-p-nav-item"
                aria-current={cat === c.id ? 'page' : undefined} onClick={() => setCat(c.id)}>
                <span className={`nav-icon-badge ${c.badge}`} aria-hidden="true"><Icon size={14} /></span>
                <span className="nav-label">{zh ? c.zh : c.en}</span>
                {n > 0 && <span className="nav-count" aria-label={tr(`${n} 项未保存`, `${n} unsaved`)}>{n}</span>}
              </button>
            )
          })}
        </nav>
        <div className="settings-pane">
          <div className="settings-pane-head">
            <h2 className="settings-pane-title">{zh ? activeCat.zh : activeCat.en}</h2>
            <span className="settings-effect-pill">{scopeLabel}</span>
          </div>
          {err && <div className="notice notice-error" role="alert"><span className="notice-main">{err}</span></div>}
          <div key={cat} className="pane-anim">{pages[cat]}</div>
        </div>
      </div>

      <div className="dialog-foot">
        <span className="foot-status" aria-live="polite">
          {changedCount > 0
            ? <><span className="dirty-dot" aria-hidden="true" />{tr(`${changedCount} 项未保存`, `${changedCount} unsaved`)}</>
            : <span className="muted">{tr('没有更改', 'No changes')}</span>}
          {changedCount > 0 && (
            <button type="button" className="link-btn" disabled={saving} onClick={resetAll}>
              {tr('撤销全部', 'Reset all')}
            </button>
          )}
        </span>
        <span className="hstack">
          <Button variant="ghost" disabled={saving} onClick={onClose}>{tr('取消', 'Cancel')}</Button>
          <Button variant="secondary" busy={saving} disabled={changedCount === 0 || !running} onClick={() => void save(true)}>
            {tr('保存并重启', 'Save & restart')}
          </Button>
          <Button variant="primary" busy={saving} disabled={changedCount === 0} onClick={() => void save(false)}>
            {tr('保存', 'Save')}
          </Button>
        </span>
      </div>
    </Modal>
  )
}
