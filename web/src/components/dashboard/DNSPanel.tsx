import { useEffect, useState } from 'react'
import { ChevronDown } from 'lucide-react'
import { useI18n } from '../../i18n'
import { SettingToggleRow } from '../common/ToggleSwitch'
import { InsetPanel } from '../common/Card'
import { DirectDNSSettings, type DNSSettings } from './DirectDNSSettings'
import type { DirectPeer } from '../../types'

type Answers = { ips?: string[]; error?: 'timeout' | 'empty' | 'failed'; lookup_ms?: number; retried?: boolean }
type Pair = { system: Answers; google: Answers }
type Round = { at: string; game: Pair; assets: Pair; google_ipv4?: boolean }
type Counts = { total: number; timeout: number; retried: number; recovered: number }
type History = {
  legacy?: Counts
  ipv4?: Counts
  connections?: { specified?: number; total: number; google: number; fallback: number; retried: number; tcp_ms: number; tls_ms: number }
  recent: Round[]
  total: number
  changes: number
  regions: Record<string, DirectPeer['region']>
  storage_error: boolean
}
type Props = {
  google?: boolean
  server?: string
  ipv4Only?: boolean
  onSave?: (patch: DNSSettings) => void
  probe: boolean
  disabled: boolean
  onChange: (key: 'dns_probe', enabled: boolean) => void
}
const key = 'cards.upstream.'

export function DNSPanel({ google = false, server = google ? '8.8.8.8' : '', ipv4Only = google, onSave, probe, disabled, onChange }: Props) {
  const { t } = useI18n()
  const [open, setOpen] = useState(false)
  const [refresh, setRefresh] = useState(0)
  const [history, setHistory] = useState<History>()
  const [error, setError] = useState(false)
  useEffect(() => {
    if (!open) return
    const controller = new AbortController()
    async function read() {
      try {
        const res = await fetch('/api/direct/dns', { signal: controller.signal })
        if (!res.ok) throw new Error()
        const data = await res.json()
        if (!controller.signal.aborted) {
          setHistory(data)
          setError(false)
        }
      } catch {
        if (!controller.signal.aborted) setError(true)
      }
    }
    read()
    const timer = probe ? window.setTimeout(read, 2000) : undefined
    const interval = probe ? window.setInterval(read, 300000) : undefined
    return () => {
      controller.abort()
      clearTimeout(timer)
      clearInterval(interval)
    }
  }, [open, probe, refresh])

  return <>
    <DirectDNSSettings key={server + '/' + ipv4Only} server={server} ipv4Only={ipv4Only}
      disabled={disabled || !onSave} onSave={patch => onSave?.(patch)} />
    <SettingToggleRow label={t(key + 'dnsProbe')} description={t(key + 'dnsProbeTip')}
      checked={probe} disabled={disabled} onChange={() => onChange('dns_probe', !probe)}>
      <button type="button" className="flex items-center gap-1 text-xs text-sys-blue py-1"
        aria-expanded={open} onClick={() => setOpen(!open)}>
        {t(key + 'dnsView')}<ChevronDown aria-hidden size={14} className={open ? 'rotate-180' : ''} />
      </button>
      {open && <InsetPanel className="space-y-2 text-xs text-label-secondary leading-relaxed">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <a href="https://db-ip.com/" target="_blank" rel="noopener noreferrer" className="underline">
            {t(key + 'peerLocation')} · DB-IP
          </a>
          <button type="button" className="text-sys-blue" onClick={() => setRefresh(v => v + 1)}>{t(key + 'dnsRefresh')}</button>
        </div>
        {error ? <p role="alert">{t(key + 'dnsReadError')}</p> : history
          ? <DNSResults history={history} /> : <p>{t('common.loading')}</p>}
      </InsetPanel>}
    </SettingToggleRow>
  </>
}

export function DNSResults({ history }: { history: History }) {
  const { t, language } = useI18n()
  const { legacy, ipv4, connections } = history
  const fmt = new Intl.DateTimeFormat(language === 'zh' ? 'zh-CN' : language === 'ja' ? 'ja-JP' : 'en-US',
    { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' })
  const answers = (data: Answers) => data.error
    ? <span className="text-sys-amber">{t(key + 'dns_' + data.error)}</span>
    : data.ips?.map(ip => (
      <div key={ip} className="flex flex-wrap gap-x-2 items-baseline">
        <code className="break-all select-text text-label-primary">{ip}</code>
        <span className="text-[11px]">{t(key + 'peer' + (history.regions[ip] || 'Unknown'))}</span>
      </div>
    ))
  const row = (r: Round) => (['game', 'assets'] as const).map(host =>
    <div key={host} className="space-y-1 mt-2">
      <div className="font-medium text-label-primary">{t(key + (host === 'game' ? 'peerGame' : 'peerAssets'))}</div>
      {(['system', 'google'] as const).map(source =>
        <div className="grid grid-cols-[auto_minmax(0,1fr)] gap-2" key={source}>
          <span className="w-14">{source === 'system' ? t(key + 'dnsSystem') : 'Google'}</span>
          <div>
            {answers(r[host][source])}
            {r[host][source].lookup_ms != null && <div className="tnum text-[11px]">
              {r[host][source].lookup_ms} ms{r[host][source].retried && ' · ' + t(key + 'dnsRetried')}
            </div>}
          </div>
        </div>
      )}
    </div>
  )
  return <>
    {history.storage_error && <p role="alert">{t(key + 'dnsStorage')}</p>}
    <p>{t(key + 'dnsStats', { total: history.total, changes: history.changes })}</p>
    {ipv4 && ipv4.total > 0 && <div className="space-y-1 tnum">
      <p className="font-medium text-label-primary">{t(key + 'dnsV4Rate', ipv4)}</p>
      <p>{t(key + 'dnsRetryStats', ipv4)}</p>
    </div>}
    {legacy && legacy.total > 0 && <p className="tnum">{t(key + 'dnsOldRate', legacy)}</p>}
    {connections && connections.total > 0 && <div className="hairline-t pt-2 space-y-1 tnum">
      <p className="font-medium text-label-primary">{t(key + 'dnsConnections', { ...connections, specified: connections.specified ?? connections.google })}</p>
      <p>{t(key + 'dnsTimes', { tcp: connections.tcp_ms, tls: connections.tls_ms || '—' })}</p>
    </div>}
    {history.recent.map((r, i) => i === 0
      ? <div className="hairline-t pt-2" key={r.at}>
          <time dateTime={r.at} className="tnum font-medium">{fmt.format(new Date(r.at))} · Google {r.google_ipv4 ? 'IPv4' : 'IPv4 + IPv6'}</time>
          {row(r)}
        </div>
      : <details className="hairline-t pt-1" key={r.at}>
          <summary className="cursor-pointer tnum">{fmt.format(new Date(r.at))} · Google {r.google_ipv4 ? 'IPv4' : 'IPv4 + IPv6'}</summary>
          {row(r)}
        </details>
    )}
    <p className="text-[11px]">{t(key + 'dnsNote')}</p>
  </>
}
