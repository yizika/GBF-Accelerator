package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"gbf-proxy/proxy"
)

func TestGBFDNSControl(t *testing.T) {
	ctrl, cleanup := setupTestControlServer(t)
	defer cleanup()
	const path = "/api/config/apply"
	for _, body := range []string{`{"direct_google_dns":"true"}`, `{"direct_google_dns":true,"dns_probe":1}`} {
		if w := postControl(ctrl, path, []byte(body)); w.Code != 400 || ctrl.cfgMgr.Get().DirectGoogleDNS || ctrl.cfgMgr.Get().DNSProbe {
			t.Fatal(w.Code, w.Body)
		}
	}
	if w := postControl(ctrl, path, []byte(`{"direct_google_dns":true,"dns_probe":true}`)); w.Code != 200 || !ctrl.cfgMgr.Get().DNSProbe || !ctrl.cfgMgr.Get().DirectGoogleDNS || ctrl.cfgMgr.Get().DirectMode {
		t.Fatal(w.Code, w.Body)
	}
	ctrl.proxySrv = &proxy.ProxyServer{}
	for _, tc := range []struct {
		method, remote string
		code           int
	}{
		{"GET", "192.168.1.2:51322", 403}, {"POST", "127.0.0.1:51202", 405}, {"GET", "127.0.0.1:51202", 200},
	} {
		r := httptest.NewRequest(tc.method, "http://127.0.0.1:8125/api/direct/dns", nil)
		r.RemoteAddr = tc.remote
		w := httptest.NewRecorder()
		ctrl.handleRoute(w, r)
		if w.Code != tc.code {
			t.Fatal(w.Code, w.Body)
		}
		if w.Code == http.StatusOK {
			var got struct{ Recent []proxy.DNSRound }
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Recent == nil || len(got.Recent) != 0 {
				t.Fatal(w.Body)
			}
		}
	}
}

func TestGBFDNSRegions(t *testing.T) {
	for ip, code := range map[string]string{"2.19.96.100": "DE", "23.52.40.10": "SG", "23.53.1.10": "FR", "2.18.242.0": "NL"} {
		if got := directRegion(netip.MustParseAddr(ip)); got != code {
			t.Errorf("%s %q", ip, got)
		}
	}
}
