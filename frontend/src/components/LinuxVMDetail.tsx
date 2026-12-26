import { ArrowLeft, Cpu, Disc, FileText, HardDrive, MemoryStick, Monitor, Play, RefreshCw, SlidersHorizontal, Square, Trash2 } from 'lucide-react'
import React, { useCallback, useEffect, useState } from 'react'
import { formatBytes, memorySafeLimitGB } from '../lib/format'
import type { HostReport, LinuxVMInfo, Locale, SetOpts } from '../types'
import { Button, IconButton, StatusShape, statusKind } from '../ui/controls'
import { Segmented } from '../ui/settings'
import { api } from '../wails'
import { GuestArt } from './GuestIcon'
import { VMScreen } from './vmPage/screen'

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
  onDelete: (vm: LinuxVMInfo) => void | Promise<void>
}

type LinuxInspectorTab = 'config' | 'activity' | 'details'

function tailLines(text: string, max = 200): string {
  if (!text) return ''
  const lines = text.replace(/\s+$/, '').split('\n')
  return lines.length <= max ? lines.join('\n') : lines.slice(lines.length - max).join('\n')
}

function memoryLabel(mib: number): string {
  if (mib >= 1024 && mib % 1024 === 0) return `${mib / 1024} GB`
  if (mib > 1024) return `${(mib / 1024).toFixed(1)} GB`
  return `${mib} MB`
}

/**
 * Workbench-style detail page for a Linux VM, matching the macOS VM page:
 * Studio Display preview, four metric cards and the right-side inspector.
 */
export const LinuxVMDetail: React.FC<Props> = ({ locale, driverID, vm, host, busy, onBack, onRefresh, onStart, onStop, onEject, onDelete }) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)
  const [tab, setTab] = useState<LinuxInspectorTab>('config')
  const [drawerOpen, setDrawerOpen] = useState(false)
  const [logKind, setLogKind] = useState<'qemu' | 'serial'>('qemu')
  const [logText, setLogText] = useState('')
  const [logBusy, setLogBusy] = useState(false)
  const baseCpus = vm.cpus
  const baseMemGB = Math.max(1, Math.round(vm.memory_mib / 1024))
  const [cpus, setCpus] = useState(baseCpus)
  const [memGB, setMemGB] = useState(baseMemGB)
  const [saving, setSaving] = useState(false)
  const [cfgError, setCfgError] = useState('')
  const [savedHint, setSavedHint] = useState('')

  const state = vm.running ? 'running' : 'stopped'
  const mediaName = vm.image_name || (vm.image === 'local-iso' ? (vm.iso ? vm.iso.split('/').pop() : 'local ISO') : vm.image)

  useEffect(() => {
    setDrawerOpen(false)
    setCfgError('')
    setSavedHint('')
  }, [vm.name])

  useEffect(() => {
    setCpus(baseCpus)
    setMemGB(baseMemGB)
  }, [vm.name, baseCpus, baseMemGB])

  const maxCPUs = Math.max(baseCpus, Math.min(8, host?.logical_cpus || 8))
  const maxMemGB = Math.max(baseMemGB, Math.min(128, Math.max(16, host ? memorySafeLimitGB(host) || 32 : 32)))
  const cpuDirty = cpus !== baseCpus
  const memDirty = memGB !== baseMemGB
  const dirtyCount = Number(cpuDirty) + Number(memDirty)
  const cpuPct = maxCPUs > 1 ? ((cpus - 1) / (maxCPUs - 1)) * 100 : 100
  const memPct = maxMemGB > 1 ? ((memGB - 1) / (maxMemGB - 1)) * 100 : 100

  const resetStaged = () => {
    setCpus(baseCpus)
    setMemGB(baseMemGB)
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

  const diskUsed = vm.disk_bytes ?? 0
  const diskTotal = vm.disk_gib * 1024 ** 3
  const diskPct = diskTotal > 0 ? Math.min(100, (diskUsed / diskTotal) * 100) : 0
  const memText = memoryLabel(vm.memory_mib)

  const cards: Array<{ key: string; icon: React.ReactNode; label: string; value: string; secondary?: string; pct?: number }> = [
    { key: 'cpu', icon: <Cpu size={13} aria-hidden="true" />, label: tr('处理器', 'CPU'), value: tr(`${vm.cpus} 核`, `${vm.cpus} cores`) },
    { key: 'mem', icon: <MemoryStick size={13} aria-hidden="true" />, label: tr('内存', 'Memory'), value: memText },
    {
      key: 'disk',
      icon: <HardDrive size={13} aria-hidden="true" />,
      label: tr('存储', 'Storage'),
      value: diskUsed > 0 ? formatBytes(diskUsed, locale) : '—',
      secondary: `/ ${vm.disk_gib} GB`,
      pct: diskPct,
    },
    {
      key: 'gfx',
      icon: <Monitor size={13} aria-hidden="true" />,
      label: tr('图形', 'Graphics'),
      value: tr('标准 VGA', 'Standard VGA'),
      secondary: '1280×720',
    },
  ]

  const kv = (label: string, value: React.ReactNode) => (
    <>
      <dt>{label}</dt>
      <dd>{value}</dd>
    </>
  )

  return (
    <div
      className="vm-workbench vm-page rg-p-vm-page"
      data-vm-state={state}
      data-driver={driverID}
      data-guest-family="linux"
    >
      <div className="vm-stage">
        <header className="vm-stage-header rg-p-vm-header" aria-labelledby="vm-name">
          <div className="vm-stage-title-group">
            <span className="vm-stage-icon-btn" aria-hidden="true">
              <GuestArt family="linux" shape="tile" />
            </span>
            <h1 className="vm-stage-name" id="vm-name"><span>{vm.name}</span></h1>
            <div className={`vm-stage-pill${vm.running ? ' is-running' : ''}`} role="status">
              <StatusShape kind={statusKind(state)} />
              <span>{vm.running ? tr('运行中', 'Running') : tr('已停止', 'Stopped')}</span>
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
            {!vm.installed && (
              <Button variant="secondary" busy={busy === `eject:${vm.name}`} disabled={!!busy} onClick={() => void onEject(vm)}>
                {tr('弹出镜像', 'Eject ISO')}
              </Button>
            )}
            <Button
              variant="secondary"
              icon={<Trash2 size={13} aria-hidden="true" />}
              busy={busy === `delvm:${vm.name}`}
              disabled={!!busy}
              onClick={() => void onDelete(vm)}
            >
              {tr('删除', 'Delete')}
            </Button>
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
              thumb={null}
              art={<GuestArt family="linux" shape="screen" className="vm-screen-art" />}
              running={vm.running}
              startLabel={tr('启动', 'Start')}
              showLabel={tr('显示窗口', 'Show window')}
              shotLabel=""
              onStart={!busy && !vm.running ? () => void onStart(vm) : undefined}
            />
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
            <div className="vm-metric-card" role="listitem" key={card.key}>
              <span className="vm-metric-top">
                <span className="vm-metric-icon">{card.icon}</span>
                <span className="vm-metric-label">{card.label}</span>
              </span>
              <span className="vm-metric-mid">
                <span className="vm-metric-val tnum">{card.value}</span>
                {card.secondary && <span className="vm-metric-sub mono tnum">{card.secondary}</span>}
              </span>
              <span className="vm-metric-bar" data-idle={card.pct === undefined || undefined} aria-hidden="true">
                {card.pct !== undefined && (
                  <span
                    className="vm-metric-fill"
                    style={{ transform: `scaleX(${Math.max(0.05, card.pct / 100)})` }}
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
                <span className="conn-title">{tr('安装状态', 'Installed')}</span>
                <span className="conn-meta">
                  {vm.installed
                    ? tr('安装完成后已弹出安装镜像，之后启动直接从系统盘进入。', 'The installer has been ejected; later boots start from the system disk.')
                    : tr('系统尚未安装。点「弹出镜像」后，之后启动直接从系统盘进入。', 'Not installed yet. Click "Eject ISO" after installing so later boots use the disk.')}
                </span>
              </div>
              <div className="conn-ctrl">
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
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('清晰度', 'Resolution')}</span>
                    <span className="insp-field-val mono">1280×720</span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('图形设备', 'Graphics device')}</span>
                    <span className="insp-field-val">{tr('标准 VGA', 'Standard VGA')}</span>
                  </div>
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
                    {tr('修改 vCPU 或内存需要重启虚拟机后生效。', 'CPU and memory changes take effect after the VM restarts.')}
                  </div>
                )}
                {cfgError && <div className="notice notice-error" role="alert"><span className="notice-main">{cfgError}</span></div>}
                {savedHint && <div className="notice notice-info" role="status"><span className="notice-main">{savedHint}</span></div>}
              </section>
              <section className="insp-group">
                <div className="insp-group-title">{tr('存储与系统', 'Storage & system')}</div>
                <div className="insp-card">
                  <div className="insp-row">
                    <span className="insp-field-label">{tr('系统盘', 'System disk')}</span>
                    <span className="insp-field-val">
                      {formatBytes(diskUsed, locale)} / {vm.disk_gib} GB
                    </span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('虚拟化加速', 'Acceleration')}</span>
                    <span className="insp-field-val">{vm.accel || '—'}</span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('客户机系统', 'Guest OS')}</span>
                    <span className="insp-field-val">Linux (x86_64)</span>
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
                    <span className="insp-field-val">
                      {vm.running ? tr(`运行中${vm.pid ? ` (PID ${vm.pid})` : ''}`, `Running${vm.pid ? ` (PID ${vm.pid})` : ''}`) : tr('已停止', 'Stopped')}
                    </span>
                  </div>
                  <div className="insp-row has-sep">
                    <span className="insp-field-label">{tr('创建时间', 'Created')}</span>
                    <span className="insp-field-val">{vm.created_at ? new Date(vm.created_at).toLocaleString() : '—'}</span>
                  </div>
                </div>
              </section>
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
                  </div>
                </div>
                {tailLines(logText)
                  ? (
                    <pre style={{ maxHeight: 380, overflow: 'auto', whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 12, margin: 0 }}>
                      {tailLines(logText)}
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
                    {kv(tr('驱动', 'Driver'), 'Linux (QEMU/KVM)')}
                    {kv(tr('客户机系统', 'Guest OS'), 'Linux (x86_64)')}
                    {kv(tr('安装镜像', 'Install image'), mediaName)}
                    {kv(tr('安装镜像路径', 'ISO path'), <span className="mono">{vm.iso || '—'}</span>)}
                    {kv(tr('系统盘', 'System disk'), <span className="mono">{vm.disk_path || 'disk.qcow2'}</span>)}
                    {kv(tr('磁盘占用', 'Disk usage'), formatBytes(diskUsed, locale))}
                    {kv(tr('虚拟机目录', 'VM directory'), <span className="mono">{vm.directory || '—'}</span>)}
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
    </div>
  )
}
