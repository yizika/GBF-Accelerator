package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Limit durable data to fixed service names. Do not retain arbitrary subdomains,
// paths, query parameters, headers, request bodies or client addresses.
const observedGame = "game.granbluefantasy.jp"

var observationCDN = regexp.MustCompile(`^(?:prd-game-a[1-5]?-(?:granbluefantasy(?:-steam)?|gbf)|granbluefantasy|gbf)\.akamaized\.net$`)

func observationTarget(host, method string) bool {
	if method != http.MethodGet && method != http.MethodPost && method != http.MethodHead {
		return false
	}
	return host == observedGame || observationCDN.MatchString(host)
}

func observationIP(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && ip.Zone() == "" && !ip.Is4In6()
}

type observationKey struct{}

// A sample belongs to a single foreground Do call. GotConn can be called more
// than once on a redirect or a transparent retry. Never credit that total time
// to the last IP, or to a different direct session after a mode change.
type requestSample struct {
	mu           sync.Mutex
	peers        *directPeers
	started      time.Time
	host, method string
	calls        int
	peer         DirectPeer
	reused       bool
	dial         *pendingDial
	owner        *directObservations
	getConn      time.Time
	use          poolUse
	saved        bool
}

func (s *ProxyServer) observeDirect(req *http.Request, client *http.Client) (*http.Request, *requestSample) {
	if s.observations == nil || s.observations.paused.Load() || req.URL.Scheme != "https" {
		return req, nil
	}
	peers := s.directPeersFor(client)
	if peers == nil {
		return req, nil
	}
	host := strings.ToLower(strings.TrimSuffix(req.URL.Hostname(), "."))
	if !observationTarget(host, req.Method) {
		return req, nil
	}
	sample := &requestSample{peers: peers, started: time.Now(), host: host, method: req.Method, owner: s.observations}
	sample.getConn = sample.started
	sample.owner.tracking.begin(sample)
	return req.WithContext(context.WithValue(req.Context(), observationKey{}, sample)), sample
}

func (p *directPeers) gotConn(req *http.Request, info httptrace.GotConnInfo) {
	peer := p.recordRequest(info.Conn)
	if sample, _ := req.Context().Value(observationKey{}).(*requestSample); sample != nil {
		sample.mu.Lock()
		sample.calls++
		sample.acquired(info, peer)
		if !info.Reused && sample.dial != nil {
			sample.dial.match(info.Conn)
		}
		sample.peer, sample.reused = peer, info.Reused
		sample.mu.Unlock()
	}
}

func elapsedMS(d time.Duration) uint16 {
	return uint16(min(max(d.Round(time.Millisecond).Milliseconds(), 1), 65535))
}

func (a *requestSample) finish(s *ProxyServer, resp *http.Response, err error) {
	if a == nil {
		return
	}
	end := time.Now()
	if a.owner != nil {
		a.owner.tracking.done(a.host)
	}
	pair := s.primaryClient.Load()
	// A replay guard error after GotConn still represents one real failure on
	// that connection. The guard itself never establishes a second connection.
	if pair == nil || pair.peers != a.peers || errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	calls, peer, reused := a.calls, a.peer, a.reused
	connID, handshake := a.use.ID, a.use.Handshake
	var stage dialStage
	if a.dial != nil && a.dial.matched {
		stage = a.dial.stage
	}
	a.mu.Unlock()
	if calls > 1 || (calls == 1 && peer.Host != a.host) {
		return
	}
	ip := peer.IP
	if calls == 0 {
		// Before GotConn only a concrete failed remote dial is attributable.
		// A DNS error, a pool timeout or an ambiguous TLS error has no known IP.
		var op *net.OpError
		if !errors.As(err, &op) || op.Op != "dial" {
			return
		}
		target, ok := op.Addr.(*net.TCPAddr)
		if !ok || target == nil {
			return
		}
		ip = target.AddrPort().Addr().Unmap()
	}
	if !observationIP(ip) {
		return
	}
	if err == nil && (resp == nil || (resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotModified)) {
		return
	}
	// Measure until upstream headers are available. Acquisition includes DNS,
	// pool wait, TCP and TLS. No reads of the response body or extra requests.
	s.observations.record(end, observationID{a.host, ip, a.method}, reused, err != nil,
		elapsedMS(peer.LastSeen.Sub(a.started)), elapsedMS(end.Sub(a.started)))
	if calls == 1 && !reused && stage.Source != "" {
		s.observations.recordConnection(connectionSample{dialStage: stage, At: peer.LastSeen.UTC(), Host: a.host,
			IP: ip, ConnID: connID, Method: a.method, Handshake: handshake})
	}
	a.saveUse(resp, err)
}
