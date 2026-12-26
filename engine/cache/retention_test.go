package cache

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func testRetention(t *testing.T) (*Manager, *retentionTracker, uint32) {
	t.Helper()
	dir := t.TempDir()
	m := NewManager(filepath.Join(dir, "cache"), 16)
	t.Cleanup(m.Close)
	m.StartRetention(filepath.Join(dir, "usage"), true, 0, nil)
	return m, m.retention.Load(), usageDay(time.Now())
}

func seedCold(t *testing.T, m *Manager, key string, age int) {
	t.Helper()
	p := writeTestDiskFile(t, m.GetCacheBase(), key, testValidPNG)
	stamp := time.Now().Add(-24 * time.Hour * time.Duration(age))
	if err := os.Chtimes(p, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeDiskExtFile(p, diskMeta{Namespace: "gbf", Size: fi.Size(), MTimeNano: fi.ModTime().UnixNano(), Verified: true, ContentType: "image/png"}); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionColdOnly(t *testing.T) {
	m, r, now := testRetention(t)
	const cold = "assets/img/cold.png"
	const hot = "assets/img/hot.png"
	const rescued = "assets/img/again.png"
	const fresh = "assets/img/new.png"
	const boundary = "assets/img/boundary.png"
	for _, key := range []string{cold, hot, rescued, boundary} {
		seedCold(t, m, key, 500)
	}
	seedCold(t, m, fresh, 1)
	writeTestDiskFile(t, m.GetCacheBase(), "assets/img/unmanaged.png", testValidPNG)
	for i := 1; i <= 9; i++ {
		seedCold(t, m, fmt.Sprintf("assets_en/%d/img/a.png", i), 500)
	}
	preview := m.ScanBreakdownWithProgress(nil, nil)
	if !preview.Valid {
		t.Fatalf("manual preview: %s", preview.ErrorMessage)
	}
	r.maintain(m, now)
	if r.lastScan != 0 {
		t.Fatal("scanned during initial grace period")
	}
	assertPathStatus(t, m.GetCacheBase(), []string{cold, cold + ".ext"}, true)
	r.start = now - 500
	r.record(usageID(boundary), now-365)
	m.RecordAssetUse("gbf", "/"+hot+"?v=2")
	m.SetBeforeUnlinkHookForTest(func(path string) {
		if filepath.Base(path) == "again.png" {
			m.RecordAssetUse("gbf", rescued)
		}
	})
	r.maintain(m, now)
	if r.lastScan != now {
		t.Fatal("scan not completed")
	}
	assertPathStatus(t, m.GetCacheBase(), []string{cold, cold + ".ext", "assets_en/1/img/a.png", "assets_en/1/img/a.png.ext"}, false)
	assertPathStatus(t, m.GetCacheBase(), []string{hot, hot + ".ext", rescued, rescued + ".ext", boundary, fresh, "assets_en/2/img/a.png", "assets_en/9/img/a.png", "assets/img/unmanaged.png"}, true)
	latest, _ := m.GetBreakdownSnapshot()
	if latest == nil || latest.SnapshotID != preview.SnapshotID || !latest.Stale {
		t.Fatal("manual preview must be invalidated, not replaced")
	}
	seedCold(t, m, cold, 500)
	r.maintain(m, now+6)
	assertPathStatus(t, m.GetCacheBase(), []string{cold}, true)
	r.maintain(m, now+7)
	assertPathStatus(t, m.GetCacheBase(), []string{cold, boundary}, false)
}

func TestRetentionSoftLimit(t *testing.T) {
	m, r, now := testRetention(t)
	r.start = now - 100
	for _, e := range []struct {
		key string
		age int
	}{{"img/b.png", 80}, {"img/a.png", 60}, {"img/c.png", 30}} {
		seedCold(t, m, e.key, e.age)
	}
	snap := m.ScanBreakdownWithProgress(nil, nil)
	if !snap.Valid || len(snap.Entries) != 3 {
		t.Fatal("invalid test snapshot")
	}
	if len(r.candidates(snap, now)) != 0 {
		t.Fatal("pressure eviction not enabled")
	}
	r.limit = snap.AssetBytes + snap.MetadataBytes - 1
	if got := r.candidates(snap, now); len(got) != 1 || got[0].Key != "img/b.png" {
		t.Fatalf("oldest first: %v", got)
	}
	r.limit = 1
	r.maintain(m, now)
	assertPathStatus(t, m.GetCacheBase(), []string{"img/b.png", "img/a.png"}, false)
	assertPathStatus(t, m.GetCacheBase(), []string{"img/c.png"}, true)
}

func TestRetentionCheckpoint(t *testing.T) {
	m, r, now := testRetention(t)
	base := m.GetCacheBase()
	r.start = now - 15
	const key = "assets/img/hot.png"
	m.RecordAssetUse("other", key)
	if r.lastUse(key) != 0 {
		t.Fatal("external namespace recorded")
	}
	m.RecordAssetUse("gbf", "/"+key)
	if err := r.flush(); err != nil {
		t.Fatal(err)
	}
	m.RecordAssetUse("gbf", key)
	if r.dirty.Load() {
		t.Fatal("repeated use on same day dirtied index")
	}
	m.Close()
	m2 := NewManager(base, 16)
	defer m2.Close()
	m2.StartRetention(r.path, true, 0, nil)
	if tr := m2.retention.Load(); tr.lastUse(key) != now || tr.start != now-15 {
		t.Fatal("lost observation window after restart")
	}
	m2.Close()
	b, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-1] ^= 1
	if err := os.WriteFile(r.path, b, 0600); err != nil {
		t.Fatal(err)
	}
	m3 := NewManager(base, 16)
	defer m3.Close()
	m3.StartRetention(r.path, true, 0, nil)
	if tr := m3.retention.Load(); tr.start != now || tr.lastUse(key) != 0 {
		t.Fatal("corrupt state reused")
	}
	m3.Close()
	m4 := NewManager(base, 16)
	defer m4.Close()
	m4.StartRetention(r.path, false, 0, nil)
	m4.RecordAssetUse("gbf", key)
	if m4.retention.Load() != nil {
		t.Fatal("disabled tracker running")
	}
	if _, err := os.Stat(r.path); !os.IsNotExist(err) {
		t.Fatal("opt-out must reset stale history")
	}
}

func TestRetentionConcurrentCheckpoint(t *testing.T) {
	m, r, now := testRetention(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				m.RecordAssetUse("gbf", fmt.Sprintf("img/%d.png", j))
			}
		}()
	}
	for i := 0; i < 5; i++ {
		if err := r.flush(); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	m.Close()
	reloaded := &retentionTracker{path: r.path, baseID: r.baseID}
	if err := reloaded.load(now); err != nil {
		t.Fatal(err)
	}
	for j := 0; j < 200; j++ {
		if reloaded.lastUse(fmt.Sprintf("img/%d.png", j)) != now {
			t.Fatal("lost concurrent update")
		}
	}
}

func TestRetentionDirectoryChange(t *testing.T) {
	m, r, now := testRetention(t)
	r.start = now - 500
	m.SetCacheBase(filepath.Join(t.TempDir(), "cache"))
	seedCold(t, m, "img/a.png", 500)
	r.maintain(m, now)
	assertPathStatus(t, m.GetCacheBase(), []string{"img/a.png"}, true)
}

type busyRetentionForeground struct{ waited bool }

func (*busyRetentionForeground) IsForegroundIdle() bool { return false }
func (f *busyRetentionForeground) WaitForegroundIdle(<-chan struct{}) bool {
	f.waited = true
	return false
}

func TestRetentionYieldsToForeground(t *testing.T) {
	m, r, now := testRetention(t)
	fg := &busyRetentionForeground{}
	r.fg = fg
	r.start = now - 500
	seedCold(t, m, "img/a.png", 500)
	r.maintain(m, now)
	if !fg.waited || r.lastScan != 0 {
		t.Fatal("busy foreground did not interrupt maintenance")
	}
	assertPathStatus(t, m.GetCacheBase(), []string{"img/a.png"}, true)
}

func TestRetentionFallbackAndWarmup(t *testing.T) {
	m, r, now := testRetention(t)
	const key = "assets/img/a.png"
	seedCold(t, m, key, 500)
	if item, _ := m.Get(key); item == nil {
		t.Fatal("disk fixture unavailable")
	}
	if r.lastUse(key) != 0 {
		t.Fatal("background read counted as foreground")
	}
	if item, src := m.GetFallback("/assets_en/img/a.png"); item == nil || src != "CROSS-LANG-JP" {
		t.Fatal("expected cross-language fallback")
	}
	if r.lastUse(key) != now {
		t.Fatal("fallback asset not protected")
	}
}
