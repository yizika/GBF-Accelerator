package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestGBFDNSRetryBudget(t *testing.T) {
	attempts := 0
	start := time.Now()
	ips, retried, err := googleA(t.Context(), observedGame, func(ctx context.Context, host string) ([]net.IP, error) {
		attempts++
		d, ok := ctx.Deadline()
		if !ok || d.Sub(start) > 1510*time.Millisecond {
			t.Fatal("missing total budget")
		}
		if attempts == 1 {
			if d.Sub(start) > 710*time.Millisecond {
				t.Fatal("first try left no time for retry")
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []net.IP{net.ParseIP("192.0.2.23")}, nil
	})
	if err != nil || !retried || attempts != 2 || len(ips) != 1 {
		t.Fatal(err, retried, attempts, ips)
	}
	attempts = 0
	_, retried, err = googleA(t.Context(), observedGame, func(ctx context.Context, h string) ([]net.IP, error) {
		attempts++
		return nil, context.DeadlineExceeded
	})
	if !errors.Is(err, context.DeadlineExceeded) || attempts != 2 || !retried {
		t.Fatal(err, attempts, retried)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_, retried, err = googleA(ctx, observedGame, func(context.Context, string) ([]net.IP, error) {
		cancel()
		return nil, context.DeadlineExceeded
	})
	if !errors.Is(err, context.Canceled) || retried {
		t.Fatal("retried canceled query")
	}
}

func TestGBFDNSPreserveGoogleUntilHardExpiry(t *testing.T) {
	var systemCalls atomic.Int32
	s := &ProxyServer{dnsCache: newDNSCache(time.Minute, 4), lookupIPFn: func(context.Context, string) ([]net.IP, error) {
		systemCalls.Add(1)
		return []net.IP{net.ParseIP("2001:db8::3")}, nil
	}}
	cache := newDNSCacheWithSWR(30*time.Second, 5*time.Minute, 4)
	calls := 0
	valid := func(context.Context, string) ([]net.IP, error) {
		calls++
		if calls == 1 {
			return nil, context.DeadlineExceeded
		}
		return []net.IP{net.ParseIP("192.0.2.3"), net.ParseIP("2001:db8::1")}, nil
	}
	var stage dialStage
	ips, err := s.resolveDirectGoogle(t.Context(), observedGame, cache, valid, &stage)
	if err != nil || len(ips) != 1 || ips[0].String() != "192.0.2.3" || stage.Source != "google" || !stage.GoogleQuery || !stage.Retried {
		t.Fatal(ips, err, stage)
	}
	setAge := func(age time.Duration) time.Time {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		item := cache.entries[observedGame]
		item.softExpiresAt = time.Now().Add(-time.Second)
		item.hardExpiresAt = time.Now().Add(age)
		cache.entries[observedGame] = item
		return item.hardExpiresAt
	}
	expiry := setAge(time.Minute)
	inRefresh := make(chan struct{})
	unblock := make(chan struct{})
	blocked := func(ctx context.Context, h string) ([]net.IP, error) {
		close(inRefresh)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-unblock:
			return nil, errors.New("failed")
		}
	}
	stage = dialStage{}
	ips, err = s.resolveDirectGoogle(t.Context(), observedGame, cache, blocked, &stage)
	if err != nil || len(ips) != 1 || ips[0].String() != "192.0.2.3" || stage.GoogleQuery || stage.Source != "google" {
		t.Fatal(ips, err, stage)
	}
	select {
	case <-inRefresh:
	case <-time.After(2 * time.Second):
		t.Fatal("no refresh")
	}
	cache.mu.Lock()
	done := cache.inFlight[observedGame].done
	cache.mu.Unlock()
	close(unblock)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh stuck")
	}
	item := cache.entries[observedGame]
	if !item.hardExpiresAt.Equal(expiry) || item.ips[0].String() != "192.0.2.3" || systemCalls.Load() != 0 || stage.GoogleQuery {
		t.Fatal("refresh poisoned cache", item, stage)
	}
	setAge(-time.Second)
	stage = dialStage{}
	ips, err = s.resolveDirectGoogle(t.Context(), observedGame, cache, func(context.Context, string) ([]net.IP, error) { return nil, context.DeadlineExceeded }, &stage)
	if err != nil || len(ips) != 1 || ips[0].String() != "2001:db8::3" || stage.Source != "fallback" || !stage.Retried || systemCalls.Load() != 1 {
		t.Fatal(ips, err, stage)
	}
	if cache.entries[observedGame].ips[0].String() != "192.0.2.3" {
		t.Fatal("system address cached as Google")
	}
}

func TestGBFDNSConnectionAttribution(t *testing.T) {
	dir := t.TempDir()
	o := &directObservations{path: filepath.Join(dir, observationFile)}
	s := &ProxyServer{observations: o}
	pair := &upstreamClients{api: &http.Client{}, peers: &directPeers{}}
	s.primaryClient.Store(pair)
	req, _ := http.NewRequest("GET", "https://"+observedGame+"/", nil)
	for _, mode := range []string{"other", "pooled", "paused", "new"} {
		o.paused.Store(false) // Start each request while recording, pause only in flight.
		r, sample := s.observeDirect(req, pair.api)
		if sample == nil {
			t.Fatal("missing foreground sample", mode)
		}
		tcp := &net.TCPConn{}
		sample.dial = &pendingDial{conn: tcp, stage: dialStage{Source: "fallback", WaitMS: 1510, TCPMS: 46, Retried: true}}
		recordHandshake(r.Context(), 53*time.Millisecond)
		if mode == "other" {
			tcp = &net.TCPConn{}
		}
		sample.dial.match(tls.Client(tcp, &tls.Config{ServerName: observedGame}))
		sample.reused = mode == "pooled"
		sample.calls = 1
		sample.peer = DirectPeer{IP: netip.MustParseAddr("192.0.2.3"), Host: observedGame, LastSeen: time.Now()}
		o.paused.Store(mode == "paused")
		sample.finish(s, &http.Response{StatusCode: 200}, nil)
		if mode != "new" && len(o.connections) != 0 {
			t.Fatal("misattributed connection", mode)
		}
	}
	o.flush()
	restored := &directObservations{path: o.path}
	if err := restored.load(time.Now()); err != nil {
		t.Fatal(err)
	}
	s.observations = restored
	summary := s.ConnectionSummary(time.Now().Add(-24 * time.Hour))
	if summary.Total != 1 || summary.Fallback != 1 || summary.Google != 0 || summary.TCPMS != 46 || summary.TLSMS != 53 || summary.Retried != 1 {
		t.Fatal(summary)
	}
	if restored.connections[0].WaitMS != 1510 {
		t.Fatal("DNS timing lost")
	}
	restored.pruneConnectionsLocked(time.Now().Add(49 * time.Hour))
	if len(restored.connections) != 0 {
		t.Fatal("expired samples retained")
	}
}

func TestGBFDNSProbeRetryIsolation(t *testing.T) {
	calls := 0
	single := func(context.Context, string) ([]net.IP, error) {
		calls++
		if calls == 1 {
			return nil, context.DeadlineExceeded
		}
		return []net.IP{net.ParseIP("192.0.2.5")}, nil
	}
	a := probeAnswers(t.Context(), observedGame, single, true)
	if a.Error != "" || !a.Retried || a.LookupMS == 0 || len(a.IPs) != 1 || calls != 2 {
		t.Fatal(a, calls)
	}
	calls = 0
	b := probeAnswers(t.Context(), observedGame, single, false)
	if b.Error != "timeout" || b.Retried || b.LookupMS == 0 || calls != 1 {
		t.Fatal(b, calls)
	}
}
