import { useEffect, useState } from 'react'
import { ChevronDown } from 'lucide-react'
import { useI18n } from '../../i18n'
import { SettingToggleRow } from '../common/ToggleSwitch'
import { InsetPanel } from '../common/Card'
import type { DirectPeer } from '../../types'

type Answers = { ips?: string[]; error?: 'timeout' | 'empty' | 'failed' }
type Pair = { system: Answers; google: Answers }
type Round = { at: string; game: Pair; assets: Pair }
type History = {
  recent: Round[]
  total: number
  changes: number
  regions: Record<string, DirectPeer['region']>
  storage_error: boolean
}
type Props = {
  google: boolean
  probe: boolean
  disabled: boolean
  onChange: (key: 'direct_google_dns' | 'dns_probe', enabled: boolean) => void
}
const key = 'cards.upstream.'

export function DNSPanel({ google, probe, disabled, onChange }: Props) {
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
    <SettingToggleRow label={t(key + 'dnsGoogle')} description={t(key + 'dnsGoogleTip')}
      checked={google} disabled={disabled} onChange={() => onChange('direct_google_dns', !google)} />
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
          <div>{answers(r[host][source])}</div>
        </div>
      )}
    </div>
  )
  return <>
    {history.storage_error && <p role="alert">{t(key + 'dnsStorage')}</p>}
    <p>{t(key + 'dnsStats', { total: history.total, changes: history.changes })}</p>
    {history.recent.map((r, i) => i === 0
      ? <div className="hairline-t pt-2" key={r.at}>
          <time dateTime={r.at} className="tnum font-medium">{fmt.format(new Date(r.at))}</time>
          {row(r)}
        </div>
      : <details className="hairline-t pt-1" key={r.at}>
          <summary className="cursor-pointer tnum">{fmt.format(new Date(r.at))}</summary>
          {row(r)}
        </details>
    )}
    <p className="text-[11px]">{t(key + 'dnsNote')}</p>
  </>
}
