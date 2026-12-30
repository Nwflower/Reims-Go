// IconServices owns all cache data. Ask it for the same local bundle
// representations Finder would request, only after a login-time reset.
ObjC.import('AppKit')
ObjC.import('CoreGraphics')

function available(value) {
    return value && !value.isNil()
}

function flag(url, key) {
    const result = Ref()
    if (!url.getResourceValueForKeyError(result, key, undefined) || !available(result[0])) return undefined
    return result[0].js
}

function localDirectory(fm, url) {
    // On Tahoe a local bundle can return nil for NSURLIsUbiquitousItemKey.
    // Require an explicit answer from the file manager before reading it.
    return url.isFileURL && flag(url, $.NSURLIsSymbolicLinkKey) === false &&
        flag(url, $.NSURLIsDirectoryKey) === true && flag(url, $.NSURLVolumeIsLocalKey) === true &&
        flag(url, $.NSURLIsUbiquitousItemKey) !== true && fm.isUbiquitousItemAtURL(url) === false
}

function canPrepare(process) {
    return !process.isLowPowerModeEnabled && Number(process.thermalState) < 2
}

function resetObserved(fm, process) {
    const marker = '/Library/Caches/com.apple.iconservices.store/store-info.plist'
    if (!fm.fileExistsAtPath(marker)) return false
    const until = process.systemUptime + 15
    while (process.systemUptime < until && canPrepare(process)) {
        $.NSThread.sleepForTimeInterval(0.25)
        if (!fm.fileExistsAtPath(marker)) {
            $.NSThread.sleepForTimeInterval(0.35)
            return !fm.fileExistsAtPath(marker)
        }
    }
    return false
}

function requestIcons(fm, process, iconClass, descriptor) {
    const seen = new Set()
    const domains = $.NSLocalDomainMask | $.NSSystemDomainMask | $.NSUserDomainMask
    const directories = fm.URLsForDirectoryInDomains($.NSApplicationDirectory, domains)
    const keys = [$.NSURLIsDirectoryKey, $.NSURLIsSymbolicLinkKey, $.NSURLVolumeIsLocalKey, $.NSURLIsUbiquitousItemKey]
    const until = process.systemUptime + 4
    for (let i = 0; i < directories.count; i++) {
        if (process.systemUptime >= until || !canPrepare(process)) return
        const parent = directories.objectAtIndex(i)
        if (!localDirectory(fm, parent)) continue
        const files = fm.contentsOfDirectoryAtURLIncludingPropertiesForKeysOptionsError(
            parent, keys, $.NSDirectoryEnumerationSkipsHiddenFiles, undefined)
        if (!available(files)) continue
        for (let j = 0; j < files.count; j++) {
            if (process.systemUptime >= until || seen.size >= 96 || !canPrepare(process)) return
            try {
                const url = files.objectAtIndex(j)
                if (url.pathExtension.js.toLowerCase() !== 'app' || !localDirectory(fm, url)) continue
                // A path URL and a file reference can yield different cache entries.
                const ref = url.fileReferenceURL
                if (!available(ref)) continue
                const key = ref.absoluteString.js
                if (seen.has(key)) continue
                seen.add(key)
                const icon = iconClass.alloc.initWithBundleURL(ref)
                if (available(icon)) icon.prepareImageForDescriptor(descriptor)
            } catch (_) {
                // A bundle can disappear between enumeration and lookup.
                continue
            }
        }
    }
}

function run() {
    try {
        const process = $.NSProcessInfo.processInfo
        if (Number(process.operatingSystemVersion.majorVersion) !== 26 || !canPrepare(process)) return
        const fm = $.NSFileManager.defaultManager
        if (!resetObserved(fm, process) || !canPrepare(process)) return
        const framework = $.NSBundle.bundleWithPath('/System/Library/PrivateFrameworks/IconServices.framework')
        if (!available(framework) || !framework.load) return
        const icon = $.NSClassFromString('ISBundleIcon')
        const image = $.NSClassFromString('ISImageDescriptor')
        if (!available(icon) || !available(image) ||
            !icon.instancesRespondToSelector($.NSSelectorFromString('initWithBundleURL:')) ||
            !icon.instancesRespondToSelector($.NSSelectorFromString('prepareImageForDescriptor:')) ||
            !image.instancesRespondToSelector($.NSSelectorFromString('initWithSize:scale:'))) return
        const screen = $.NSScreen.mainScreen
        if (!available(screen)) return
        const descriptor = image.alloc.initWithSizeScale($.CGSizeMake(64, 64), screen.backingScaleFactor)
        const workspace = $.NSWorkspace.sharedWorkspace
        if (!available(descriptor) || !workspace.respondsToSelector($.NSSelectorFromString('currentIconAppearanceConfiguration')) ||
            !descriptor.respondsToSelector($.NSSelectorFromString('applyIconAppearanceConfiguration:')) ||
            !descriptor.respondsToSelector($.NSSelectorFromString('setBackgroundStyle:'))) return
        descriptor.backgroundStyle = $.NSBackgroundStyleEmphasized
        descriptor.applyIconAppearanceConfiguration(workspace.currentIconAppearanceConfiguration)
        requestIcons(fm, process, icon, descriptor)
    } catch (_) {
        // Private API availability varies. Leave normal on-demand rendering intact.
        return
    }
}
