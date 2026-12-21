import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { ChartNoAxesColumn, ChevronRight, Download, Radio } from 'lucide-react'
import { directObservations, observationUrl } from '../../api'
import { useI18n } from '../../i18n'
import type { DirectPeer, ObservationReport, ObservationRow, ObservationWindow, RuntimeStatus } from '../../types'
import { Badge } from '../common/Badge'
import { InfoTip } from '../common/InfoTip'
import { Modal } from '../common/Modal'
import { ToggleSwitch } from '../common/ToggleSwitch'

type Peers = NonNullable<RuntimeStatus['direct_peers']>
type PanelProps = { peers: Peers; enabled: boolean; storageError?: boolean }

const windows = [['10m', 'short'], ['48h', 'medium'], ['7d', 'long']] as const
const columns = 'grid grid-cols-2 sm:grid-cols-[minmax(175px,2fr)_repeat(4,minmax(0,1fr))_minmax(52px,0.65fr)] gap-x-2 gap-y-2 items-center'
const pill = 'text-xs font-medium rounded-md px-2.5 py-1.5 transition-colors aria-pressed:bg-white dark:aria-pressed:bg-slate-700 aria-pressed:shadow-sm aria-pressed:text-sys-blue text-label-secondary hover:text-label-primary'
const group = 'inline-flex items-center rounded-lg p-0.5 bg-slate-500/10'
const key = 'cards.observe.'

export function ObservationPanel({ peers, enabled, storageError }: PanelProps) {
  const { t } = useI18n()
  const [open, setOpen] = useState(false)
  return (
    <div className="hairline-t pt-1.5 mt-0.5">
      <button type="button" onClick={() => setOpen(true)} aria-haspopup="dialog"
        className="flex w-full flex-wrap items-center justify-between gap-1.5 py-1 text-xs rounded-md hover:text-sys-blue">
        <span className="flex items-center gap-1.5 font-medium">
          <ChartNoAxesColumn className="w-3.5 h-3.5 text-sys-blue" />
          {t(key + 'title')}
          <Badge dot variant={storageError ? 'amber' : enabled ? 'green' : 'neutral'} className="px-1.5 py-0.5">
            {t(key + (storageError ? 'warning' : enabled ? 'active' : 'paused'))}
          </Badge>
        </span>
        <span className="flex items-center gap-0.5 text-sys-blue">{t(key + 'open')}<ChevronRight className="w-3.5 h-3.5" /></span>
      </button>
      {open && createPortal(<ObservationDialog peers={peers} onClose={() => setOpen(false)} />, document.body)}
    </div>
  )
}

function ObservationDialog({ peers, onClose }: { peers: Peers; onClose: () => void }) {
  const { t } = useI18n()
  const [period, setPeriod] = useState<ObservationWindow>('48h')
  const [report, setReport] = useState<ObservationReport>()
  const [error, setError] = useState('')
  const [saving, setSaving] = useState(false)
  const pending = useRef<AbortController | null>(null)

  useEffect(() => {
    if (saving) return
    const load = async () => {
      if (pending.current) return
      const controller = new AbortController()
      pending.current = controller
      try {
        const next = await directObservations(period, undefined, controller.signal)
        if (controller.signal.aborted) return
        setReport(next)
        setError(prev => prev === 'loadError' ? '' : prev)
      } catch {
        if (!controller.signal.aborted) setError('loadError')
      } finally {
        if (pending.current === controller) pending.current = null
      }
    }
    void load()
    const timer = window.setInterval(load, 10000)
    return () => {
      window.clearInterval(timer)
      pending.current?.abort()
      pending.current = null
    }
  }, [period, saving])

  async function toggle() {
    if (saving || !report) return
    pending.current?.abort()
    setSaving(true)
    try {
      setReport(await directObservations(period, !report.enabled))
      setError('')
    } catch {
      setError('changeError')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal isOpen onClose={onClose} title={t(key + 'title')} subtitle={t(key + 'subtitle')} maxWidth="max-w-3xl">
      <div className="space-y-3 text-xs">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className={group} role="group" aria-label={t(key + 'period')}>
            {windows.map(([value, label]) => (
              <button type="button" key={value} aria-pressed={period === value} disabled={saving} className={pill}
                onClick={() => { if (value !== period) { setReport(undefined); setPeriod(value) } }}>
                {t(key + label)}
              </button>
            ))}
          </div>
          {report && <div className="flex items-center gap-2">
            <span className="text-label-secondary">{t(key + (report.enabled ? 'active' : 'paused'))}</span>
            <ToggleSwitch checked={report.enabled} ariaLabel={t(key + 'toggle')} onChange={toggle} disabled={saving} />
            <a href={observationUrl(period) + '&download=1'} download={`GBF-observations-${period}.json`} title={t(key + 'exportTip')}
              className="ml-1 inline-flex items-center gap-1.5 ui-control rounded-lg px-2.5 py-1.5 font-medium">
              <Download className="h-3.5 w-3.5" />{t(key + 'export')}
            </a>
          </div>}
        </div>
        {error && <p role="alert" className="text-sys-red">{t(key + error)}</p>}
        {!report && !error && <p role="status" className="text-label-secondary">{t(key + 'loading')}</p>}
        {report?.storage_error && <p role="alert" className="text-amber-700 dark:text-amber-400">{t(key + 'storageError')}</p>}
        {report?.truncated && <p className="text-amber-700 dark:text-amber-400">{t(key + 'truncated')}</p>}
        <ObservationDetails report={report} peers={peers} />
      </div>
    </Modal>
  )
}

function recordCount(row: ObservationRow) {
  return row.new_count + row.reused_count + row.failures
}

function canCompare(rows: ObservationRow[]) {
  const seen = new Set<string>()
  return rows.some(r => {
    if (r.reused_count < 5) return false
    const k = r.host + '/' + r.method
    if (seen.has(k)) return true
    seen.add(k)
    return false
  })
}

export function ObservationDetails({ report, peers }: { report?: ObservationReport; peers: Peers }) {
  const { t, language } = useI18n()
  const [game, setGame] = useState(true)
  const [limit, setLimit] = useState(12)
  // Preserve the selected service while a new time window loads.
  if (!report) return null
  const count = (isGame: boolean) => report.rows.reduce((sum, r) => r.game === isGame ? sum + recordCount(r) : sum, 0)
  const latest = (game ? peers.game : peers.assets)[0]
  const rows = report.rows.filter(r => r.game === game)
  const leaders = rows.filter(r => r.preferred).length
  const latestRow = rows.find(r => r.ip === latest?.ip && r.host === latest.host)
  rows.sort((a, b) => Number(b.preferred) - Number(a.preferred) || Number(b === latestRow) - Number(a === latestRow))
  const format = (s: string) => new Date(s).toLocaleString(language, {
    month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false,
  })

  return (
    <>
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className={group}>
          {[true, false].map(isGame => (
            <button key={String(isGame)} type="button" className={pill} aria-pressed={game === isGame}
              onClick={() => { setGame(isGame); setLimit(12) }}>
              {t(isGame ? 'cards.upstream.peerGame' : 'cards.upstream.peerAssets')}
              <span className="ml-1.5 tnum opacity-80">{count(isGame).toLocaleString(language)}</span>
            </button>
          ))}
        </div>
        <span className="text-label-tertiary tnum">{t(key + 'refresh', { time: format(report.generated) })}</span>
      </div>
      {!rows.length ? (
        <div className="py-8 px-3 text-center rounded-xl bg-slate-500/5">
          <Radio className="w-6 h-6 mx-auto text-sys-blue mb-2" />
          <div className="font-semibold text-[13px]">{t(key + 'noSamples')}</div>
          <p className="mt-1.5 text-label-secondary">{t(key + (report.enabled ? 'waiting' : 'resume'))}</p>
        </div>
      ) : (
        <div className="rounded-xl border border-hairline overflow-hidden">
          <div className="flex flex-wrap items-center gap-1.5 text-label-secondary bg-sky-500/[.07] px-3 py-2">
            <ChartNoAxesColumn className="w-4 h-4 text-sys-blue" />
            <span className="font-medium">{t(key + (leaders ? 'withLead' : canCompare(rows) ? 'similar' : 'needMore'), { count: leaders })}</span>
            <InfoTip text={t(key + 'rule')} ariaLabel={t(key + 'rule')} />
          </div>
          <div className={columns + ' hidden sm:grid px-3 py-2 text-right text-label-tertiary font-medium text-[11px]'}>
            {['destination', 'setup', 'cold', 'warm', 'tail', 'failed'].map(label =>
              <span key={label} className="first:text-left">{t(key + label)}</span>)}
          </div>
          {rows.slice(0, limit).map(r =>
            <ObservationEntry key={r.host + r.ip + r.method} row={r} last={format(r.last_seen)} latest={latest} />)}
          {rows.length > limit && (
            <button type="button" className="w-full text-sys-blue py-2 hairline-t" onClick={() => setLimit(n => n + 12)}>
              {t(key + 'more', { count: Math.min(rows.length - limit, 12) })}
            </button>
          )}
        </div>
      )}
      <div className="flex items-center flex-wrap justify-between gap-2 text-[11px] text-label-tertiary">
        {report.since && <span className="tnum">{t(key + 'from', { time: format(report.since) })}</span>}
        <a className="underline underline-offset-2" href="https://db-ip.com/" target="_blank" rel="noopener noreferrer">{t(key + 'estimate')}</a>
      </div>
      <details className="text-label-secondary leading-relaxed">
        <summary className="cursor-pointer font-medium">{t(key + 'notes')}</summary>
        {rows.length > 0 && <p className="mt-1.5">{t(key + 'rule')}</p>}
        {['timing', 'limits', 'privacy'].map(k => <p key={k} className="mt-1.5">{t(key + k)}</p>)}
      </details>
    </>
  )
}

function ObservationEntry({ row, latest, last }: { row: ObservationRow; latest?: DirectPeer; last: string }) {
  const { t } = useI18n()
  const region = row.region === 'HK' ? 'peerHK' : row.region === 'JP' ? 'peerJP' : 'peerUnknown'
  const cell = (label: string, value: number, count?: number) => (
    <div className="text-left sm:text-right tnum">
      <span className="sm:hidden text-[11px] text-label-tertiary mr-2">{t(key + label)}</span>
      <span className={label === 'warm' && value ? 'text-sys-blue font-semibold' : 'font-medium'}>
        {value ? value + ' ms' : '—'}
      </span>
      {count !== undefined && <div className="text-[10.5px] text-label-tertiary">{t(key + 'count', { count })}</div>}
    </div>
  )
  return (
    <div className={columns + ' hairline-t px-3 py-2.5'}>
      <div className="col-span-2 sm:col-span-1 min-w-0 space-y-1">
        <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1">
          <code className="break-all font-semibold select-text">{row.ip}</code>
          <span className="text-label-secondary text-[11px]">{t('cards.upstream.' + region)}</span>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-[10px] text-label-secondary font-mono">{row.method}</span>
          {latest?.ip === row.ip && latest.host === row.host && <Badge variant="blue" className="!px-1.5 !py-0.5">{t(key + 'latest')}</Badge>}
          {row.preferred && <Badge variant="green" className="!px-1.5 !py-0.5">{t(key + 'preferred')}</Badge>}
        </div>
        {!row.game && <div className="text-[10px] text-label-tertiary break-all select-text">{row.host}</div>}
        <div className="text-[10.5px] text-label-tertiary tnum">{last}</div>
      </div>
      {cell('setup', row.setup_ms)}
      {cell('cold', row.new_ms, row.new_count)}
      {cell('warm', row.reused_ms, row.reused_count)}
      {cell('tail', row.reused_p95_ms)}
      <div className="tnum sm:text-right">
        <span className="sm:hidden text-[11px] text-label-tertiary mr-2">{t(key + 'failed')}</span>
        <span className={row.failures ? 'text-amber-700 dark:text-amber-400' : 'text-label-tertiary'}>{row.failures}</span>
      </div>
    </div>
  )
}
