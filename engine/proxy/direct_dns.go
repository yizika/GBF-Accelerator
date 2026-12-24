package proxy

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"
)

const (
	googleDNSTimeout = 1500 * time.Millisecond
	googleFirstTry   = 700 * time.Millisecond
)

type dnsLookup func(context.Context, string) ([]net.IP, error)

func lookupGoogle(ctx context.Context, host string) ([]net.IP, error) {
	// A private resolver per attempt prevents a retry joining a timed-out
	// lookup. Limit the OS server loop to one UDP exchange plus TCP on truncation.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var udp, tcp bool
	resolver := net.Resolver{PreferGo: true, Dial: func(_ context.Context, network, _ string) (net.Conn, error) {
		if network == "udp" && !udp {
			udp = true
		} else if network == "tcp" && !tcp {
			tcp = true
		} else {
			return nil, context.DeadlineExceeded
		}
		c, err := (&net.Dialer{}).DialContext(ctx, network, "8.8.8.8:53")
		if err == nil {
			// LookupIP can return before its internal, five-second read ends.
			context.AfterFunc(ctx, func() { _ = c.Close() })
		}
		return c, err
	}}
	return resolver.LookupIP(ctx, "ip4", host+".")
}

// Both the comparison worker and real direct lookups use the same budget.
// Only a transient DNS failure permits a second query, never an HTTP replay.
func googleA(ctx context.Context, host string, once dnsLookup) ([]net.IP, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, googleDNSTimeout)
	defer cancel()
	first, stop := context.WithTimeout(ctx, googleFirstTry)
	ips, err := once(first, host)
	timedOut := errors.Is(first.Err(), context.DeadlineExceeded)
	stop()
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	var ne net.Error
	if err == nil || !(timedOut || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &ne) && (ne.Timeout() || ne.Temporary()))) {
		return ips, false, err
	}
	ips, err = once(ctx, host)
	if ctx.Err() != nil {
		return nil, true, ctx.Err()
	}
	return ips, true, err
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

// Keep system answers out of Google's cache. A failed background refresh
// must leave the original hard expiry intact, even if system DNS works.
func (s *ProxyServer) resolveDirectGoogle(ctx context.Context, host string, cache *dnsCache, once dnsLookup, stage *dialStage) ([]net.IP, error) {
	stage.Source = "google"
	return googleOrSystem(ctx, host, func(ctx context.Context, name string) ([]net.IP, error) {
		return cache.lookup(ctx, name, func(lookupCtx context.Context, key string) ([]net.IP, error) {
			ips, retried, err := googleA(lookupCtx, key, once)
			// Background refreshes use a separate context and must never mutate
			// a foreground connection's sample after lookup has returned.
			if lookupCtx == ctx {
				stage.GoogleQuery = true
				stage.Retried = retried
			}
			if err != nil {
				return nil, err
			}
			valid := make([]net.IP, 0, len(ips))
			for _, ip := range ips {
				if ip.To4() != nil && ip.IsGlobalUnicast() && !ip.IsPrivate() {
					valid = append(valid, ip)
				}
			}
			if len(valid) == 0 {
				return nil, &net.DNSError{Name: key, Err: "no public IPv4 addresses"}
			}
			return valid, nil
		})
	}, func(ctx context.Context, name string) ([]net.IP, error) {
		stage.Source = "fallback"
		return s.dnsCache.lookup(ctx, name, s.resolveHostIPs)
	})
}

func (s *ProxyServer) googleDirectDialer(cache *dnsCache) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 15 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		host = strings.TrimSuffix(strings.ToLower(host), ".")
		if err != nil || !googleTarget(host, port) {
			return s.directDialContext(ctx, network, addr)
		}
		var stage dialStage
		start := time.Now()
		ips, err := s.resolveDirectGoogle(ctx, host, cache, lookupGoogle, &stage)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, &net.DNSError{Err: "no addresses", Name: host}
		}
		return dialObserved(ctx, dialer, network, port, ips, cache.recordDialResult, start, stage)
	}
}
