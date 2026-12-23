package proxy

import (
	"context"
	"net"
	"strings"
	"time"
)

const googleDNSTimeout = 1500 * time.Millisecond

// Keep this resolver private. The system resolver still handles proxy endpoints,
// security checks and other traffic. The trailing dot prevents suffix searches.
var googleResolver = &net.Resolver{
	PreferGo: true,
	Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, "8.8.8.8:53")
	},
}

type dnsLookup func(context.Context, string) ([]net.IP, error)

func lookupGoogle(ctx context.Context, host string) ([]net.IP, error) {
	return googleResolver.LookupIP(ctx, "ip", host+".")
}

func googleTarget(host, port string) bool {
	return port == "443" && (host == observedGame || observationCDN.MatchString(host))
}

func googleOrSystem(ctx context.Context, host string, google, system dnsLookup) ([]net.IP, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline, cancel := context.WithTimeout(ctx, googleDNSTimeout)
	ips, err := google(deadline, host)
	cancel()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err == nil {
		valid := make([]net.IP, 0, len(ips))
		for _, ip := range ips {
			if ip.IsGlobalUnicast() && !ip.IsPrivate() {
				valid = append(valid, ip)
			}
		}
		if len(valid) > 0 {
			return valid, nil
		}
	}
	// No connection or HTTP request has been attempted at this point.
	return system(ctx, host)
}

func (s *ProxyServer) googleDirectDialer(cache *dnsCache) func(context.Context, string, string) (net.Conn, error) {
	resolve := func(ctx context.Context, host string) ([]net.IP, error) {
		return googleOrSystem(ctx, host, lookupGoogle, s.resolveHostIPs)
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 15 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		host = strings.TrimSuffix(strings.ToLower(host), ".")
		if err != nil || !googleTarget(host, port) {
			return s.directDialContext(ctx, network, addr)
		}
		ips, err := cache.lookup(ctx, host, resolve)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, &net.DNSError{Err: "no addresses", Name: host}
		}
		return dialHappyEyeballs(ctx, dialer, network, port, ips, cache.recordDialResult)
	}
}
