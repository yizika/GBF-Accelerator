package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gbf-proxy/proxy"
)

func TestRequestPeersControlRoute(t *testing.T) {
	c := &ControlServer{}
	for _, tc := range []struct {
		remote string
		want   int
	}{{"127.0.0.1:51200", 200}, {"192.168.1.5:51200", 403}} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8125/api/direct/peers", nil)
		r.RemoteAddr = tc.remote
		w := httptest.NewRecorder()
		c.handleRoute(w, r)
		if w.Code != tc.want {
			t.Fatalf("unexpected status for %s: %d", tc.remote, w.Code)
		}
		if w.Code == 200 && (strings.TrimSpace(w.Body.String()) != "null" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store")) {
			t.Fatal("inactive proxy must not return addresses or allow caching")
		}
	}
}

func TestObservationControlRoute(t *testing.T) {
	c := &ControlServer{proxySrv: &proxy.ProxyServer{}}
	closeStore := c.proxySrv.StartDirectObservations(t.TempDir())
	defer closeStore()
	const path = "http://127.0.0.1:8125/api/direct/observations"
	call := func(method, window, body, remote, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path+window, strings.NewReader(body))
		r.RemoteAddr = remote
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		c.handleRoute(w, r)
		return w
	}
	const local = "127.0.0.1:51200"
	for window, minutes := range map[string]int{"": 2880, "?window=48h": 2880, "?window=10m": 10, "?window=7d": 10080} {
		w := call(http.MethodGet, window, "", local, "")
		var report proxy.ObservationReport
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil || report.Minutes != minutes || report.Rows == nil || !report.Enabled || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("bad response %s %d %s", window, w.Code, w.Body.String())
		}
	}
	for suffix, window := range map[string]string{"": "48h", "&window=7d": "7d", "&window=10m": "10m"} {
		w := call(http.MethodGet, "?download=1"+suffix, "", local, "")
		if w.Code != 200 || w.Header().Get("Content-Disposition") != `attachment; filename="GBF-observations-`+window+`.json"` {
			t.Fatalf("incorrect download for %s: %v", window, w.Header())
		}
	}
	const off = `{"enabled":false}`
	for _, tc := range []struct {
		method, window, body, remote, origin string
		want                                 int
	}{
		{"GET", "", "", "192.168.1.5:51200", "", 403},
		{"POST", "", off, "192.168.1.5:51200", "", 403},
		{"POST", "", off, local, "https://not-local.example", 403},
		{"PUT", "", off, local, "", 405},
		{"GET", "?window=all", "", local, "", 400},
		{"POST", "", `{"enabled":"false"}`, local, "", 400},
		{"POST", "", "{}", local, "", 400},
		{"POST", "", off + strings.Repeat(" ", 512), local, "", 400},
	} {
		if w := call(tc.method, tc.window, tc.body, tc.remote, tc.origin); w.Code != tc.want || !c.proxySrv.ObservationEnabled() {
			t.Fatalf("control isolation failed %+v %d", tc, w.Code)
		}
	}
	if w := call("POST", "", off, local, "http://127.0.0.1:8125"); w.Code != 200 || c.proxySrv.ObservationEnabled() {
		t.Fatalf("did not pause %d", w.Code)
	}
}
