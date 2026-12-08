import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

test('settings gates data migration on VM state and ongoing migration tasks', async () => {
  globalThis.window = {}
  try {
    const { render } = await loadTestModule(`
      import { createElement } from 'react'
      import { renderToStaticMarkup } from 'react-dom/server.edge'
      import { AppSettingsPage } from './components/AppSettingsPage'
      import { TooltipProvider } from './ui/controls'
      export const render = (vmState, transitions, tasks) => renderToStaticMarkup(createElement(TooltipProvider, null,
        createElement(AppSettingsPage, { locale: 'en-US', themeMode: 'system', tasks, state: {
          config: { data_root: 'old' }, host: {}, transitions, vms: [{ name: 'Test VM', state: vmState }],
        } })))
    `)
    for (const [vmState, transitions, tasks, blocked] of [
      ['stopped', {}, [], false],
      ['running', {}, [], true],
      ['suspended', {}, [], true],
      ['stopped', { 'Test VM': 'starting' }, [], true],
      ['stopped', {}, [{ kind: 'data-root-migrate', status: 'running' }], true],
    ]) {
      const html = render(vmState, transitions, tasks)
      const move = [...html.matchAll(/<button\b([^>]*)>(.*?)<\/button>/gs)].find(([, , body]) => body.endsWith('Move data'))
      assert.ok(move, 'Move data button')
      assert.equal(move[1].includes('disabled'), blocked, vmState)
      assert.equal(html.includes('Shut down “Test VM”'), vmState !== 'stopped' || !!transitions['Test VM'])
    }
  } finally {
    delete globalThis.window
  }
})
