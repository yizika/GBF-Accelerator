package proxy

import (
	"context"
	"crypto/tls"
	"net"
	"net/netip"
	"slices"
	"time"
)

const maxConnectionSamples = 16384

// WaitMS includes resolver cache and singleflight wait, and any system
// fallback. TCPMS covers the entire TCP race up to the winning connection.
type dialStage struct {
	Resolver    string `json:"resolver,omitempty"`
	IPv4Only    bool   `json:"ipv4_only,omitempty"`
	Source      string `json:"source"`
	GoogleQuery bool   `json:"google_query,omitempty"`
	Retried     bool   `json:"retried,omitempty"`
	WaitMS      uint16 `json:"dns_wait_ms"`
	TCPMS       uint16 `json:"tcp_ms"`
	TLSMS       uint16 `json:"tls_ms,omitempty"`
}
type connectionSample struct {
	dialStage
	At        time.Time  `json:"at"`
	Host      string     `json:"host"`
	IP        netip.Addr `json:"ip"`
	ConnID    uint64     `json:"conn_id,omitempty"`
	Method    string     `json:"method,omitempty"`
	Handshake string     `json:"handshake,omitempty"`
}

type pendingDial struct {
	conn    net.Conn
	stage   dialStage
	matched bool
}

// A transport can give the requesting goroutine a pooled connection while
// its dial continues in the background. Never assign that dial to the request.
func dialObserved(ctx context.Context, d *net.Dialer, network, port string, ips []net.IP, onResult func(net.IP, error), start time.Time, stage dialStage) (net.Conn, error) {
	sample, _ := ctx.Value(observationKey{}).(*requestSample)
	if sample == nil || port != "443" {
		return dialHappyEyeballs(ctx, d, network, port, ips, onResult)
	}
	tcpStart := time.Now()
	conn, err := dialHappyEyeballs(ctx, d, network, port, ips, onResult)
	if tcp, ok := conn.(*net.TCPConn); ok && err == nil {
		stage.WaitMS = elapsedMS(tcpStart.Sub(start))
		stage.TCPMS = elapsedMS(time.Since(tcpStart))
		sample.mu.Lock()
		if sample.calls == 0 {
			if sample.owner != nil {
				conn = &observedTCP{TCPConn: tcp, opened: time.Now(), owner: sample.owner}
			}
			sample.dial = &pendingDial{conn: conn, stage: stage}
		}
		sample.mu.Unlock()
	}
	return conn, err
}

func recordHandshake(ctx context.Context, duration time.Duration) {
	if sample, _ := ctx.Value(observationKey{}).(*requestSample); sample != nil {
		sample.mu.Lock()
		if sample.dial != nil && sample.calls == 0 {
			sample.dial.stage.TLSMS = elapsedMS(duration)
		}
		sample.mu.Unlock()
	}
}

func (d *pendingDial) match(conn net.Conn) {
	if tlsConn, ok := conn.(*tls.Conn); ok {
		d.matched = tlsConn.NetConn() == d.conn
	}
}

func (o *directObservations) recordConnection(row connectionSample) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.paused.Load() {
		return
	}
	if len(o.week) >= maxConnectionSamples {
		o.week = o.week[1:]
	}
	o.week = append(o.week, row)
	o.connections = o.week[len(o.week)-min(len(o.week), len(o.connections)+1):]
	o.dirty = true
}

type ConnectionSummary struct {
	Total     int    `json:"total"`
	Google    int    `json:"google"`
	Specified int    `json:"specified"`
	Fallback  int    `json:"fallback"`
	Retried   int    `json:"retried"`
	TCPMS     uint16 `json:"tcp_ms"`
	TLSMS     uint16 `json:"tls_ms"`
}

// Disclose only aggregate timings in the on-demand DNS panel. The underlying
// records stay in the local observations file.
func (s *ProxyServer) ConnectionSummary(since time.Time) ConnectionSummary {
	var result ConnectionSummary
	o := s.observations
	if o == nil {
		return result
	}
	o.mu.Lock()
	rows := slices.Clone(o.connections)
	o.mu.Unlock()
	var tcp, tlsTimes []uint16
	for _, r := range rows {
		if r.At.Before(since) {
			continue
		}
		result.Total++
		switch r.Source {
		case "google":
			result.Google++
			result.Specified++
		case "specified":
			result.Specified++
		case "fallback":
			result.Fallback++
		}
		if r.Retried {
			result.Retried++
		}
		tcp = append(tcp, r.TCPMS)
		if r.TLSMS != 0 {
			tlsTimes = append(tlsTimes, r.TLSMS)
		}
	}
	slices.Sort(tcp)
	slices.Sort(tlsTimes)
	result.TCPMS = percentileMS(tcp, 50)
	result.TLSMS = percentileMS(tlsTimes, 50)
	return result
}
