package control

import (
	"net/http"
	"slices"
	"time"

	"gbf-proxy/proxy"
)

func sameDNSAnswers(a, b proxy.DNSAnswers) bool {
	return a.Error == b.Error && slices.Equal(a.IPs, b.IPs)
}
func sameDNSPair(a, b proxy.DNSPair) bool {
	return sameDNSAnswers(a.Google, b.Google) && sameDNSAnswers(a.System, b.System)
}

type dnsCounts struct {
	Total     int `json:"total"`
	Timeout   int `json:"timeout"`
	Retried   int `json:"retried"`
	Recovered int `json:"recovered"`
}

func (d *dnsCounts) add(a proxy.DNSAnswers) {
	d.Total++
	if a.Error == "timeout" {
		d.Timeout++
	}
	if a.Retried {
		d.Retried++
		if a.Error == "" && len(a.IPs) > 0 {
			d.Recovered++
		}
	}
}

// Only this on-demand loopback endpoint returns the recent DNS snapshots.
func (c *ControlServer) handleDNSHistory(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		c.sendJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if c.proxySrv == nil {
		c.sendJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "history unavailable"})
		return
	}
	rows, failed := c.proxySrv.DNSHistory()
	regions := map[string]string{}
	recent := make([]proxy.DNSRound, 0, 12)
	total, changes := 0, 0
	var legacy, ipv4 dnsCounts
	cutoff := time.Now().Add(-48 * time.Hour)
	for i := len(rows) - 1; i >= 0 && rows[i].At.After(cutoff); i-- {
		r := rows[i]
		total++
		counts := &legacy
		if r.GoogleIPv4 {
			counts = &ipv4
		}
		counts.add(r.Game.Google)
		counts.add(r.Assets.Google)
		if i+1 < len(rows) {
			newer := rows[i+1]
			if sameDNSPair(r.Game, newer.Game) && sameDNSPair(r.Assets, newer.Assets) {
				continue
			}
			changes++
		}
		if len(recent) >= cap(recent) {
			continue
		}
		recent = append(recent, r)
		for _, a := range []proxy.DNSAnswers{r.Game.System, r.Game.Google, r.Assets.System, r.Assets.Google} {
			for _, ip := range a.IPs {
				regions[ip.String()] = directRegion(ip)
			}
		}
	}
	c.sendJSON(w, http.StatusOK, map[string]any{
		"recent": recent, "regions": regions, "total": total, "changes": changes, "storage_error": failed,
		"legacy": legacy, "ipv4": ipv4, "connections": c.proxySrv.ConnectionSummary(time.Now().Add(-24 * time.Hour)),
	})
}
