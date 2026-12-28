import React from 'react'

/**
 * DistroIcon renders a small, recognizable brand tile for a Linux
 * distribution (or Windows) keyed by the backend's canonical os_id.
 * Unknown ids fall back to a generic terminal glyph so the UI never shows an
 * empty slot.
 */
export interface DistroIconProps {
  /** canonical id from the backend (ubuntu, debian, fedora, ...). */
  id?: string
  size?: number
  /** accessibility / tooltip label, e.g. the os_name. */
  title?: string
}

const brand = {
  ubuntu: '#E95420',
  debian: '#A80030',
  fedora: '#294172',
  arch: '#1793D1',
  alpine: '#0D597F',
  centos: '#262577',
  rocky: '#10B981',
  almalinux: '#1E5A9E',
  opensuse: '#73BA25',
  manjaro: '#35BF5C',
  mint: '#86BE43',
  deepin: '#2C9BFF',
  kylin: '#2B6CB0',
  uos: '#E60012',
  windows: '#00A4EF',
  android: '#3DDC84',
  phoenix: '#F25C05',
  ios: '#24242E',
  linux: '#FCC624',
  ventoy: '#2F6FB0',
  generic: '#475569',
}

const logo = (id: string): React.ReactNode => {
  const white = '#fff'
  switch (id) {
    case 'ubuntu':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.ubuntu} />
          <circle cx="12" cy="12" r="6.4" fill="none" stroke={white} strokeWidth="2.1" />
          <circle cx="12" cy="5.6" r="1.7" fill={white} />
          <circle cx="5.8" cy="15.4" r="1.7" fill={white} />
          <circle cx="18.2" cy="15.4" r="1.7" fill={white} />
        </g>
      )
    case 'debian':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.debian} />
          <path d="M7 18c0-3.6 2.6-5.4 5.4-5.4 2.8 0 4.6 1.8 4.6 4.2" fill="none" stroke={white} strokeWidth="2.3" strokeLinecap="round" />
          <path d="M17 6c0 3.6-2.6 5.4-5.4 5.4-2.8 0-4.6-1.8-4.6-4.2" fill="none" stroke={white} strokeWidth="2.3" strokeLinecap="round" />
        </g>
      )
    case 'fedora':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.fedora} />
          <path d="M12 12C10.2 9.8 7.6 9.8 7 12c-.6 2.4 2.9 2.6 5 0 2.2-2.7 4.7-2.7 5.3 0 .7 2.4-2.8 2.6-5.3 0" fill="none" stroke={white} strokeWidth="2.1" strokeLinecap="round" />
        </g>
      )
    case 'arch':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.arch} />
          <path d="M12 5l7 14h-2.2L12 8.6 7.2 19H5z" fill={white} />
        </g>
      )
    case 'alpine':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.alpine} />
          <path d="M5.5 17l4.2-7.5 2.3 4.2 1.3-2.1L17.5 17z" fill={white} />
        </g>
      )
    case 'centos':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill="#fff" />
          <circle cx="12" cy="8.6" r="3.4" fill="#932279" />
          <circle cx="15.4" cy="12" r="3.4" fill="#F0B429" />
          <circle cx="12" cy="15.4" r="3.4" fill="#2B6CB0" />
          <circle cx="8.6" cy="12" r="3.4" fill="#71708A" />
        </g>
      )
    case 'rocky':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.rocky} />
          <path d="M6.5 16.5L12 7l5.5 9.5z" fill={white} />
        </g>
      )
    case 'almalinux':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.almalinux} />
          <path d="M12 6l6 12h-2.2L12 10.2 8.2 18H6z" fill={white} />
        </g>
      )
    case 'opensuse':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.opensuse} />
          <path d="M12 6c3.2 0 5.4 2.2 5.4 5.4 0 2.8-2.4 4.8-5.4 4.8-2.6 0-4.6-1.7-4.6-4.2 0-2.2 1.8-3.6 4-3.6 1.9 0 3.2 1.1 3.2 2.7 0 1.3-1 2.2-2.4 2.2" fill="none" stroke={white} strokeWidth="2.2" strokeLinecap="round" />
        </g>
      )
    case 'manjaro':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.manjaro} />
          <rect x="6.4" y="11" width="2.6" height="7" rx="1.3" fill={white} />
          <rect x="10.7" y="8.4" width="2.6" height="9.6" rx="1.3" fill={white} />
          <rect x="15" y="5.8" width="2.6" height="12.2" rx="1.3" fill={white} />
        </g>
      )
    case 'mint':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.mint} />
          <path d="M12 5c3.9 0 7 3.1 7 7 0 3.9-3.1 7-7 7s-7-3.1-7-7c0-3.9 3.1-7 7-7z" fill={white} />
          <path d="M12 19c0-3.2 0-6.4 0-7" fill="none" stroke={brand.mint} strokeWidth="1.4" strokeLinecap="round" />
        </g>
      )
    case 'deepin':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.deepin} />
          <path d="M12 6c3.2 0 5.4 2.2 5.4 5.4 0 2.8-2.4 4.8-5.4 4.8-2.6 0-4.6-1.7-4.6-4.2 0-2.2 1.8-3.6 4-3.6" fill="none" stroke={white} strokeWidth="2.2" strokeLinecap="round" />
        </g>
      )
    case 'kylin':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.kylin} />
          <path d="M8 6v12M8 12l7-6M8 12l7 6" fill="none" stroke={white} strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" />
        </g>
      )
    case 'uos':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.uos} />
          <path d="M7 7v10M7 7h8a2.5 2.5 0 010 5H7" fill="none" stroke={white} strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" />
        </g>
      )
    case 'windows':
      return (
        <g>
          <rect width="24" height="24" rx="5" fill={brand.windows} />
          <path d="M6.2 8.2h5.2v5.2H6.2zM12.6 8.2h5.2v5.2h-5.2zM6.2 14.6h5.2v5.2H6.2zM12.6 14.6h5.2v5.2h-5.2z" fill={white} />
        </g>
      )
    case 'android':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.android} />
          <path d="M8.2 9.2l-1.3-2.1M15.8 9.2l1.3-2.1" stroke={white} strokeWidth="1.5" strokeLinecap="round" />
          <path d="M7.5 11.4a4.5 4.5 0 019 0v4.2a1.4 1.4 0 01-1.4 1.4H8.9a1.4 1.4 0 01-1.4-1.4z" fill={white} />
          <circle cx="10.2" cy="12.4" r="0.75" fill={brand.android} />
          <circle cx="13.8" cy="12.4" r="0.75" fill={brand.android} />
          <path d="M7.6 13.6H6.9a1.1 1.1 0 00-1.1 1.1v1.7a1.1 1.1 0 001.1 1.1h.7M16.4 13.6h.7a1.1 1.1 0 011.1 1.1v1.7a1.1 1.1 0 01-1.1 1.1h-.7" fill="none" stroke={white} strokeWidth="1.2" strokeLinecap="round" />
        </g>
      )
    case 'phoenix':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.phoenix} />
          <path
            d="M12 4.6c1.5 1.9 2.3 3.8 2.3 5.6 0 1-.3 1.9-.8 2.7 2.4-1.3 4.7-1.6 6.5-.7-1.4 1.5-3.2 2.6-5.3 3.2 1.4 1.1 2 2.6 1.7 4.3-1.6-1-2.8-2.2-4.4-3.6-1.6 1.4-2.8 2.6-4.4 3.6-.3-1.7.3-3.2 1.7-4.3-2.1-.6-3.9-1.7-5.3-3.2 1.8-.9 4.1-.6 6.5.7-.5-.8-.8-1.7-.8-2.7 0-1.8.8-3.7 2.3-5.6z"
            fill={white}
          />
          <circle cx="12" cy="9.6" r="1.1" fill={brand.phoenix} />
        </g>
      )
    case 'ios':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.ios} />
          <path
            d="M12.9 10.1c-.05-1.6 1.3-2.4 1.4-2.45-.77-1.12-1.98-1.27-2.42-1.29-1.05-.1-2.05.61-2.56.61-.51 0-1.37-.6-2.25-.58-1.14.02-2.22.67-2.8.67-.57 0-1.1-.37-1.44-.95-.34-.58-.24-1.5-.24-1.52.15-.11.33-.29.44-.29.11 0 .27.07.42.07.15 0 .3-.07.45-.07.14 0 .3.06.43.06.12 0 .27-.06.42-.06.34 0 .71.21.9.53-.02.01-1.4.86-1.4 2.35 0 1.28.75 2.36 1.84 2.36.95 0 1.63-.61 2.4-.61.77 0 1.37.37 1.82.95.22.31.31.65.31.67-.03.02-1.04-.42-1.04-1.7zM11.4 15.6c-.5 0-.92-.47-.92-.92s.42-.92.92-.92.93.47.93.92-.43.92-.93.92z"
            fill={white}
          />
        </g>
      )
    case 'linux':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.linux} />
          <path d="M12 6.4c-2.6 0-4.4 2-4.4 4.8 0 1.6.5 2.9-.4 4.3-.5.8-.2 1.9.7 2.2 1.1.4 2.7.7 4.1.7s3-.3 4.1-.7c.9-.3 1.2-1.4.7-2.2-.9-1.4-.4-2.7-.4-4.3 0-2.8-1.8-4.8-4.4-4.8z" fill={white} />
          <circle cx="10.3" cy="11.5" r="0.9" fill={brand.linux} />
          <circle cx="13.7" cy="11.5" r="0.9" fill={brand.linux} />
          <path d="M10.8 14.5c.8.7 1.6.7 2.4 0" fill="none" stroke={brand.linux} strokeWidth="1.1" strokeLinecap="round" />
        </g>
      )
    case 'ventoy':
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.ventoy} />
          <path d="M6 6l6 12L18 6" fill="none" stroke={white} strokeWidth="3" strokeLinecap="round" strokeLinejoin="round" />
        </g>
      )
    default:
      return (
        <g>
          <rect width="24" height="24" rx="12" fill={brand.generic} />
          <path d="M6 8l4 2.6L6 13.2" fill="none" stroke={white} strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M12 14.5h6" stroke={white} strokeWidth="2" strokeLinecap="round" />
        </g>
      )
  }
}

export const DistroIcon: React.FC<DistroIconProps> = ({ id, size = 24, title }) => {
  const key = id && id in brand ? id : 'generic'
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      role="img"
      aria-label={title || key}
      style={{ flexShrink: 0, borderRadius: '50%', display: 'block' }}
    >
      {title && <title>{title}</title>}
      {logo(key)}
    </svg>
  )
}
