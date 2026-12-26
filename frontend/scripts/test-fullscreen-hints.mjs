import assert from 'node:assert/strict'
import test, { after, before } from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

let fixture
before(async () => {
  globalThis.window = {}
  fixture = await loadTestModule(`
    import { createElement as h } from 'react'
    import { renderToStaticMarkup } from 'react-dom/server.edge'
    import { AppContext } from './lib/appContext'
    import { FullscreenLaunchHint } from './components/FullscreenHints'
    import { VMPage } from './components/VMPage'
    import { TooltipProvider } from './ui/controls'

    export function hint(fullscreenHotkey, graphics, os = 'windows', locale = 'zh-CN') {
      const value = { locale, state: { host: { os } }, fullscreenHotkey }
      return renderToStaticMarkup(h(AppContext.Provider, { value }, h(FullscreenLaunchHint, { graphics })))
    }

    export function vm(detail, fullscreenHotkey, state = 'running') {
      return renderToStaticMarkup(h(TooltipProvider, null, h(VMPage, {
        locale: 'en-US', name: 'mac', driverID: '', state, macosMajor: null, pending: [],
        host: { os: 'windows' }, detail, fullscreenHotkey,
      })))
    }
  `)
})
after(() => { delete globalThis.window })

test('borderless launch explains the manual exit path or the effective shortcut', () => {
  assert.match(fixture.hint(), /Ctrl\+Alt\+Win.*管理窗口.*系统托盘.*设置 → 窗口与快捷键/)
  assert.match(fixture.hint(undefined, undefined, 'windows', 'en-US'), /system tray.*Window and shortcuts/)
  assert.match(fixture.hint('Shift+F9'), /Shift\+F9 退出全屏/)
  assert.doesNotMatch(fixture.hint(undefined, undefined, 'linux'), /Ctrl\+Alt\+Win|系统托盘/)
  const svga = fixture.hint('Shift+F9', 'vmware-svga')
  assert.match(svga, /Ctrl\+Alt\+F/)
  assert.doesNotMatch(svga, /Shift\+F9/)
})

test('running VM footer shows an exit path without a hotkey and skips headless or stopped VMs', () => {
  assert.match(fixture.vm({ borderless: true }), /vm-shortcut-foot.*Ctrl\+Alt\+Win.*main window or system tray/)
  assert.match(fixture.vm({}, 'Shift+F9'), /vm-shortcut-foot.*Shift\+F9/)
  assert.match(fixture.vm({ graphics: 'vmware-svga' }, 'Shift+F9'), /vm-shortcut-foot.*Ctrl\+Alt\+F/)
  assert.doesNotMatch(fixture.vm({ headless: true }), /vm-shortcut-foot/)
  assert.doesNotMatch(fixture.vm({}, undefined, 'stopped'), /vm-shortcut-foot/)
})
