import React, { useState } from 'react'
import { FolderOpen } from 'lucide-react'
import '../i18n/domains/plugins.gen'
import '../i18n/domains/settings.gen'
import { locText, parseAppError, t } from '../i18n'
import { Locale, SettingProperty, SettingsSchema } from '../types'
import { Button } from '../ui/controls'
import { NumberField, PopupSelect, Segmented, SetGroup, SetRow, Switch } from '../ui/settings'
import { api } from '../wails'

interface Props {
  locale: Locale
  schema: SettingsSchema
  values: Record<string, unknown>
  scopeFilter?: 'app' | 'vm'
  groupFilter?: string
  onChange: (next: Record<string, unknown>, patch: Record<string, unknown>) => void
  hideGroupHeader?: boolean
  pathFields?: Readonly<Record<string, string | true>>
  hideFields?: readonly string[]
  disabled?: boolean
  /** Only the trusted driver's create form supplies a native file picker. */
  filePicker?: { supports: (prop: SettingProperty) => boolean; pick: (label: string) => Promise<string> }
}

const SECRET_MASK = '••••••••'
const FORBIDDEN_KEYS = new Set(['__proto__', 'constructor', 'prototype'])

/** Lazy-loaded JSON Schema form renderer supporting x-secret, x-effect, and x-scope. */
export const SchemaForm: React.FC<Props> = ({
  locale, schema, values, scopeFilter, groupFilter, onChange, hideGroupHeader, hideFields, pathFields, disabled, filePicker,
}) => {
  const [picking, setPicking] = useState('')
  const [pickError, setPickError] = useState<{ key: string; text: string } | null>(null)
  const propsMap = schema.properties ?? {}
  const keys = (schema['x-order'] && schema['x-order'].length > 0
    ? schema['x-order'].filter((k) => !FORBIDDEN_KEYS.has(k) && Object.prototype.hasOwnProperty.call(propsMap, k))
    : Object.keys(propsMap).filter((k) => !FORBIDDEN_KEYS.has(k))
  ).filter((k) => {
    if (hideFields?.includes(k)) return false
    const prop = propsMap[k]
    const effScope = prop['x-scope'] || schema['x-scope'] || 'app'
    const effGroup = prop['x-group'] || schema['x-group'] || ''
    if (scopeFilter && effScope !== scopeFilter && effScope !== 'both') return false
    if (groupFilter && effGroup !== groupFilter) return false
    return true
  })

  if (keys.length === 0) return null

  const setKey = (k: string, v: unknown) => {
    const next: Record<string, unknown> = {}
    for (const [ek, ev] of Object.entries(values)) {
      if (propsMap[ek]?.['x-secret'] && ev === SECRET_MASK) continue
      next[ek] = ev
    }
    next[k] = v
    onChange(next, { [k]: v })
  }

  const effectBadge = (prop: SettingProperty) => {
    const eff = prop['x-effect']
    if (!eff) return null
    const label = t(locale, eff === 'immediate' ? 'effectImmediate' : 'effectNextStart')
    return <span className={`badge rg-p-badge ${eff === 'immediate' ? 'badge-ok' : ''}`}>{label}</span>
  }

  const isWideEnum = (prop: SettingProperty) => {
    if (!prop.enum || prop.enum.length === 0 || prop.enum.length > 3) return false
    const labels = prop.enum.map((val, idx) => locText(prop['x-enumLabels']?.[idx], locale, val))
    return labels.reduce((sum, s) => sum + s.length, 0) > 20 || labels.some((s) => s.length > 10)
  }

  const renderControl = (k: string, prop: SettingProperty, wide = false) => {
    const cur = values[k] ?? prop.default
    const label = locText(prop.title, locale, k)

    if (prop.type === 'boolean') {
      return (
        <Switch
          label={label}
          checked={Boolean(cur)}
          onChange={(checked) => setKey(k, checked)}
        />
      )
    }

    if (prop.enum && prop.enum.length > 0) {
      const options = prop.enum.map((val, idx) => ({
        value: val,
        label: locText(prop['x-enumLabels']?.[idx], locale, val),
      }))
      if (options.length <= 3) {
        return (
          <Segmented
            label={label}
            value={String(cur ?? prop.enum[0])}
            options={options}
            wide={wide}
            onChange={(val) => setKey(k, val)}
          />
        )
      }
      return (
        <PopupSelect
          label={label}
          value={String(cur ?? prop.enum[0])}
          options={options}
          onChange={(val) => setKey(k, val)}
        />
      )
    }

    if (prop.type === 'integer' || prop.type === 'number') {
      const numVal = Number(cur ?? 0)
      return (
        <NumberField
          label={label}
          value={Number.isFinite(numVal) ? numVal : 0}
          min={prop.minimum ?? 0}
          max={prop.maximum ?? 65535}
          step={prop.type === 'number' ? 0.1 : 1}
          onChange={(n) => setKey(k, n)}
        />
      )
    }

    if (prop['x-secret']) {
      const isMasked = cur === SECRET_MASK
      const hasSecret = isMasked || String(cur ?? '') !== ''
      return (
        <div className="input-group">
          <input
            key={`${k}:${hasSecret ? 'present' : 'empty'}`}
            type="password"
            className="input rg-p-input"
            aria-label={label}
            autoComplete="new-password"
            placeholder={isMasked ? SECRET_MASK : undefined}
            defaultValue={isMasked ? '' : String(cur ?? '')}
            onBlur={(e) => {
              const next = e.currentTarget.value
              if (next !== (isMasked ? '' : String(cur ?? ''))) setKey(k, next)
            }}
          />
          {hasSecret && (
            <button type="button" className="btn rg-p-button btn-ghost" onClick={() => setKey(k, '')}>
              {t(locale, 'pluginClearSecret')}
            </button>
          )}
        </div>
      )
    }

    const textInput = (
      <input
        type="text"
        className="input rg-p-input"
        aria-label={label}
        value={String(cur ?? '')}
        onChange={(e) => setKey(k, e.target.value)}
      />
    )
    const pathField = pathFields?.[k]
    if (pathField === undefined && !filePicker?.supports(prop)) return textInput
    return (
      <div className="input-group">
        {textInput}
        <Button icon={<FolderOpen size={14} />} busy={picking === k} disabled={!!picking} onClick={async () => {
          setPicking(k)
          setPickError(null)
          try {
            const path = pathField === true ? await api.PickDirectory(label)
              : typeof pathField === 'string' ? await api.PickFile(label, pathField)
              : await filePicker!.pick(label)
            if (path) setKey(k, path)
          } catch (e) {
            setPickError({ key: k, text: parseAppError(e).summary })
          } finally {
            setPicking('')
          }
        }}>{t(locale, 'choose')}</Button>
      </div>
    )
  }

  const rows = keys.map((k) => {
    const prop = propsMap[k]
    const title = locText(prop.title, locale, k)
    const desc = locText(prop.description, locale)
    const badge = effectBadge(prop)
    const wide = isWideEnum(prop)
    const node = renderControl(k, prop, wide)
    return (
      <SetRow
        key={k}
        title={title}
        disabled={disabled}
        error={pickError?.key === k ? pickError.text : undefined}
        desc={badge || desc ? <span className="hstack">{badge}{desc ? <span>{desc}</span> : null}</span> : undefined}
        control={wide ? undefined : node}
        block={wide ? node : undefined}
      />
    )
  })

  if (hideGroupHeader) return <>{rows}</>
  return (
    <SetGroup title={locText(schema.title, locale, t(locale, 'pluginSettings'))}>
      {rows}
    </SetGroup>
  )
}
