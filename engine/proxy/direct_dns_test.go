package proxy

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"gbf-proxy/config"
)

func TestGBFDNSPolicy(t *testing.T) {
	for _, host := range []string{observedGame, probeAsset, "prd-game-a5-gbf.akamaized.net"} {
		if !googleTarget(host, "443") || googleTarget(host, "8125") || googleTarget(host, "80") {
			t.Fatal(host)
		}
	}
	for _, host := range []string{"localhost", "127.0.0.1", "other.akamaized.net", "example.org", "evil." + observedGame, observedGame + ".example.org"} {
		if googleTarget(host, "443") {
			t.Fatal(host)
		}
	}
	s := &ProxyServer{failover: newFailoverManager(), dnsCache: newDNSCache(time.Minute, 10)}
	c := config.DefaultConfig()
	if c.DirectGoogleDNS || c.DNSProbe {
		t.Fatal("must opt in")
	}
	c.DirectGoogleDNS = true
	c.UpstreamProxy = "http://127.0.0.1:7897"
	s.updateClients(&c)
	if s.primaryClient.Load().googleDNS != nil {
		t.Fatal("proxy uses Google DNS")
	}
	c.DirectMode = true
	s.updateClients(&c)
	g := s.primaryClient.Load()
	if g.googleDNS == nil || g.googleDNS == s.dnsCache {
		t.Fatal("missing isolated cache")
	}
	s.updateClients(&c)
	if s.primaryClient.Load().googleDNS != g.googleDNS {
		t.Fatal("lost live cache")
	}
	c.DirectGoogleDNS = false
	s.updateClients(&c)
	if p := s.primaryClient.Load(); p.googleDNS != nil || p.peers == g.peers {
		t.Fatal("old DNS or peers carried over")
	}
	c.DirectGoogleDNS = true
	s.updateClients(&c)
	if s.primaryClient.Load().googleDNS == g.googleDNS {
		t.Fatal("reused retired cache")
	}
}

func TestGBFDNSFallback(t *testing.T) {
	calls := 0
	system := func(ctx context.Context, host string) ([]net.IP, error) {
		calls++
		return []net.IP{net.ParseIP("192.0.2.9")}, nil
	}
	for _, tc := range []struct {
		ips      []net.IP
		err      error
		fallback bool
	}{
		{[]net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("2001:db8::1")}, nil, false},
		{[]net.IP{net.ParseIP("10.0.0.1")}, nil, true},
		{nil, nil, true}, {nil, context.DeadlineExceeded, true}, {nil, errors.New("dns failed"), true},
	} {
		calls = 0
		google := func(ctx context.Context, host string) ([]net.IP, error) {
			if d, ok := ctx.Deadline(); !ok || time.Until(d) > googleDNSTimeout || host != observedGame {
				t.Fatal("unbounded or wrong name")
			}
			return tc.ips, tc.err
		}
		ips, err := googleOrSystem(t.Context(), observedGame, google, system)
		if err != nil || len(ips) != 1 {
			t.Fatal(ips, err)
		}
		if tc.fallback && (calls != 1 || ips[0].String() != "192.0.2.9") || !tc.fallback && (calls != 0 || ips[0].String() != "2001:db8::1") {
			t.Fatal(calls, ips)
		}
	}
	calls = 0
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := googleOrSystem(ctx, observedGame, system, system); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatal("queried on cancellation")
	}
}

func TestGBFDNSProbe(t *testing.T) {
	var queries atomic.Int32
	src := func(ctx context.Context, h string) ([]net.IP, error) {
		if h != observedGame && h != probeAsset {
			t.Errorf("unexpected name %s", h)
		}
		queries.Add(1)
		return []net.IP{net.ParseIP("192.0.2.2"), net.ParseIP("192.0.2.1"), net.ParseIP("192.0.2.2"), net.ParseIP("127.0.0.1")}, nil
	}
	row := probeDNS(t.Context(), src, func(context.Context, string) ([]net.IP, error) {
		queries.Add(1)
		return nil, errors.New("private error text")
	})
	if queries.Load() != 4 {
		t.Fatal(queries.Load())
	}
	for _, p := range []DNSPair{row.Game, row.Assets} {
		if !slices.Equal(p.System.IPs, []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")}) || p.Google.Error != "failed" || len(p.Google.IPs) != 0 {
			t.Fatal(p)
		}
	}
}

func TestGBFDNSHistory(t *testing.T) {
	now := time.Now().UTC()
	h := dnsHistory{}
	for i := 0; i <= probeLimit; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		h.update(at, &DNSRound{At: at})
	}
	if len(h.rows) != 576 {
		t.Fatal(len(h.rows))
	}
	h.path = filepath.Join(t.TempDir(), "dns-observations.json")
	h.update(now.Add(probeRetention+575*time.Minute), nil)
	if len(h.rows) != 1 {
		t.Fatal("expiration", len(h.rows))
	}
	at := now.Add(probeRetention + 576*time.Minute)
	if wait := h.update(at, &DNSRound{At: at}); wait != 5*time.Minute || len(h.rows) != 1 || h.failed {
		t.Fatal(wait, len(h.rows), h.failed)
	}
	loaded := dnsHistory{path: h.path}
	loaded.load()
	if loaded.failed || len(loaded.rows) != 1 || loaded.update(at.Add(time.Minute), nil) != 4*time.Minute {
		t.Fatal("restart without cooldown")
	}
	if err := os.WriteFile(h.path, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded.load()
	loaded.update(at, &DNSRound{At: at})
	if b, err := os.ReadFile(h.path); err != nil || string(b) != "bad" || !loaded.failed {
		t.Fatal("damaged file overwritten")
	}
}
