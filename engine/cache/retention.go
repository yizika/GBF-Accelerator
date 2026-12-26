package cache

import (
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	retentionTask = "cold_assets"
	retentionDays = 365
	pressureDays  = 30
)

// StartRetention runs once at desktop startup, before accepting requests.
// An opt-out or directory change invalidates prior observation coverage.
func (m *Manager) StartRetention(path string, enabled bool, limitGiB int, fg ForegroundWaiter) {
	gen, base := m.currentGenAndBase()
	abs, err := filepath.Abs(base)
	if err != nil {
		return
	}
	today := usageDay(time.Now())
	t := &retentionTracker{path: path, generation: gen, baseID: usageID(abs), start: today, fg: fg, done: make(chan struct{})}
	if !enabled {
		if t.load(today) == nil {
			// Only remove our own checksummed checkpoint for this cache.
			if err := os.Remove(path); err != nil {
				log.Printf("[cache] 无法重置访问记录: %v", err)
			}
		}
		return
	}
	if limitGiB > 0 && int64(limitGiB) < 1<<33 {
		t.limit = int64(limitGiB) << 30
	}
	if err := t.load(today); err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[cache] 重新开始缓存观察: %v", err)
		}
		t.dirty.Store(true)
	}
	if !m.retention.CompareAndSwap(nil, t) {
		return
	}
	go func() {
		defer close(t.done)
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-m.stopPersist:
				t.checkpoint(m)
				return
			case now := <-ticker.C:
				if t.fg != nil && !t.fg.IsForegroundIdle() {
					continue
				}
				t.maintain(m, usageDay(now))
				t.checkpoint(m)
			}
		}
	}()
}

func (t *retentionTracker) checkpoint(m *Manager) {
	if t.overflow.Load() || m.currentGeneration() != t.generation {
		// Incomplete observation history can only be used after a new grace period.
		t.start = usageDay(time.Now())
		t.dirty.Store(true)
	}
	if err := t.flush(); err != nil {
		log.Printf("[cache] 无法保存缓存访问记录: %v", err)
	}
}

func (t *retentionTracker) waitIdle(stop <-chan struct{}) bool {
	return t != nil && !t.overflow.Load() && (t.fg == nil || t.fg.IsForegroundIdle() || t.fg.WaitForegroundIdle(stop))
}

// Recheck under the existing per-file deletion guard, without waiting for
// foreground work while holding any cache lock.
func (t *retentionTracker) canRemove(e SnapshotEntry, stop <-chan struct{}) bool {
	select {
	case <-stop:
		return false
	default:
	}
	if t == nil || t.overflow.Load() || (t.fg != nil && !t.fg.IsForegroundIdle()) {
		return false
	}
	return t.lastUse(e.Key)+t.minimumAge() < t.scanDay
}

func (t *retentionTracker) minimumAge() uint32 {
	if t.limit > 0 {
		return pressureDays
	}
	return retentionDays
}

func (t *retentionTracker) maintain(m *Manager, today uint32) {
	if today <= t.start+t.minimumAge() || today < t.lastScan+7 || t.overflow.Load() ||
		t.generation != m.currentGeneration() || m.ValidateDestructiveCacheDir() != nil {
		return
	}
	if err := t.flush(); err != nil {
		log.Printf("[cache] 访问记录保存失败，跳过自动清理: %v", err)
		return
	}
	snap := m.scanBreakdown(nil, m.stopPersist, t)
	if !snap.Valid || snap.Generation != t.generation || snap.ReadErrors > 0 {
		return
	}
	candidates := t.candidates(snap, today)
	if len(candidates) > 0 {
		t.scanDay = today
		res := m.executeControlledDeletion(retentionTask, snap, candidates, nil, nil, m.stopPersist)
		t.scanDay = 0
		log.Printf("[cache] 自动清理 %d 个素材，释放 %.2f MiB，跳过 %d，失败 %d", res.DeletedAssetFiles, res.FreedMB, res.SkippedChangedCount, res.FailedCount)
		if res.Cancelled {
			return
		}
	}
	// Retire expired fingerprints, including paths removed by manual cleanup.
	for i := range t.shards {
		s := &t.shards[i]
		s.mu.Lock()
		for id, day := range s.days {
			if day+retentionDays < today {
				delete(s.days, id)
			}
		}
		s.mu.Unlock()
	}
	t.lastScan = today
	t.dirty.Store(true)
}

func (t *retentionTracker) candidates(snap *BreakdownSnapshot, today uint32) []SnapshotEntry {
	// Breakdown orders numeric versions newest first in each language.
	protected := make(map[string]bool)
	for _, g := range snap.VersionGroups {
		if g.Namespace != "gbf" {
			continue
		}
		for _, v := range g.Versions[:min(DefaultVersionKeep, len(g.Versions))] {
			protected[g.ResourcePrefix+"/"+v.Version] = true
		}
	}
	type ranked struct {
		idx int
		day uint32
	}
	var eligible []ranked
	var total int64
	for i, e := range snap.Entries {
		if e.NS != "gbf" || !e.HasMeta || e.MTimeNano <= 0 {
			continue
		}
		total += e.Size + e.MetaBytes
		if prefix, version, _, ok := ParseVersionedEntry(e.NS, e.Key); ok && protected[prefix+"/"+version] {
			continue
		}
		day := max(t.start, usageDay(time.Unix(0, e.MTimeNano)), t.lastUse(e.Key))
		if day+t.minimumAge() < today {
			eligible = append(eligible, ranked{i, day})
		}
	}
	sort.SliceStable(eligible, func(i, j int) bool { return eligible[i].day < eligible[j].day })
	var result []SnapshotEntry
	for _, item := range eligible {
		if item.day+retentionDays >= today && total <= t.limit {
			break
		}
		e := snap.Entries[item.idx]
		result = append(result, e)
		total -= e.Size + e.MetaBytes
	}
	return result
}
