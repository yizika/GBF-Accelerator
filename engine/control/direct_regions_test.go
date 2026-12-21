package control

import (
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"gbf-proxy/proxy"
)

func TestDirectRegionRanges(t *testing.T) {
	if len(directRegions()) == 0 {
		t.Fatal("missing, corrupt or unsorted region table")
	}
	for address, want := range map[string]string{
		"23.33.126.0": "HK", "23.33.126.255": "HK", "23.33.127.0": "JP",
		"23.206.203.4": "HK", "::ffff:23.208.12.142": "HK",
		"2001:200::": "JP", "2001:218:6002::3": "HK",
		"::1": "", "192.0.2.1": "", "2001:db8::1": "", "23.33.125.255": "",
	} {
		if got := directRegion(netip.MustParseAddr(address)); got != want {
			t.Errorf("region(%s) = %q, want %q", address, got, want)
		}
	}
}

func TestDirectPeerStatus(t *testing.T) {
	if got, err := json.Marshal(directPeerList(nil)); err != nil || string(got) != "[]" {
		t.Fatalf("waiting list must be an array: %s, %v", got, err)
	}
	list := directPeerList([]proxy.DirectPeer{{
		Host: "game.granbluefantasy.jp", IP: netip.MustParseAddr("23.33.126.32"),
		LastSeen: time.Date(2026, 12, 21, 4, 5, 6, 0, time.UTC),
	}})
	data, err := json.Marshal(list)
	const want = `[{"host":"game.granbluefantasy.jp","ip":"23.33.126.32","region":"HK","last_seen":"2026-12-21T04:05:06Z"}]`
	if err != nil || string(data) != want {
		t.Fatalf("wrong direct peer payload: %s, %v", data, err)
	}
}
