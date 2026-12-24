import { renderToStaticMarkup } from 'react-dom/server'
import { it, expect } from 'vitest'
import { I18nProvider } from '../../i18n'
import { DNSPanel, DNSResults } from './DNSPanel'

it('separates legacy dual-stack results, retry recoveries and actual fallback connections', () => {
  const pair = { system: { ips: ['192.0.2.1'] }, google: { ips: ['192.0.2.2'], lookup_ms: 756, retried: true } }
  const html = renderToStaticMarkup(<DNSResults history={{
    recent: [{ at: '2026-12-24T00:10:00Z', game: pair, assets: pair, google_ipv4: true }],
    regions: {}, storage_error: false, total: 9, changes: 2,
    legacy: { total: 8, timeout: 2, retried: 0, recovered: 0 },
    ipv4: { total: 10, timeout: 1, retried: 4, recovered: 3 },
    connections: { total: 6, fallback: 2, google: 4, retried: 1, tcp_ms: 46, tls_ms: 53 },
  }} />)
  expect(html).toContain('旧版 Google 双栈超时 2 / 8')
  expect(html).toContain('Google IPv4 超时 1 / 10')
  expect(html).toContain('其中 3 次成功')
  expect(html).toContain('回退系统 2 次')
  expect(html).toContain('TCP 46 ms')
  expect(html).toContain('TLS 53 ms')
  expect(html).toContain('756')
  expect(html).toContain('已重查')
})

it('keeps probe and routing controls independent and collapsed', () => {
  const html = renderToStaticMarkup(<DNSPanel google={false} probe disabled={false} onChange={() => {}} />)
  expect(html.match(/aria-checked="\w+"/g)).toEqual(['aria-checked="false"', 'aria-checked="true"'])
  expect(html).toContain('aria-expanded="false"')
  expect(html).toContain('8.8.8.8')
})

it.each([['zh', '德国', '超时'], ['en', 'Germany', 'Timeout'], ['ja', 'ドイツ', '時間切れ']] as const)(
  'renders the most recent round and independent errors in %s', (language, country, error) => {
    const pair = { system: { ips: ['192.0.2.1'] }, google: { error: 'timeout' as const } }
    const history = {
      recent: ['2026-12-23T00:10:00Z', '2026-12-23T00:05:00Z'].map(at => ({ at, game: pair, assets: pair })),
      regions: { '192.0.2.1': 'DE' as const }, storage_error: false, total: 3, changes: 1,
    }
    const html = renderToStaticMarkup(<I18nProvider initialLanguage={language}><DNSResults history={history} /></I18nProvider>)
    expect(html).toContain(country)
    expect(html).toContain(error)
    expect(html).toContain('192.0.2.1')
    expect(html).toContain('<details')
    expect(html).not.toContain('cards.upstream.')
  },
)
