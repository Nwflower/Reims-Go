import assert from 'node:assert/strict'
import test from 'node:test'
import { host32K200, host4K150, mod } from './auto-resolution-fixtures.mjs'

test('vmware-svga disables and hides auto resolution across wizard, settings, and summary (#5)', () => {
  // Wizard initialization: svga defaults to auto_resolution: false, reims-vgpu defaults to true
  assert.deepEqual(mod.initialWizardResolution(host4K150, true, 'vmware-svga'), {
    auto_resolution: false,
    resolution: '3200x1800',
  })
  assert.deepEqual(mod.initialWizardResolution(host4K150, true, 'reims-vgpu'), {
    auto_resolution: true,
    resolution: '3200x1800',
  })

  // Switching graphics in wizard disables auto on svga, and restores auto on reims-vgpu only if user did not pick a fixed preset
  const autoPreset = mod.resolveAutoDisplayPreset(host4K150, false, true)
  assert.deepEqual(
    mod.switchWizardGraphics({ graphics: 'vmware-svga', manualResolutionPicked: false, autoPreset }),
    { graphics: 'vmware-svga', auto_resolution: false },
  )
  assert.deepEqual(
    mod.switchWizardGraphics({ graphics: 'reims-vgpu', manualResolutionPicked: false, autoPreset }),
    { graphics: 'reims-vgpu', auto_resolution: true, resolution: '3200x1800' },
  )
  assert.deepEqual(
    mod.switchWizardGraphics({ graphics: 'reims-vgpu', manualResolutionPicked: true, autoPreset }),
    { graphics: 'reims-vgpu' },
  )

  // SettingsModal switching to svga only patches graphics and exits custom input (R2 #11)
  assert.deepEqual(mod.switchSettingsGraphics('vmware-svga'), {
    patch: { graphics: 'vmware-svga' },
    forceCustomRes: false,
  })
  const svgaState = mod.deriveSettingsResolutionState({
    form: { graphics: 'vmware-svga', auto_resolution: true, resolution: 'not-a-res', borderless: false },
    displayProfile: host4K150,
    fixedModeSupported: true,
    forceCustomRes: true,
  })
  assert.notEqual(svgaState.resValue, mod.AUTO_RESOLUTION_OPTION)
  assert.equal(svgaState.customRes, false)
  assert.equal(svgaState.resBad, false)

  // R2 #2: SVGA never includes the AUTO resolution card in SettingsModal or CreateWizard options
  const activePresets = mod.windowDisplayPresets(host4K150, true)
  const settingsSvgaOpts = mod.buildResolutionOptions({
    graphics: 'vmware-svga',
    autoPreset,
    activePresets,
    includeCustom: true,
  })
  const wizardSvgaOpts = mod.buildResolutionOptions({
    graphics: 'vmware-svga',
    autoPreset,
    activePresets,
  })
  assert.equal(settingsSvgaOpts.some((o) => o.value === mod.AUTO_RESOLUTION_OPTION), false)
  assert.equal(wizardSvgaOpts.some((o) => o.value === mod.AUTO_RESOLUTION_OPTION), false)
  const settingsVgpuOpts = mod.buildResolutionOptions({
    graphics: 'reims-vgpu',
    autoPreset,
    activePresets,
    includeCustom: true,
  })
  const wizardVgpuOpts = mod.buildResolutionOptions({
    graphics: 'reims-vgpu',
    autoPreset,
    activePresets,
  })
  assert.equal(settingsVgpuOpts[0].value, mod.AUTO_RESOLUTION_OPTION)
  assert.equal(wizardVgpuOpts[0].value, mod.AUTO_RESOLUTION_OPTION)

  // Settings save diff never sends auto_resolution: true for vmware-svga
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['graphics', 'auto_resolution'], {
      name: 'mac',
      graphics: 'vmware-svga',
      auto_resolution: true,
      resolution: '1920x1080',
    }),
    { name: 'mac', graphics: 'vmware-svga', auto_resolution: false },
  )

  // graphicsLabel never renders auto resolution label for vmware-svga
  const svgaDetail = {
    graphics: 'vmware-svga',
    gpu: 'auto',
    resolution: '3200x1800',
    auto_resolution: true,
    displays: 1,
  }
  assert.equal(mod.graphicsLabel('zh-CN', svgaDetail, host4K150), mod.t('zh-CN', 'softwareGraphics'))
  assert.equal(mod.graphicsLabel('en-US', svgaDetail, host4K150), mod.t('en-US', 'softwareGraphics'))
})

test('installer wizard draft enables auto resolution by default while preserving user fixed drafts (#7)', () => {
  const installerDraftVgpu = mod.initialWizardResolution(host4K150, true, 'reims-vgpu')
  assert.deepEqual(installerDraftVgpu, { auto_resolution: true, resolution: '3200x1800' })

  const installerDraftSvga = mod.initialWizardResolution(host4K150, true, 'vmware-svga')
  assert.deepEqual(installerDraftSvga, { auto_resolution: false, resolution: '3200x1800' })

  // Returning from a failed create preserves explicit auto_resolution: false
  const failedFixedDraft = {
    name: 'macos-tahoe',
    graphics: 'reims-vgpu',
    auto_resolution: false,
    resolution: '2560x1440',
    borderless: false,
  }
  const effectiveFixed = mod.resolveEffectiveWizardOpts(
    failedFixedDraft,
    mod.resolveAutoDisplayPreset(host32K200, false, true),
  )
  assert.equal(effectiveFixed.auto_resolution, false)
  assert.equal(effectiveFixed.resolution, '2560x1440')
})

test('effective wizard opts track host screen changes in auto mode without mutating fixed mode (#8)', () => {
  const autoOptsFrom4K = {
    name: 'macos-tahoe',
    graphics: 'reims-vgpu',
    auto_resolution: true,
    resolution: '3200x1800',
    borderless: false,
  }
  // Host switches to 3.2K screen while wizard stays open or restores an auto draft
  const effectiveOn32K = mod.resolveEffectiveWizardOpts(
    autoOptsFrom4K,
    mod.resolveAutoDisplayPreset(host32K200, false, true),
  )
  assert.equal(effectiveOn32K.auto_resolution, true)
  assert.equal(effectiveOn32K.resolution, '2880x1800')

  // Borderless auto mode on 4K updates to 5120x2880
  const effectiveBorderless = mod.resolveEffectiveWizardOpts(
    { ...autoOptsFrom4K, borderless: true },
    mod.resolveAutoDisplayPreset(host4K150, true, true),
  )
  assert.equal(effectiveBorderless.resolution, '5120x2880')

  // Fixed mode keeps user-selected resolution even when host changes
  const fixedOpts = { ...autoOptsFrom4K, auto_resolution: false, resolution: '2560x1440' }
  const effectiveFixed = mod.resolveEffectiveWizardOpts(
    fixedOpts,
    mod.resolveAutoDisplayPreset(host32K200, false, true),
  )
  assert.equal(effectiveFixed.auto_resolution, false)
  assert.equal(effectiveFixed.resolution, '2560x1440')
})

test('custom resolution canonicalizes on blur and save diff to match Go validator (#9)', () => {
  assert.equal(mod.canonicalResolution('3200 × 1800'), '3200x1800')
  assert.equal(mod.canonicalResolution('  3200X1800  '), '3200x1800')
  assert.equal(mod.canonicalResolution('2400 x 1500'), '2400x1500')
  assert.equal(mod.canonicalResolution(''), '')

  const presets = mod.windowDisplayPresets(host4K150, true)

  // Typing a known preset with × or uppercase X snaps back and writes canonical preset value
  assert.deepEqual(
    mod.resolveCustomResBlur({
      resolution: '3200 × 1800',
      autoResolution: false,
      forceCustomRes: true,
      activePresets: presets,
    }),
    { exitCustom: true, nextResolution: '3200x1800' },
  )
  assert.deepEqual(
    mod.resolveCustomResBlur({
      resolution: '3200X1800',
      autoResolution: false,
      forceCustomRes: true,
      activePresets: presets,
    }),
    { exitCustom: true, nextResolution: '3200x1800' },
  )

  // Typing a non-preset valid size canonicalizes without exiting custom input
  assert.deepEqual(
    mod.resolveCustomResBlur({
      resolution: ' 2400 × 1500 ',
      autoResolution: false,
      forceCustomRes: true,
      activePresets: presets,
    }),
    { exitCustom: false, nextResolution: '2400x1500' },
  )

  // Save diff always canonicalizes resolution even if saved before blur
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['auto_resolution', 'resolution'], {
      name: 'mac',
      graphics: 'reims-vgpu',
      auto_resolution: false,
      resolution: '3200 × 1800',
    }),
    { name: 'mac', auto_resolution: false, resolution: '3200x1800' },
  )
})

test('background baseline refresh syncs untouched fields so saving memory never overwrites external auto_resolution (#11)', () => {
  const initialBase = {
    name: 'mac',
    memory: '8G',
    graphics: 'reims-vgpu',
    auto_resolution: true,
    resolution: '3200x1800',
  }
  // User only edits memory
  const touched = new Set(mod.expandTouchedSettingsFields(['memory']))
  const editedForm = { ...initialBase, memory: '16G' }

  // External CLI disables auto_resolution and sets fixed 2560x1440; background poll refreshes base
  const refreshedBase = {
    ...initialBase,
    auto_resolution: false,
    resolution: '2560x1440',
  }
  const syncedForm = mod.syncUntouchedSettingsForm(editedForm, refreshedBase, touched)
  assert.equal(syncedForm.memory, '16G')
  assert.equal(syncedForm.auto_resolution, false)
  assert.equal(syncedForm.resolution, '2560x1440')

  // Only memory differs from refreshedBase, so save diff only sends memory
  const dirtyFields = ['memory', 'auto_resolution', 'resolution'].filter(
    (k) => syncedForm[k] !== refreshedBase[k],
  )
  assert.deepEqual(dirtyFields, ['memory'])
  assert.deepEqual(mod.buildSettingsSaveDiff('mac', dirtyFields, syncedForm), {
    name: 'mac',
    memory: '16G',
  })

  // Touching resolution pairs both resolution and auto_resolution so background refresh preserves user edits
  const resTouched = new Set(mod.expandTouchedSettingsFields(['resolution']))
  assert.ok(resTouched.has('resolution'))
  assert.ok(resTouched.has('auto_resolution'))
  const editedResForm = { ...initialBase, auto_resolution: false, resolution: '1920x1080' }
  const syncedWhileEditingRes = mod.syncUntouchedSettingsForm(editedResForm, refreshedBase, resTouched)
  assert.equal(syncedWhileEditingRes.auto_resolution, false)
  assert.equal(syncedWhileEditingRes.resolution, '1920x1080')
})
