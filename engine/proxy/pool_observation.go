package proxy

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

const (
	maxPoolUses    = 100000
	maxSessionBins = 7 * 24 * 60
)

// One matched foreground acquisition. No headers, URL, socket addresses of
// clients, TLS ticket contents, cache keys or free-form errors are collected.
type poolUse struct {
	At        int64      `json:"at_ms"`
	ID        uint64     `json:"conn_id"`
	Host      string     `json:"host"`
	IP        netip.Addr `json:"ip"`
	Method    string     `json:"method"`
	Reused    bool       `json:"reused"`
	Idle      bool       `json:"was_idle,omitempty"`
	IdleMS    int64      `json:"idle_ms,omitempty"`
	AcquireUS int64      `json:"acquire_us"`
	GapMS     int64      `json:"gap_ms"` // -1 on first request
	InFlight  int        `json:"other_in_flight"`
	Handshake string     `json:"handshake,omitempty"`
	H2        bool       `json:"h2,omitempty"`
	End       string     `json:"signal,omitempty"`
	Rejected  bool       `json:"idle_rejected,omitempty"`
}

type hostActivity struct {
	last   time.Time
	active int
}

type closedTCP struct {
	ID         uint64 `json:"conn_id"`
	At         int64  `json:"at_ms"`
	LifetimeMS int64  `json:"lifetime_ms"`
}

// Delegate all I/O to the original TCP socket. Close records the local end
// of its lifetime, without inferring who initiated the shutdown.
type observedTCP struct {
	*net.TCPConn
	opened time.Time
	owner  *directObservations
	id     atomic.Uint64
	closed atomic.Bool
}

func (c *observedTCP) Close() error {
	err := c.TCPConn.Close()
	if c.closed.Swap(true) {
		return err
	}
	id := c.id.Load()
	o := c.owner
	if id == 0 || o.paused.Load() {
		return err
	}
	now := time.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.paused.Load() {
		if len(o.closed) >= maxConnectionSamples {
			o.closed = o.closed[1:]
		}
		o.closed = append(o.closed, closedTCP{id, now.UnixMilli(), now.Sub(c.opened).Milliseconds()})
		o.dirty = true
	}
	return err
}

type poolTracking struct {
	mu    sync.Mutex
	hosts map[string]*hostActivity
	ids   map[weak.Pointer[tls.Conn]]uint64
	seq   uint64
}

func (t *poolTracking) begin(a *requestSample) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hosts == nil {
		t.hosts = make(map[string]*hostActivity)
	}
	h := t.hosts[a.host]
	if h == nil {
		h = &hostActivity{}
		t.hosts[a.host] = h
	}
	a.use.GapMS = -1
	if !h.last.IsZero() {
		a.use.GapMS = max(0, a.started.Sub(h.last).Milliseconds())
	}
	a.use.InFlight = h.active
	h.active++
	if a.started.After(h.last) {
		h.last = a.started
	}
}

func (t *poolTracking) done(host string) {
	t.mu.Lock()
	t.hosts[host].active--
	t.mu.Unlock()
}

// Weak keys do not extend the lifetime of a pooled socket. A reused connection
// first observed mid-life is flagged as reused, not counted as a new handshake.
func (t *poolTracking) id(c *tls.Conn) uint64 {
	k := weak.Make(c)
	t.mu.Lock()
	defer t.mu.Unlock()
	if id := t.ids[k]; id != 0 {
		return id
	}
	if t.ids == nil {
		t.ids = make(map[weak.Pointer[tls.Conn]]uint64)
	}
	if len(t.ids) >= 256 {
		for key := range t.ids {
			if key.Value() == nil {
				delete(t.ids, key)
			}
		}
		if len(t.ids) >= 512 {
			clear(t.ids)
		}
	}
	t.seq++
	t.ids[k] = t.seq
	return t.seq
}

func (a *requestSample) acquired(info httptrace.GotConnInfo, peer DirectPeer) {
	tc, ok := info.Conn.(*tls.Conn)
	if !ok || a.owner == nil || peer.Host != a.host || !observationIP(peer.IP) {
		return
	}
	u := &a.use
	u.At = peer.LastSeen.UnixMilli()
	u.ID = a.owner.tracking.id(tc)
	if c, ok := tc.NetConn().(*observedTCP); ok {
		c.id.CompareAndSwap(0, u.ID)
		u.ID = c.id.Load()
	}
	u.Method, u.Host, u.IP = a.method, a.host, peer.IP
	u.Reused, u.Idle = info.Reused, info.WasIdle
	if info.WasIdle {
		u.IdleMS = info.IdleTime.Milliseconds()
	}
	u.AcquireUS = max(0, peer.LastSeen.Sub(a.getConn).Microseconds())
	if !info.Reused {
		state := tc.ConnectionState()
		if state.HandshakeComplete {
			u.Handshake = "full"
			if state.DidResume {
				u.Handshake = "resumed"
			}
		}
	}
}

// Add instrumentation to the existing callbacks without replacing the API
// replay guard. PutIdleConn may run after Do returns, or not at all (HTTP/2).
func tracePool(req *http.Request, trace *httptrace.ClientTrace) {
	a, _ := req.Context().Value(observationKey{}).(*requestSample)
	if a == nil {
		return
	}
	previous := trace.GetConn
	trace.GetConn = func(addr string) {
		if previous != nil {
			previous(addr)
		}
		a.mu.Lock()
		a.getConn = time.Now()
		a.mu.Unlock()
	}
	trace.PutIdleConn = func(err error) {
		if err == nil {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.use.Rejected = true
		if !a.saved {
			return
		}
		o := a.owner
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.paused.Load() {
			return
		}
		for i := len(o.pool) - 1; i >= 0; i-- {
			if o.pool[i].ID == a.use.ID && o.pool[i].At == a.use.At {
				o.pool[i].Rejected = true
				o.dirty = true
				break
			}
		}
	}
}

func (a *requestSample) saveUse(resp *http.Response, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	o := a.owner
	if o == nil || a.calls != 1 || a.use.ID == 0 {
		return
	}
	u := a.use
	if resp != nil {
		u.H2 = resp.ProtoMajor == 2
		if resp.Close {
			u.End = "response_close"
		}
	}
	if err != nil {
		var ne net.Error
		switch {
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			u.End = "eof"
		case errors.As(err, &ne) && ne.Timeout():
			u.End = "timeout"
		default:
			u.End = "error"
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.paused.Load() {
		return
	}
	if len(o.pool) >= maxPoolUses {
		o.pool = o.pool[1:]
	}
	o.pool = append(o.pool, u)
	o.dirty = true
	a.saved = true
}

// ClientSessionCache.Get receives no request context. Count all direct cache
// lookups separately (including asset prefetch). Never infer resumption from
// a hit. Only ConnectionState.DidResume on an actual handshake establishes it.
type sessionCount struct {
	Minute    int64  `json:"minute"`
	API       uint64 `json:"api"`
	APIHits   uint64 `json:"api_hits"`
	Assets    uint64 `json:"assets"`
	AssetHits uint64 `json:"asset_hits"`
}

type countingTLSCache struct {
	tls.ClientSessionCache
	server *ProxyServer
	pair   *upstreamClients
	asset  bool
}

func (c countingTLSCache) Get(key string) (*tls.ClientSessionState, bool) {
	value, hit := c.ClientSessionCache.Get(key)
	if c.server.primaryClient.Load() != c.pair || !observationTarget(key, "GET") {
		return value, hit
	}
	o := c.server.observations
	if o == nil || o.paused.Load() {
		return value, hit
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.paused.Load() {
		return value, hit
	}
	minute := time.Now().Unix() / 60
	if n := len(o.sessions); n == 0 || o.sessions[n-1].Minute != minute {
		if n >= maxSessionBins {
			o.sessions = o.sessions[1:]
		}
		o.sessions = append(o.sessions, sessionCount{Minute: minute})
	}
	r := &o.sessions[len(o.sessions)-1]
	if c.asset {
		r.Assets++
		if hit {
			r.AssetHits++
		}
	} else {
		r.API++
		if hit {
			r.APIHits++
		}
	}
	o.dirty = true
	return value, hit
}

func (s *ProxyServer) countDirectSessions(pair *upstreamClients) {
	for _, cl := range []*http.Client{pair.api, pair.asset} {
		cfg := cl.Transport.(*http.Transport).TLSClientConfig
		cfg.ClientSessionCache = countingTLSCache{cfg.ClientSessionCache, s, pair, cl == pair.asset}
	}
}

func validHandshake(v string) bool { return v == "" || v == "full" || v == "resumed" }

func (o *directObservations) loadPool(state observationFileData) error {
	var seq uint64
	if len(state.Closed) > maxConnectionSamples {
		return errors.New("excessive closure history")
	}
	for _, r := range state.Closed {
		if r.ID == 0 || r.At <= 0 || r.LifetimeMS < 0 {
			return errors.New("invalid TCP lifetime")
		}
		seq = max(seq, r.ID)
	}
	for _, row := range state.Connections {
		seq = max(seq, row.ConnID)
	}
	for _, u := range state.Pool {
		if !observationTarget(u.Host, u.Method) || !observationIP(u.IP) || u.ID == 0 || u.At <= 0 || !validHandshake(u.Handshake) ||
			(u.Reused && u.Handshake != "") || u.IdleMS < 0 || u.AcquireUS < 0 || u.GapMS < -1 || u.InFlight < 0 {
			return errors.New("invalid pool observation")
		}
		switch u.End {
		case "", "response_close", "eof", "timeout", "error":
		default:
			return errors.New("invalid pool signal")
		}
		seq = max(seq, u.ID)
	}
	for _, r := range state.Sessions {
		if r.APIHits > r.API || r.AssetHits > r.Assets {
			return errors.New("invalid TLS counters")
		}
	}
	if seq >= 1<<63 {
		return errors.New("invalid connection ID")
	}
	o.tracking.seq = seq
	o.closed = state.Closed
	o.pool, o.sessions = state.Pool, state.Sessions
	return nil
}

func (o *directObservations) prunePoolLocked(now time.Time) {
	n, m, k := len(o.pool), len(o.sessions), len(o.closed)
	from, to := now.Add(-observationWeek).UnixMilli(), now.UnixMilli()
	o.pool = slices.DeleteFunc(o.pool, func(u poolUse) bool { return u.At <= from || u.At > to })
	o.sessions = slices.DeleteFunc(o.sessions, func(r sessionCount) bool { return r.Minute <= from/60000 || r.Minute > to/60000 })
	o.closed = slices.DeleteFunc(o.closed, func(r closedTCP) bool { return r.At <= from || r.At > to })
	if len(o.pool) != n || len(o.sessions) != m || len(o.closed) != k {
		o.dirty = true
	}
}
