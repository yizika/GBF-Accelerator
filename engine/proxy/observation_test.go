package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gbf-proxy/config"
	"gbf-proxy/telemetry"
)

func testRegion(netip.Addr) string { return "HK" }

var testDirectID = observationID{observedGame, netip.MustParseAddr("192.0.2.45"), "GET"}

func TestObservationReportWindowsAndQuantiles(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 0, 26, 0, time.UTC)
	o := &directObservations{}
	id := testDirectID
	for _, age := range []time.Duration{168 * time.Hour, 50 * time.Hour, 11 * time.Minute} {
		o.record(now.Add(-age), id, true, false, 0, 999)
	}
	o.record(now, id, false, false, 47, 157)
	for _, ms := range []uint16{60, 80, 70, 500, 90} {
		o.record(now, id, true, false, 0, ms)
	}
	o.record(now, id, true, true, 0, 0)
	report := o.report(now, 10, testRegion)
	if len(report.Rows) != 1 || report.Since == nil || !report.Since.Equal(now.Truncate(time.Minute)) {
		t.Fatalf("wrong report %+v", report)
	}
	r := report.Rows[0]
	if !r.Game || r.NewCount != 1 || r.SetupMS != 47 || r.NewMS != 157 || r.ReusedCount != 5 || r.ReusedMS != 80 || r.ReusedP95MS != 500 || r.Failures != 1 || r.Preferred {
		t.Fatalf("wrong row %+v", r)
	}
	if o.report(now, 48*60, testRegion).Rows[0].ReusedCount != 6 || o.report(now, observationMinutes, testRegion).Rows[0].ReusedCount != 7 {
		t.Fatal("wrong retention")
	}
	if o.bins[len(o.bins)-1].Warm[1] != 80 {
		t.Fatal("report sorted live data in place")
	}
	if len(o.report(now.Add(7*24*time.Hour), observationMinutes, testRegion).Rows) != 0 {
		t.Fatal("report includes expired samples")
	}
}

func TestObservationPreferenceRequiresComparableStableSamples(t *testing.T) {
	a := ObservationRow{observationID: testDirectID, ReusedCount: 5, ReusedMS: 80, ReusedP95MS: 120}
	b := a
	b.IP = netip.MustParseAddr("192.0.2.46")
	b.ReusedMS = 100
	for _, tc := range []struct {
		name string
		edit func(*ObservationRow)
		want bool
	}{
		{"exact margin", func(*ObservationRow) {}, true},
		{"too few", func(r *ObservationRow) { r.ReusedCount = 4 }, false},
		{"different method", func(r *ObservationRow) { r.Method = "POST" }, false},
		{"different host", func(r *ObservationRow) { r.Host = defaultGBFHost }, false},
		{"slower tail", func(r *ObservationRow) { r.ReusedP95MS++ }, false},
		{"small lead", func(r *ObservationRow) { r.ReusedMS++ }, false},
		{"more errors", func(r *ObservationRow) { r.Failures++ }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []ObservationRow{b, a}
			tc.edit(&rows[1])
			markPreferred(rows)
			if rows[0].Preferred || rows[1].Preferred != tc.want {
				t.Fatalf("wrong recommendation %+v", rows)
			}
		})
	}
}

func TestObservationPersistencePauseAndRecovery(t *testing.T) {
	dir := t.TempDir()
	s := &ProxyServer{}
	closeFirst := s.StartDirectObservations(dir)
	defer closeFirst()
	s.observations.record(time.Now(), testDirectID, false, false, 75, 88)
	s.SetObservationEnabled(false)
	s.observations.record(time.Now(), testDirectID, true, false, 0, 1)
	closeFirst()
	next := &ProxyServer{}
	stop := next.StartDirectObservations(dir)
	defer stop()
	r := next.DirectObservationReport(48*60, testRegion)
	if r.Enabled || r.StorageError || len(r.Rows) != 1 || r.Rows[0].NewMS != 88 || r.Rows[0].ReusedCount != 0 {
		t.Fatalf("restart mismatch %+v", r)
	}
	next.SetObservationEnabled(true)
	next.observations.record(time.Now(), testDirectID, true, false, 0, 42)
	stop()
	o := &directObservations{path: filepath.Join(dir, observationFile)}
	if err := o.load(time.Now()); err != nil || o.total != 2 || o.paused.Load() {
		t.Fatalf("final flush %v count %d", err, o.total)
	}
	broken := []byte(`{"version":2,"unexpected":true}`)
	if err := os.WriteFile(o.path, broken, 0600); err != nil {
		t.Fatal(err)
	}
	unknown := &ProxyServer{}
	closeThird := unknown.StartDirectObservations(dir)
	unknown.observations.record(time.Now(), testDirectID, true, false, 0, 35)
	closeThird()
	b, err := os.ReadFile(o.path)
	if err != nil || !bytes.Equal(b, broken) || !unknown.ObservationStorageError() {
		t.Fatal("did not preserve unrecognized file")
	}
}

func TestObservationConcurrentSaveBoundAndReload(t *testing.T) {
	o := &directObservations{path: filepath.Join(t.TempDir(), observationFile)}
	now := time.Now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 400 {
				o.record(now, testDirectID, i%2 == 0, false, 34, 98)
				if i%75 == 0 {
					o.flush()
					o.report(now, 10, testRegion)
				}
			}
		})
	}
	wg.Wait()
	o.flush()
	restored := &directObservations{path: o.path}
	if err := restored.load(now); err != nil || restored.total != 1600 {
		t.Fatalf("lost observations %v %d", err, restored.total)
	}
	// Cross the sample cap without creating a large fixture.
	o.bins[0].Failed = observationLimit - o.total
	o.total = observationLimit
	o.record(now.Add(time.Minute), testDirectID, true, false, 0, 99)
	if o.total != 1 || !o.report(now.Add(time.Minute), 10, testRegion).Truncated {
		t.Fatal("oldest bucket was not evicted")
	}
}

func TestObservationIgnoresProxyRetiredRequestsAndUnknownTargets(t *testing.T) {
	o := &directObservations{}
	s := &ProxyServer{observations: o}
	pair := &upstreamClients{api: &http.Client{}, asset: &http.Client{}, peers: &directPeers{}}
	s.primaryClient.Store(pair)
	req, _ := http.NewRequest("GET", "https://"+observedGame+"/rest/test?uid=private", nil)
	if r, a := s.observeDirect(req, &http.Client{}); a != nil || r != req {
		t.Fatal("proxy or unrelated client was observed")
	}
	for _, h := range []string{"unrelated.example", "gbf.akamaized.net.example", "connect.mobage.jp", "personal.granbluefantasy.akamaized.net"} {
		u, _ := http.NewRequest("GET", "https://"+h+"/", nil)
		if _, a := s.observeDirect(u, pair.api); a != nil {
			t.Fatalf("observed %s", h)
		}
	}
	if _, a := s.observeDirect(req, pair.api); a == nil {
		t.Fatal("missing direct observer")
	}
	good := &http.Response{StatusCode: 200}
	info := httptrace.GotConnInfo{Conn: observedTestConn{host: observedGame, ip: "192.0.2.45"}, Reused: true}
	for _, mode := range []string{"redirect", "cancel", "server-error", "network", "dial", "retired"} {
		u, a := s.observeDirect(req, pair.api)
		if mode != "dial" {
			pair.peers.gotConn(u, info)
		}
		switch mode {
		case "redirect":
			pair.peers.gotConn(u, info)
			a.finish(s, good, nil)
		case "cancel":
			a.finish(s, nil, context.Canceled)
		case "server-error":
			a.finish(s, &http.Response{StatusCode: 500}, nil)
		case "network":
			a.finish(s, nil, io.ErrUnexpectedEOF)
		case "dial":
			a.finish(s, nil, &net.OpError{Op: "dial", Addr: info.Conn.RemoteAddr(), Err: errors.New("refused")})
		case "retired":
			s.primaryClient.Store(&upstreamClients{peers: &directPeers{}})
			a.finish(s, good, nil)
		}
	}
	if o.total != 2 || o.bins[0].Failed != 2 {
		t.Fatalf("bad observation filters %+v", o.bins)
	}
}

// The upstream is a private test server. Present a documentation address to
// the observation callback and exercise the actual HTTP/1.1 reuse/replay path.
type testRemoteConn struct{ net.Conn }

func (c testRemoteConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("192.0.2.45"), Port: 443}
}

func TestObservationNoReplayOrSensitiveData(t *testing.T) {
	var requests atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method == http.MethodPost {
			if r.Header.Get("Idempotency-Key") != "secret-header" || r.Header.Get("Cookie") != "session=private" {
				t.Error("business headers changed")
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		_, _ = io.WriteString(w, "unchanged")
	}))
	defer ts.Close()
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.InsecureSkipVerify = true // only the ephemeral loopback fixture
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", ts.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		return testRemoteConn{c}, nil
	}
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	stats := telemetry.NewStats()
	defer stats.Close()
	cfg := config.NewManager("")
	s := NewProxyServer(cfg, nil, nil, stats)
	defer s.Stop()
	setTestAPIClient(s, client)
	s.primaryClient.Store(&upstreamClients{api: client, asset: client, peers: &directPeers{}})
	dir := t.TempDir()
	closeObservations := s.StartDirectObservations(dir)
	defer closeObservations()
	for _, method := range []string{"GET", "GET", "POST"} {
		req, _ := http.NewRequest(method, "https://"+observedGame+"/rest/private-path?uid=private", http.NoBody)
		req.Header.Set("Idempotency-Key", "secret-header")
		req.Header.Set("Cookie", "session=private")
		var reply bytes.Buffer
		s.handleDynamicAPI(&reply, req, observedGame)
		if method == "GET" && (!strings.HasSuffix(reply.String(), "unchanged") || strings.Count(reply.String(), "Set-Cookie:") != 2) {
			t.Fatalf("wrong response %s", reply.String())
		}
		if method == "POST" && !strings.HasPrefix(reply.String(), "HTTP/1.1 502") {
			t.Fatal("expected dropped connection")
		}
	}
	if requests.Load() != 3 {
		t.Fatalf("unexpected upstream attempts %d", requests.Load())
	}
	item, _ := http.NewRequest("GET", "https://"+defaultGBFHost+"/assets/test.png?secret=query", nil)
	for _, prefetch := range []bool{false, true} {
		var resp *http.Response
		var err error
		if prefetch {
			resp, err = client.Do(s.traceAsset(item, s.directPeersFor(client), false))
		} else {
			resp, err = s.doAssetRequest(client, item)
		}
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	closeObservations()
	raw, err := os.ReadFile(filepath.Join(dir, observationFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"private", "secret", "uid=", "session", "unchanged", "rest/", "assets/", "Set-Cookie"} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Fatalf("sensitive data leaked %q", bad)
		}
	}
	report := s.DirectObservationReport(10, testRegion)
	if len(report.Rows) != 3 {
		t.Fatalf("expected three traffic groups %+v", report.Rows)
	}
	for _, r := range report.Rows {
		switch {
		case !r.Game:
			if r.NewCount != 1 || r.ReusedCount != 0 || r.Host != defaultGBFHost {
				t.Fatalf("background fetch counted %+v", r)
			}
		case r.Method == "POST":
			if r.Failures != 1 || r.NewCount+r.ReusedCount != 0 {
				t.Fatalf("invalid POST measurement %+v", r)
			}
		default:
			if r.ReusedCount != 1 || r.NewCount != 1 || r.NewMS < r.SetupMS {
				t.Fatalf("invalid GET timings %+v", r)
			}
		}
	}
}
