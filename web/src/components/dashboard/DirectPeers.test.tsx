import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { I18nProvider } from '../../i18n'
import type { DirectPeer } from '../../types'
import { DirectPeers } from './DirectPeers'

const last_seen = '2026-12-21T12:00:00Z'
const game: DirectPeer = { host: 'game.granbluefantasy.jp', ip: '23.33.126.32', region: 'HK', last_seen }
const asset: DirectPeer = { host: 'prd-game-a-granbluefantasy.akamaized.net', ip: '2001:200::1', region: 'JP', last_seen }

describe('DirectPeers', () => {
  it('keeps the most recent IP in the summary and separates game and asset history', () => {
    const html = renderToStaticMarkup(
      <DirectPeers peers={{ game: [game, { ...game, ip: '192.0.2.2', region: '' }], assets: [asset] }} />,
    )
    const rows = html.split('<details')
    expect(rows).toHaveLength(3)
    expect(rows[1].split('</summary>')[0]).toContain(game.ip)
    expect(rows[1].split('</summary>')[0]).not.toContain('192.0.2.2')
    expect(rows[1]).toContain(game.host)
    expect(rows[1]).toContain('香港')
    expect(rows[1]).toContain('192.0.2.2')
    expect(rows[1]).toContain('未识别')
    expect(rows[2]).toContain(asset.ip)
    expect(rows[2]).toContain(asset.host)
    expect(rows[2]).toContain('日本')
    expect(rows[2]).toContain(last_seen)
    expect(html).toContain('href="https://db-ip.com/"')
  })

  it('renders empty states without inventing a location or a time', () => {
    const html = renderToStaticMarkup(<DirectPeers peers={{ game: [], assets: [] }} />)
    expect(html).toContain('等待请求')
    expect(html).toContain('等待下载')
    expect(html).not.toContain('<time')
    expect(html).not.toContain('<details')
  })

  it.each([['en', 'Hong Kong', 'Japan'], ['ja', '香港', '日本']] as const)(
    'localizes edge locations for %s', (language, hk, jp) => {
      const html = renderToStaticMarkup(
        <I18nProvider initialLanguage={language}><DirectPeers peers={{ game: [game], assets: [asset] }} /></I18nProvider>,
      )
      expect(html).toContain(hk)
      expect(html).toContain(jp)
      expect(html).not.toContain('cards.upstream.')
    },
  )
})
