package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"gbf-proxy/config"
)

const (
	probeAsset     = "prd-game-a-granbluefantasy.akamaized.net"
	probePeriod    = 5 * time.Minute
	probeRetention = 48 * time.Hour
	probeLimit     = int(probeRetention / probePeriod)
	weekLimit      = int(observationWeek / probePeriod)
	probeIPLimit   = 8
	probeFileLimit = 4 << 20
)

type DNSAnswers struct {
	IPs      []netip.Addr `json:"ips,omitempty"`
	Error    string       `json:"error,omitempty"`
	LookupMS uint16       `json:"lookup_ms,omitempty"`
	Retried  bool         `json:"retried,omitempty"`
}
type DNSPair struct {
	System DNSAnswers `json:"system"`
	Google DNSAnswers `json:"google"`
}
type DNSRound struct {
	At         time.Time `json:"at"`
	GoogleIPv4 bool      `json:"google_ipv4,omitempty"`
	Game       DNSPair   `json:"game"`
	Assets     DNSPair   `json:"assets"`
}

type dnsHistory struct {
	mu     sync.Mutex
	rows   []DNSRound // Recent dashboard window, backed by week.
	week   []DNSRound
	path   string
	failed bool
}

func probeAnswers(ctx context.Context, host string, lookup dnsLookup, google bool) (result DNSAnswers) {
	start := time.Now()
	var ips []net.IP
	var err error
	var retried bool
	if google {
		ips, retried, err = queryWithRetry(ctx, host, lookup)
	} else {
		ips, err = lookup(ctx, host)
	}
	defer func() {
		result.LookupMS = elapsedMS(time.Since(start))
		result.Retried = retried
	}()
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
			return DNSAnswers{Error: "timeout"}
		}
		return DNSAnswers{Error: "failed"}
	}
	var list []netip.Addr
	for _, ip := range ips {
		if addr, ok := netip.AddrFromSlice(ip); ok && observationIP(addr.Unmap()) {
			list = append(list, addr.Unmap())
		}
	}
	if len(list) == 0 {
		return DNSAnswers{Error: "empty"}
	}
	slices.SortFunc(list, netip.Addr.Compare)
	list = slices.Compact(list)
	return DNSAnswers{IPs: list[:min(len(list), probeIPLimit)]}
}

// Run only fixed-name lookups, with no routing fallback, transport cache or
// game connection. Sorting the sets ignores DNS round-robin order changes.
func probeDNS(ctx context.Context, system, google dnsLookup) DNSRound {
	ctx, cancel := context.WithTimeout(ctx, directDNSTimeout)
	defer cancel()
	row := DNSRound{At: time.Now().UTC(), GoogleIPv4: true}
	var wg sync.WaitGroup
	for host, pair := range map[string]*DNSPair{observedGame: &row.Game, probeAsset: &row.Assets} {
		wg.Go(func() { pair.System = probeAnswers(ctx, host, system, false) })
		wg.Go(func() { pair.Google = probeAnswers(ctx, host, google, true) })
	}
	wg.Wait()
	return row
}

func validDNSRows(rows []DNSRound) bool {
	if len(rows) > weekLimit {
		return false
	}
	for i, r := range rows {
		if r.At.IsZero() || (i > 0 && !r.At.After(rows[i-1].At)) {
			return false
		}
		for _, a := range []DNSAnswers{r.Game.System, r.Game.Google, r.Assets.System, r.Assets.Google} {
			if len(a.IPs) > probeIPLimit || (a.Error != "" && a.Error != "timeout" && a.Error != "failed" && a.Error != "empty") {
				return false
			}
			for _, ip := range a.IPs {
				if !observationIP(ip) {
					return false
				}
			}
		}
	}
	return true
}

func (h *dnsHistory) load() {
	f, err := os.Open(h.path)
	if os.IsNotExist(err) {
		return
	}
	if err == nil {
		defer f.Close()
		var raw []byte
		raw, err = io.ReadAll(io.LimitReader(f, probeFileLimit+1))
		if err == nil && len(raw) <= probeFileLimit && json.Unmarshal(raw, &h.week) == nil && validDNSRows(h.week) {
			if len(h.week) > 0 {
				h.recent(h.week[len(h.week)-1].At)
			}
			return
		}
	}
	// Preserve unreadable files, continue in memory and report the error.
	h.rows = nil
	h.week = nil
	h.failed = true
	h.path = ""
}

func (h *dnsHistory) recent(now time.Time) {
	h.rows = h.week[max(0, len(h.week)-probeLimit):]
	for len(h.rows) > 0 && !h.rows[0].At.After(now.Add(-probeRetention)) {
		h.rows = h.rows[1:]
	}
}

// Only the worker writes. Readers never wait for DNS or disk I/O.
func (h *dnsHistory) update(now time.Time, row *DNSRound) time.Duration {
	h.mu.Lock()
	before := len(h.week)
	h.week = slices.DeleteFunc(h.week, func(r DNSRound) bool { return r.At.After(now) || !r.At.After(now.Add(-observationWeek)) })
	if row != nil {
		h.week = append(h.week, *row)
		if len(h.week) > weekLimit {
			h.week = h.week[len(h.week)-weekLimit:]
		}
	}
	h.recent(now)
	rows := h.week
	save := h.path != "" && (row != nil || before != len(rows) || h.failed)
	h.mu.Unlock()
	if save {
		err := saveLocalHistory(h.path, rows)
		h.mu.Lock()
		h.failed = err != nil
		h.mu.Unlock()
	}
	if len(rows) == 0 {
		return 0
	}
	return max(0, rows[len(rows)-1].At.Add(probePeriod).Sub(now))
}

// StartDNSHistory runs once for the app lifetime, also in proxy mode. Settings
// changes wake a single worker. Never queue catch-up rounds after sleep.
func (s *ProxyServer) StartDNSHistory(baseDir string) func() {
	h := &dnsHistory{path: filepath.Join(baseDir, "dns-observations.json")}
	h.load()
	s.dnsHistory = h
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	// Only a successfully persisted opt-in may enable external queries.
	var enabled atomic.Bool
	enabled.Store(s.cfgMgr.Get().DNSProbe)
	s.cfgMgr.OnUpdate(func(cfg *config.Config) {
		if enabled.Swap(cfg.DNSProbe) == cfg.DNSProbe {
			return
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			wait := h.update(time.Now(), nil)
			if !enabled.Load() {
				wait = probePeriod
			} else if wait == 0 {
				row := probeDNS(ctx, s.resolveHostIPs, lookupGoogle)
				if ctx.Err() != nil {
					return
				}
				if !enabled.Load() {
					continue
				}
				wait = h.update(time.Now(), &row)
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(wait):
			}
		}
	}()
	return sync.OnceFunc(func() { cancel(); <-done })
}

func (s *ProxyServer) DNSHistory() ([]DNSRound, bool) {
	h := s.dnsHistory
	if h == nil {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.rows), h.failed
}
