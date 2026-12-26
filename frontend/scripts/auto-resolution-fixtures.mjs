import { loadTestModule } from './load-test-module.mjs'

export const mod = await loadTestModule(`
  import './i18n/domains/settings.gen'
  import './i18n/domains/wizard.gen'
  export * from './i18n'
  export * from './lib/format'
  export * from './lib/displayResolution'
`)

export const host4K150 = {
  primary_display: { width: 3840, height: 2160, scale_pct: 150, work_width: 3840, work_height: 2088, primary: true },
  display_presets: [
    { resolution: '3200x1800', label: '3200 × 1800', hidpi: true, recommended: true },
    { resolution: '2880x1620', label: '2880 × 1620', hidpi: true },
    { resolution: '2560x1440', label: '2560 × 1440', hidpi: false },
  ],
  fullscreen_hidpi: true,
  recommended_gpu: { name: 'NVIDIA GeForce RTX 4070', kind: 'discrete' },
  gpus: [{ name: 'NVIDIA GeForce RTX 4070', kind: 'discrete' }],
}

export const host32K200 = {
  primary_display: { width: 3200, height: 2000, scale_pct: 200, work_width: 3200, work_height: 1904, primary: true },
  display_presets: [
    { resolution: '2880x1800', label: '2880 × 1800', hidpi: true, recommended: true },
    { resolution: '2560x1600', label: '2560 × 1600', hidpi: true },
    { resolution: '1920x1200', label: '1920 × 1200', hidpi: false },
  ],
  fullscreen_hidpi: true,
  recommended_gpu: { name: 'Intel(R) Arc Graphics', kind: 'integrated' },
  gpus: [{ name: 'Intel(R) Arc Graphics', kind: 'integrated' }],
}
