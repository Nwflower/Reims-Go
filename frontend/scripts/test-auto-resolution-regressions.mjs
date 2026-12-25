import assert from 'node:assert/strict'
import test from 'node:test'
import { host32K200, host4K150, mod } from './auto-resolution-fixtures.mjs'

test('R2 #7: switching VMs resets settings draft to target VM baseline without leaking previous VM edits', () => {
  const baseA = {
    name: 'vm-a',
    graphics: 'reims-vgpu',
    auto_resolution: true,
    resolution: '3200x1800',
    memory: '8G',
  }
  const baseB = {
    name: 'vm-b',
    graphics: 'reims-vgpu',
    auto_resolution: true,
    resolution: '2880x1800',
    memory: '16G',
  }
  const touchedA = new Set(mod.expandTouchedSettingsFields(['resolution', 'memory']))
  const editedA = { ...baseA, auto_resolution: false, resolution: '2560x1440', memory: '12G' }

  const switched = mod.reconcileSettingsFormOnBaseChange({
    previousVMKey: 'builtin.driver.reims-macos:vm-a',
    nextVMKey: 'builtin.driver.reims-macos:vm-b',
    form: editedA,
    base: baseB,
    touchedFields: touchedA,
  })
  assert.equal(switched.resetDraft, true)
  assert.deepEqual(switched.form, baseB)

  const dirtyB = Object.keys(baseB).filter((k) => switched.form[k] !== baseB[k])
  assert.deepEqual(dirtyB, [])
  assert.deepEqual(mod.buildSettingsSaveDiff('vm-b', dirtyB, switched.form, baseB), { name: 'vm-b' })
})

test('R2 #5: internal digit spaces never match presets, keep custom input visible, and block save', () => {
  const hostWith1080 = {
    ...host4K150,
    display_presets: [
      ...host4K150.display_presets,
      { resolution: '1920x1080', label: '1920 × 1080', hidpi: false },
    ],
  }

  assert.equal(mod.canonicalResolution('1 920x1080'), '1 920x1080')
  assert.equal(mod.normalizeResolution('1 920x1080'), '1 920x1080')
  assert.equal(mod.isValidResolution('1 920x1080'), false)

  // Even when forceCustomRes is false (custom input opened automatically due to non-preset old value),
  // pasting "1 920x1080" must NOT match 1920x1080 preset, must keep input visible, and must set resBad = true.
  const badState = mod.deriveSettingsResolutionState({
    form: { graphics: 'reims-vgpu', auto_resolution: false, resolution: '1 920x1080', borderless: false },
    displayProfile: hostWith1080,
    fixedModeSupported: true,
    forceCustomRes: false,
  })
  assert.equal(badState.presetHit, false)
  assert.equal(badState.customRes, true)
  assert.equal(badState.resBad, true)

  // Spaces around × or uppercase X still match preset and canonicalize to 3200x1800
  assert.equal(mod.isValidResolution('3200 × 1800'), true)
  assert.equal(mod.isValidResolution('3200X1800'), true)
  const goodState = mod.deriveSettingsResolutionState({
    form: { graphics: 'reims-vgpu', auto_resolution: false, resolution: '3200 × 1800', borderless: false },
    displayProfile: hostWith1080,
    fixedModeSupported: true,
    forceCustomRes: false,
  })
  assert.equal(goodState.presetHit, true)
  assert.equal(goodState.matchedPreset?.resolution, '3200x1800')
  assert.equal(goodState.resBad, false)
  assert.deepEqual(
    mod.resolveCustomResBlur({
      resolution: '3200 × 1800',
      autoResolution: false,
      forceCustomRes: false,
      activePresets: goodState.activePresets,
    }),
    { exitCustom: true, nextResolution: '3200x1800' },
  )
})

test('R2 #11: switching vGPU+auto to SVGA and resetting graphics leaves 0 changes; saving SVGA disables auto', () => {
  const base = {
    name: 'mac',
    graphics: 'reims-vgpu',
    auto_resolution: true,
    resolution: '3200x1800',
  }

  // Temporarily switch to SVGA
  const svgaSwitch = mod.switchSettingsGraphics('vmware-svga')
  assert.deepEqual(svgaSwitch, { patch: { graphics: 'vmware-svga' }, forceCustomRes: false })
  const svgaForm = { ...base, ...svgaSwitch.patch }
  assert.equal(svgaForm.auto_resolution, true)

  // Resetting graphics row back to reims-vgpu restores clean form with 0 changes
  const resetForm = { ...svgaForm, graphics: base.graphics }
  const dirtyAfterReset = ['graphics', 'auto_resolution', 'resolution'].filter((k) => resetForm[k] !== base[k])
  assert.deepEqual(dirtyAfterReset, [])
  assert.equal(mod.countChangedSettingsFields(dirtyAfterReset), 0)
  assert.deepEqual(mod.buildSettingsSaveDiff('mac', dirtyAfterReset, resetForm, base), { name: 'mac' })

  // Saving SVGA directly sends graphics: 'vmware-svga' and turns off auto_resolution when base had it on
  const dirtyOnSvga = ['graphics', 'auto_resolution', 'resolution'].filter((k) => svgaForm[k] !== base[k])
  assert.deepEqual(dirtyOnSvga, ['graphics'])
  assert.deepEqual(mod.buildSettingsSaveDiff('mac', dirtyOnSvga, svgaForm, base), {
    name: 'mac',
    graphics: 'vmware-svga',
    auto_resolution: false,
  })

  // If base already had auto_resolution: false, saving SVGA only sends graphics
  const baseFixed = { ...base, auto_resolution: false }
  assert.deepEqual(mod.buildSettingsSaveDiff('mac', ['graphics'], { ...baseFixed, graphics: 'vmware-svga' }, baseFixed), {
    name: 'mac',
    graphics: 'vmware-svga',
  })
})

test('R2 #3: CreateWizard preserves manual fixed resolution across SVGA create failure and return to vGPU', () => {
  const autoPreset = mod.resolveAutoDisplayPreset(host4K150, false, true)
  // Step 1: User starts on vGPU and manually picks fixed 2560x1440
  let opts = {
    name: 'macos-tahoe',
    graphics: 'reims-vgpu',
    ...mod.initialWizardResolution(host4K150, true, 'reims-vgpu'),
    borderless: false,
  }
  let manualResolutionPicked = true
  opts = { ...opts, ...mod.selectWizardResolution('2560x1440', autoPreset) }
  assert.equal(opts.auto_resolution, false)
  assert.equal(opts.resolution, '2560x1440')

  // Step 2: User switches to SVGA and submits; create fails and saves draft with manualResolution: true
  opts = { ...opts, ...mod.switchWizardGraphics({ graphics: 'vmware-svga', manualResolutionPicked, autoPreset }) }
  const failedDraft = {
    opts: mod.resolveEffectiveWizardOpts(opts, autoPreset),
    step: 5,
    manualResolution: manualResolutionPicked,
  }
  assert.equal(failedDraft.opts.graphics, 'vmware-svga')
  assert.equal(failedDraft.opts.auto_resolution, false)
  assert.equal(failedDraft.opts.resolution, '2560x1440')

  // Step 3: Reopen wizard from failed draft and switch back to vGPU
  const restoredManual = mod.initialWizardManualResolution(failedDraft)
  assert.equal(restoredManual, true)
  const backToVgpu = mod.switchWizardGraphics({
    graphics: 'reims-vgpu',
    manualResolutionPicked: restoredManual,
    autoPreset,
  })
  const restoredOpts = { ...failedDraft.opts, ...backToVgpu }
  assert.equal(restoredOpts.graphics, 'reims-vgpu')
  assert.equal(restoredOpts.auto_resolution, false)
  assert.equal(restoredOpts.resolution, '2560x1440')

  // Fallback behavior when draft.manualResolution is omitted
  assert.equal(mod.initialWizardManualResolution(null), false)
  assert.equal(
    mod.initialWizardManualResolution({ opts: { graphics: 'vmware-svga', auto_resolution: false } }),
    false,
  )
  assert.equal(
    mod.initialWizardManualResolution({ opts: { graphics: 'reims-vgpu', auto_resolution: false } }),
    true,
  )
})

test('R3 #3 & #6: turning off auto includes fixed resolution; switching to SVGA omits hidden invalid resolution', () => {
  // R3 #3: switching from auto back to fixed card matching display-0 resolution still submits explicit resolution
  // so any per-display list (e.g. 3200x1800,2560x1440) is replaced uniformly.
  const baseAuto = { name: 'mac', graphics: 'reims-vgpu', auto_resolution: true, resolution: '3200x1800' }
  const formFixed = { ...baseAuto, auto_resolution: false, resolution: '3200x1800' }
  assert.deepEqual(mod.buildSettingsSaveDiff('mac', ['auto_resolution'], formFixed, baseAuto), {
    name: 'mac',
    auto_resolution: false,
    resolution: '3200x1800',
  })

  // R3 #6: typing invalid custom resolution then switching to SVGA does not submit hidden invalid resolution
  const baseVgpu = { name: 'mac', graphics: 'reims-vgpu', auto_resolution: false, resolution: '2560x1440' }
  const formSvgaWithHiddenInvalid = {
    ...baseVgpu,
    graphics: 'vmware-svga',
    resolution: '1 920x1080',
  }
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['graphics', 'resolution'], formSvgaWithHiddenInvalid, baseVgpu),
    {
      name: 'mac',
      graphics: 'vmware-svga',
    },
  )
})

test('lock_aspect_ratio save diff, vmware-svga clearing, and pendingChangeText formatting', () => {
  const baseVgpuOff = {
    name: 'mac',
    graphics: 'reims-vgpu',
    auto_resolution: false,
    lock_aspect_ratio: false,
    resolution: '2560x1440',
  }
  const baseVgpuOn = {
    ...baseVgpuOff,
    lock_aspect_ratio: true,
  }

  // Toggling lock_aspect_ratio on/off under reims-vgpu sends explicit boolean
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['lock_aspect_ratio'], { ...baseVgpuOff, lock_aspect_ratio: true }, baseVgpuOff),
    { name: 'mac', lock_aspect_ratio: true },
  )
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['lock_aspect_ratio'], { ...baseVgpuOn, lock_aspect_ratio: false }, baseVgpuOn),
    { name: 'mac', lock_aspect_ratio: false },
  )

  // Switching from reims-vgpu (with lock_aspect_ratio enabled) to vmware-svga clears lock_aspect_ratio
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['graphics'], { ...baseVgpuOn, graphics: 'vmware-svga' }, baseVgpuOn),
    { name: 'mac', graphics: 'vmware-svga', lock_aspect_ratio: false },
  )

  // Switching to vmware-svga when lock_aspect_ratio was already false only sends graphics
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['graphics'], { ...baseVgpuOff, graphics: 'vmware-svga' }, baseVgpuOff),
    { name: 'mac', graphics: 'vmware-svga' },
  )

  // Even if lock_aspect_ratio is toggled true and then graphics switches to vmware-svga, save diff sends false
  assert.deepEqual(
    mod.buildSettingsSaveDiff(
      'mac',
      ['graphics', 'lock_aspect_ratio'],
      { ...baseVgpuOff, graphics: 'vmware-svga', lock_aspect_ratio: true },
      baseVgpuOff,
    ),
    { name: 'mac', graphics: 'vmware-svga', lock_aspect_ratio: false },
  )

  // pendingChangeText formats lock_aspect_ratio in zh-CN and en-US
  const pendingOffZh = mod.pendingChangeText('zh-CN', { field: 'lock_aspect_ratio', from: 'true', to: 'false' }, host4K150)
  const pendingOffEn = mod.pendingChangeText('en-US', { field: 'lock_aspect_ratio', from: 'true', to: 'false' }, host4K150)
  const pendingOnZh = mod.pendingChangeText('zh-CN', { field: 'lock_aspect_ratio', from: 'false', to: 'true' }, host4K150)
  const pendingOnEn = mod.pendingChangeText('en-US', { field: 'lock_aspect_ratio', from: 'false', to: 'true' }, host4K150)
  assert.equal(pendingOffZh, '锁定窗口宽高比 开启 → 关闭')
  assert.equal(pendingOffEn, 'Lock window aspect ratio On → Off')
  assert.equal(pendingOnZh, '锁定窗口宽高比 关闭 → 开启')
  assert.equal(pendingOnEn, 'Lock window aspect ratio Off → On')
  assert.ok(!pendingOffZh.includes('lock_aspect_ratio'))
  assert.ok(!pendingOffEn.includes('lock_aspect_ratio'))

  // Hint selection reflects the actual running process mode while running, and runtime capability when stopped
  assert.equal(mod.aspectLockHintKey({ running: false, runtimeSupported: true, nativeActive: false }), 'lockAspectRatioHint')
  assert.equal(mod.aspectLockHintKey({ running: false, runtimeSupported: false, nativeActive: false }), 'lockAspectRatioFallbackHint')
  assert.equal(mod.aspectLockHintKey({ running: true, runtimeSupported: true, nativeActive: true }), 'lockAspectRatioHint')
  assert.equal(mod.aspectLockHintKey({ running: true, runtimeSupported: true, nativeActive: false }), 'lockAspectRatioRunningFallbackHint')
  assert.equal(mod.aspectLockHintKey({ running: true, runtimeSupported: false, nativeActive: false }), 'lockAspectRatioFallbackHint')
  assert.equal(mod.aspectLockHintKey({ running: true, runtimeSupported: false, nativeActive: true }), 'lockAspectRatioHint')

  // Saving only lock_aspect_ratio on a running non-native VM applies immediately
  assert.equal(mod.isImmediateAspectLockOnlySave({ changedFields: ['lock_aspect_ratio'], running: true, nativeActive: false }), true)
  assert.equal(mod.isImmediateAspectLockOnlySave({ changedFields: ['lock_aspect_ratio'], running: true, nativeActive: true }), false)
  assert.equal(mod.isImmediateAspectLockOnlySave({ changedFields: ['lock_aspect_ratio', 'cpus'], running: true, nativeActive: false }), false)
  assert.equal(mod.isImmediateAspectLockOnlySave({ changedFields: ['lock_aspect_ratio'], running: false, nativeActive: false }), false)
})
