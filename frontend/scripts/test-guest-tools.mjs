import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

test('Guest Tools offers an update when a connected guest is older than the bundled agent', async () => {
  // Wails reads its window bindings at import time. Static rendering uses the VM detail before the first live poll.
  globalThis.window = {}
  try {
    const { render } = await loadTestModule(`
      import { createElement } from 'react'
      import { renderToStaticMarkup } from 'react-dom/server.edge'
      import { TooltipProvider } from './ui/controls'
      import { VMPage } from './components/VMPage'

      export function render(installed, bundled, connected = true) {
        return renderToStaticMarkup(createElement(TooltipProvider, null, createElement(VMPage, {
          locale: 'en-US', name: 'mac', driverID: '', state: 'running', macosMajor: null,
          host: {}, pending: [], currentAgentVersion: bundled,
          detail: { guest_tools_configured: true, guest_tools_connected: connected, guest_tools_agent_version: installed }
        })))
      }
    `)
    for (const [guest, bundled, connected, needsUpdate] of [
      [13, 14, true, true], [14, 14, true, false], [14, 15, true, true],
      [15, 15, true, false], [16, 15, true, false], [14, 15, false, false],
      [15, 14, true, false], [0, 14, true, false], [13, 14, false, false],
    ]) {
      const html = render(guest, bundled, connected)
      const context = `guest v${guest}, bundled v${bundled}, connected=${connected}`
      assert.equal(html.includes('>Update needed<'), needsUpdate, context)
      assert.equal(html.includes('Update…</button>'), needsUpdate, context)
    }
  } finally {
    delete globalThis.window
  }
})
