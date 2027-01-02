import { Monitor, Smartphone, Terminal } from 'lucide-react'
import React from 'react'
import { FYRUN_ARM64_DRIVER_ID, type GuestFamily } from '../lib/endpoints'
import { HostIcon } from '../ui/themeVisuals'

const ART_FAMILIES: readonly string[] = ['linux', 'windows', 'android']

/** Keep version artwork for the legacy macOS driver. */
export const hasGuestArt = (family: GuestFamily, driverID?: string): boolean =>
  driverID === FYRUN_ARM64_DRIVER_ID || ART_FAMILIES.includes(family)

const GuestIcon: React.FC<{ family: GuestFamily; size?: number }> = ({ family, size = 15 }) => {
  switch (family) {
    case 'macos':
      return <svg width={size} height={size} viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
        <path d="M12 6c0-2.6 2.1-4.7 4.9-5-.1 2.7-2.1 5-4.9 5ZM12 7.4c-2.2 0-3.5-2-6.6-.5C.3 9.4 2.9 18.1 6.6 22c1.7 1.8 3.2-.2 5.4-.2 2.4 0 3.8 2.1 5.7 0 1.4-1.5 2.5-3.4 3.2-5.4-4.2-1.7-4.4-6.5-.8-8.6C17 4.4 14.3 7.4 12 7.4Z" />
      </svg>
    case 'linux':
      return <HostIcon name="guest-linux"><Terminal size={size} aria-hidden="true" /></HostIcon>
    case 'windows':
      return <HostIcon name="guest-windows"><Monitor size={size} aria-hidden="true" /></HostIcon>
    case 'android':
      return <HostIcon name="guest-android"><Smartphone size={size} aria-hidden="true" /></HostIcon>
    default:
      return null
  }
}

/** The sidebar tile or VM screen picture of a guest, or null when the macOS artwork applies. */
export const GuestArt: React.FC<{ family: GuestFamily; shape: 'tile' | 'screen'; className?: string }> = ({ family, shape, className }) => {
  if (family !== 'macos' && !hasGuestArt(family)) return null
  return (
    <span className={`guest-art guest-art-${shape}${className ? ` ${className}` : ''}`} data-guest-family={family} aria-hidden="true">
      <GuestIcon family={family} size={shape === 'tile' ? 15 : 44} />
    </span>
  )
}
