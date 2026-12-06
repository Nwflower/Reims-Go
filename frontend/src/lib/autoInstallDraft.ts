export interface AutoInstallDraftFields {
  enabled: boolean
  autoInstall: boolean
  installGuestTools: boolean
  fullName: string
  accountName: string
  password: string
  appearance: 'auto' | 'light' | 'dark'
  slaAccepted: boolean
  saveUnlockCredential: boolean
}

export const defaultAutoInstallDraft = (): AutoInstallDraftFields => ({
  enabled: false,
  autoInstall: false,
  installGuestTools: true,
  fullName: 'Reims User',
  accountName: 'reims',
  password: '',
  appearance: 'auto',
  slaAccepted: false,
  saveUnlockCredential: false,
})

const ASCII_PRINTABLE = /^[\x20-\x7E]+$/
const ACCOUNT_NAME_RE = /^[a-z][a-z0-9_-]{0,31}$/

export function validateAutoInstallDraft(d: AutoInstallDraftFields, requireSLA = d.enabled): boolean {
  if (requireSLA && !d.slaAccepted) return false
  if (!d.enabled) return true
  if (!d.slaAccepted) return false
  if (!d.fullName.trim() || !ASCII_PRINTABLE.test(d.fullName.trim())) return false
  if (!ACCOUNT_NAME_RE.test(d.accountName.trim().toLowerCase())) return false
  if (d.password.length < 4 || d.password.length > 256 || !ASCII_PRINTABLE.test(d.password)) return false
  return true
}
