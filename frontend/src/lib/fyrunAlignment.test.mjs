import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { loadTestModule } from '../../scripts/load-test-module.mjs'

let mod

before(async () => {
  globalThis.window = {
    go: { app: { App: {} } },
  }
  globalThis.localStorage = { getItem: () => null, setItem: () => {} }
  mod = await loadTestModule(`
    import { createElement } from 'react'
    import { renderToStaticMarkup } from 'react-dom/server.edge'
    import { TooltipProvider } from './ui/controls'
    import { RuntimeOnline } from './components/RuntimeOnline'
    import { HostView } from './components/HostView'
    import { LogPanel } from './components/LogPanel'
    import { TroubleshootPage } from './components/TroubleshootPage'
    import { StorageSettingsPane, AdvancedSettingsPane } from './components/vmSettings/StorageInputAdvancedPanes'
    import { useDiskMaintenance } from './components/vmSettings/disk'
    import { useDriveShares, useSharedFolders } from './components/vmSettings/sharing'
    import { HypervisorSettingsSection } from './components/appSettings/HypervisorSettingsSection'
    export * from './lib/runtimeStatus'
    export * from './lib/endpoints'
    export * from './lib/hypervisor'
    export * from './lib/logs'
    export { t } from './i18n'

    const wrap = (node) => renderToStaticMarkup(createElement(TooltipProvider, null, node))
    function StorageHarness(props) {
      const disk = useDiskMaintenance({ locale: props.locale, driverID: '', vm: props.detail.name, diskPath: props.detail.disk, running: props.running, onError: () => {} })
      const drives = useDriveShares(props.detail.name)
      const folders = useSharedFolders(props.detail.name, props.locale)
      return createElement(StorageSettingsPane, { ...props, disk, drives, folders })
    }
    export const renderRuntimeOnline = (props) => wrap(createElement(RuntimeOnline, props))
    export const renderHostView = (props) => wrap(createElement(HostView, props))
    export const renderLogPanel = (props) => wrap(createElement(LogPanel, props))
    export const renderTroubleshoot = (props) => wrap(createElement(TroubleshootPage, props))
    export const renderStoragePane = (props) => wrap(createElement(StorageHarness, props))
    export const renderAdvancedPane = (props) => wrap(createElement(AdvancedSettingsPane, props))
    export const renderHypervisorSection = (props) => wrap(createElement(HypervisorSettingsSection, props))
  `)
})

after(() => {
  delete globalThis.window
  delete globalThis.localStorage
})

const fyrunPkg = (caps = ['x86-macos-q35'], extra = {}) => ({
  kind: 'fyrun',
  commit: 'fyrun-v1.2.0',
  dir: 'D:/Data/runtimes/fyrun/fyrun-v1.2.0',
  active: true,
  manifest: {
    kind: 'fyrun',
    name: 'FyRun',
    runtime_api: '1.0.0',
    qemu_version: '',
    capabilities: caps,
  },
  ...extra,
})

const qemuPkg = (commit = '6a1f03f', active = true) => ({
  kind: 'reims-vgpu',
  commit,
  dir: `D:/Data/runtimes/${commit}`,
  active,
  manifest: {
    kind: 'reims-vgpu',
    qemu_version: 'QEMU emulator version 11.1.90 [reims]',
  },
})

const noop = () => {}

test('resolveFyRunStatus and formatRuntimeVersion read DoctorSnapshot.FyRun and runtime metadata without assuming qemu_version', () => {
  const readyFromDoctor = mod.resolveFyRunStatus([], {
    runtime: fyrunPkg(['x86-macos-q35']),
    state: 'ready',
    'x86-macos-q35': true,
  })
  assert.equal(readyFromDoctor.reported, true)
  assert.equal(readyFromDoctor.state, 'ready')
  assert.equal(readyFromDoctor.macosQ35, true)
  assert.equal(mod.hasFyRunMacOSRuntime([], { runtime: fyrunPkg(), state: 'ready', 'x86-macos-q35': true }), true)

  const missingQ35 = mod.resolveFyRunStatus([fyrunPkg([])])
  assert.equal(missingQ35.reported, true)
  assert.equal(missingQ35.state, 'ready')
  assert.equal(missingQ35.macosQ35, false)
  assert.equal(mod.hasFyRunMacOSRuntime([fyrunPkg([])]), false)

  assert.equal(
    mod.formatRuntimeVersion(fyrunPkg(['x86-macos-q35']), {
      macosQ35Ready: 'x86-macos-q35 ready',
      macosQ35Missing: 'x86-macos-q35 unavailable',
    }),
    'FyRun · API 1.0.0 · x86-macos-q35 ready',
  )
  assert.equal(mod.formatRuntimeVersion(qemuPkg()), 'QEMU 11.1.90 · reims')
  assert.equal(mod.isFyRunMacOSActive([fyrunPkg()], undefined, undefined), true)
  assert.equal(mod.isFyRunMacOSActive([fyrunPkg(), qemuPkg()], qemuPkg(), undefined), false)
  assert.equal(mod.isFyRunMacOSActive([fyrunPkg()], fyrunPkg(), undefined), true)
})

test('RuntimeOnline and HostView surface FyRun version and x86-macos-q35 readiness cleanly', () => {
  const fyrunStatus = {
    runtime: fyrunPkg(['x86-macos-q35']),
    state: 'ready',
    'x86-macos-q35': true,
  }
  const htmlEn = mod.renderRuntimeOnline({
    locale: 'en-US',
    channel: 'stable',
    installed: [fyrunPkg(['x86-macos-q35'])],
    fyrun: fyrunStatus,
    task: null,
    onChannel: noop,
    onInstall: noop,
    onActivate: async () => {},
    onCancel: noop,
  })
  assert.match(htmlEn, /FyRun runtime/)
  assert.match(htmlEn, /fyrun-v1\.2\.0/)
  assert.match(htmlEn, /x86-macos-q35 ready/)
  assert.match(htmlEn, /FyRun · API 1\.0\.0/)
  assert.doesNotMatch(htmlEn, /QEMU/)

  const htmlZh = mod.renderRuntimeOnline({
    locale: 'zh-CN',
    channel: 'stable',
    installed: [fyrunPkg([])],
    fyrun: { runtime: fyrunPkg([]), state: 'ready', 'x86-macos-q35': false },
    task: null,
    onChannel: noop,
    onInstall: noop,
    onActivate: async () => {},
    onCancel: noop,
  })
  assert.match(htmlZh, /FyRun 运行时/)
  assert.match(htmlZh, /缺少 x86-macos-q35/)

  const hostHtml = mod.renderHostView({
    locale: 'en-US',
    hostReady: true,
    runtimeTask: null,
    onRefresh: async () => {},
    onError: noop,
    onChannel: noop,
    onInstallRuntime: noop,
    onImportRuntime: async () => {},
    onCancelTask: noop,
    state: {
      host: { os: 'windows', arch: 'amd64', whpx: 'ready', gpus: [], total_ram_gb: 32, avail_ram_gb: 20, free_disk_gb: 120 },
      config: { runtime_channel: 'stable', data_root: 'D:\\ReimsData' },
      runtimes: [fyrunPkg(['x86-macos-q35'])],
      fyrun: fyrunStatus,
      vms: [],
      transitions: {},
    },
  })
  assert.match(hostHtml, /FyRun fyrun-v1\.2/)
  assert.match(hostHtml, /x86-macos-q35 ready/)
})

test('resolveVMLogMode and LogPanel show FyRun log labels alongside QEMU and hosted driver logs', () => {
  assert.equal(
    mod.resolveVMLogMode({
      selectedVM: { driver_id: 'builtin.driver.reims-macos', state: 'running' },
      selectedIsMacOS: true,
      driverLogMode: 'app',
      fyrunMacOSActive: true,
    }),
    'fyrun',
  )
  assert.equal(
    mod.resolveVMLogMode({
      selectedVM: { driver_id: 'builtin.driver.reims-macos', state: 'running' },
      selectedIsMacOS: true,
      driverLogMode: 'app',
      fyrunMacOSActive: false,
    }),
    'serial',
  )
  assert.equal(
    mod.resolveVMLogMode({
      selectedVM: { driver_id: 'reims.driver.linux-fyrun', state: 'running' },
      selectedIsMacOS: false,
      driverLogMode: 'serial',
      fyrunMacOSActive: false,
    }),
    'fyrun',
  )
  assert.equal(
    mod.resolveVMLogMode({
      selectedVM: { driver_id: 'builtin.driver.stambha', state: 'running' },
      selectedIsMacOS: false,
      driverLogMode: 'driver',
      fyrunMacOSActive: true,
    }),
    'driver',
  )

  const baseProps = {
    resetRequest: 0,
    open: true,
    onToggle: noop,
    tab: 'app',
    onTab: noop,
    lines: [],
    unseenErrors: 0,
    onClear: noop,
    vmLog: '',
    onRefreshVMLog: noop,
    task: null,
    runningTasks: 0,
    onCancelTask: noop,
  }
  const fyrunEn = mod.renderLogPanel({ ...baseProps, locale: 'en-US', logMode: 'fyrun' })
  assert.match(fyrunEn, /title="fyrun-serial\.log"[^>]*>FyRun Serial</)
  assert.match(fyrunEn, /title="fyrun\.log"[^>]*>FyRun</)
  assert.doesNotMatch(fyrunEn, />QEMU</)

  const fyrunZh = mod.renderLogPanel({ ...baseProps, locale: 'zh-CN', logMode: 'fyrun' })
  assert.match(fyrunZh, /title="fyrun-serial\.log"[^>]*>FyRun 串口</)
  assert.match(fyrunZh, /title="fyrun\.log"[^>]*>FyRun</)

  const qemuEn = mod.renderLogPanel({ ...baseProps, locale: 'en-US', logMode: 'serial' })
  assert.match(qemuEn, /title="serial\.log"[^>]*>Serial</)
  assert.match(qemuEn, /title="qemu\.log"[^>]*>QEMU</)

  const driverEn = mod.renderLogPanel({ ...baseProps, locale: 'en-US', logMode: 'driver' })
  assert.match(driverEn, />VM log</)
  assert.doesNotMatch(driverEn, /fyrun-serial\.log|qemu\.log/)

  const precision = mod.createLogLine({
    line: '[FyRun] reims-vgpu: newRenderPipelineStateWithDescriptor:error:: metal2vulkan-runtime made it with a precision note (metal2vulkan-degrade-device-denormals): note',
  })
  assert.equal(precision.level, 'info')
})

test('TroubleshootPage surfaces FyRun migration guidance and avoids QEMU-only ASLR toggle on FyRun-only Windows hosts', () => {
  const winHost = { os: 'windows', arch: 'amd64', whpx: 'ready', data_root: 'D:\\ReimsData', gpus: [] }
  const fyrunOnly = mod.renderTroubleshoot({
    locale: 'en-US',
    exportingDiagnostics: false,
    onExportDiagnostics: noop,
    onOpenLogs: noop,
    onRefresh: async () => {},
    onError: noop,
    state: {
      host: winHost,
      config: { data_root: 'D:\\ReimsData', qemu_aslr: false },
      runtimes: [fyrunPkg(['x86-macos-q35'])],
      fyrun: { runtime: fyrunPkg(['x86-macos-q35']), state: 'ready', 'x86-macos-q35': true },
    },
  })
  assert.match(fyrunOnly, /FyRun runtime &amp; VM migration/)
  assert.match(fyrunOnly, /Legacy macOS VM migration guidance/)
  assert.match(fyrunOnly, /opencore\.pre-fyrun\.qcow2/)
  assert.doesNotMatch(fyrunOnly, /Dock blank-icon workaround/)

  const mixed = mod.renderTroubleshoot({
    locale: 'zh-CN',
    exportingDiagnostics: false,
    onExportDiagnostics: noop,
    onOpenLogs: noop,
    onRefresh: async () => {},
    onError: noop,
    state: {
      host: winHost,
      config: { data_root: 'D:\\ReimsData', qemu_aslr: false },
      runtimes: [qemuPkg(), fyrunPkg(['x86-macos-q35'])],
      active_runtime: qemuPkg(),
      fyrun: { runtime: fyrunPkg(['x86-macos-q35']), state: 'ready', 'x86-macos-q35': true },
    },
  })
  assert.match(mixed, /FyRun 运行时与旧虚拟机迁移/)
  assert.match(mixed, /Dock 图标空白修复/)
  assert.match(mixed, /仅适用于旧版 QEMU 运行时/)

  const linuxHost = mod.renderTroubleshoot({
    locale: 'en-US',
    exportingDiagnostics: false,
    onExportDiagnostics: noop,
    onOpenLogs: noop,
    onRefresh: async () => {},
    onError: noop,
    state: {
      host: { os: 'linux', arch: 'amd64', kvm: 'ready', data_root: '/home/u/.reims', gpus: [] },
      config: { data_root: '/home/u/.reims' },
      runtimes: [],
    },
  })
  assert.doesNotMatch(linuxHost, /Dock blank-icon workaround|FyRun runtime &amp; VM migration/)
})

test('Storage and Advanced settings panes adapt QEMU labels cleanly when FyRun macOS is active', () => {
  const rowProps = (field) => ({ field, dirty: false, onReset: noop, resetLabel: 'Reset', error: undefined })
  const advFyRun = mod.renderAdvancedPane({
    locale: 'en-US',
    form: { logs: true, log_level: 'info', stop_timeout: 90, extra_args: '' },
    fyrunEngine: true,
    customLog: false,
    setCustomLog: noop,
    rowProps,
    set: noop,
  })
  assert.match(advFyRun, /Runtime engine/)
  assert.match(advFyRun, /Legacy extra arguments/)
  assert.match(advFyRun, /ignored when running macOS with FyRun/)

  const advLegacy = mod.renderAdvancedPane({
    locale: 'en-US',
    form: { logs: true, log_level: 'info', stop_timeout: 90, extra_args: '' },
    fyrunEngine: false,
    customLog: false,
    setCustomLog: noop,
    rowProps,
    set: noop,
  })
  assert.match(advLegacy, />QEMU</)
  assert.match(advLegacy, /Extra QEMU arguments/)

  const storageFyRun = mod.renderStoragePane({
    locale: 'en-US',
    host: { os: 'windows', arch: 'amd64', whpx: 'ready', data_root: 'D:\\ReimsData', gpus: [] },
    detail: { name: 'mac', disk: 'disk.qcow2', has_installer: false, state: 'stopped', network_mode: 'nat' },
    form: { disk_controller: 'ahci', disk_cache: 'default', network: true, ssh_port: 2222 },
    base: { disk_controller: 'ahci', disk_cache: 'default', network: true, ssh_port: 2222 },
    running: false,
    busy: false,
    changedCount: 0,
    diskCacheSupported: false,
    fyrunEngine: true,
    toolsVersion: 0,
    dirty: () => false,
    reset: () => noop,
    issueOf: () => undefined,
    rowProps,
    set: noop,
    setBusy: noop,
    setErr: noop,
    onSaved: noop,
  })
  assert.match(storageFyRun, /NVMe is recommended for FyRun macOS/)
})

test('hypervisor helpers respect non-Windows capabilities and HypervisorSettingsSection notes FyRun WHPX usage', () => {
  const linuxView = mod.buildHypervisorSettingsView(
    'en-US',
    {
      os: 'linux',
      arch: 'amd64',
      whpx: '',
      capabilities: { provider: 'kvm', virtualization: 'ready', runner: 'ready', hypervisor_boot: false },
    },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(linuxView.supported, false)
  assert.equal(linuxView.expanded, false)

  const html = mod.renderHypervisorSection({
    locale: 'en-US',
    onRefresh: noop,
    onError: noop,
    state: {
      host: { os: 'windows', arch: 'amd64', whpx: 'ready', hvci_enabled: false, vbs_running: false, gpus: [] },
      config: { enable_hypervisor_switch: false },
      runtimes: [fyrunPkg(['x86-macos-q35'])],
      fyrun: { runtime: fyrunPkg(['x86-macos-q35']), state: 'ready', 'x86-macos-q35': true },
      vms: [],
      transitions: {},
    },
  })
  assert.match(html, /FyRun uses Windows Hypervisor Platform directly/)
})

test('every MigrationBlockerCode maps to a synchronized en-US and zh-CN i18n message', () => {
  const allCodes = [
    'fyrun_running',
    'active_qemu_pid',
    'legacy_suspend',
    'mid_install_sata',
    'disk_incompatible',
    'custom_efi',
    'invalid_opencore',
    'unsupported_vm',
  ]
  for (const code of allCodes) {
    const key = mod.migrationBlockerKey({ code })
    assert.equal(mod.migrationBlockerKey(code), key)
    const en = mod.t('en-US', key)
    const zh = mod.t('zh-CN', key)
    assert.notEqual(en, key)
    assert.notEqual(zh, key)
    assert.ok(en.length > 10 && zh.length > 5)
  }
})

test('describeFyRunRuntimeStatus ignores non-FyRun remote entries', () => {
  const qemuRemote = { kind: 'reims-vgpu', commit: 'deadbeef', channel: 'stable', archive_size: 100 }
  const fyrunRemote = { kind: 'fyrun', commit: 'fyrun-v2.0.0', channel: 'stable', archive_size: 100 }
  const linuxHost = { os: 'linux', arch: 'amd64' }
  const mismatched = mod.describeFyRunRuntimeStatus(
    [fyrunPkg(['x86-macos-q35'])],
    { runtime: fyrunPkg(['x86-macos-q35']), state: 'ready', 'x86-macos-q35': true },
    qemuRemote,
    linuxHost,
  )
  assert.equal(mismatched.latestCommit, '')
  assert.equal(mismatched.updatable, false)

  const matched = mod.describeFyRunRuntimeStatus(
    [fyrunPkg(['x86-macos-q35'])],
    { runtime: fyrunPkg(['x86-macos-q35']), state: 'ready', 'x86-macos-q35': true },
    fyrunRemote,
    linuxHost,
  )
  assert.equal(matched.latestCommit, 'fyrun-v2.0.0')
  assert.equal(matched.updatable, true)
})
