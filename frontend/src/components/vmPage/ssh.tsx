import * as Alert from '@radix-ui/react-alert-dialog'
import * as Menu from '@radix-ui/react-dropdown-menu'
import { Code2, Copy, FileCode2, Terminal, UserRound } from 'lucide-react'
import React, { useEffect, useState } from 'react'
import { I18nKey, t } from '../../i18n'
import { sshCommand } from '../../lib/format'
import { Locale } from '../../types'
import { api } from '../../wails'
import { Button, IconButton } from '../../ui/controls'
import { ActionMenu } from '../../ui/menu'

interface Options {
  locale: Locale
  driverID: string
  name: string
  /** The remembered user belongs to the macOS connection row; other drivers keep theirs in their endpoints. */
  enabled: boolean
  onToast: (title: string) => void
  onError: (title: string, e: unknown) => void
}

/** The SSH user remembered for the VM (.reims-go-ssh-user) and the actions that use it. */
export function useSSHAccess({ locale, driverID, name, enabled, onToast, onError }: Options) {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [sshUser, setSshUser] = useState('')
  const [sshUserDialog, setSshUserDialog] = useState(false)
  const [sshUserDraft, setSshUserDraft] = useState('')
  useEffect(() => { setSshUserDialog(false) }, [driverID, name])
  useEffect(() => {
    if (!enabled) { setSshUser(''); return }
    let live = true
    api.GetVMSSHUser(driverID, name)
      .then((u) => { if (live) setSshUser(u ?? '') })
      .catch((e) => {
        console.warn('[ssh] GetVMSSHUser failed:', driverID, name, e)
        if (live) setSshUser('')
      })
    return () => { live = false }
  }, [driverID, name, enabled])

  const openSSHTerminal = () => {
    api.OpenSSHTerminal(driverID, name, sshUser).catch((e) => onError(tr('failSSH'), e))
  }
  const writeSSHConfig = () => {
    api.WriteSSHConfig(driverID, name, sshUser)
      .then((alias) => onToast(tr('toastSSHConfigWritten', { alias })))
      .catch((e) => onError(tr('failSSH'), e))
  }
  const openVSCodeSSH = () => {
    api.OpenVSCodeSSH(driverID, name, sshUser).catch((e) => onError(tr('failSSH'), e))
  }
  const saveSSHUser = async () => {
    const next = sshUserDraft.trim()
    setSshUserDialog(false)
    try {
      await api.SetVMSSHUser(driverID, name, next)
      setSshUser(next)
      onToast(tr('toastSSHUserSaved'))
    } catch (e) {
      onError(tr('failSSH'), e)
    }
  }

  return { sshUser, sshUserDialog, setSshUserDialog, sshUserDraft, setSshUserDraft, openSSHTerminal, writeSSHConfig, openVSCodeSSH, saveSSHUser }
}

type SSHAccess = ReturnType<typeof useSSHAccess>

export const SSHRow: React.FC<{ locale: Locale; vmKey: string; port: number; state: SSHAccess; onCopy: (text: string) => void }> = ({ locale, vmKey, port, state, onCopy }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { sshUser, openSSHTerminal, writeSSHConfig, openVSCodeSSH, setSshUserDraft, setSshUserDialog } = state
  const sshText = sshUser ? `ssh -p ${port} ${sshUser}@127.0.0.1` : sshCommand(port)
  return (
    <div className="conn-row">
      <div className="conn-main">
        <span className="conn-title">SSH</span>
      </div>
      <div className="conn-ctrl">
        <div className="ssh-pill">
          <code>{sshText}</code>
          <IconButton small label={tr('copy')} icon={<Copy size={13} />} onClick={() => onCopy(sshText)} />
        </div>
        <Button icon={<Terminal size={13} aria-hidden="true" />} onClick={openSSHTerminal}>
          {tr('sshOpenTerminal')}
        </Button>
        <ActionMenu key={vmKey} locale={locale} label={tr('sshMore')} small>
          <Menu.Item className="menu-item rg-p-menu-item" onSelect={writeSSHConfig}>
            <FileCode2 size={14} /> {tr('sshWriteConfig')}
          </Menu.Item>
          <Menu.Item className="menu-item rg-p-menu-item" onSelect={openVSCodeSSH}>
            <Code2 size={14} /> {tr('sshOpenVSCode')}
          </Menu.Item>
          <Menu.Separator className="menu-sep" />
          <Menu.Item className="menu-item rg-p-menu-item" onSelect={() => { setSshUserDraft(sshUser); setSshUserDialog(true) }}>
            <UserRound size={14} /> {tr('sshSetUser')}
          </Menu.Item>
        </ActionMenu>
      </div>
    </div>
  )
}

/** Asks for the user name the SSH actions sign in with. */
export const SSHUserDialog: React.FC<{ locale: Locale; state: SSHAccess }> = ({ locale, state }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { sshUserDialog, setSshUserDialog, sshUserDraft, setSshUserDraft, saveSSHUser } = state
  if (!sshUserDialog) return null
  return (
    <Alert.Root open onOpenChange={(open) => { if (!open) setSshUserDialog(false) }}>
      <Alert.Portal>
        <Alert.Overlay className="overlay" />
        <Alert.Content className="dialog rg-p-dialog sm" data-tone="neutral">
          <div className="dialog-body">
            <Alert.Title className="dialog-title">{tr('sshUserTitle')}</Alert.Title>
            <Alert.Description className="dialog-desc">{tr('sshUserDesc')}</Alert.Description>
            <div className="field field-spaced">
              <input
                className="input rg-p-input mono"
                value={sshUserDraft}
                spellCheck={false}
                autoComplete="off"
                placeholder={tr('sshUserPlaceholder')}
                autoFocus
                onChange={(e) => setSshUserDraft(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); void saveSSHUser() } }}
              />
            </div>
          </div>
          <div className="dialog-foot">
            <Alert.Cancel asChild><button type="button" className="btn rg-p-button">{tr('cancel')}</button></Alert.Cancel>
            <Alert.Action asChild>
              <button type="button" className="btn rg-p-button btn-primary" onClick={() => void saveSSHUser()}>{tr('save')}</button>
            </Alert.Action>
          </div>
        </Alert.Content>
      </Alert.Portal>
    </Alert.Root>
  )
}
