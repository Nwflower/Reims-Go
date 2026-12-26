export function isWindowsRawDevicePath(disk?: string): boolean {
  const path = (disk ?? '').trim().replace(/\//g, '\\')
  return /^\\\\\.\\(physicaldrive|harddisk|volume\{)|^\\\\\?\\(physicaldrive|volume\{)/i.test(path)
}
