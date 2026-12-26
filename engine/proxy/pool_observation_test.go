package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gbf-proxy/config"
	"gbf-proxy/telemetry"
)

func TestWeekDNSHistory(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	h := dnsHistory{}
	for i := 2017; i > 0; i-- {
		at := now.Add(-time.Duration(i) * 5 * time.Minute)
		h.update(at, &DNSRound{At: at})
	}
	h.path = filepath.Join(t.TempDir(), "dns-observations.json")
	h.update(now, &DNSRound{At: now})
	next := dnsHistory{path: h.path}
	next.load()
	if next.failed || len(next.week) != 2016 || len(next.rows) != 576 || !next.week[0].At.Equal(now.Add(-7*24*time.Hour+5*time.Minute)) {
		t.Fatalf("invalid week, %v %d %d", next.failed, len(next.week), len(next.rows))
	}
	next.update(now.Add(7*24*time.Hour), nil)
	if len(next.week) != 0 || len(next.rows) != 0 {
		t.Fatal("expired DNS rounds")
	}
}

func TestWeekPoolStore(t *testing.T) {
	now := time.Now().UTC()
	ip := netip.MustParseAddr("192.0.2.11")
	o := &directObservations{path: filepath.Join(t.TempDir(), observationFile)}
	for i, age := range []int{170, 144, 50, 1} {
		at := now.Add(-time.Duration(age) * time.Hour)
		id := uint64(i + 1)
		o.recordConnection(connectionSample{dialStage: dialStage{Source: "google", TCPMS: 46, TLSMS: 52}, At: at, Host: observedGame, IP: ip, ConnID: id, Method: "POST", Handshake: "resumed"})
		o.pool = append(o.pool, poolUse{ID: id, At: at.UnixMilli(), Method: "POST", IP: ip, Host: observedGame, Handshake: "resumed"})
		o.closed = append(o.closed, closedTCP{id, at.UnixMilli(), 34})
		o.sessions = append(o.sessions, sessionCount{Minute: at.Unix() / 60, API: 2, APIHits: 1})
	}
	o.flush()
	next := &directObservations{path: o.path}
	if err := next.load(now); err != nil {
		t.Fatal(err)
	}
	if len(next.week) != 3 || len(next.connections) != 1 || len(next.pool) != 3 || len(next.closed) != 3 || len(next.sessions) != 3 || next.tracking.seq != 4 || next.week[0].Handshake != "resumed" {
		t.Fatal("weekly state lost")
	}
	next.pruneConnectionsLocked(now.Add(168 * time.Hour))
	if len(next.pool)+len(next.week)+len(next.closed)+len(next.sessions) != 0 {
		t.Fatal("expired connection detail")
	}
	legacy := []byte(`{"version":1,"bins":[],"connections":[{"source":"google","tcp_ms":55,"at":"` + now.Format(time.RFC3339) + `","host":"game.granbluefantasy.jp","ip":"192.0.2.11"}]}`)
	if err := os.WriteFile(o.path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if err := next.load(now); err != nil || len(next.week) != 1 || next.week[0].Handshake != "" {
		t.Fatal("legacy connection must remain unclassified", err)
	}
}

func TestPoolObservationSignals(t *testing.T) {
	o := &directObservations{}
	s := &ProxyServer{observations: o}
	pair := &upstreamClients{api: &http.Client{}, peers: &directPeers{}}
	s.primaryClient.Store(pair)
	req, _ := http.NewRequest("POST", "https://"+observedGame+"/", nil)
	obs, a := s.observeDirect(req, pair.api)
	_, other := s.observeDirect(req, pair.api)
	if other.use.InFlight != 1 || other.use.GapMS < 0 || a.use.GapMS != -1 {
		t.Fatal("activity")
	}
	other.finish(s, nil, context.Canceled)
	tr := &httptrace.ClientTrace{}
	tracePool(obs, tr)
	tr.GetConn(observedGame)
	raw := &observedTCP{TCPConn: &net.TCPConn{}, opened: time.Now().Add(-time.Second), owner: o}
	tc := tls.Client(raw, &tls.Config{ServerName: observedGame})
	a.calls = 1
	a.peer = DirectPeer{Host: observedGame, IP: netip.MustParseAddr("192.0.2.11"), LastSeen: time.Now()}
	a.reused = true
	a.acquired(httptrace.GotConnInfo{Conn: tc, Reused: true, WasIdle: true, IdleTime: 3 * time.Second}, a.peer)
	a.finish(s, &http.Response{StatusCode: 200, Close: true}, nil)
	tr.PutIdleConn(errors.New("sensitive text"))
	_ = raw.Close()
	_ = raw.Close()
	if len(o.pool) != 1 || o.pool[0].IdleMS != 3000 || !o.pool[0].Rejected || o.pool[0].End != "response_close" || len(o.closed) != 1 || o.closed[0].ID != o.pool[0].ID || o.closed[0].LifetimeMS < 1000 {
		t.Fatal("lost lifecycle signal")
	}
	if o.tracking.hosts[observedGame].active != 0 {
		t.Fatal("leaked activity")
	}
}

func TestPoolCacheCounters(t *testing.T) {
	o := &directObservations{path: filepath.Join(t.TempDir(), observationFile)}
	s := &ProxyServer{observations: o}
	cfg := config.DefaultConfig()
	pair := buildUpstreamClients(&cfg, "")
	s.primaryClient.Store(pair)
	s.countDirectSessions(pair)
	c := pair.api.Transport.(*http.Transport).TLSClientConfig.ClientSessionCache
	cs := &tls.ClientSessionState{}
	c.Put(observedGame, cs)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if v, ok := c.Get(observedGame); !ok || v != cs {
					t.Error("cache forwarding")
				}
			}
		}()
	}
	o.flush()
	wg.Wait()
	c.Get("unrelated.example")
	s.SetObservationEnabled(false)
	c.Get(observedGame)
	s.SetObservationEnabled(true)
	s.primaryClient.Store(nil)
	c.Get(observedGame)
	var hits, total uint64
	for _, r := range o.sessions {
		hits += r.APIHits
		total += r.API
	}
	if total != 800 || hits != 800 {
		t.Fatal(total, hits)
	}
}

// Local TLS fixture exercises ticket issuance, a reused socket and a resumed
// handshake. Only the remote address presented to attribution is synthetic.
func TestTLSObservationLifecycle(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer ts.Close()
	cfg := config.NewManager("")
	cfg.Update(func(c *config.Config) { c.DirectMode = true; c.EnableAPITelemetry = true })
	stats := telemetry.NewStats()
	defer stats.Close()
	s := NewProxyServer(cfg, nil, nil, stats)
	defer s.Stop()
	o := &directObservations{path: filepath.Join(t.TempDir(), observationFile)}
	s.observations = o
	cl := s.primaryClient.Load().api
	tr := cl.Transport.(*http.Transport)
	tr.TLSClientConfig.InsecureSkipVerify = true // isolated httptest certificate only
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", ts.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		conn := testRemoteConn{raw}
		a := ctx.Value(observationKey{}).(*requestSample)
		a.mu.Lock()
		a.dial = &pendingDial{conn: conn, stage: dialStage{Source: "system", TCPMS: 1}}
		a.mu.Unlock()
		return conn, nil
	}
	for i := 0; i < 3; i++ {
		if i == 2 {
			cl.CloseIdleConnections()
		}
		req, _ := http.NewRequest("GET", "https://"+observedGame+"/hidden?secret=yes", nil)
		req, a := s.observeDirect(req, cl)
		req, cancel := s.prepareAPIRequestTrace(req, cl, nil)
		resp, err := cl.Do(req)
		a.finish(s, resp, err)
		if err != nil {
			cancel(nil)
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		cancel(nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	o.flush()
	if len(o.pool) != 3 || !o.pool[1].Reused || o.pool[0].ID != o.pool[1].ID || o.pool[2].ID == o.pool[0].ID || len(o.week) != 2 || o.week[0].Handshake != "full" || o.week[1].Handshake != "resumed" || o.week[1].TLSMS == 0 {
		t.Fatalf("pool=%+v connections=%+v", o.pool, o.week)
	}
	var hits, total uint64
	for _, r := range o.sessions {
		hits += r.APIHits
		total += r.API
	}
	if hits != 1 || total != 2 {
		t.Fatal(hits, total)
	}
	raw, err := os.ReadFile(o.path)
	if err != nil || bytes.Contains(raw, []byte("hidden")) || bytes.Contains(raw, []byte("secret")) {
		t.Fatal("unsafe history", err)
	}
}
