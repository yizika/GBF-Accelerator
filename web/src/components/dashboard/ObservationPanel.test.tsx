import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { directObservations, observationUrl } from '../../api'
import { I18nProvider } from '../../i18n'
import type { ObservationReport, ObservationRow } from '../../types'
import { DirectPeers } from './DirectPeers'
import { ObservationDetails } from './ObservationPanel'

const timestamp = '2026-12-21T12:00:00Z'
const first: ObservationRow = {
  game: true, host: 'game.granbluefantasy.jp', ip: '192.0.2.1', region: 'HK', last_seen: timestamp,
  method: 'GET', new_count: 2, setup_ms: 100, new_ms: 240, reused_count: 8,
  reused_ms: 122, reused_p95_ms: 250, failures: 1, preferred: false,
}
const second: ObservationRow = { ...first, ip: '2001:db8::2', region: 'JP', preferred: true,
  failures: 0, reused_ms: 80, reused_p95_ms: 126 }
const peers = { game: [first], assets: [] }
const report: ObservationReport = { enabled: true, storage_error: false, truncated: false,
  generated: timestamp, since: timestamp, minutes: 2880, rows: [first, second] }

describe('direct observation panel', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('distinguishes active, paused and failed persistence', () => {
    expect(renderToStaticMarkup(<DirectPeers peers={peers} observing />)).toContain('记录中')
    expect(renderToStaticMarkup(<DirectPeers peers={peers} observing={false} />)).toContain('已暂停')
    expect(renderToStaticMarkup(<DirectPeers peers={peers} observing storageError />)).toContain('保存异常')
  })

  it('does not infer a winner for sparse, empty or unlike samples', () => {
    const empty = renderToStaticMarkup(<ObservationDetails peers={peers} report={{...report, rows: []}} />)
    expect(empty).toContain('这个时段还没有可比较的记录')
    expect(empty).not.toContain('历史领先')
    const single = renderToStaticMarkup(<ObservationDetails peers={peers}
      report={{ ...report, rows: [first, { ...second, preferred: false, method: 'POST' }] }} />)
    expect(single).toContain('样本积累中')
    const equal = renderToStaticMarkup(<ObservationDetails peers={peers}
      report={{...report, rows: [first, {...second, preferred: false, reused_ms: 121}]}} />)
    expect(equal).toContain('暂无明显优势')
  })

  it('separates last used from historical leader and excludes assets from the game rows', () => {
    const html = renderToStaticMarkup(<ObservationDetails peers={peers} report={{
      ...report, rows: [...report.rows, { ...first, game: false, host: 'gbf.akamaized.net', ip: '192.0.2.42' }],
    }} />)
    const start = html.indexOf(second.ip)
    const end = html.indexOf(first.ip)
    expect(start).toBeGreaterThan(0)
    expect(end).toBeGreaterThan(start)
    expect(html.slice(start, end)).toContain('历史领先')
    expect(html.slice(start, end)).not.toContain('最近使用')
    expect(html.slice(end)).toContain('最近使用')
    expect(html).toContain('80 ms')
    expect(html).toContain('250 ms')
    expect(html).not.toContain('192.0.2.42')
  })

  it.each([['en', 'Past leader'], ['ja', '過去の優位']] as const)('supports %s', (language, lead) => {
    const html = renderToStaticMarkup(<I18nProvider initialLanguage={language}>
      <ObservationDetails peers={peers} report={report} />
    </I18nProvider>)
    expect(html).toContain(lead)
    expect(html).not.toContain('cards.observe.')
  })

  it('reads the selected window and changes recording without modifying the proxy config', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ok: true, json: async () => report})
    vi.stubGlobal('fetch', fetchMock)
    expect(observationUrl('7d')).toBe('/api/direct/observations?window=7d')
    expect(await directObservations('48h')).toEqual(report)
    expect(fetchMock.mock.calls[0][0]).toBe('/api/direct/observations?window=48h')
    expect(fetchMock.mock.calls[0][1].method).toBeUndefined()
    await directObservations('10m', false)
    expect(fetchMock).toHaveBeenLastCalledWith('/api/direct/observations?window=10m', expect.objectContaining({
      method: 'POST', body: '{"enabled":false}', headers: { 'Content-Type': 'application/json' },
    }))
    fetchMock.mockResolvedValueOnce({ok: false, status: 503})
    await expect(directObservations('48h')).rejects.toThrow('HTTP 503')
  })
})
