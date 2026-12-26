package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"gbf-proxy/config"
)

const (
	observationMinutes  = 7 * 24 * 60
	observationWeek     = observationMinutes * time.Minute
	observationLimit    = 300000
	observationBinLimit = 65536
	observationFile     = "direct-observations.json"
)

type observationID struct {
	Host   string     `json:"host"`
	IP     netip.Addr `json:"ip"`
	Method string     `json:"method"`
}

// One bin per minute, IP, host and method. Durations are only appended.
// Readers copy the slice headers and never sort or modify the shared values.
type observationBin struct {
	observationID
	Minute int64    `json:"minute"`
	Setup  []uint16 `json:"setup,omitempty"`
	Cold   []uint16 `json:"cold,omitempty"`
	Warm   []uint16 `json:"warm,omitempty"`
	Failed int      `json:"failed,omitempty"`
}

func (b *observationBin) count() int { return len(b.Cold) + len(b.Warm) + b.Failed }

type observationFileData struct {
	Version     int                `json:"version"`
	Paused      bool               `json:"paused"`
	Trimmed     int64              `json:"trimmed,omitempty"`
	Bins        []observationBin   `json:"bins"`
	Connections []connectionSample `json:"connections,omitempty"`
	Pool        []poolUse          `json:"pool,omitempty"`
	Sessions    []sessionCount     `json:"tls_cache,omitempty"`
	Closed      []closedTCP        `json:"closed,omitempty"`
}

type directObservations struct {
	paused      atomic.Bool
	saveFailed  atomic.Bool
	mu          sync.Mutex
	bins        []observationBin
	connections []connectionSample // Recent window used by the dashboard.
	week        []connectionSample
	pool        []poolUse
	sessions    []sessionCount
	closed      []closedTCP
	tracking    poolTracking
	total       int
	trimmed     int64
	dirty       bool
	path        string
	saveMu      sync.Mutex
}

// StartDirectObservations is called once before listeners start. This lifetime
// is independent of the proxy's user-controlled stop/start and of the web UI.
func (s *ProxyServer) StartDirectObservations(baseDir string) func() {
	o := &directObservations{path: filepath.Join(baseDir, observationFile)}
	if err := o.load(time.Now()); err != nil {
		// Keep an unreadable or newer file intact. The UI reports memory-only mode.
		o.path = ""
		o.saveFailed.Store(true)
		if s.stats != nil {
			s.stats.Log("WARN", "[OBSERVE] Cannot load local observation history. Recording in memory only.")
		}
	}
	s.observations = o
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				o.flush()
			case <-stop:
				o.flush()
				return
			}
		}
	}()
	return sync.OnceFunc(func() { close(stop); <-done })
}

func (o *directObservations) load(now time.Time) error {
	f, err := os.Open(o.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	const maxFile = 64 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return err
	}
	var saved observationFileData
	if len(data) > maxFile || json.Unmarshal(data, &saved) != nil || saved.Version != 1 || len(saved.Bins) > observationBinLimit || len(saved.Connections) > maxConnectionSamples || len(saved.Pool) > maxPoolUses || len(saved.Sessions) > maxSessionBins {
		return fmt.Errorf("invalid observation history")
	}
	for _, r := range saved.Connections {
		_, validResolver := config.ParseDNSServer(r.Resolver)
		if !observationTarget(r.Host, "GET") || (r.Method != "" && !observationTarget(r.Host, r.Method)) || !validHandshake(r.Handshake) || !observationIP(r.IP) || r.At.IsZero() || r.TCPMS == 0 ||
			(r.Source != "google" && r.Source != "specified" && r.Source != "fallback" && r.Source != "system") || !validResolver {
			return fmt.Errorf("invalid connection sample")
		}
	}
	var last int64
	count := 0
	for i := range saved.Bins {
		b := &saved.Bins[i]
		if !observationTarget(b.Host, b.Method) || !observationIP(b.IP) || b.Minute < last ||
			b.Failed < 0 || b.Failed > observationLimit || len(b.Cold) != len(b.Setup) || b.count() == 0 {
			return fmt.Errorf("invalid observation bin")
		}
		last = b.Minute
		count += b.count()
		if count > observationLimit {
			return fmt.Errorf("too many observations")
		}
	}
	if err := o.loadPool(saved); err != nil {
		return err
	}
	o.paused.Store(saved.Paused)
	o.trimmed = saved.Trimmed
	o.bins, o.total = saved.Bins, count
	o.week = saved.Connections
	o.pruneConnectionsLocked(now)
	o.pruneLocked(now.Unix() / 60)
	return nil
}

func (o *directObservations) pruneLocked(minute int64) {
	for len(o.bins) > 0 && o.bins[len(o.bins)-1].Minute > minute {
		last := len(o.bins) - 1
		o.total -= o.bins[last].count()
		o.bins[last] = observationBin{}
		o.bins = o.bins[:last]
		o.dirty = true
	}
	for len(o.bins) > 0 {
		oldest := &o.bins[0]
		if oldest.Minute > minute-observationMinutes {
			if o.total <= observationLimit && len(o.bins) <= observationBinLimit {
				break
			}
			o.trimmed = oldest.Minute
		}
		o.total -= oldest.count()
		*oldest = observationBin{}
		o.bins = o.bins[1:]
		o.dirty = true
	}
}

func (o *directObservations) record(now time.Time, id observationID, reused, failed bool, setup, elapsed uint16) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.paused.Load() {
		return
	}
	minute := now.Unix() / 60
	// Concurrent completions straddling a minute boundary may arrive out of order.
	if n := len(o.bins); n > 0 && o.bins[n-1].Minute == minute+1 {
		minute++
	}
	o.pruneLocked(minute)
	idx := len(o.bins)
	for i := idx - 1; i >= 0 && o.bins[i].Minute == minute; i-- {
		if o.bins[i].observationID == id {
			idx = i
			break
		}
	}
	if idx == len(o.bins) {
		o.bins = append(o.bins, observationBin{observationID: id, Minute: minute})
	}
	b := &o.bins[idx]
	switch {
	case failed:
		b.Failed++
	case reused:
		b.Warm = append(b.Warm, elapsed)
	default:
		b.Setup = append(b.Setup, setup)
		b.Cold = append(b.Cold, elapsed)
	}
	o.total++
	o.dirty = true
	o.pruneLocked(minute)
}

func (o *directObservations) pruneConnectionsLocked(now time.Time) {
	before := len(o.week)
	cutoff := now.Add(-observationWeek)
	o.week = slices.DeleteFunc(o.week, func(s connectionSample) bool {
		return !s.At.After(cutoff) || s.At.After(now)
	})
	o.connections = o.week
	for len(o.connections) > 0 && !o.connections[0].At.After(now.Add(-probeRetention)) {
		o.connections = o.connections[1:]
	}
	o.prunePoolLocked(now)
	if len(o.week) != before {
		o.dirty = true
	}
}

func (o *directObservations) flush() {
	if o.path == "" {
		return
	}
	o.saveMu.Lock()
	defer o.saveMu.Unlock()
	o.mu.Lock()
	o.pruneConnectionsLocked(time.Now())
	o.pruneLocked(time.Now().Unix() / 60)
	if !o.dirty {
		o.mu.Unlock()
		return
	}
	state := observationFileData{Version: 1, Paused: o.paused.Load(), Trimmed: o.trimmed, Bins: slices.Clone(o.bins),
		Connections: slices.Clone(o.week), Pool: slices.Clone(o.pool), Sessions: slices.Clone(o.sessions), Closed: slices.Clone(o.closed)}
	o.dirty = false
	o.mu.Unlock()

	err := saveObservations(o.path, state)
	o.saveFailed.Store(err != nil)
	if err != nil {
		o.mu.Lock()
		o.dirty = true
		o.mu.Unlock()
	}
}

func saveObservations(path string, state observationFileData) error {
	return saveLocalHistory(path, state)
}

func saveLocalHistory(path string, state any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".observations-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(state)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (s *ProxyServer) SetObservationEnabled(enabled bool) {
	if o := s.observations; o != nil {
		o.mu.Lock()
		o.paused.Store(!enabled)
		o.dirty = true
		o.mu.Unlock()
		o.flush()
	}
}

func (s *ProxyServer) ObservationEnabled() bool {
	return s.observations != nil && !s.observations.paused.Load()
}

func (s *ProxyServer) ObservationStorageError() bool {
	return s.observations != nil && s.observations.saveFailed.Load()
}
