package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigShardEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte("engine: {shard: 0, shards: 1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SYNTHUSERS_SHARD", "2")
	t.Setenv("SYNTHUSERS_SHARDS", "4")
	cfg, err := loadConfig(path)
	if err != nil || cfg.Engine.ShardIndex != 2 || cfg.Engine.ShardCount != 4 {
		t.Fatalf("cfg = %+v, err = %v; want shard 2 of 4", cfg, err)
	}
	t.Setenv("SYNTHUSERS_SHARD", "two")
	if _, err := loadConfig(path); err == nil {
		t.Fatal("a non-numeric SYNTHUSERS_SHARD must be rejected")
	}
}
