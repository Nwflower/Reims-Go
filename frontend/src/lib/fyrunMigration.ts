import { parseAppError } from '../i18n'
import type { MigrationBlocker } from '../types'
import { api } from '../wails'

const MACOS_GUEST_PLUGIN_ID = 'builtin.guest.macos'

type FyRunOpenCoreMigrationState = 'ready' | 'needs_upgrade' | 'custom_efi' | 'invalid'

interface FyRunDiskMigrationCheck {
  path: string
  format?: string
  compatible: boolean
  valid: boolean
  incompatible_zstd?: boolean
  failure?: string
  backing_file?: string
  snapshot_count?: number
  errors?: string[]
}

export interface FyRunMigrationReport {
  vm_dir: string
  ready: boolean
  can_migrate: boolean
  blockers?: MigrationBlocker[]
  actions?: string[]
  fyrun_running?: boolean
  active_qemu_pid?: number
  legacy_suspend?: boolean
  legacy_suspend_formats?: string[]
  mid_install_sata?: boolean
  storage_bus?: string
  needs_storage_bus_nvme?: boolean
  disk: FyRunDiskMigrationCheck
  opencore_path?: string
  opencore_backup_path?: string
  opencore_backup_exists?: boolean
  opencore_state: FyRunOpenCoreMigrationState
}

interface FyRunMigrateOptions {
  discardLegacySuspend: boolean
  upgradeNVMe: boolean
}

const MIGRATION_ERROR_PATTERNS = [
  'VM migration to FyRun is blocked',
  'migrate to NVMe and VirtualSMC OpenCore',
  'upgrade_opencore_virtualsmc',
  'upgrade_storage_bus_nvme',
  'resolve the QEMU suspend state before starting FyRun',
  'stop legacy QEMU and resolve its suspend state first',
  'custom EFI detected, restore standard OpenCore before starting FyRun',
]

/** Detects StartVM failures caused by a missing or incomplete FyRun macOS runtime. */
export function isFyRunRuntimeMissingError(err: unknown): boolean {
  const parsed = parseAppError(err)
  if (parsed.code === 'E_FYRUN_RUNTIME_MISSING') return true
  const raw = err instanceof Error ? err.message : String(err ?? '')
  const text = `${parsed.summary}\n${raw}`.toLowerCase()
  return text.includes('fyrun x86-macos-q35') || text.includes('install the fyrun macos runtime')
}

/** Detects StartVM failures caused by an unmigrated legacy macOS VM under FyRun. */
export function isFyRunMigrationBlockedError(err: unknown): boolean {
  const parsed = parseAppError(err)
  const raw = err instanceof Error ? err.message : String(err ?? '')
  const text = `${parsed.summary}\n${raw}`.toLowerCase()
  return MIGRATION_ERROR_PATTERNS.some((p) => text.includes(p.toLowerCase()))
}

/** Reports whether the migration report still requires any mutation before FyRun launch. */
export function fyRunMigrationNeedsAction(report: FyRunMigrationReport): boolean {
  return Boolean(
    !report.ready
    || report.legacy_suspend
    || report.needs_storage_bus_nvme
    || report.opencore_state !== 'ready',
  )
}

/**
 * Mirrors backend FyRunMigrator.Migrate fail-closed validation so the GUI only
 * enables submission when all blockers are satisfied or explicitly confirmed.
 */
export function canExecuteFyRunMigration(
  report: FyRunMigrationReport | null,
  opts: FyRunMigrateOptions,
): boolean {
  if (!report || !fyRunMigrationNeedsAction(report)) return false
  const blockers = report.blockers ?? []
  for (const b of blockers) {
    if (b.code === 'legacy_suspend') {
      if (!opts.discardLegacySuspend) return false
      continue
    }
    return false
  }
  if (report.legacy_suspend && !opts.discardLegacySuspend) return false
  if (report.mid_install_sata) return false
  if (report.opencore_state === 'custom_efi' || report.opencore_state === 'invalid') return false
  if (!report.disk?.compatible || !report.disk?.valid) return false
  if (report.needs_storage_bus_nvme && !opts.upgradeNVMe) return false
  return true
}

export async function preflightFyRunMigration(name: string): Promise<FyRunMigrationReport> {
  const res = await api.InvokePluginCommand(MACOS_GUEST_PLUGIN_ID, 'fyrun.preflight', { name })
  return res as FyRunMigrationReport
}

export async function migrateVMToFyRun(name: string, opts: FyRunMigrateOptions): Promise<void> {
  await api.InvokePluginCommand(MACOS_GUEST_PLUGIN_ID, 'fyrun.migrate', {
    name,
    discard_legacy_suspend: opts.discardLegacySuspend,
    upgrade_nvme: opts.upgradeNVMe,
  })
}

export async function rollbackFyRunMigration(name: string): Promise<void> {
  await api.InvokePluginCommand(MACOS_GUEST_PLUGIN_ID, 'fyrun.rollback', { name })
}
