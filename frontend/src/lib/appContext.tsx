import { createContext, useContext, type ReactNode } from 'react'
import type { AppState, Locale, Task, VMBusyAction, VMDetail, VMListItem, ViewContribution } from '../types'
import type { ToastInput } from '../ui/toast'
import type { PluginViewRoute } from './pluginViewRouter'
import type { useAppearance } from './useAppearance'
import type { useAppUpdate } from './useAppUpdate'
import type { useCreateVMFlow } from './useCreateVMFlow'
import type { useHostStreams } from './useHostStreams'
import type { usePluginViews } from './usePluginViews'
import type { useUpdateChannel } from './useUpdateChannel'
import type { useVMActions } from './useVMActions'

interface AppContextValue {
  state: AppState | null
  locale: Locale
  appearance: ReturnType<typeof useAppearance>
  selected: string
  selectedVM: VMListItem | undefined
  selectedIsMacOS: boolean
  effectiveState: string
  detail: VMDetail | null
  fixedModeSupported: boolean
  fullscreenHotkey?: string
  displayNames: Record<string, string>
  busyActions: Record<string, VMBusyAction>
  tasks: Task[]
  actions: ReturnType<typeof useVMActions>
  wizard: ReturnType<typeof useCreateVMFlow>
  streams: ReturnType<typeof useHostStreams>
  plugins: ReturnType<typeof usePluginViews>
  update: ReturnType<typeof useAppUpdate>
  channel: ReturnType<typeof useUpdateChannel>
  findVM: (keyOrName: string) => VMListItem | undefined
  setSelected: (id: string) => void
  navigateHost: (target: { page?: string; vm?: string }) => void
  renderPluginView: (route: PluginViewRoute, view: ViewContribution, dialog?: boolean) => ReactNode
  refresh: (reloadDetail?: boolean) => Promise<AppState | null>
  setLang: (locale: Locale) => Promise<void>
  cancelTask: (id: string) => void
  copy: (text: string) => Promise<void>
  typeText: (key: string, driverID: string, name: string, text: string) => void
  pushToast: (toast: ToastInput) => void
  fail: (title: string, error: unknown) => void
}

export const AppContext = createContext<AppContextValue | null>(null)

export function useAppContext() {
  const app = useContext(AppContext)
  if (!app) throw new Error('AppContext provider is missing')
  return app
}
