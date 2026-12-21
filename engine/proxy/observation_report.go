package proxy

import (
	"net/netip"
	"slices"
	"strings"
	"time"
)

// A row describes a single method, hostname and destination. Median and P95
// are nearest-rank values. Zero means no sample, never an instantaneous reply.
type ObservationRow struct {
	observationID
	Game        bool      `json:"game"`
	Region      string    `json:"region"`
	LastSeen    time.Time `json:"last_seen"`
	SetupMS     uint16    `json:"setup_ms"`
	NewCount    int       `json:"new_count"`
	NewMS       uint16    `json:"new_ms"`
	ReusedCount int       `json:"reused_count"`
	ReusedMS    uint16    `json:"reused_ms"`
	ReusedP95MS uint16    `json:"reused_p95_ms"`
	Failures    int       `json:"failures"`
	Preferred   bool      `json:"preferred"`
}

type ObservationReport struct {
	Enabled      bool             `json:"enabled"`
	StorageError bool             `json:"storage_error"`
	Truncated    bool             `json:"truncated"`
	Minutes      int              `json:"minutes"`
	Generated    time.Time        `json:"generated"`
	Since        *time.Time       `json:"since"`
	Rows         []ObservationRow `json:"rows"`
}

func percentileMS(sorted []uint16, p int) uint16 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[(len(sorted)*p-1)/100]
}

func (s *ProxyServer) DirectObservationReport(minutes int, region func(netip.Addr) string) ObservationReport {
	return s.observations.report(time.Now(), minutes, region)
}

func (o *directObservations) report(now time.Time, minutes int, region func(netip.Addr) string) ObservationReport {
	result := ObservationReport{Minutes: minutes, Generated: now, Rows: []ObservationRow{}}
	if o == nil {
		return result
	}
	cutoff := now.Unix()/60 - int64(minutes)
	o.mu.Lock()
	result.Enabled = !o.paused.Load()
	result.StorageError = o.saveFailed.Load()
	result.Truncated = o.trimmed > cutoff
	start := len(o.bins)
	for start > 0 && o.bins[start-1].Minute > cutoff {
		start--
	}
	bins := slices.Clone(o.bins[start:])
	o.mu.Unlock()

	totals := make(map[observationID]*observationBin)
	for _, b := range bins {
		if b.Minute > now.Unix()/60 {
			continue
		}
		if result.Since == nil {
			first := time.Unix(b.Minute*60, 0)
			result.Since = &first
		}
		v := totals[b.observationID]
		if v == nil {
			v = &observationBin{}
			totals[b.observationID] = v
		}
		v.Minute = b.Minute
		v.Failed += b.Failed
		v.Setup = append(v.Setup, b.Setup...)
		v.Cold = append(v.Cold, b.Cold...)
		v.Warm = append(v.Warm, b.Warm...)
	}
	for id, v := range totals {
		slices.Sort(v.Warm)
		slices.Sort(v.Cold)
		slices.Sort(v.Setup)
		row := ObservationRow{
			observationID: id, Game: id.Host == observedGame, Region: region(id.IP), LastSeen: time.Unix(v.Minute*60, 0),
			SetupMS: percentileMS(v.Setup, 50), NewCount: len(v.Cold), NewMS: percentileMS(v.Cold, 50),
			ReusedCount: len(v.Warm), ReusedMS: percentileMS(v.Warm, 50), ReusedP95MS: percentileMS(v.Warm, 95), Failures: v.Failed,
		}
		result.Rows = append(result.Rows, row)
	}
	slices.SortFunc(result.Rows, func(a, b ObservationRow) int {
		if c := b.LastSeen.Compare(a.LastSeen); c != 0 {
			return c
		}
		if a.Host != b.Host {
			return strings.Compare(a.Host, b.Host)
		}
		if c := a.IP.Compare(b.IP); c != 0 {
			return c
		}
		return strings.Compare(a.Method, b.Method)
	})
	markPreferred(result.Rows)
	return result
}

// Compare only similar observations. Historical highlights are informational,
// never used by the dialer. Reject fast but unstable winners.
func markPreferred(rows []ObservationRow) {
	type group struct{ host, method string }
	candidates := make(map[group][]int)
	for i, r := range rows {
		if r.ReusedCount >= 5 {
			key := group{r.Host, r.Method}
			candidates[key] = append(candidates[key], i)
		}
	}
	for _, indices := range candidates {
		if len(indices) < 2 {
			continue
		}
		best := indices[0]
		for _, i := range indices[1:] {
			if rows[i].ReusedMS < rows[best].ReusedMS {
				best = i
			}
		}
		winner := rows[best]
		count := func(r ObservationRow) int64 { return int64(r.NewCount + r.ReusedCount + r.Failures) }
		eligible := true
		for _, i := range indices {
			if i == best {
				continue
			}
			other := rows[i]
			if int(winner.ReusedMS)*5 > int(other.ReusedMS)*4 || winner.ReusedP95MS > other.ReusedP95MS ||
				int64(winner.Failures)*count(other) > int64(other.Failures)*count(winner) {
				eligible = false
				break
			}
		}
		rows[best].Preferred = eligible
	}
}
