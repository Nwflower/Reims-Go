import { buildTitleMenus, MENU_IDS, type MenuCommand, type TitleMenuState } from '../lib/titleMenu'

type NativeRow = { label?: string; command?: MenuCommand; checked?: boolean; key?: string }
export type MenuClick = { scope: string; command: MenuCommand }

export interface NativeMenuState {
  workspaceReady: boolean
  dialogOpen: boolean
  selectedVMKey?: string
  vmSettingsReady: boolean
}

export function buildNativeMenu(props: TitleMenuState, state: NativeMenuState, fullscreen?: boolean) {
  const menus = buildTitleMenus(props, fullscreen)
  const commands = new Set<MenuCommand>()
  const groups = MENU_IDS.map((id) => ({
    label: menus[id].label,
    rows: menus[id].rows.map((row): NativeRow => {
      if (row.kind === 'separator') return {}
      if (row.kind === 'label') return { label: row.label }
      const alwaysAvailable = row.command === 'website' || row.command === 'docs' || row.command === 'project' || row.command === 'report'
      const enabled = !state.dialogOpen && (state.workspaceReady || alwaysAvailable) && !row.disabled
        && (row.command !== 'vmSettings' || state.vmSettingsReady)
      if (enabled) commands.add(row.command)
      return { label: row.label, command: enabled ? row.command : undefined, checked: row.checked, key: row.macKey }
    }),
  }))
  return { groups, commands, scope: state.selectedVMKey ?? '' }
}

export function resolveMenuClick(entry: MenuClick, scope: string, commands: ReadonlySet<MenuCommand>): MenuCommand | undefined {
  if (!commands.has(entry.command)) return undefined
  if ((entry.command.startsWith('vm:') || entry.command === 'vmSettings') && entry.scope !== scope) return undefined
  return entry.command
}
