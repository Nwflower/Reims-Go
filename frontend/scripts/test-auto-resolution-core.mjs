import assert from 'node:assert/strict'
import test from 'node:test'
import { host32K200, host4K150, mod } from './auto-resolution-fixtures.mjs'

test('resolveAutoDisplayPreset matches Go RecommendAutoResolution for 4K 16:9 and 3.2K 16:10', () => {
  // 4K 16:9 @ 150%
  const win4k = mod.resolveAutoDisplayPreset(host4K150, false, true)
  assert.equal(win4k.resolution, '3200x1800')
  assert.equal(win4k.hidpi, true)

  const fs4kFixed = mod.resolveAutoDisplayPreset(host4K150, true, true)
  assert.equal(fs4kFixed.resolution, '5120x2880')
  assert.equal(fs4kFixed.hidpi, true)
  assert.equal(fs4kFixed.scaleBadge, '1.5×')

  const fs4kNoFixed = mod.resolveAutoDisplayPreset(host4K150, true, false)
  assert.equal(fs4kNoFixed.resolution, '3840x2160')
  assert.equal(fs4kNoFixed.hidpi, true)
  assert.equal(fs4kNoFixed.native, true)

  // 3.2K 16:10 @ 200% (scale >= 175 -> native fullscreen even with fixedModeSupported)
  const win32k = mod.resolveAutoDisplayPreset(host32K200, false, true)
  assert.equal(win32k.resolution, '2880x1800')
  assert.equal(win32k.hidpi, true)

  const fs32kFixed = mod.resolveAutoDisplayPreset(host32K200, true, true)
  assert.equal(fs32kFixed.resolution, '3200x2000')
  assert.equal(fs32kFixed.hidpi, true)
  assert.equal(fs32kFixed.native, true)

  const fs32kNoFixed = mod.resolveAutoDisplayPreset(host32K200, true, false)
  assert.equal(fs32kNoFixed.resolution, '3200x2000')
  assert.equal(fs32kNoFixed.hidpi, true)
  assert.equal(fs32kNoFixed.native, true)
})

test('resolveAutoDisplayPreset falls back safely to 1920x1080 non-HiDPI when host display is empty or invalid (#6)', () => {
  const emptyHost = {}
  const winEmpty = mod.resolveAutoDisplayPreset(emptyHost, false, true)
  assert.equal(winEmpty.resolution, '1920x1080')
  assert.equal(winEmpty.hidpi, false)

  for (const fixedModeSupported of [true, false]) {
    const fsEmpty = mod.resolveAutoDisplayPreset(emptyHost, true, fixedModeSupported)
    assert.equal(fsEmpty.resolution, '1920x1080')
    assert.equal(fsEmpty.label, '1920 × 1080')
    assert.equal(fsEmpty.hidpi, false)
    assert.equal(fsEmpty.native, true)
    assert.equal(fsEmpty.recommended, true)

    const zeroHeightHost = {
      primary_display: { width: 3200, height: 0, scale_pct: 150, primary: true },
      fullscreen_hidpi: true,
    }
    const fsZeroHeight = mod.resolveAutoDisplayPreset(zeroHeightHost, true, fixedModeSupported)
    assert.equal(fsZeroHeight.resolution, '1920x1080')
    assert.equal(fsZeroHeight.label, '1920 × 1080')
    assert.equal(fsZeroHeight.hidpi, false)
    assert.equal(fsZeroHeight.native, true)
  }
})

test('SettingsModal auto resolution never falls into custom or resBad across display and borderless switches', () => {
  // Auto mode with a resolution from 4K screen, now moved to 3.2K screen where 3200x1800 is not a preset
  const onLaptop = mod.deriveSettingsResolutionState({
    form: { auto_resolution: true, resolution: '3200x1800', borderless: false },
    displayProfile: host32K200,
    fixedModeSupported: true,
    forceCustomRes: false,
  })
  assert.equal(onLaptop.presetHit, false)
  assert.equal(onLaptop.customRes, false)
  assert.equal(onLaptop.resValue, mod.AUTO_RESOLUTION_OPTION)
  assert.equal(onLaptop.resBad, false)
  assert.equal(onLaptop.autoPreset.resolution, '2880x1800')

  // Even empty or invalid resolution string must not trigger resBad while auto_resolution is on
  const emptyResAuto = mod.deriveSettingsResolutionState({
    form: { auto_resolution: true, resolution: '', borderless: false },
    displayProfile: host4K150,
    fixedModeSupported: true,
    forceCustomRes: true,
  })
  assert.equal(emptyResAuto.customRes, false)
  assert.equal(emptyResAuto.resBad, false)
  assert.equal(emptyResAuto.resValue, mod.AUTO_RESOLUTION_OPTION)

  // Toggling borderless in auto mode keeps auto_resolution intact and refreshes autoPreset
  const borderlessPatch = mod.toggleSettingsBorderless({
    borderless: true,
    form: { auto_resolution: true, resolution: '3200x1800' },
    displayProfile: host4K150,
    targetDisplay: host4K150.primary_display,
    presets: onLaptop.presets,
    fsPresets: onLaptop.fsPresets,
    customRes: false,
  })
  assert.deepEqual(borderlessPatch, { borderless: true })

  const afterBorderless = mod.deriveSettingsResolutionState({
    form: { auto_resolution: true, resolution: '3200x1800', borderless: true },
    displayProfile: host4K150,
    fixedModeSupported: true,
    forceCustomRes: false,
  })
  assert.equal(afterBorderless.resValue, mod.AUTO_RESOLUTION_OPTION)
  assert.equal(afterBorderless.autoPreset.resolution, '5120x2880')
})

test('SettingsModal dirty count, save payload, reset, and custom blur snap-back behave consistently', () => {
  const baseFixed = { name: 'mac', auto_resolution: false, resolution: '3200x1800', borderless: false }
  const autoPreset = mod.resolveAutoDisplayPreset(host4K150, false, true)

  // Fixed -> Auto: keeps base.resolution so only auto_resolution is dirty (count = 1), save diff omits resolution
  const toAuto = mod.selectSettingsResolution({
    value: mod.AUTO_RESOLUTION_OPTION,
    form: { resolution: '2560x1440' },
    base: baseFixed,
    autoPreset,
  })
  assert.equal(toAuto.forceCustomRes, false)
  assert.deepEqual(toAuto.patch, { auto_resolution: true, resolution: '3200x1800' })
  assert.equal(mod.countChangedSettingsFields(['auto_resolution']), 1)
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['auto_resolution', 'resolution'], { ...baseFixed, auto_resolution: true, resolution: '2560x1440' }),
    { name: 'mac', auto_resolution: true },
  )

  // Auto -> Fixed different resolution: both fields dirty, UI count = 1, save diff sends both
  assert.equal(mod.countChangedSettingsFields(['auto_resolution', 'resolution']), 1)
  assert.equal(mod.countChangedSettingsFields(['auto_resolution', 'resolution', 'borderless']), 2)
  assert.deepEqual(
    mod.buildSettingsSaveDiff('mac', ['auto_resolution', 'resolution'], { ...baseFixed, auto_resolution: false, resolution: '2560x1440' }),
    { name: 'mac', auto_resolution: false, resolution: '2560x1440' },
  )

  // Selecting custom disables auto_resolution and falls back to autoPreset when empty
  const toCustom = mod.selectSettingsResolution({
    value: mod.CUSTOM_RESOLUTION_OPTION,
    form: { resolution: '' },
    base: baseFixed,
    autoPreset,
  })
  assert.equal(toCustom.forceCustomRes, true)
  assert.deepEqual(toCustom.patch, { auto_resolution: false, resolution: '3200x1800' })

  // Typing a known preset in custom input snaps back to preset card on blur
  const typedPreset = mod.deriveSettingsResolutionState({
    form: { auto_resolution: false, resolution: '3200x1800', borderless: false },
    displayProfile: host4K150,
    fixedModeSupported: true,
    forceCustomRes: true,
  })
  assert.equal(typedPreset.presetHit, true)
  assert.equal(typedPreset.customRes, true)
  assert.equal(
    mod.shouldExitCustomResOnBlur({ autoResolution: false, forceCustomRes: true, presetHit: typedPreset.presetHit }),
    true,
  )

  // Typing an invalid custom resolution triggers resBad and does not snap back
  const typedInvalid = mod.deriveSettingsResolutionState({
    form: { auto_resolution: false, resolution: 'not-a-res', borderless: false },
    displayProfile: host4K150,
    fixedModeSupported: true,
    forceCustomRes: true,
  })
  assert.equal(typedInvalid.presetHit, false)
  assert.equal(typedInvalid.resBad, true)
  assert.equal(
    mod.shouldExitCustomResOnBlur({ autoResolution: false, forceCustomRes: true, presetHit: typedInvalid.presetHit }),
    false,
  )
})

test('CreateWizard defaults to auto resolution and keeps preview resolution synced on borderless toggle', () => {
  const init = mod.initialWizardResolution(host4K150, true)
  assert.deepEqual(init, { auto_resolution: true, resolution: '3200x1800' })

  const windowPresets = mod.windowDisplayPresets(host4K150, true)
  const fullscreenPresets = mod.fullscreenDisplayPresets(host4K150)

  // Toggling borderless ON in auto mode updates preview resolution to fullscreen auto preset
  const fsOnFixed = mod.toggleWizardBorderless({
    borderless: true,
    opts: init,
    host: host4K150,
    fixedModeSupported: true,
    windowPresets,
    fullscreenPresets,
  })
  assert.deepEqual(fsOnFixed, { borderless: true, auto_resolution: true, resolution: '5120x2880' })

  const fsOnNoFixed = mod.toggleWizardBorderless({
    borderless: true,
    opts: init,
    host: host4K150,
    fixedModeSupported: false,
    windowPresets,
    fullscreenPresets,
  })
  assert.deepEqual(fsOnNoFixed, { borderless: true, auto_resolution: true, resolution: '3840x2160' })

  // Selecting a fixed preset turns auto_resolution off
  const fixedChoice = mod.selectWizardResolution('2560x1440', mod.resolveAutoDisplayPreset(host4K150, false, true))
  assert.deepEqual(fixedChoice, { auto_resolution: false, resolution: '2560x1440' })

  // Selecting AUTO turns auto_resolution back on with current autoPreset
  const autoChoice = mod.selectWizardResolution(mod.AUTO_RESOLUTION_OPTION, mod.resolveAutoDisplayPreset(host4K150, true, true))
  assert.deepEqual(autoChoice, { auto_resolution: true, resolution: '5120x2880' })
})

test('VM summary, formatResolutionLabel, and pendingChangeText format auto_resolution in zh-CN and en-US', () => {
  const trZh = (k, v) => mod.t('zh-CN', k, v)
  const trEn = (k, v) => mod.t('en-US', k, v)

  assert.equal(mod.formatResolutionLabel('3200x1800', true, trZh), '自动（3200 × 1800）')
  assert.equal(mod.formatResolutionLabel('3200x1800', true, trEn), 'Auto (3200 × 1800)')
  assert.equal(mod.formatResolutionLabel('3200x1800', false, trZh), '3200 × 1800')
  assert.equal(mod.formatResolutionLabel('', true, trEn), 'Auto')

  const autoDetail = {
    graphics: 'reims-vgpu',
    gpu: 'auto',
    resolution: '3200x1800',
    auto_resolution: true,
    displays: 1,
  }
  assert.equal(mod.graphicsLabel('zh-CN', autoDetail, host4K150), 'RTX 4070 · 自动（3200 × 1800）')
  assert.equal(mod.graphicsLabel('en-US', autoDetail, host4K150), 'RTX 4070 · Auto (3200 × 1800)')

  const fixedDetail = { ...autoDetail, auto_resolution: false }
  assert.equal(mod.graphicsLabel('en-US', fixedDetail, host4K150), 'RTX 4070 · 1800p')

  const pendingOnZh = mod.pendingChangeText('zh-CN', { field: 'auto_resolution', from: 'false', to: 'true' }, host4K150)
  const pendingOffEn = mod.pendingChangeText('en-US', { field: 'auto_resolution', from: 'true', to: 'false' }, host4K150)
  assert.equal(pendingOnZh, '自动分辨率 关闭 → 开启')
  assert.equal(pendingOffEn, 'Auto resolution On → Off')
  assert.ok(!pendingOnZh.includes('auto_resolution'))
  assert.ok(!pendingOffEn.includes('auto_resolution'))
})
