import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'
import { readStyleSources } from './read-style-sources.mjs'

const {
  canSubmitDataRoot,
  DATA_ROOT_CHECK_DEBOUNCE_MS,
  nextDataRootSelection,
  resolveVisibleDataRootCheck,
  shouldShowCustomFreeHint,
} = await loadTestModule(`export * from './lib/setupFolder'`)

const stylesDir = path.resolve(import.meta.dirname, '..', 'src', 'styles')

test('typing keeps previous custom feedback visible but blocks Continue until current path is checked', () => {
  const prevCheck = {
    path: 'D:\\V',
    source: 'custom',
    result: { path: 'D:\\V', free_gb: 500, system: false, external: false, has_config: false },
  }
  const nextSelection = { path: 'D:\\VM', source: 'custom', immediate: false }
  const visible = resolveVisibleDataRootCheck(nextSelection, prevCheck)
  assert.equal(visible, prevCheck.result)
  assert.equal(shouldShowCustomFreeHint(nextSelection, visible), true)
  assert.equal(canSubmitDataRoot(nextSelection, prevCheck), false)
  assert.ok(DATA_ROOT_CHECK_DEBOUNCE_MS >= 100 && DATA_ROOT_CHECK_DEBOUNCE_MS <= 300)

  const currentCheck = {
    path: 'D:\\VM',
    source: 'custom',
    result: { path: 'D:\\VM', free_gb: 500, system: false, external: false, has_config: false },
  }
  assert.equal(canSubmitDataRoot(nextSelection, currentCheck), true)
})

test('switching presets or picking via Browse does not leak another folder feedback or error', () => {
  const presetA = {
    path: 'C:\\Data\\reims-go',
    source: 'preset',
    result: { path: 'C:\\Data\\reims-go', free_gb: 120, system: true, external: false, has_config: false },
  }
  const presetBSelection = { path: 'D:\\Data\\reims-go', source: 'preset', immediate: true }
  assert.equal(resolveVisibleDataRootCheck(presetBSelection, presetA), null)
  assert.equal(canSubmitDataRoot(presetBSelection, presetA), false)

  const typedErr = {
    path: 'D:\\',
    source: 'custom',
    result: { path: 'D:\\', free_gb: 0, system: false, external: false, has_config: false, error: 'choose a folder, not a whole drive' },
  }
  const browseSelection = { path: 'D:\\VMs', source: 'custom', immediate: true }
  assert.equal(resolveVisibleDataRootCheck(browseSelection, typedErr), null)
  assert.equal(canSubmitDataRoot(browseSelection, typedErr), false)

  const customSelection = { path: 'D', source: 'custom', immediate: false }
  assert.equal(resolveVisibleDataRootCheck(customSelection, presetA), null)
  assert.equal(shouldShowCustomFreeHint(customSelection, null), false)
})

test('immediate selection advances seq for the same path so Browse, focus, and retries run immediately', () => {
  const typed = nextDataRootSelection({ path: '', source: 'preset', immediate: true }, 'D:\\VMs', 'custom', false)
  const sameTyped = nextDataRootSelection(typed, 'D:\\VMs', 'custom', false)
  assert.equal(sameTyped, typed)

  const browsed = nextDataRootSelection(typed, 'D:\\VMs', 'custom', true)
  assert.notEqual(browsed, typed)
  assert.equal(browsed.immediate, true)
  assert.ok((browsed.seq ?? 0) > (typed.seq ?? 0))

  const retried = nextDataRootSelection(browsed, 'D:\\VMs', 'custom', true)
  assert.notEqual(retried, browsed)
  assert.ok((retried.seq ?? 0) > (browsed.seq ?? 0))
})

test('an empty selection or an error result hides the custom free-space hint and disables Continue', () => {
  const validCustom = {
    path: 'D:\\VMs',
    source: 'custom',
    result: { path: 'D:\\VMs', free_gb: 500, system: false, external: false, has_config: false },
  }
  const emptySel = { path: '', source: 'custom', immediate: false }
  assert.equal(resolveVisibleDataRootCheck(emptySel, validCustom), null)
  assert.equal(canSubmitDataRoot(emptySel, validCustom), false)

  const errCheck = {
    path: 'D:\\',
    source: 'custom',
    result: { path: 'D:\\', free_gb: 0, system: false, external: false, has_config: false, error: 'choose a folder, not a whole drive' },
  }
  const sel = { path: 'D:\\', source: 'custom', immediate: false }
  const visible = resolveVisibleDataRootCheck(sel, errCheck)
  assert.equal(visible?.error, 'choose a folder, not a whole drive')
  assert.equal(shouldShowCustomFreeHint(sel, visible), false)
  assert.equal(canSubmitDataRoot(sel, errCheck), false)
})

test('folder setup renders a persistent feedback slot inside top-anchored setup layout', async () => {
  const css = readStyleSources(stylesDir).combined
  const setupBlock = css.match(/\.setup\s*\{[^}]*\}/)?.[0] ?? ''
  assert.match(setupBlock, /align-items\s*:\s*start/)
  assert.match(setupBlock, /scrollbar-gutter\s*:\s*stable/)
  assert.doesNotMatch(setupBlock, /place-items\s*:\s*center/)

  const feedbackBlock = css.match(/\.setup-feedback\s*\{[^}]*\}/)?.[0] ?? ''
  assert.match(feedbackBlock, /min-height\s*:\s*\d+px/)
  assert.match(feedbackBlock, /overflow-wrap\s*:\s*anywhere/)

  globalThis.window = {}
  try {
    const { render } = await loadTestModule(`
      import { createElement } from 'react'
      import { renderToStaticMarkup } from 'react-dom/server.edge'
      import { TooltipProvider } from './ui/controls'
      import { Setup } from './components/Setup'
      export function render() {
        const state = {
          host: { os: 'windows', arch: 'amd64', whpx: 'ready', total_ram_gb: 16, avail_ram_gb: 12, free_disk_gb: 100 },
          config: { locale: 'auto', runtime_channel: 'stable' },
          runtimes: [],
        }
        return renderToStaticMarkup(createElement(TooltipProvider, null,
          createElement(Setup, { locale: 'en-US', state, stage: 'folder' })))
      }
    `)
    const markup = render()
    assert.match(markup, /class="setup-choices"/)
    assert.match(markup, /class="setup-feedback"/)
    assert.match(markup, /Choose a data folder/)
  } finally {
    delete globalThis.window
  }
})
