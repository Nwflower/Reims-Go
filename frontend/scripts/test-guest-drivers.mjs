import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { defaultGuestDriver, distroDownloadModeKey, eligibleGuestDrivers, filePickerPattern, filterDistributionsForModes, findDistroDownloadTask, hasGuestImagePicker, hasRestoreImagePicker, isAndroidDriver, mapDistroDownloadToOptions, mergeDriverPlanOptions, needsRuntimeSetup, restoreImageField } = await loadTestModule(`export * from './lib/guestDrivers'`)

const mac = { os: 'darwin', arch: 'arm64' }
const win = { os: 'windows', arch: 'amd64' }
const restore = { type: 'string', 'x-filePattern': '*.ipsw' }
const create_schema = { properties: { restore_path: restore } }
const native = { id: 'example.native', runtime_kind: 'external', builtin: true, create_schema }
const thirdParty = { id: 'example.additional', runtime_kind: 'external', create_schema }
const legacy = { id: 'builtin.driver.reims-macos', runtime_kind: 'reims-vgpu', builtin: true }

test('Windows IPSW requires the built-in ARM installer and never selects x86', () => {
  const arm = { id: 'builtin.driver.stambha', builtin: true, create_schema: { properties: { restore_ipsw: restore } } }
  assert.equal(defaultGuestDriver([legacy, arm], win, 'ipsw'), arm)
  assert.equal(defaultGuestDriver([legacy, { ...arm, create_schema: {} }], win, 'ipsw'), undefined)
  assert.equal(defaultGuestDriver([{ ...arm, builtin: false }], win, 'ipsw'), undefined)
})

test('Windows IPSW selects the FyRun ARM64 driver without a Stambha runtime and prefers it otherwise', () => {
  const schema = { properties: { restore_ipsw: restore } }
  const stambha = { id: 'builtin.driver.stambha', runtime_kind: 'stambha-hosted', builtin: true, create_schema: schema }
  const fyrun = { id: 'builtin.driver.macos-arm64-fyrun', runtime_kind: 'fyrun', builtin: true, create_schema: schema }
  const drivers = [legacy, stambha, fyrun]
  assert.equal(defaultGuestDriver(eligibleGuestDrivers(drivers, true, false), win, 'ipsw'), fyrun)
  assert.equal(defaultGuestDriver(eligibleGuestDrivers(drivers, true, true), win, 'ipsw'), fyrun)
  assert.equal(defaultGuestDriver([legacy, { ...fyrun, builtin: false }], win, 'ipsw'), undefined)
})

test('Apple Silicon skips portable runtime setup, but Windows still offers it when missing', () => {
  assert.equal(needsRuntimeSetup(mac, false), false)
  assert.equal(needsRuntimeSetup(win, false), true)
  assert.equal(needsRuntimeSetup(win, true), false)
  assert.equal(needsRuntimeSetup({ os: 'darwin', arch: 'amd64' }, false), false)
})

test('a host-provided external driver can create without a portable runtime', () => {
  const eligible = eligibleGuestDrivers([legacy, native, thirdParty], false)
  assert.deepEqual(eligible, [native, thirdParty])
  assert.equal(defaultGuestDriver(eligible, mac), native)
  assert.equal(defaultGuestDriver([thirdParty, native], mac), thirdParty)
  assert.equal(defaultGuestDriver(eligible, mac, 'offline'), undefined)
  assert.equal(defaultGuestDriver([thirdParty, legacy], win), legacy)
  assert.equal(defaultGuestDriver([thirdParty, legacy], win, 'online'), legacy)
  assert.deepEqual(eligibleGuestDrivers([legacy, native], true), [legacy, native])
})

test('Windows exposes only the managed drivers with their matching runtime', () => {
  const arm = { id: 'builtin.driver.stambha', runtime_kind: 'stambha-hosted', builtin: true }
  const drivers = [legacy, arm]
  assert.deepEqual(eligibleGuestDrivers(drivers, false, true), [arm])
  assert.equal(defaultGuestDriver([arm], win), arm)
  assert.deepEqual(eligibleGuestDrivers(drivers, true, false), [legacy])
  assert.deepEqual(eligibleGuestDrivers(drivers, true, true), drivers)
})

test('cached IPSW routes only to the trusted native restore driver', () => {
  assert.equal(defaultGuestDriver([thirdParty, legacy, native], mac, 'ipsw'), native)
  assert.equal(defaultGuestDriver([thirdParty, legacy], mac, 'ipsw'), undefined)
  assert.equal(defaultGuestDriver([legacy, native], win, 'ipsw'), undefined)
  assert.equal(restoreImageField(native, mac), 'restore_path')
})

test('only a host-trusted create schema can add the IPSW picker', () => {
  assert.equal(hasRestoreImagePicker(native, restore), true)
  assert.equal(hasRestoreImagePicker(thirdParty, restore), false)
  assert.equal(hasRestoreImagePicker(native, { ...restore, 'x-filePattern': '*.ipsw;*' }), false)
  assert.equal(hasRestoreImagePicker(native, { ...restore, type: 'integer' }), false)
})

test('built-in Linux and WSL drivers support validated guest image file patterns', () => {
  const wsl = { id: 'wsl.driver', runtime_kind: 'external', builtin: true }
  const vmm = { id: 'linux.fyrun', runtime_kind: 'fyrun', builtin: true }
  const rootfsProp = { type: 'string', 'x-filePattern': '*.tar.gz;*.tar.xz;*.tar;*.wsl' }
  const diskProp = { type: 'string', 'x-filePattern': '*.vhdx;*.iso;*.img;*.raw' }

  // Non-macOS runtimes (external or dedicated fyrun) remain eligible without reims-vgpu,
  // while unknown/custom runtime kinds still require an active runtime.
  const customKind = { id: 'thirdparty.qemu-ovmf', runtime_kind: 'qemu-ovmf' }
  assert.deepEqual(eligibleGuestDrivers([legacy, wsl, vmm, customKind], false, false), [wsl, vmm])
  assert.deepEqual(eligibleGuestDrivers([legacy, wsl, vmm, customKind], true, false), [legacy, wsl, vmm, customKind])

  assert.equal(hasGuestImagePicker(wsl, rootfsProp), true)
  assert.equal(filePickerPattern(wsl, rootfsProp), '*.tar.gz;*.tar.xz;*.tar;*.wsl')
  assert.equal(hasGuestImagePicker(wsl, diskProp), true)
  assert.equal(filePickerPattern(wsl, diskProp), '*.vhdx;*.iso;*.img;*.raw')
  assert.equal(hasGuestImagePicker(native, restore), true)
  assert.equal(filePickerPattern(native, restore), '*.ipsw')

  // Official host-authorized sidecar drivers (builtin: false, file_picker_allowed: true) also get validated image/UEFI pickers.
  const trustedSidecar = { id: 'official.linux.fyrun', runtime_kind: 'fyrun', file_picker_allowed: true }
  assert.equal(hasGuestImagePicker(trustedSidecar, rootfsProp), true)
  assert.equal(filePickerPattern(trustedSidecar, { type: 'string', 'x-filePattern': '*.fd;*.bin' }), '*.fd;*.bin')

  // Reject untrusted third-party drivers, wildcards, executables, and non-string fields.
  assert.equal(hasGuestImagePicker(thirdParty, rootfsProp), false)
  assert.equal(filePickerPattern(wsl, { type: 'string', 'x-filePattern': '*.tar.gz;*' }), undefined)
  assert.equal(filePickerPattern(wsl, { type: 'string', 'x-filePattern': '*.exe' }), undefined)
  assert.equal(filePickerPattern(wsl, { type: 'integer', 'x-filePattern': '*.iso' }), undefined)
  assert.equal(filePickerPattern(wsl, { type: 'string', 'x-filePattern': '' }), undefined)
})

test('filterDistributionsForModes matches boot modes and falls back safely', () => {
  const catalog = [
    { id: 'debian-13', name: 'Debian 13', supported_boot_modes: ['linux-direct', 'cloud-image'] },
    { id: 'ubuntu-24.04', name: 'Ubuntu 24.04', supported_boot_modes: ['wsl-rootfs', 'linux-direct', 'cloud-image'] },
    { id: 'alpine', name: 'Alpine', supported_boot_modes: ['wsl-rootfs'] },
    { id: 'empty', name: 'Empty', supported_boot_modes: [] },
  ]
  assert.deepEqual(
    filterDistributionsForModes(catalog, ['wsl-rootfs']).map((d) => d.id),
    ['ubuntu-24.04', 'alpine'],
  )
  assert.deepEqual(
    filterDistributionsForModes(catalog, ['linux-direct']).map((d) => d.id),
    ['debian-13', 'ubuntu-24.04'],
  )
  assert.deepEqual(
    filterDistributionsForModes(catalog, []).map((d) => d.id),
    ['debian-13', 'ubuntu-24.04', 'alpine'],
  )
  // M3: Incompatible modes must return empty rather than leaking unrelated distros.
  assert.deepEqual(filterDistributionsForModes(catalog, ['uefi-iso']), [])
})

test('mergeDriverPlanOptions fills missing defaults without clobbering user edits', () => {
  const merged = mergeDriverPlanOptions(
    { distro: 'debian-13', cpus: 4 },
    { options: { distro: 'ubuntu', cpus: 2, memory_mib: 2048, net_enabled: true } },
  )
  assert.deepEqual(merged, { distro: 'debian-13', cpus: 4, memory_mib: 2048, net_enabled: true })
  const unchanged = mergeDriverPlanOptions(merged, { options: { cpus: 2, memory_mib: 1024 } })
  assert.equal(unchanged, merged)
})

test('Android driver detection and trusted file picker patterns', () => {
  const android = { id: 'reims.driver.android', builtin: true, capabilities: ['adb', 'create_plan'] }
  const customAdb = { id: 'community.phone-vm', capabilities: ['adb'] }
  const linux = { id: 'reims.driver.linux-fyrun', builtin: true, capabilities: ['create_plan'] }
  const isoProp = { type: 'string', 'x-filePattern': '*.iso' }

  assert.equal(isAndroidDriver(android), true)
  assert.equal(isAndroidDriver(customAdb), true)
  assert.equal(isAndroidDriver({ id: 'custom.android.driver' }), true)
  assert.equal(isAndroidDriver(linux), false)
  assert.equal(isAndroidDriver(undefined), false)

  assert.equal(filePickerPattern(android, isoProp), '*.iso')
  assert.equal(filePickerPattern({ id: 'reims.driver.linux-fyrun', file_picker_allowed: true }, { type: 'string', 'x-filePattern': '*.fd;*.bin' }), '*.fd;*.bin')
  assert.equal(filePickerPattern({ id: 'thirdparty.untrusted', file_picker_allowed: false }, { type: 'string', 'x-filePattern': '*.iso' }), undefined)
})

test('mapDistroDownloadToOptions and findDistroDownloadTask wire downloaded assets into driver forms', () => {
  const wslProps = { rootfs_path: { type: 'string' }, distro: { type: 'string' } }
  const vmmProps = { kernel: { type: 'string' }, initrd: { type: 'string' }, disk: { type: 'string' } }

  const wslMapped = mapDistroDownloadToOptions(
    JSON.stringify({ distro_id: 'ubuntu', rootfs_path: 'D:\\Data\\images\\ubuntu\\rootfs.tar.gz' }),
    wslProps,
  )
  assert.deepEqual(wslMapped, { rootfs_path: 'D:\\Data\\images\\ubuntu\\rootfs.tar.gz' })

  const vmmMapped = mapDistroDownloadToOptions(
    JSON.stringify({
      distro_id: 'ubuntu',
      kernel: 'D:\\Data\\images\\ubuntu\\vmlinuz',
      initrd: 'D:\\Data\\images\\ubuntu\\initrd',
      disk: 'D:\\Data\\images\\ubuntu\\cloudimg.img',
    }),
    vmmProps,
  )
  assert.deepEqual(vmmMapped, {
    kernel: 'D:\\Data\\images\\ubuntu\\vmlinuz',
    initrd: 'D:\\Data\\images\\ubuntu\\initrd',
    disk: 'D:\\Data\\images\\ubuntu\\cloudimg.img',
  })

  assert.deepEqual(mapDistroDownloadToOptions('not-json', wslProps), {})

  const tasks = [
    { id: '1', kind: 'distro-download', vm: 'distro:debian:vmm:13' },
    { id: '2', kind: 'distro-download', vm: 'distro:ubuntu:wsl-rootfs:24.04' },
    { id: '3', kind: 'distro-download', vm: 'distro:ubuntu:vmm:24.04' },
  ]
  assert.equal(distroDownloadModeKey(['wsl-rootfs']), 'wsl-rootfs')
  assert.equal(distroDownloadModeKey(['linux-direct', 'cloud-image']), 'vmm')
  assert.equal(findDistroDownloadTask(tasks, 'ubuntu', 'wsl-rootfs')?.id, '2')
  assert.equal(findDistroDownloadTask(tasks, 'ubuntu', 'vmm')?.id, '3')
  assert.equal(findDistroDownloadTask(tasks, 'debian', 'wsl-rootfs'), undefined)
  assert.equal(findDistroDownloadTask(tasks, 'fedora'), undefined)
})
