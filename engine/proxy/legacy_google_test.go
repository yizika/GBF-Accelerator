package proxy

import (
	"context"
	"net"
)

// Bind the original Google regression suite to the generalized implementation.
const googleDNSTimeout = directDNSTimeout

var googleA = queryWithRetry
var googleTarget = directDNSTarget
var googleOrSystem = specifiedOrSystem

func (s *ProxyServer) resolveDirectGoogle(ctx context.Context, host string, cache *dnsCache, once dnsLookup, stage *dialStage) ([]net.IP, error) {
	r := directResolver{server: "8.8.8.8", ipv4Only: true, cache: cache}
	return r.resolve(ctx, host, once, func(ctx context.Context, name string) ([]net.IP, error) {
		return s.dnsCache.lookup(ctx, name, s.resolveHostIPs)
	}, stage)
}
