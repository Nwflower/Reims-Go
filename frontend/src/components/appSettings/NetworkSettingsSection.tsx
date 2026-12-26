import { Check, CircleAlert } from 'lucide-react'
import React from 'react'
import '../../i18n/domains/settings.gen'
import { I18nKey, t } from '../../i18n'
import {
  CUSTOM_GITHUB_MIRROR_VALUE,
  GITHUB_MIRROR_PRESETS,
  isPresetGitHubMirrorURL,
  isValidGitHubMirrorURL,
  normalizeGitHubMirrorURL,
} from '../../lib/githubMirror'
import type { Config, Locale } from '../../types'
import { Button } from '../../ui/controls'
import { PopupSelect, Switch } from '../../ui/settings'
import { api } from '../../wails'
import { useEndpointConfig } from './useEndpointConfig'

type HostDNSMode = 'system' | 'doh'

const DEFAULT_DOH_URL = 'https://dns.alidns.com/dns-query'
const CUSTOM_DOH_VALUE = '__custom__'

const DOH_PRESETS: ReadonlyArray<{ url: string; labelKey: I18nKey; host: string }> = [
  { url: 'https://dns.alidns.com/dns-query', labelKey: 'hostDNSPresetAliDNS', host: 'dns.alidns.com' },
  { url: 'https://doh.pub/dns-query', labelKey: 'hostDNSPresetDNSPod', host: 'doh.pub' },
  { url: 'https://cloudflare-dns.com/dns-query', labelKey: 'hostDNSPresetCloudflare', host: 'cloudflare-dns.com' },
  { url: 'https://dns.google/dns-query', labelKey: 'hostDNSPresetGoogle', host: 'dns.google' },
]

function normalizeHostDNSMode(mode?: string): HostDNSMode {
  return mode === 'doh' ? 'doh' : 'system'
}

function normalizeDoHURL(url?: string): string {
  const trimmed = url?.trim() ?? ''
  return trimmed || DEFAULT_DOH_URL
}

function isPresetDoHURL(url: string): boolean {
  return DOH_PRESETS.some((p) => p.url === url)
}

function isValidDoHURL(raw: string): boolean {
  const trimmed = raw.trim()
  if (!trimmed.startsWith('https://')) return false
  try {
    const parsed = new URL(trimmed)
    return parsed.protocol === 'https:' && Boolean(parsed.hostname) && !parsed.username && !parsed.password && !parsed.hash
  } catch {
    return false
  }
}

interface Props {
  config: Config
  locale: Locale
  onRefresh: () => void
  onError: (title: string, e: unknown) => void
}

async function loadDNS() {
  const cfg = await api.GetHostDNSConfig()
  return cfg && { mode: normalizeHostDNSMode(cfg.mode), url: normalizeDoHURL(cfg.doh_url) }
}

async function loadMirror() {
  const cfg = await api.GetGitHubMirrorConfig()
  return cfg && { mode: Boolean(cfg.enabled), url: normalizeGitHubMirrorURL(cfg.url) }
}

type TestValues = Record<string, string | number>

const endpoints = {
  dns: {
    presets: DOH_PRESETS, customValue: CUSTOM_DOH_VALUE, title: 'hostDNSDoHTitle', subtitle: 'hostDNSDoHSub',
    custom: 'hostDNSPresetCustom', placeholder: 'hostDNSCustomPlaceholder', invalid: 'hostDNSInvalidURL',
    saved: 'hostDNSSaved', test: 'hostDNSTest', testing: 'hostDNSTesting',
    success: 'hostDNSTestOK', failure: 'hostDNSTestFailed',
  },
  mirror: {
    presets: GITHUB_MIRROR_PRESETS, customValue: CUSTOM_GITHUB_MIRROR_VALUE,
    title: 'githubMirrorEndpointTitle', subtitle: 'githubMirrorEndpointSub', custom: 'githubMirrorPresetCustom',
    placeholder: 'githubMirrorCustomPlaceholder', invalid: 'githubMirrorInvalidURL', saved: 'githubMirrorSaved',
    test: 'githubMirrorTest', testing: 'githubMirrorTesting', success: 'githubMirrorTestOK', failure: 'githubMirrorTestFailed',
  },
} as const

function EndpointConfigRow<M>({ locale, endpoint, kind }: {
  locale: Locale
  endpoint: ReturnType<typeof useEndpointConfig<M, TestValues>>
  kind: keyof typeof endpoints
}) {
  const labels = endpoints[kind]
  const { title, subtitle, presets, customValue } = labels
  const tr = (key: I18nKey, vars?: TestValues) => t(locale, key, vars)
  const { saving, testing, custom, draft, feedback, commit } = endpoint
  const invalid = feedback?.kind === 'invalid'
  const ok = feedback?.kind === 'saved' || feedback?.kind === 'success'
  const message = feedback?.kind === 'success' ? tr(labels.success, feedback.result)
    : feedback?.kind === 'failure' ? tr(labels.failure, { reason: feedback.reason })
    : tr(invalid ? labels.invalid : labels.saved)

  return (
    <div className="row row-stack">
      <div className="row-head">
        <div className="row-main">
          <div className="row-title">{tr(title)}</div>
          <div className="row-sub">{tr(subtitle)}</div>
        </div>
        <div className="row-right">
          <PopupSelect
            label={tr(title)}
            value={endpoint.value}
            onChange={endpoint.select}
            disabled={saving}
            options={[
              ...presets.map((p) => ({ value: p.url, label: tr(p.labelKey), detail: p.host })),
              { value: customValue, label: tr(labels.custom) },
            ]}
          />
          <Button
            busy={testing}
            disabled={saving}
            onMouseDown={kind === 'mirror' ? (e) => e.preventDefault() : undefined}
            onClick={() => void endpoint.test()}
          >
            {tr(testing ? labels.testing : labels.test)}
          </Button>
        </div>
      </div>
      {(custom || feedback) && (
        <div className="host-dns-extra">
          {custom && (
            <div className="host-dns-custom">
              <input
                className="input rg-p-input mono"
                type="url"
                value={draft}
                readOnly={saving}
                spellCheck={false}
                autoComplete="off"
                placeholder={tr(labels.placeholder)}
                aria-label={tr(title)}
                aria-invalid={invalid || undefined}
                onChange={(e) => endpoint.changeDraft(e.target.value)}
                onBlur={() => commit(false)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    commit(true)
                  }
                }}
              />
              <Button
                busy={saving}
                disabled={saving || !draft.trim()}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => commit(true)}
              >
                {tr('save')}
              </Button>
            </div>
          )}
          {feedback && (
            <div className={`host-dns-feedback ${ok ? 'ok-text' : 'danger-text'}`} role={ok ? 'status' : 'alert'}>
              {ok ? <Check size={13} aria-hidden="true" /> : <CircleAlert size={13} aria-hidden="true" />}
              <span className={feedback.kind === 'success' ? 'mono' : undefined}>{message}</span>
            </div>
          )}
        </div>
      )}
    </div>
  )
}

export const NetworkSettingsSection: React.FC<Props> = (props) => (
  <NetworkEditors key={props.config.data_root} {...props} />
)

function NetworkEditors({ config, locale, onRefresh, onError }: Props) {
  const tr = (k: I18nKey) => t(locale, k)
  const handleError = (e: unknown) => onError(tr('failGeneric'), e)
  const dns = useEndpointConfig<HostDNSMode, TestValues>({
    initial: { mode: normalizeHostDNSMode(config.host_dns_mode), url: normalizeDoHURL(config.host_dns_doh_url) },
    load: loadDNS,
    save: ({ mode, url }) => api.SetHostDNSConfig({ mode, doh_url: url }),
    test: async ({ mode, url }) => {
      const res = await api.TestHostDNS({ mode, doh_url: url })
      return {
        domain: res.domain || 'example.com',
        ips: (res.addresses ?? []).slice(0, 2).join(', '),
        ms: res.elapsed_ms ?? 0,
      }
    },
    normalize: normalizeDoHURL,
    valid: isValidDoHURL,
    isPreset: isPresetDoHURL,
    customValue: endpoints.dns.customValue,
    keepCustom: true,
    onRefresh,
    onError: handleError,
  })
  const mirror = useEndpointConfig<boolean, TestValues>({
    initial: { mode: Boolean(config.github_mirror_enabled), url: normalizeGitHubMirrorURL(config.github_mirror_url) },
    load: loadMirror,
    save: ({ mode, url }) => api.SetGitHubMirrorConfig({ enabled: mode, url }),
    test: async ({ url }) => {
      const res = await api.TestGitHubMirror({ enabled: true, url })
      return { host: res.host || url, status: res.status_code ?? 200, ms: res.elapsed_ms ?? 0 }
    },
    normalize: normalizeGitHubMirrorURL,
    valid: isValidGitHubMirrorURL,
    isPreset: isPresetGitHubMirrorURL,
    customValue: endpoints.mirror.customValue,
    onRefresh,
    onError: handleError,
  })

  return (
    <section className="section">
      <div className="section-title">{tr('catNetwork')}</div>
      <div className="list">
        <div className="row">
          <div className="row-main">
            <div className="row-title">{tr('hostDNSModeTitle')}</div>
            <div className="row-sub">{tr(dns.mode === 'doh' ? 'hostDNSModeDoHSub' : 'hostDNSModeSystemSub')}</div>
          </div>
          <div className="row-right">
            <PopupSelect<HostDNSMode>
              label={tr('hostDNSModeTitle')}
              value={dns.mode}
              onChange={dns.changeMode}
              disabled={dns.saving}
              options={[
                { value: 'system', label: tr('hostDNSModeSystem') },
                { value: 'doh', label: tr('hostDNSModeDoH') },
              ]}
            />
          </div>
        </div>
        {dns.mode === 'doh' && <EndpointConfigRow locale={locale} endpoint={dns} kind="dns" />}
        <div className="row">
          <div className="row-main">
            <div className="row-title">{tr('githubMirrorTitle')}</div>
            <div className="row-sub">{tr(mirror.mode ? 'githubMirrorOnSub' : 'githubMirrorOffSub')}</div>
          </div>
          <div className="row-right">
            <Switch
              label={tr('githubMirrorTitle')}
              disabled={mirror.saving}
              checked={mirror.mode}
              onChange={mirror.changeMode}
            />
          </div>
        </div>
        {mirror.mode && <EndpointConfigRow locale={locale} endpoint={mirror} kind="mirror" />}
      </div>
    </section>
  )
}
