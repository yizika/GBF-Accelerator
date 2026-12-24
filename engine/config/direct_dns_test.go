package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirectDNSConfig(t *testing.T) {
	for _, raw := range []string{" ", "::1", "::ffff:127.0.0.1", "fe80::10%eth0", "fd00::1", "0.0.0.0", "169.254.1.1", "100.64.0.2", "192.168.0.1", "224.1.1.1", "8.8.8.8:53", "example.org"} {
		if _, ok := ParseDNSServer(raw); ok {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{"", "1.1.1.1", "8.8.8.8", "223.5.5.5", "119.29.29.29", "2001:4860:4860::8888"} {
		if got, ok := ParseDNSServer(raw); !ok || got != raw {
			t.Fatal(raw)
		}
	}
	file := filepath.Join(t.TempDir(), "config.json")
	m := NewManager(file)
	c := m.Get()
	if c.DirectDNSServer != "" || c.DirectDNSIPv4Only {
		t.Fatal("must opt in")
	}
	c.DirectDNSServer, c.DirectDNSIPv4Only = "1.1.1.1", true
	if err := m.Commit(c); err != nil {
		t.Fatal(err)
	}
	got := NewManager(file).Get()
	if got.DirectDNSServer != c.DirectDNSServer || !got.DirectDNSIPv4Only {
		t.Fatal("restart")
	}
}

func TestDirectDNSLegacy(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.json")
	for _, tc := range []struct {
		body, server string
		v4           bool
	}{
		{`{"direct_google_dns":true,"dns_probe":true}`, "8.8.8.8", true},
		{`{"direct_google_dns":true,"dns_probe":true,"direct_dns_server":"1.1.1.1"}`, "1.1.1.1", false},
		{`{"direct_google_dns":true,"dns_probe":true,"direct_dns_server":"127.0.0.1"}`, "", false},
	} {
		if err := os.WriteFile(file, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		m := NewManager(file)
		c := m.Get()
		if c.DirectDNSServer != tc.server || c.DirectDNSIPv4Only != tc.v4 || !c.DNSProbe || c.DirectGoogleDNS != tc.v4 {
			t.Fatal("legacy migration")
		}
		if err := m.Commit(c); err != nil {
			t.Fatal(err)
		}
		if got := NewManager(file).Get(); got.DirectDNSServer != tc.server || got.DirectDNSIPv4Only != tc.v4 || !got.DNSProbe {
			t.Fatal("migration lost")
		}
	}
}
