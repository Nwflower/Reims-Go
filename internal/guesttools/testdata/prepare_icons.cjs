// Run the same JXA entry point with a deterministic clock and a file manager
// that records requests. No macOS frameworks or user files are involved.
const fs = require('node:fs')
const assert = require('node:assert/strict')
const vm = require('node:vm')
const script = new vm.Script(fs.readFileSync(process.argv[2], 'utf8') + '\nrun()')

function trial(options = {}) {
  let now = 0
  const prepared = []
  const obj = (rest = {}) => ({ isNil: () => false, ...rest })
  const list = (items) => obj({ count: items.length, objectAtIndex: (i) => items[i] })
  const local = { link: false, dir: true, local: true, cloud: options.nilKey ? null : false }
  function item(id, flags = {}, ext = 'app') {
    return {
      isFileURL: true, pathExtension: { js: ext },
      getResourceValueForKeyError(out, key) {
        const value = { ...local, ...flags }[key]
        if (value === undefined) return false
        out[0] = value === null ? null : obj({ js: value })
        return true
      },
      fileReferenceURL: obj({ absoluteString: { js: id } })
    }
  }
  const apps = options.many
    ? Array.from({ length: 120 }, (_, i) => item(String(i)))
    : [item('one'), item('one'), item('linked', { link: true }), item('missing', { local: undefined }),
       item('cloud', { cloud: true }), item('placeholder', { cloud: null }), item('unknown'),
       item('not-app', {}, 'png'), item('gone'), item('two', {}, 'APP')]
  const fm = {
    isUbiquitousItemAtURL(url) {
      const key = url.fileReferenceURL.absoluteString.js
      if (options.uncertain || key === 'unknown') return undefined
      return key === 'placeholder'
    },
    fileExistsAtPath() {
      if (options.absent) return false
      return options.kept || now < 2 || (options.returned && now > 2.1)
    },
    URLsForDirectoryInDomains: () => list([item('net', { local: false }), item('Applications')]),
    contentsOfDirectoryAtURLIncludingPropertiesForKeysOptionsError(parent) {
      if (parent.fileReferenceURL.absoluteString.js !== 'Applications') return list([item('remote')])
      return list(apps)
    }
  }
  const info = {
    get systemUptime() { return now },
    get thermalState() { return options.hot || (options.heating && prepared.length) ? 2 : 0 },
    operatingSystemVersion: { majorVersion: options.release || 26 },
    isLowPowerModeEnabled: !!options.battery
  }
  const descriptor = obj({ respondsToSelector: () => true,
    applyIconAppearanceConfiguration(v) { this.style = v } })
  const image = obj({ instancesRespondToSelector: () => true,
    alloc: { initWithSizeScale(size, scale) { descriptor.size = size; descriptor.scale = scale; return descriptor } } })
  const icon = obj({ instancesRespondToSelector: () => !options.missingAPI,
    alloc: { initWithBundleURL(ref) {
      if (ref.absoluteString.js === 'gone') throw Error('disappeared')
      return obj({ prepareImageForDescriptor(d) {
        prepared.push([ref.absoluteString.js, d.style, d.size, d.scale, d.backgroundStyle])
        now += options.seconds || 0.01
      } })
    } } })
  const $ = {
    NSProcessInfo: { processInfo: info }, NSFileManager: { defaultManager: fm },
    NSThread: { sleepForTimeInterval: (dt) => { now += dt } },
    NSBundle: { bundleWithPath: () => obj({ load: !options.missingFramework }) },
    NSClassFromString: (s) => s === 'ISBundleIcon' ? icon : image,
    NSSelectorFromString: (s) => s,
    NSScreen: { mainScreen: obj({ backingScaleFactor: 2 }) },
    NSWorkspace: { sharedWorkspace: { respondsToSelector: () => true, currentIconAppearanceConfiguration: 'dark' } },
    NSBackgroundStyleEmphasized: 1, CGSizeMake: (w, h) => [w, h],
    NSURLIsDirectoryKey: 'dir', NSURLVolumeIsLocalKey: 'local',
    NSURLIsSymbolicLinkKey: 'link', NSURLIsUbiquitousItemKey: 'cloud'
  }
  script.runInNewContext({ $, ObjC: { import() {} }, Ref: () => [] }, { timeout: 1000 })
  return { prepared, now }
}

assert.deepEqual(trial().prepared, [['one', 'dark', [64, 64], 2, 1], ['two', 'dark', [64, 64], 2, 1]])
assert.deepEqual(trial({ nilKey: true }).prepared, trial().prepared)
assert.deepEqual(trial({ nilKey: true, uncertain: true }).prepared, [])
for (const options of [{ absent: true }, { kept: true }, { returned: true }, { battery: true },
  { hot: true }, { release: 25 }, { release: 27 }, { missingAPI: true }, { missingFramework: true }]) {
  const result = trial(options)
  assert.deepEqual(result.prepared, [])
  assert.ok(result.now <= 15)
}
assert.equal(trial({ many: true }).prepared.length, 96)
assert.equal(trial({ many: true, seconds: 1 }).prepared.length, 4)
assert.equal(trial({ heating: true }).prepared.length, 1)
