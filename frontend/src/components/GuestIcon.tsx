import { Monitor, Smartphone, Terminal } from 'lucide-react'
import React from 'react'
import { GuestFamily } from '../lib/endpoints'
import { HostIcon } from '../ui/themeVisuals'

const ART_FAMILIES: readonly string[] = ['linux', 'windows', 'android']

/** Whether a family has its own picture here (macOS and unknown families do not). */
export const hasGuestArt = (family: GuestFamily): boolean => ART_FAMILIES.includes(family)

/**
 * A non-macOS guest's icon, replaceable by themes through the guest-* icon
 * names. macOS keeps its version artwork (VersionArt), so this returns null
 * for it and for an unknown family and the caller falls back to that artwork.
 */
const GuestIcon: React.FC<{ family: GuestFamily; size?: number }> = ({ family, size = 15 }) => {
  switch (family) {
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
  if (!hasGuestArt(family)) return null
  return (
    <span className={`guest-art guest-art-${shape}${className ? ` ${className}` : ''}`} data-guest-family={family} aria-hidden="true">
      <GuestIcon family={family} size={shape === 'tile' ? 15 : 44} />
    </span>
  )
}
