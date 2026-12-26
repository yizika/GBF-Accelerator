package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRetentionSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if c := NewManager(path).Get(); c.EnableCacheRetention || c.CacheSoftLimitGiB != 0 {
		t.Fatal("cleanup must be opt-in")
	}
	if err := os.WriteFile(path, []byte(`{"enable_cache_retention":true,"cache_soft_limit_gib":10}`), 0600); err != nil {
		t.Fatal(err)
	}
	m := NewManager(path)
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	if c := NewManager(path).Get(); !c.EnableCacheRetention || c.CacheSoftLimitGiB != 10 {
		t.Fatal("lost cleanup settings")
	}
}
