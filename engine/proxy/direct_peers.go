package proxy

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
	"weak"
)

// DirectPeer is a destination actually used by a GBF HTTPS request. No URL,
// request header or client address is retained.
type DirectPeer struct {
	Host     string
	IP       netip.Addr
	LastSeen time.Time
}

const peerLimit = 4

type directPeers struct {
	mu        sync.Mutex
	game      []DirectPeer
	assets    []DirectPeer
	lastGame  weak.Pointer[tls.Conn]
	lastAsset weak.Pointer[tls.Conn]
}

// Associate the trace with the selected client, not a later config snapshot.
// A late GotConn from a retired transport cannot populate a new session.
func (s *ProxyServer) directPeersFor(client *http.Client) *directPeers {
	pair := s.primaryClient.Load()
	if pair == nil || client == nil || (client != pair.api && client != pair.asset) {
		return nil
	}
	return pair.peers
}

func (s *ProxyServer) doAssetRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	if peers := s.directPeersFor(client); peers != nil {
		observedReq, sample := s.observeDirect(req, client)
		resp, err := client.Do(s.traceAsset(observedReq, peers, s.telemetryEnabled()))
		sample.finish(s, resp, err)
		return resp, err
	}
	return client.Do(s.tracedRequest(req))
}

// GotConn covers both new and reused connections. The TLS name follows the
// actual connection even when an asset redirects to a different host.
func (p *directPeers) record(conn net.Conn) DirectPeer {
	// Avoid re-reading TLS state and classifying the host on a reused
	// connection. Weak references never keep retired connections alive.
	tc, _ := conn.(*tls.Conn)
	if tc != nil {
		p.mu.Lock()
		var head []DirectPeer
		if p.lastGame.Value() == tc {
			head = p.game
		} else if p.lastAsset.Value() == tc {
			head = p.assets
		}
		if len(head) > 0 {
			head[0].LastSeen = time.Now()
			peer := head[0]
			p.mu.Unlock()
			return peer
		}
		p.mu.Unlock()
	}
	tlsConn, ok := conn.(interface{ ConnectionState() tls.ConnectionState })
	if !ok {
		return DirectPeer{}
	}
	remote, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok || remote == nil {
		return DirectPeer{}
	}
	ip := remote.AddrPort().Addr().Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLoopback() {
		return DirectPeer{}
	}
	host := strings.TrimSuffix(strings.ToLower(tlsConn.ConnectionState().ServerName), ".")
	var list *[]DirectPeer
	switch {
	case host == "game.granbluefantasy.jp":
		list = &p.game
	case isGBFAkamaiNormalized(host):
		list = &p.assets
	default:
		return DirectPeer{}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if list == &p.game {
		p.lastGame = weak.Make(tc)
	} else {
		p.lastAsset = weak.Make(tc)
	}
	peers := *list
	i := 0
	for i < len(peers) && peers[i].IP != ip {
		i++
	}
	if i == peerLimit {
		i--
	} else if i == len(peers) {
		peers = append(peers, DirectPeer{})
	}
	copy(peers[1:i+1], peers[:i])
	peers[0] = DirectPeer{Host: host, IP: ip, LastSeen: time.Now()}
	*list = peers
	return peers[0]
}

// DirectPeers returns independent snapshots in most-recently-used order.
func (s *ProxyServer) DirectPeers() (game, assets []DirectPeer) {
	pair := s.primaryClient.Load()
	if pair == nil || pair.peers == nil {
		return nil, nil
	}
	p := pair.peers
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.game), slices.Clone(p.assets)
}
