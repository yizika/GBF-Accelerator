import { ChevronDown, MapPin } from 'lucide-react'
import { useI18n } from '../../i18n'
import type { DirectPeer, RuntimeStatus } from '../../types'
import { Badge } from '../common/Badge'
import { InsetPanel } from '../common/Card'
import { InfoTip } from '../common/InfoTip'
import { ObservationPanel } from './ObservationPanel'

function PeerAddress({ peer }: { peer: DirectPeer }) {
  const { t } = useI18n()
  const key = peer.region === 'HK' ? 'peerHK' : peer.region === 'JP' ? 'peerJP' : 'peerUnknown'
  return (
    <>
      <code className="min-w-0 flex-1 font-mono tnum text-label-primary select-text break-all">{peer.ip}</code>
      <Badge variant={peer.region === 'HK' ? 'blue' : peer.region === 'JP' ? 'amber' : 'neutral'}>
        {t(`cards.upstream.${key}`)}
      </Badge>
    </>
  )
}

function PeerRow({ peers, game }: { peers: DirectPeer[]; game: boolean }) {
  const { t, language } = useI18n()
  const label = t(game ? 'cards.upstream.peerGame' : 'cards.upstream.peerAssets')
  if (!peers.length) {
    return (
      <div className="flex items-center justify-between gap-2 py-1.5">
        <span>{label}</span>
        <span className="text-label-tertiary">{t(game ? 'cards.upstream.peerWaiting' : 'cards.upstream.peerCached')}</span>
      </div>
    )
  }
  return (
    <details className="group">
      <summary className="flex items-center gap-2 py-1.5 cursor-pointer list-none [&::-webkit-details-marker]:hidden">
        <span className="shrink-0">{label}</span>
        <PeerAddress peer={peers[0]} />
        <ChevronDown aria-hidden className="w-3.5 h-3.5 shrink-0 text-label-tertiary group-open:rotate-180" />
      </summary>
      <ul className="pb-1.5 space-y-2">
        {peers.map((peer, index) => (
          <li key={peer.ip} className={index ? 'hairline-t pt-2' : ''}>
            {index > 0 && (
              <div className="flex items-center gap-2 mb-1">
                <PeerAddress peer={peer} />
              </div>
            )}
            <div className="font-mono text-[11px] break-all select-text">{peer.host}</div>
            <div className="flex flex-wrap justify-between gap-x-2 text-[11px] text-label-tertiary">
              <span>{t('cards.upstream.peerLastSeen')}</span>
              <time className="tnum" dateTime={peer.last_seen}>
                {new Date(peer.last_seen).toLocaleString(language, { hour12: false })}
              </time>
            </div>
          </li>
        ))}
      </ul>
    </details>
  )
}

export function DirectPeers({ peers, observing, storageError }: {
  peers: NonNullable<RuntimeStatus['direct_peers']>
  observing?: boolean
  storageError?: boolean
}) {
  const { t } = useI18n()
  return (
    <InsetPanel className="text-xs text-label-secondary !py-2">
      <div className="flex items-center justify-between flex-wrap gap-x-2 gap-y-1 mb-1">
        <div className="flex items-center gap-1.5 font-medium">
          <MapPin aria-hidden className="w-3.5 h-3.5 text-sys-blue" />
          {t('cards.upstream.directPeers')}
          <InfoTip text={t('cards.upstream.directPeersTip')} ariaLabel={t('cards.upstream.directPeers')} />
        </div>
        <span className="text-[11px] text-label-tertiary">
          {t('cards.upstream.peerLocation')} ·{' '}
          <a href="https://db-ip.com/" target="_blank" rel="noopener noreferrer" className="underline underline-offset-2 hover:text-sys-blue">
            DB-IP
          </a>
        </span>
      </div>
      <PeerRow peers={peers.game} game />
      <div className="hairline-t">
        <PeerRow peers={peers.assets} game={false} />
      </div>
      {observing !== undefined && (
        <ObservationPanel peers={peers} enabled={observing} storageError={storageError} />
      )}
    </InsetPanel>
  )
}
