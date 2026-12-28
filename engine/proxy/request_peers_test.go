package proxy

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"testing"

	"gbf-proxy/config"
	"gbf-proxy/telemetry"
)

type observedTestConn struct {
	net.Conn
	host, ip string
}

func (c observedTestConn) ConnectionState() tls.ConnectionState {
	return tls.ConnectionState{ServerName: c.host}
}

func (c observedTestConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(c.ip), Port: 443}
}

func TestRequestPeersTrackConnectionsAndIsolateModes(t *testing.T) {
	cfg := config.NewManager("")
	stats := telemetry.NewStats()
	defer stats.Close()
	s := NewProxyServer(cfg, nil, nil, stats)
	defer s.Stop()
	setDirect := func(enabled bool) {
		t.Helper()
		if _, err := cfg.UpdateWithError(func(c *config.Config) {
			c.DirectMode = enabled
			c.UpstreamProxy = "http://127.0.0.1:7897"
			c.AssetUpstreamProxy = "socks5://127.0.0.1:7898"
		}); err != nil {
			t.Fatal(err)
		}
	}
	setDirect(true)
	req, err := http.NewRequest(http.MethodGet, "https://game.granbluefantasy.jp/rest/test?secret=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	api := s.getAPIClient()
	traced, cancel := s.prepareAPIRequestTrace(req, api, nil)
	defer cancel(nil)
	apiTrace := httptrace.ContextClientTrace(traced.Context())
	apiTrace.GetConn("game.granbluefantasy.jp:443")
	apiTrace.GotConn(httptrace.GotConnInfo{Conn: observedTestConn{host: "GAME.granbluefantasy.jp", ip: "23.33.126.32"}, Reused: true})

	peers := s.directPeersFor(s.getAssetClient())
	assetTrace := httptrace.ContextClientTrace(s.traceAsset(req, peers, false).Context())
	assetTrace.GotConn(httptrace.GotConnInfo{Conn: observedTestConn{host: defaultGBFHost, ip: "2001:db8::a"}})
	for _, host := range []string{"unrelated.test", "ws.game.granbluefantasy.jp", "game.granbluefantasy.jp.example", "connect.mobage.jp"} {
		peers.recordRequest(observedTestConn{host: host, ip: "192.0.2.1"})
	}
	peers.recordRequest(observedTestConn{host: defaultGBFHost, ip: "127.0.0.1"})
	peers.recordRequest(nil)
	game, assets := s.RequestPeers()
	if len(game) != 1 || game[0].Host != "game.granbluefantasy.jp" || game[0].IP.String() != "23.33.126.32" || game[0].LastSeen.IsZero() {
		t.Fatalf("unexpected main site peer: %+v", game)
	}
	if len(assets) != 1 || assets[0].Host != defaultGBFHost || assets[0].IP.String() != "2001:db8::a" {
		t.Fatalf("unexpected CDN peer: %+v", assets)
	}
	if stats.ReusedConns.Load() != 1 || stats.NewConns.Load() != 0 {
		t.Fatal("background observation changed foreground counters")
	}
	setDirect(false)
	if s.directPeersFor(s.getAPIClient()) != nil || s.directPeersFor(s.getAssetClient()) != nil {
		t.Fatal("proxied clients must not be recorded")
	}
	setDirect(true)
	assetTrace.GotConn(httptrace.GotConnInfo{Conn: observedTestConn{host: defaultGBFHost, ip: "23.208.12.142"}})
	game, assets = s.RequestPeers()
	if len(game)+len(assets) != 0 || s.directPeersFor(api) != nil {
		t.Fatal("a retired direct session leaked into a new session")
	}
}

func TestRequestPeersConcurrentHistory(t *testing.T) {
	s := &ProxyServer{}
	p := &directPeers{}
	s.primaryClient.Store(&upstreamClients{peers: p})
	var wg sync.WaitGroup
	for _, ip := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4", "192.0.2.5"} {
		wg.Go(func() {
			for range 50 {
				p.recordRequest(observedTestConn{host: defaultGBFHost, ip: ip})
				_, snapshot := s.RequestPeers()
				snapshot[0].Host = "mutated"
			}
		})
	}
	wg.Wait()
	for _, ip := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4", "::ffff:192.0.2.2"} {
		p.recordRequest(observedTestConn{host: defaultGBFHost, ip: ip})
	}
	game, assets := s.RequestPeers()
	if len(game) != 0 || len(assets) != 4 {
		t.Fatalf("unexpected history: %+v, %+v", game, assets)
	}
	for i, ip := range []string{"192.0.2.2", "192.0.2.4", "192.0.2.3", "192.0.2.1"} {
		if assets[i].IP.String() != ip || assets[i].Host != defaultGBFHost {
			t.Fatalf("wrong order or aliased snapshot: %+v", assets)
		}
	}
}
