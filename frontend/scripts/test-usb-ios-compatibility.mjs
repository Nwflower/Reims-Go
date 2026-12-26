import assert from 'node:assert/strict'
import test, { after, before } from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

let render
before(async () => {
  globalThis.window = {}
  const fixture = await loadTestModule(`
    import { createElement as h } from 'react'
    import { renderToStaticMarkup } from 'react-dom/server.edge'
    import { USBDescription } from './components/vmSettings/ExtraDevices'

    export function describe(id, name, windowsRuntime = true, locale = 'en-US') {
      return renderToStaticMarkup(h(USBDescription, {
        device: { id, name, notes: 'port 1-2' }, windowsRuntime, locale,
      }))
    }
  `)
  render = fixture.describe
})
after(() => { delete globalThis.window })

test('Windows shows the iOS limitation for Apple mobile names and generic mobile PIDs', () => {
  for (const [id, name] of [
    ['05ac:ffff', 'Apple iPhone'], ['05AC:EEEE', 'iPad Pro'],
    ['05ac:12a8', 'Apple Mobile Device'], ['05AC:12AB', 'USB Composite Device'],
  ]) {
    const html = render(id, name)
    assert.ok(html.includes(id + ' · port 1-2'))
    assert.match(html, /Windows USB backend.*macOS may not recognize.*Single-configuration.*#31/)
  }
  assert.match(render('05ac:12ab', 'iPad', true, 'zh-CN'), /配置切换.*可能无法识别.*普通 U 盘.*已知限制/)
})

test('ordinary USB devices, Apple peripherals and non-Windows hosts retain plain descriptions', () => {
  for (const [id, name, windows] of [
    ['0781:5581', 'USB Flash Drive'], ['1234:12a8', 'iPhone'],
    ['05ac:0265', 'Magic Trackpad'], ['05ac:0267', 'Magic Keyboard'],
    ['05ac:0269', 'Magic Mouse'], ['05ac:1234', 'Magic Keyboard for iPad'],
    ['05ac:12a7', 'Apple TV'], ['05ac:12a8', 'iPhone', false],
  ]) {
    assert.equal(render(id, name, windows), id + ' · port 1-2')
  }
})
