package control

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"gbf-proxy/proxy"
)

// DB-IP Country Lite, 2026-12, filtered to HK/JP/DE/FR/NL/SG (CC BY 4.0).
// https://db-ip.com/db/download/ip-to-country-lite
// Regenerate with tools/Update-DirectRegions.ps1. No remote lookups.
//
//go:embed direct_regions.csv.gz
var regionTable []byte

type regionRange struct {
	first, last netip.Addr
	code        string
}

// Load once on the control plane, never during a game request.
var directRegions = sync.OnceValue(func() []regionRange {
	r, err := gzip.NewReader(bytes.NewReader(regionTable))
	if err != nil {
		return nil
	}
	defer r.Close()
	var ranges []regionRange
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		start, rest, _ := strings.Cut(scanner.Text(), ",")
		end, code, _ := strings.Cut(rest, ",")
		first, err1 := netip.ParseAddr(start)
		last, err2 := netip.ParseAddr(end)
		switch code {
		case "HK", "JP", "DE", "FR", "NL", "SG":
		default:
			return nil
		}
		if err1 != nil || err2 != nil ||
			first.BitLen() != last.BitLen() || last.Less(first) ||
			(len(ranges) > 0 && !ranges[len(ranges)-1].last.Less(first)) {
			return nil
		}
		ranges = append(ranges, regionRange{first, last, code})
	}
	if scanner.Err() != nil {
		return nil
	}
	return ranges
})

func directRegion(ip netip.Addr) string {
	ranges := directRegions()
	ip = ip.Unmap()
	i := sort.Search(len(ranges), func(i int) bool { return !ranges[i].last.Less(ip) })
	if i < len(ranges) && !ip.Less(ranges[i].first) {
		return ranges[i].code
	}
	return ""
}

type directPeerStatus struct {
	Host     string     `json:"host"`
	IP       netip.Addr `json:"ip"`
	Region   string     `json:"region"`
	LastSeen time.Time  `json:"last_seen"`
}

func directPeerList(peers []proxy.DirectPeer) []directPeerStatus {
	out := make([]directPeerStatus, len(peers))
	for i, p := range peers {
		out[i] = directPeerStatus{p.Host, p.IP, directRegion(p.IP), p.LastSeen}
	}
	return out
}
