import assert from 'node:assert/strict'
import test, { after, before } from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

let app
before(async () => {
  globalThis.window = {}
  app = await loadTestModule(`
    import { createElement as h } from 'react'
    import { renderToStaticMarkup } from 'react-dom/server.edge'
    import { vmListMetadata } from './App'
    import { AppMainView } from './components/AppMainView'
    import { AppDialogs } from './components/AppDialogs'
    import { AppContext } from './lib/appContext'
    import { TooltipProvider } from './ui/controls'

    export { vmListMetadata }
    export function render(vms) {
      const route = { pluginId: 'test', viewId: 'dialog', location: 'dialog' }
      const value = {
        locale: 'en-US', state: { vms }, selectedVM: vms[0], ...vmListMetadata(vms),
        appearance: {}, actions: {}, wizard: {}, update: {},
        streams: { elevationQueue: [], confirmQueue: [] },
        plugins: { pluginViewState: { dialogs: [route] }, findRouteView: () => route },
        renderPluginView: (_, view, dialog) => dialog && h('aside', { key: view.viewId }, view.viewId),
      }
      return renderToStaticMarkup(h(AppContext.Provider, { value },
        h(TooltipProvider, null, h(AppMainView), h(AppDialogs))))
    }
  `)
})
after(() => { delete globalThis.window })

test('VM metadata follows each state snapshot and keeps same-name drivers separate', () => {
  const mac = { name: 'dev', driver_id: 'builtin.driver.reims-macos', note: ' Sonoma ', macos_version: '26.7.3' }
  const other = { name: 'dev', driver_id: 'other', note: 'Sequoia' }
  const key = 'builtin.driver.reims-macos:dev'
  const first = app.vmListMetadata([mac, other])
  assert.equal(first.displayNames[key], 'Sonoma')
  assert.equal(first.displayNames['other:dev'], 'Sequoia')
  assert.equal(first.macosMajors[key], 26)
  assert.equal(first.macosMajors['other:dev'], null)

  const next = app.vmListMetadata([{ ...mac, note: 'Ventura', macos_version: undefined }, { name: 'tahoe' }])
  assert.equal(next.macosMajors[key], 13)
  assert.equal(next.displayNames.tahoe, '')
  assert.equal(next.macosMajors.tahoe, 26)
  assert.equal(next.displayNames['other:dev'], undefined)
})

test('the main view and plugin dialogs share the app provider without per-VM calls', () => {
  const html = app.render([{ name: 'dev', driver_id: 'missing', note: 'Saved label', state: 'driver_unavailable' }])
  assert.match(html, /<h1>Saved label<\/h1>/)
  assert.match(html, /<aside>dialog<\/aside>/)
})
