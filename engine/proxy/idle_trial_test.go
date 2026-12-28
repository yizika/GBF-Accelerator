package proxy

import (
	"net/http"
	"testing"
	"time"

	"gbf-proxy/config"
)

func TestIdleTrialIsolatesAPIExpiry(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DirectMode, cfg.DirectDNSServer, cfg.DirectDNSIPv4Only = true, "8.8.8.8", true
	cfg.APIMaxConnections, cfg.APIMaxKeepalive = 16, 4
	cfg.AssetMaxConnections, cfg.AssetMaxKeepalive, cfg.AssetKeepaliveExpiry = 32, 16, 60
	s := &ProxyServer{failover: newFailoverManager()}
	for _, seconds := range []int{20, 45} {
		cfg.APIKeepaliveExpiry = float64(seconds)
		s.updateClients(&cfg)
		p := s.primaryClient.Load()
		api := p.api.Transport.(*http.Transport)
		asset := p.asset.Transport.(*http.Transport)
		if api.IdleConnTimeout != time.Duration(seconds)*time.Second || api.MaxIdleConnsPerHost != 4 ||
			api.MaxConnsPerHost != 16 || api.ForceAttemptHTTP2 || api.TLSClientConfig.ClientSessionCache == nil {
			t.Fatalf("unexpected API transport for %ds trial", seconds)
		}
		if asset.IdleConnTimeout != time.Minute || asset.MaxIdleConnsPerHost != 16 || asset.MaxConnsPerHost != 32 ||
			!asset.ForceAttemptHTTP2 || asset.TLSClientConfig.ClientSessionCache == nil {
			t.Fatal("asset transport changed")
		}
		if p.resolver == nil || !p.resolver.ipv4Only || p.resolver.server != cfg.DirectDNSServer {
			t.Fatal("resolver settings changed")
		}
	}
}
