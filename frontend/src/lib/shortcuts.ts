// Application shortcuts follow the renderer's keyboard conventions. Guest
// key injection and the Windows system-wide fullscreen hook are independent.
const macKeyboard = typeof navigator !== 'undefined' && navigator.platform.startsWith('Mac')

export function shortcut(key: string, mac = macKeyboard): string {
  return mac ? '⌘' + (key === 'Enter' ? '↩' : key) : 'Ctrl+' + key
}

export function isShortcut(event: KeyboardEvent, mac = macKeyboard): boolean {
  if (event.defaultPrevented || event.isComposing || event.repeat || event.shiftKey || event.altKey) return false
  return mac ? !!event.metaKey && !event.ctrlKey : !!event.ctrlKey && !event.metaKey
}
