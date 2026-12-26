import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const {
  hostCapabilities, hostIsReady, needsPortableRuntime, getHostAdviceFlags, needsRuntimeSetup, eligibleGuestDrivers,
  describeHostKVM, describeHostVirtualization, hostProviderLabel,
  shortcut, isShortcut, buildTitleMenus, vmFeatures, editableDriverSettings, updatePhase, visibleRelease,
} = await loadTestModule(`
  import './i18n/domains/core.gen'
  import './i18n/domains/settings.gen'
  import './i18n/domains/vm.gen'
  export * from './lib/hostCapabilities'
  export * from './lib/hostAdvice'
  export * from './lib/guestDrivers'
  export * from './lib/hypervisor'
  export * from './lib/shortcuts'
  export * from './lib/titleMenu'
  export * from './lib/endpoints'
  export * from './lib/driverSettings'
  export * from './lib/updatePolicy'
`)

const mac = { os: 'darwin', arch: 'arm64', apple_virtualization: { ready: true } }
const win = { os: 'windows', arch: 'amd64', whpx: 'ready' }
const winCaps = hostCapabilities(win)
const macCaps = hostCapabilities(mac)

test('Windows on ARM skips x64 runtime setup and keeps third-party drivers available', () => {
  const host = { ...win, arch: 'arm64', whpx: 'missing' }
  const caps = hostCapabilities(host)
  assert.equal(caps.virtualization, 'unsupported')
  assert.equal(caps.hypervisor_boot, false)
  assert.equal(hostIsReady(caps, true), false)
  assert.equal(needsRuntimeSetup(host, false), false)
  const external = { id: 'plugin', runtime_kind: 'external' }
  const builtin = { id: 'builtin.driver.reims-macos', builtin: true }
  assert.deepEqual(eligibleGuestDrivers([builtin, external], true, false, host), [external])
})

test('legacy reports use compatible defaults and capabilities override OS hints', () => {
  assert.equal(hostIsReady(winCaps, false), false)
  assert.equal(hostIsReady(winCaps, true), true)
  assert.equal(hostIsReady(macCaps, false), true)
  assert.equal(needsRuntimeSetup({ ...win, capabilities: macCaps }, false), false)
  for (const key of ['performance_cores', 'hypervisor_boot', 'cpu_affinity', 'defender', 'processor_scheduling',
    'tray', 'fullscreen_hotkey', 'windows_runtime', 'raw_disk', 'hosted_ipsw', 'vulkan']) {
    assert.equal(winCaps[key], true, key)
    assert.equal(macCaps[key], false, key)
  }
  assert.equal(hostCapabilities({ os: 'other' }).update, 'unavailable')
  assert.equal(winCaps.update, 'automatic')
  assert.equal(macCaps.update, 'manual')
  assert.equal(macCaps.native_menu, true)
  assert.equal(macCaps.native_title_bar, true)
  assert.equal(winCaps.native_title_bar, false)
  assert.equal(winCaps.portable_runtime, true)
  assert.equal(winCaps.packet_uplink, true)
})

test('Linux x86_64 uses KVM, native titlebar without macOS application menu, and portable runtime', () => {
  const linux = { os: 'linux', arch: 'amd64', kvm: 'ready' }
  const caps = hostCapabilities(linux)
  assert.equal(caps.provider, 'kvm')
  assert.equal(caps.virtualization, 'ready')
  assert.equal(caps.native_title_bar, true)
  assert.equal(caps.native_menu, false)
  assert.equal(caps.portable_runtime, true)
  assert.equal(caps.windows_runtime, false)
  assert.equal(caps.packet_uplink, false)
  assert.equal(caps.vulkan, true)
  assert.equal(caps.update, 'manual')
  assert.equal(caps.credentials, 'secret_service')
  assert.equal(needsPortableRuntime(caps), true)
  assert.equal(needsRuntimeSetup(linux, false), true)
  assert.equal(needsRuntimeSetup(linux, true), false)
  assert.equal(hostIsReady(caps, false), false)
  assert.equal(hostIsReady(caps, true), true)
  assert.equal(hostProviderLabel(caps, (k) => k), 'KVM')

  const linuxArm = hostCapabilities({ os: 'linux', arch: 'arm64' })
  assert.equal(linuxArm.provider, 'none')
  assert.equal(linuxArm.virtualization, 'unsupported')
  assert.equal(linuxArm.portable_runtime, false)

  for (const state of ['missing', 'permission', 'no_virt', 'unsupported']) {
    const desc = describeHostKVM('en-US', state)
    assert.equal(desc.tone, 'warn')
    assert.ok(desc.short.length > 0 && desc.hint.length > 0, state)
    const virt = describeHostVirtualization('en-US', { ...linux, kvm: state, whpx: 'unsupported' }, { ...caps, virtualization: 'not_ready' }, false)
    assert.equal(virt.short, desc.short)
    assert.equal(virt.hint, desc.hint)
    assert.equal(virt.canEnable, false)
  }
  assert.equal(getHostAdviceFlags({ host: { ...linux, capabilities: { ...caps, virtualization: 'not_ready' } } }, false).virtualization, true)
  assert.equal(getHostAdviceFlags({ host: { ...linux, capabilities: { ...caps, virtualization: 'probing' } } }, false).virtualization, false)
})

test('host advice and wizard recover together without hiding external plugins', () => {
  const builtin = { id: 'builtin.driver.apple-vz', runtime_kind: 'external', builtin: true, create_schema: {
    properties: { restore: { type: 'string', 'x-filePattern': '*.ipsw' } },
  } }
  const plugin = { ...builtin, builtin: false, id: 'plugin' }
  for (const runner of ['probing', 'not_ready', 'failed', 'authorization_required', 'ready']) {
    const capabilities = { ...macCaps, runner }
    const host = { ...mac, capabilities, whpx: 'missing', pending_hypervisor_boot: 'off',
      processor_scheduling: 'programs', defender_realtime_active: true, data_root: '/tmp/example' }
    const ready = hostIsReady(capabilities, false)
    const nativeVM = { driver_id: 'builtin.driver.apple-vz', capabilities: ['hosted', 'window'] }
    assert.equal(vmFeatures(nativeVM, host).runnerReady, ready)
    assert.equal(vmFeatures({ ...nativeVM, driver_id: 'external' }, host).runnerReady, true)
    const { rows } = buildTitleMenus({ locale: 'en-US', vm: { state: 'stopped', features: vmFeatures(nativeVM, host) } }).vm
    assert.equal(rows.some((row) => row.command === 'vm:start'), ready)
    assert.equal(rows.some((row) => row.command === 'vm:delete' && !row.disabled), true)
    assert.equal(ready, runner === 'ready')
    assert.deepEqual(getHostAdviceFlags({ host }, ready), {
      virtualization: !ready && runner !== 'probing', processorScheduling: false,
      defenderExclusion: false, dataRootPath: host.data_root,
    })
    assert.deepEqual(eligibleGuestDrivers([builtin, plugin], false, false, host), ready ? [builtin, plugin] : [plugin])
  }
})

test('a startup report still being probed gives no host advice', () => {
  const host = { ...win, whpx: 'missing', processor_scheduling: 'programs', defender_realtime_active: true, data_root: 'D:/data' }
  const before = getHostAdviceFlags({ host }, false)
  assert.equal(before.virtualization && before.processorScheduling && before.defenderExclusion, true)
  assert.deepEqual(getHostAdviceFlags({ host: { ...host, probing: true } }, false), {
    virtualization: false, processorScheduling: false, defenderExclusion: false, dataRootPath: '',
  })
})

test('only the primary modifier triggers a shortcut, without stealing Option or IME input', () => {
  assert.equal(shortcut('N', false), 'Ctrl+N')
  assert.equal(shortcut('N', true), '⌘N')
  assert.equal(isShortcut({ ctrlKey: true }, false), true)
  assert.equal(isShortcut({ metaKey: true }, true), true)
  assert.equal(isShortcut({ ctrlKey: true }, true), false)
  for (const key of ['ctrlKey', 'shiftKey', 'altKey', 'isComposing', 'defaultPrevented', 'repeat']) {
    assert.equal(isShortcut({ metaKey: true, [key]: true }, true), false)
  }
})

test('hosted VM menus honor driver capabilities and editable schema, without Windows actions', () => {
  const vm = { name: 'same', driver_id: 'a', capabilities: ['hosted', 'window'], state: 'stopped',
    driver_data: { cpus: 4, memory: '8G', another: true, private: 'masked', unsupported: [], constructor: 1 } }
  const driver = { id: 'a', settings_schema: { 'x-scope': 'vm', properties: {
    cpus: { type: 'integer' }, memory: { type: 'string' }, private: { type: 'string', 'x-secret': true },
    another: { type: 'boolean', 'x-scope': 'app' }, unsupported: { type: 'array' },
    absent: { type: 'boolean', default: true }, constructor: { type: 'integer' },
  } } }
  const settings = editableDriverSettings(vm, driver)
  assert.deepEqual(settings.values, { cpus: 4, memory: '8G' })
  assert.equal(settings.key, 'a:same')
  assert.equal(settings.canEditDriver, true)
  const runningSettings = editableDriverSettings({ ...vm, state: 'running' }, driver)
  assert.equal(runningSettings?.running, true)
  assert.equal(runningSettings?.canEditDriver, false)
  assert.equal(editableDriverSettings({ ...vm, driver_id: 'b' }, driver)?.canEditDriver, false)
  assert.equal(editableDriverSettings({ ...vm, driver_data: {} }, driver)?.canEditDriver, false)
  const features = vmFeatures(vm)
  assert.equal(features.snapshot || features.affinity || features.suspend || features.resize, false)
  const menus = buildTitleMenus({ locale: 'en-US', vm: { ...vm, features, driverSettings: true }, updateMode: 'unavailable' })
  assert.equal(menus.vm.rows.some((row) => row.command === 'vmSettings' && !row.disabled), true)
  assert.equal(menus.help.rows.some((row) => row.command === 'update'), false)
  assert.deepEqual(buildTitleMenus({ locale: 'en-US', vm: null }).vm.rows.map((row) => row.command), ['new'])
  const headless = vmFeatures({ ...vm, driver_data: { headless_restore: true } })
  assert.equal(headless.window || headless.fullscreen || headless.screenshot, false)
  assert.deepEqual(menus.vm.rows.filter((row) => ['vm:suspend', 'vm:screenshot', 'vm:fullscreen'].includes(row.command)), [])
})

test('manual release policy ignores obsolete automatic tasks and refuses mismatched or untrusted links', () => {
  const releases = 'https://github.com/Nwflower/Reims-Go/releases'
  const name = 'reims-go-v1.0.0-macos-arm64.dmg'
  const info = { has_update: true, latest: 'v1.0.0', asset_name: name, page_url: releases + '/tag/v1.0.0',
    download_url: releases + '/download/v1.0.0/' + name }
  assert.equal(updatePhase('automatic', info, { status: 'done' }), 'ready')
  assert.equal(updatePhase('manual', info, { status: 'done' }), 'manual')
  assert.equal(updatePhase('unavailable', info, null), 'none')
  assert.equal(visibleRelease('unavailable', info), null)
  assert.deepEqual(visibleRelease('manual', info), info)
  assert.equal(visibleRelease('automatic', { ...info, channel: 'stable' }).channel, 'stable')
  for (const patch of [
    { latest: 'v1.0.1' }, { latest: 'v1.0' }, { asset_name: 'reims-go-v1.0.0-windows-amd64.exe' }, { download_url: undefined },
    { download_url: info.download_url + '.exe' }, { download_url: 'https://example.org/' + name },
    { page_url: releases + '/tag/../other' }, { page_url: 'https://example.org/' },
  ]) assert.equal(visibleRelease('manual', { ...info, ...patch }).download_url, undefined)
  assert.equal(visibleRelease('manual', { ...info, page_url: 'https://example.org/' }).page_url, releases)
})
