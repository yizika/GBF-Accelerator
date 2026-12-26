package cache

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	usageMagic       = "GBFUSE01"
	usageShards      = 64
	maxUsagePerShard = 16384
	usageHeader      = len(usageMagic) + 8 + 4 + 4
	usageMaxSize     = usageHeader + usageShards*maxUsagePerShard*12 + 4
)

type usageShard struct {
	mu   sync.Mutex
	days map[uint64]uint32
}

// The worker owns the schedule and the file. Requests only touch one shard.
// Use UTC days, rounding expiry up so no item expires partway through day 365.
type retentionTracker struct {
	shards          [usageShards]usageShard
	dirty           atomic.Bool
	overflow        atomic.Bool
	start, lastScan uint32
	scanDay         uint32
	path            string
	baseID          uint64
	generation      uint64
	limit           int64
	fg              ForegroundWaiter
	done            chan struct{}
}

func usageDay(t time.Time) uint32 { return uint32(t.Unix() / 86400) }

// Stable FNV-1a, folding case for case-insensitive disks. A collision only
// prolongs retention because a shared record always keeps the latest day.
func usageID(key string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		h = (h ^ uint64(c)) * 1099511628211
	}
	return h
}

// RecordAssetUse is called for foreground demand (including HEAD and 304),
// never for background discovery, warmup, verification or prefetch.
func (m *Manager) RecordAssetUse(ns, path string) {
	t := m.retention.Load()
	if t == nil || ns != "gbf" {
		return
	}
	key := normalizeCleanKey(path)
	if key == "" {
		return
	}
	t.record(usageID(key), usageDay(time.Now()))
}

func (t *retentionTracker) record(id uint64, day uint32) {
	s := &t.shards[id%usageShards]
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.days[id]; old < day {
		if old == 0 && len(s.days) >= maxUsagePerShard {
			// Losing a record must never let a hot resource look cold.
			t.overflow.Store(true)
			return
		}
		if s.days == nil {
			s.days = make(map[uint64]uint32)
		}
		s.days[id] = day
		t.dirty.Store(true)
	}
}

func (t *retentionTracker) lastUse(key string) uint32 {
	id := usageID(key)
	s := &t.shards[id%usageShards]
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.days[id]
}

// A checkpoint contains a cache root fingerprint, start/scan days and
// (fingerprint, day) pairs. No request URLs, headers or bodies are saved.
func (t *retentionTracker) load(today uint32) error {
	f, err := os.Open(t.path)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(usageMaxSize)+1))
	if err != nil {
		return err
	}
	le := binary.LittleEndian
	if len(b) < usageHeader+4 || len(b) > usageMaxSize || (len(b)-usageHeader-4)%12 != 0 ||
		string(b[:8]) != usageMagic || crc32.ChecksumIEEE(b[:len(b)-4]) != le.Uint32(b[len(b)-4:]) ||
		le.Uint64(b[8:]) != t.baseID {
		return errors.New("invalid usage index or different cache directory")
	}
	start, last := le.Uint32(b[16:]), le.Uint32(b[20:])
	if start == 0 || start > today || last > today {
		return errors.New("invalid usage dates")
	}
	for p := usageHeader; p < len(b)-4; p += 12 {
		t.record(le.Uint64(b[p:]), le.Uint32(b[p+8:]))
	}
	t.start, t.lastScan = start, last
	t.dirty.Store(false)
	return nil
}

func (t *retentionTracker) flush() (err error) {
	if !t.dirty.Swap(false) {
		return nil
	}
	defer func() {
		if err != nil {
			t.dirty.Store(true)
		}
	}()
	// Reserve the snapshot buffer before holding a shard for iteration.
	// No filesystem calls run under a lock shared with requests.
	size := usageHeader + 4
	for i := range t.shards {
		s := &t.shards[i]
		s.mu.Lock()
		size += 12 * len(s.days)
		s.mu.Unlock()
	}
	le := binary.LittleEndian
	b := append(make([]byte, 0, size), usageMagic...)
	b = le.AppendUint64(b, t.baseID)
	b = le.AppendUint32(b, t.start)
	b = le.AppendUint32(b, t.lastScan)
	for i := range t.shards {
		s := &t.shards[i]
		s.mu.Lock()
		for id, day := range s.days {
			b = le.AppendUint64(b, id)
			b = le.AppendUint32(b, day)
		}
		s.mu.Unlock()
	}
	b = le.AppendUint32(b, crc32.ChecksumIEEE(b))
	f, err := os.CreateTemp(filepath.Dir(t.path), ".cache-usage-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), t.path)
}
