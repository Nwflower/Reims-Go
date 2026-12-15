import type { AutoInstallerProviderView, VMDetail } from '../types'

export interface AutoInstallDraftFields {
  enabled: boolean
  autoInstall: boolean
  installGuestTools: boolean
  fullName: string
  accountName: string
  password: string
  appearance: 'auto' | 'light' | 'dark'
  saveUnlockCredential: boolean
}

type AutoInstallFieldErrorKey =
  | 'autoInstallFullNameErr'
  | 'autoInstallAccountNameErr'
  | 'autoInstallPasswordErr'

interface AutoInstallFieldErrors {
  fullName?: AutoInstallFieldErrorKey
  accountName?: AutoInstallFieldErrorKey
  password?: AutoInstallFieldErrorKey
}

export const defaultAutoInstallDraft = (): AutoInstallDraftFields => ({
  enabled: false,
  autoInstall: true,
  installGuestTools: true,
  fullName: 'Reims User',
  accountName: 'reims',
  password: '',
  appearance: 'auto',
  saveUnlockCredential: false,
})

const ASCII_PRINTABLE = /^[\x20-\x7E]+$/
const ACCOUNT_NAME_RE = /^[a-z][a-z0-9_-]{0,31}$/

export function getAutoInstallFieldErrors(d: AutoInstallDraftFields): AutoInstallFieldErrors {
  if (!d.enabled) return {}
  const errors: AutoInstallFieldErrors = {}
  const fullName = d.fullName.trim()
  if (!fullName || !ASCII_PRINTABLE.test(fullName)) {
    errors.fullName = 'autoInstallFullNameErr'
  }
  const accountName = d.accountName.trim().toLowerCase()
  if (!ACCOUNT_NAME_RE.test(accountName)) {
    errors.accountName = 'autoInstallAccountNameErr'
  }
  if (d.password.length < 4 || d.password.length > 256 || !ASCII_PRINTABLE.test(d.password)) {
    errors.password = 'autoInstallPasswordErr'
  }
  return errors
}

export function validateAutoInstallCredentials(d: AutoInstallDraftFields): boolean {
  const errors = getAutoInstallFieldErrors(d)
  return !errors.fullName && !errors.accountName && !errors.password
}

export function requiresAppleSLAConfirmation(provisionActive: boolean, autoInstallActive: boolean): boolean {
  return provisionActive || autoInstallActive
}

export function isOfflineInstallerPath(path?: string | null): boolean {
  const lower = (path ?? '').trim().toLowerCase()
  return lower.includes('offline-installer') && !lower.endsWith('.dmg')
}

export function supportsOfflineProvisioningSource(sourceMode?: string, installerPath?: string): boolean {
  if (sourceMode === 'offline') return true
  if (sourceMode === 'installer') return isOfflineInstallerPath(installerPath)
  return false
}

export function supportsAutoInstallerForSource(
  provider: Pick<AutoInstallerProviderView, 'requires_offline_installer'> | undefined,
  sourceMode?: string,
  installerPath?: string,
): boolean {
  if (!provider) return false
  if (provider.requires_offline_installer) {
    return supportsOfflineProvisioningSource(sourceMode, installerPath)
  }
  return sourceMode === 'offline' || sourceMode === 'installer' || sourceMode === 'apple'
}

export function supportsAutoInstallerForVM(
  provider: Pick<AutoInstallerProviderView, 'requires_offline_installer'> | undefined,
  detail: Pick<VMDetail, 'has_installer' | 'installer_path'> | null | undefined,
  hasActiveSession: boolean,
): boolean {
  if (!provider) return false
  if (hasActiveSession) return true
  if (!provider.requires_offline_installer) return true
  return !!detail?.has_installer && isOfflineInstallerPath(detail.installer_path)
}
