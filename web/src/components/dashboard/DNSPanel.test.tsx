import { renderToStaticMarkup } from 'react-dom/server'
import { it, expect } from 'vitest'
import { I18nProvider } from '../../i18n'
import { DNSPanel, DNSResults } from './DNSPanel'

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
