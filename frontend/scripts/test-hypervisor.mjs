import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const {
  buildHypervisorSettingsView,
  describeHostWHPX,
  hasHypervisorBlockingWork,
  t,
} = await loadTestModule(`export * from './lib/hypervisor'; export { t } from './i18n'`)

test('hypervisor switch gate is off and collapsed by default to preserve existing UX', () => {
  const view = buildHypervisorSettingsView(
    'zh-CN',
    { whpx: 'ready', pending_hypervisor_boot: '', hvci_enabled: false, vbs_running: false },
    {},
    false,
  )
  assert.equal(view.supported, true)
  assert.equal(view.gateEnabled, false)
  assert.equal(view.expanded, false)
})

test('unlocked hypervisor settings reflect active, off, pending, undo, and HVCI states', () => {
  const active = buildHypervisorSettingsView(
    'en-US',
    { whpx: 'ready', pending_hypervisor_boot: '', hvci_enabled: true, vbs_running: true },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(active.expanded, true)
  assert.equal(active.badgeClass, 'badge-ok')
  assert.equal(active.targetEnable, false)
  assert.equal(active.isUndo, false)
  assert.equal(active.actionVariant, 'secondary')
  assert.equal(active.disableBlockedByVMs, false)
  assert.equal(active.showHVCINotice, true)

  const blocked = buildHypervisorSettingsView(
    'en-US',
    { whpx: 'ready', pending_hypervisor_boot: '', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    true,
  )
  assert.equal(blocked.disableBlockedByVMs, true)

  const pendingOff = buildHypervisorSettingsView(
    'en-US',
    { whpx: 'ready', pending_hypervisor_boot: 'off', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(pendingOff.isUndo, true)
  assert.equal(pendingOff.targetEnable, true)
  assert.equal(pendingOff.badgeClass, 'badge-warn')

  const hvOff = buildHypervisorSettingsView(
    'en-US',
    { whpx: 'hypervisor_off', pending_hypervisor_boot: '', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    true, // running VMs check should never block enabling Hyper-V
  )
  assert.equal(hvOff.targetEnable, true)
  assert.equal(hvOff.actionVariant, 'primary')
  assert.equal(hvOff.disableBlockedByVMs, false)
  assert.equal(hvOff.showHVCINotice, false)
})

test('hasHypervisorBlockingWork detects running/transitioning VMs and vm-create tasks only', () => {
  assert.equal(hasHypervisorBlockingWork([{ name: 'a', state: 'stopped' }], {}, []), false)
  assert.equal(hasHypervisorBlockingWork([{ name: 'a', state: 'suspended' }], {}, []), false)
  assert.equal(hasHypervisorBlockingWork([{ name: 'a', state: 'running' }], {}, []), true)
  assert.equal(hasHypervisorBlockingWork([{ name: 'a', state: 'stopped' }], { a: 'starting' }, []), true)
  assert.equal(
    hasHypervisorBlockingWork(
      [{ name: 'a', state: 'stopped' }],
      {},
      [{ id: 't1', kind: 'installer-download', status: 'running' }],
    ),
    false,
  )
  assert.equal(
    hasHypervisorBlockingWork(
      [{ name: 'a', state: 'stopped' }],
      {},
      [{ id: 't2', kind: 'vm-create', status: 'running' }],
    ),
    true,
  )
})

test('unsupported WHPX takes precedence over stale restart prompts', () => {
  for (const pending of ['', 'auto', 'off']) {
    const host = { whpx: 'unsupported', pending_hypervisor_boot: pending }
    for (const locale of ['zh-CN', 'en-US']) {
      const info = describeHostWHPX(locale, host)
      assert.equal(info.canEnable, false)
      assert.equal(info.tone, 'warn')
      assert.match(info.hint, /Windows.*ARM/)
    }
  }
})

test('describeHostWHPX distinguishes hypervisor_off from BIOS no_hypervisor and pending states', () => {
  const ready = describeHostWHPX('zh-CN', { whpx: 'ready', pending_hypervisor_boot: '' })
  assert.equal(ready.tone, 'ok')
  assert.equal(ready.canEnable, false)

  const hvOff = describeHostWHPX('zh-CN', { whpx: 'hypervisor_off', pending_hypervisor_boot: '' })
  assert.equal(hvOff.tone, 'warn')
  assert.equal(hvOff.canEnable, true)

  const noHv = describeHostWHPX('zh-CN', { whpx: 'no_hypervisor', pending_hypervisor_boot: '' })
  assert.equal(noHv.tone, 'warn')
  assert.equal(noHv.canEnable, false)

  const pendingOn = describeHostWHPX('zh-CN', { whpx: 'hypervisor_off', pending_hypervisor_boot: 'auto' })
  assert.equal(pendingOn.tone, 'warn')
  assert.equal(pendingOn.canEnable, false)

  // When WHPX is currently ready and pending === 'off', the hint must clarify
  // that WHPX is still active right now and will turn off after restarting Windows.
  const pendingOffZh = describeHostWHPX('zh-CN', { whpx: 'ready', pending_hypervisor_boot: 'off' })
  assert.equal(pendingOffZh.tone, 'warn')
  assert.equal(pendingOffZh.canEnable, false)
  assert.notEqual(pendingOffZh.hint, pendingOn.hint)
  assert.match(pendingOffZh.hint, /当前可用/)

  const pendingOffEn = describeHostWHPX('en-US', { whpx: 'ready', pending_hypervisor_boot: 'off' })
  assert.match(pendingOffEn.hint, /Active now/i)
})

test('hypervisor action buttons and short notices follow design-guidelines copy rules', () => {
  for (const key of ['hypervisorActionDisable', 'hypervisorActionEnable', 'hypervisorActionUndo', 'hypervisorOpenCoreIsolation', 'hypervisorConfirmDisableBtn', 'hypervisorConfirmEnableBtn']) {
    const zh = t('zh-CN', key)
    const en = t('en-US', key)
    assert.ok(zh.length >= 2 && zh.length <= 5, `zh-CN button ${key}="${zh}" must be 2–5 chars`)
    assert.doesNotMatch(zh, /[。！!请您]|成功/, `zh-CN button ${key}="${zh}" violates copy rules`)
    assert.doesNotMatch(en, /[.!]$/, `en-US button ${key}="${en}" must not end with punctuation`)
  }
})

test('persisted boot launch state keeps the reverse action available after a restart', () => {
  // User disabled the hypervisor, restarted Windows, the pending marker expired,
  // but VBS/HVCI still keeps a hypervisor running. The old logic fell back to
  // whpx === 'ready' and showed "disable" forever with no way back.
  const offButRunning = buildHypervisorSettingsView(
    'zh-CN',
    { whpx: 'ready', pending_hypervisor_boot: '', hypervisor_boot_launch: 'off', hvci_enabled: true, vbs_running: true },
    { enable_hypervisor_switch: true },
    false,
  )
  // The badge now reports what is actually running (a hypervisor is still
  // loaded), while the sub line explains that the boot entry is off and the
  // button still offers the reverse action so there is no dead loop.
  assert.equal(offButRunning.badgeLabel, t('zh-CN', 'hypervisorBadgeActive'))
  assert.equal(offButRunning.subLabel, t('zh-CN', 'hypervisorSubOffStillRunning'))
  assert.equal(offButRunning.actionLabel, t('zh-CN', 'hypervisorActionEnable'))
  assert.equal(offButRunning.targetEnable, true)
  assert.equal(offButRunning.isUndo, false)
  assert.equal(offButRunning.showHVCINotice, true)
  assert.match(offButRunning.stateLine, /启动项：已关闭/)
  assert.match(offButRunning.stateLine, /当前运行：已激活/)

  // After clicking "enable", the stored value flips to auto and the button
  // goes back to "disable": the switch is fully reversible from the UI.
  const onAndRunning = buildHypervisorSettingsView(
    'zh-CN',
    { whpx: 'ready', pending_hypervisor_boot: '', hypervisor_boot_launch: 'auto', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(onAndRunning.targetEnable, false)
  assert.equal(onAndRunning.actionLabel, t('zh-CN', 'hypervisorActionDisable'))
  assert.equal(onAndRunning.badgeClass, 'badge-ok')

  const offAndStopped = buildHypervisorSettingsView(
    'en-US',
    { whpx: 'hypervisor_off', pending_hypervisor_boot: '', hypervisor_boot_launch: 'off', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(offAndStopped.targetEnable, true)
  assert.equal(offAndStopped.actionLabel, t('en-US', 'hypervisorActionEnable'))

  // auto but the hypervisor is not running: the live state wins and reports
  // "turned off", the sub line notes the record is out of date, and the button
  // offers to enable again (a stale record must not offer "disable").
  const autoPending = buildHypervisorSettingsView(
    'en-US',
    { whpx: 'hypervisor_off', pending_hypervisor_boot: '', hypervisor_boot_launch: 'auto', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(autoPending.badgeLabel, t('en-US', 'hypervisorBadgeOff'))
  assert.equal(autoPending.subLabel, t('en-US', 'hypervisorSubOffRecordedOn'))
  assert.equal(autoPending.actionLabel, t('en-US', 'hypervisorActionEnable'))
  assert.equal(autoPending.targetEnable, true)

  // No persisted record keeps the legacy runtime-based fallback.
  const unknown = buildHypervisorSettingsView(
    'zh-CN',
    { whpx: 'ready', pending_hypervisor_boot: '', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(unknown.stateLine, '')
  assert.equal(unknown.targetEnable, false)

  // Within the same boot session, a pending change still shows "undo".
  const pending = buildHypervisorSettingsView(
    'zh-CN',
    { whpx: 'ready', pending_hypervisor_boot: 'off', hypervisor_boot_launch: 'off', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(pending.isUndo, true)
  assert.equal(pending.targetEnable, true)
  assert.equal(pending.actionLabel, t('zh-CN', 'hypervisorActionUndo'))
})

test('live state wins over a stale boot record changed outside the app', () => {
  // A script or an elevated command line turned hypervisorlaunchtype off, but
  // the app still records "auto" from an earlier toggle. The badge must follow
  // what is actually running instead of claiming the hypervisor is active.
  const staleAutoButOff = buildHypervisorSettingsView(
    'zh-CN',
    { whpx: 'hypervisor_off', pending_hypervisor_boot: '', hypervisor_boot_launch: 'auto', hvci_enabled: false, vbs_running: false },
    { enable_hypervisor_switch: true },
    false,
  )
  assert.equal(staleAutoButOff.badgeLabel, t('zh-CN', 'hypervisorBadgeOff'))
  assert.equal(staleAutoButOff.subLabel, t('zh-CN', 'hypervisorSubOffRecordedOn'))
  assert.match(staleAutoButOff.stateLine, /可能已过期/)
  assert.match(staleAutoButOff.stateLine, /当前运行：已关闭/)
  // Nothing is running, so the only sensible action is to enable again; the
  // stale "auto" record must not offer "disable" a second time.
  assert.equal(staleAutoButOff.actionLabel, t('zh-CN', 'hypervisorActionEnable'))
  assert.equal(staleAutoButOff.targetEnable, true)
})

test('settings view stays consistent across every live/record/pending combination', () => {
  const view = (host, blocking = false) => buildHypervisorSettingsView(
    'zh-CN',
    { pending_hypervisor_boot: '', hvci_enabled: false, vbs_running: false, ...host },
    { enable_hypervisor_switch: true },
    blocking,
  )

  // Normal off: record off, nothing running.
  const normalOff = view({ whpx: 'hypervisor_off', hypervisor_boot_launch: 'off' })
  assert.equal(normalOff.badgeLabel, t('zh-CN', 'hypervisorBadgeOff'))
  assert.equal(normalOff.subLabel, t('zh-CN', 'hypervisorSubOff'))
  assert.equal(normalOff.actionLabel, t('zh-CN', 'hypervisorActionEnable'))
  assert.match(normalOff.stateLine, /当前运行：已关闭/)
  assert.doesNotMatch(normalOff.stateLine, /可能已过期/)

  // Normal on: record auto, running.
  const normalOn = view({ whpx: 'ready', hypervisor_boot_launch: 'auto' })
  assert.equal(normalOn.badgeLabel, t('zh-CN', 'hypervisorBadgeActive'))
  assert.equal(normalOn.subLabel, t('zh-CN', 'hypervisorSubActive'))
  assert.equal(normalOn.actionLabel, t('zh-CN', 'hypervisorActionDisable'))
  assert.match(normalOn.stateLine, /当前运行：已激活/)
  assert.doesNotMatch(normalOn.stateLine, /可能已过期/)

  // No record at all (fresh install, or another version never wrote it).
  const noRecordRunning = view({ whpx: 'ready' })
  assert.equal(noRecordRunning.badgeLabel, t('zh-CN', 'hypervisorBadgeActive'))
  assert.equal(noRecordRunning.actionLabel, t('zh-CN', 'hypervisorActionDisable'))
  assert.equal(noRecordRunning.stateLine, '')

  const noRecordOff = view({ whpx: 'hypervisor_off' })
  assert.equal(noRecordOff.badgeLabel, t('zh-CN', 'hypervisorBadgeOff'))
  assert.equal(noRecordOff.actionLabel, t('zh-CN', 'hypervisorActionEnable'))
  assert.equal(noRecordOff.stateLine, '')

  // Pending change (clicked this boot, not restarted yet) overrides both.
  const pendingOn = view({ whpx: 'hypervisor_off', hypervisor_boot_launch: 'auto', pending_hypervisor_boot: 'auto' })
  assert.equal(pendingOn.isUndo, true)
  assert.equal(pendingOn.actionLabel, t('zh-CN', 'hypervisorActionUndo'))
  assert.equal(pendingOn.badgeLabel, t('zh-CN', 'hypervisorBadgePendingOn'))
  assert.equal(pendingOn.subLabel, t('zh-CN', 'hypervisorSubPendingOn'))
  // A pending transition is not a stale record: no "may be stale" state line.
  assert.equal(pendingOn.stateLine, '')

  const pendingOff = view({ whpx: 'ready', hypervisor_boot_launch: 'off', pending_hypervisor_boot: 'off' })
  assert.equal(pendingOff.isUndo, true)
  assert.equal(pendingOff.actionLabel, t('zh-CN', 'hypervisorActionUndo'))
  assert.equal(pendingOff.targetEnable, true)
  assert.equal(pendingOff.stateLine, '')

  // Platform missing / BIOS virtualization off: still readable, offers enable.
  const missing = view({ whpx: 'missing' })
  assert.equal(missing.supported, true)
  assert.equal(missing.badgeLabel, t('zh-CN', 'whpxMissingShort'))
  assert.equal(missing.subLabel, t('zh-CN', 'hypervisorSubMissing'))
  assert.equal(missing.actionLabel, t('zh-CN', 'hypervisorActionEnable'))
  assert.equal(missing.targetEnable, true)

  const noHv = view({ whpx: 'no_hypervisor' })
  assert.equal(noHv.badgeLabel, t('zh-CN', 'whpxNoHvShort'))
  assert.equal(noHv.subLabel, t('zh-CN', 'hypervisorSubNoHv'))
  assert.equal(noHv.actionLabel, t('zh-CN', 'hypervisorActionEnable'))

  // A platform problem is not a stale record: no "may be stale" label even
  // when the persisted record says "auto".
  const missingWithRecord = view({ whpx: 'missing', hypervisor_boot_launch: 'auto' })
  assert.equal(missingWithRecord.stateLine, '')
  const noHvWithRecord = view({ whpx: 'no_hypervisor', hypervisor_boot_launch: 'auto' })
  assert.equal(noHvWithRecord.stateLine, '')

  // Unsupported host keeps the whole card hidden.
  const unsupported = view({ whpx: 'unsupported' })
  assert.equal(unsupported.supported, false)
  assert.equal(unsupported.gateEnabled, false)
  assert.equal(unsupported.expanded, false)

  // Blocking VMs only block "disable", never "enable".
  assert.equal(view({ whpx: 'hypervisor_off', hypervisor_boot_launch: 'off' }, true).disableBlockedByVMs, false)
  assert.equal(view({ whpx: 'ready', hypervisor_boot_launch: 'auto' }, true).disableBlockedByVMs, true)
})


