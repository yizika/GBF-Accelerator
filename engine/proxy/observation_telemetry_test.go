package proxy

import (
	"crypto/tls"
	"net/http"
	"net/http/httptrace"
	"testing"

	"gbf-proxy/config"
	"gbf-proxy/telemetry"
)

func TestDirectObservationAndStageTelemetryIsolation(t *testing.T) {
	for _, tt := range []struct {
		name                           string
		api, enabled, prefetch, paused bool
		wantStages, wantRows           int
	}{
		{name: "foreground_asset", enabled: true, wantStages: 1, wantRows: 1},
		{name: "foreground_api", api: true, enabled: true, wantStages: 1, wantRows: 1},
		{name: "prefetch", enabled: true, prefetch: true},
		{name: "telemetry_off_asset", wantRows: 1},
		{name: "telemetry_off_api", api: true, wantRows: 1},
		{name: "observations_paused_asset", enabled: true, paused: true, wantStages: 1},
		{name: "observations_paused_api", api: true, enabled: true, paused: true, wantStages: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.NewManager("")
			if _, err := cfg.UpdateWithError(func(c *config.Config) {
				c.DirectMode = true
				c.EnableAPITelemetry = tt.enabled
			}); err != nil {
				t.Fatal(err)
			}
			stats := telemetry.NewStats()
			defer stats.Close()
			s := NewProxyServer(cfg, nil, nil, stats)
			defer s.Stop()
			s.observations = &directObservations{}
			s.observations.paused.Store(tt.paused)
			host, cl := defaultGBFHost, s.getAssetClient()
			if tt.api {
				host, cl = observedGame, s.getAPIClient()
			}
			req, err := http.NewRequest(http.MethodGet, "https://"+host+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			var sample *requestSample
			if !tt.prefetch {
				req, sample = s.observeDirect(req, cl)
			}
			if tt.api {
				traced, cancel := s.prepareAPIRequestTrace(req, cl, nil)
				defer cancel(nil)
				req = traced
			} else {
				req = s.traceAsset(req, s.directPeersFor(cl), s.telemetryEnabled() && !tt.prefetch)
			}
			tr := httptrace.ContextClientTrace(req.Context())
			if tr == nil || tr.GotConn == nil {
				t.Fatal("direct connection observer disappeared")
			}
			if tt.wantStages == 1 {
				if tr.DNSStart == nil || tr.DNSDone == nil || tr.ConnectStart == nil || tr.ConnectDone == nil ||
					tr.TLSHandshakeStart == nil || tr.TLSHandshakeDone == nil || tr.WroteRequest == nil || tr.GotFirstResponseByte == nil {
					t.Fatal("lost stage trace")
				}
				tr.DNSStart(httptrace.DNSStartInfo{})
				tr.DNSDone(httptrace.DNSDoneInfo{})
				tr.ConnectStart("tcp", "192.0.2.20:443")
				tr.ConnectDone("tcp", "192.0.2.20:443", nil)
				tr.TLSHandshakeStart()
				tr.TLSHandshakeDone(tls.ConnectionState{}, nil)
			} else if tr.DNSStart != nil || tr.DNSDone != nil || tr.ConnectStart != nil || tr.ConnectDone != nil ||
				tr.TLSHandshakeStart != nil || tr.TLSHandshakeDone != nil || tr.WroteRequest != nil || tr.GotFirstResponseByte != nil {
				t.Fatal("leaked stage trace")
			}
			tr.GotConn(httptrace.GotConnInfo{Conn: observedTestConn{host: host, ip: "192.0.2.20"}})
			if tt.wantStages == 1 {
				tr.WroteRequest(httptrace.WroteRequestInfo{})
				tr.GotFirstResponseByte()
				tr.GotFirstResponseByte() // Duplicate callbacks must not count the same request twice.
			}
			sample.finish(s, &http.Response{StatusCode: http.StatusOK}, nil)
			if rows := s.DirectObservationReport(10, testRegion).Rows; len(rows) != tt.wantRows || len(rows) > 0 && (rows[0].NewCount != 1 || rows[0].Game != tt.api) {
				t.Fatalf("wrong observation %+v", rows)
			}
			for stage, got := range map[string]int{
				"dns":             stats.UpstreamDNSSnapshot().Samples,
				"tcp":             stats.UpstreamConnectSnapshot().Samples,
				"tls":             stats.UpstreamTLSSnapshot().Samples,
				"ttfb":            stats.UpstreamTTFBSnapshot().Samples,
				"new connections": int(stats.NewConns.Load()),
			} {
				if got != tt.wantStages {
					t.Fatalf("%s count %d, want %d", stage, got, tt.wantStages)
				}
			}
			g, a := s.RequestPeers()
			if len(g)+len(a) != 1 {
				t.Fatal("recent direct address not retained")
			}
		})
	}
}
