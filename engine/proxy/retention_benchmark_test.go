package proxy

import (
	"io"
	"net/http"
	"path/filepath"
	"testing"

	"gbf-proxy/cache"
	"gbf-proxy/config"
	"gbf-proxy/telemetry"
)

// Exercise the entire foreground handler, with no network or browser timing.
func BenchmarkRetentionRAMHit(b *testing.B) {
	for _, mode := range []string{"off", "on"} {
		b.Run(mode, func(b *testing.B) {
			dir := b.TempDir()
			m := cache.NewManager(filepath.Join(dir, "cache"), 16)
			stats := telemetry.NewStats()
			defer stats.Close()
			defer m.Close()
			m.StartRetention(filepath.Join(dir, "usage"), mode == "on", 0, stats)
			s := &ProxyServer{cfgMgr: config.NewManager(""), cacheMgr: m, stats: stats}
			const host = "prd-game-a-granbluefantasy.akamaized.net"
			req, err := http.NewRequest(http.MethodGet, "https://"+host+benchAssetPath, nil)
			if err != nil {
				b.Fatal(err)
			}
			req.RequestURI = benchAssetPath
			body := benchCachedAssetPayload(8 * 1024)
			if _, ok := m.SaveRAM(benchAssetPath, map[string]string{"content-type": "application/javascript"}, body); !ok {
				b.Fatal("seed RAM")
			}
			s.handleStaticAssetLower(io.Discard, req, host, benchAssetPath)
			if _, src := m.Get(benchAssetPath); src != "RAM" {
				b.Fatalf("expected RAM, got %q", src)
			}
			b.ReportAllocs()
			for b.Loop() {
				s.handleStaticAssetLower(io.Discard, req, host, benchAssetPath)
			}
		})
	}
}
