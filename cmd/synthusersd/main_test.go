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
	cfg, err := loadConfig(path, nil)
	if err != nil || cfg.Engine.ShardIndex != 2 || cfg.Engine.ShardCount != 4 {
		t.Fatalf("cfg = %+v, err = %v; want shard 2 of 4", cfg, err)
	}
	t.Setenv("SYNTHUSERS_SHARD", "two")
	if _, err := loadConfig(path, nil); err == nil {
		t.Fatal("a non-numeric SYNTHUSERS_SHARD must be rejected")
	}
}

func TestLoadConfigURLs(t *testing.T) {
	t.Chdir(t.TempDir()) // no config.yaml here
	cfg, err := loadConfig("", []string{"https://example.com/", "http://localhost:3000/app"})
	if err != nil || len(cfg.Targets) != 2 || !cfg.JS.Enabled || cfg.JS.SampleDefault == 0 {
		t.Fatalf("cfg = %+v, err = %v; want 2 targets with JS checks on", cfg, err)
	}
	if a, b := cfg.Targets[0].Name, cfg.Targets[1].Name; a != "example.com" || b != "localhost:3000/app" {
		t.Fatalf("names = %q, %q", a, b)
	}
	if a, b := cfg.Targets[0].ID, cfg.Targets[1].ID; a != "example-com" || b != "localhost-3000-app" {
		t.Fatalf("ids = %q, %q", a, b) // ids are used in API paths
	}
	for _, bad := range []string{"example.com", "localhost:3000", "ftp://x.example", "-config"} {
		if _, err := loadConfig("", []string{bad}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := loadConfig("", nil); err == nil {
		t.Error("no URL and no config.yaml must be an error")
	}

	// With a file, URLs add to its targets and its settings win.
	if err := os.WriteFile("c.yaml", []byte("targets: [{id: shop, start_url: https://shop.example/}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadConfig("c.yaml", []string{"https://example.com"})
	if err != nil || len(cfg.Targets) != 2 || cfg.JS.Enabled {
		t.Fatalf("file + URL: cfg = %+v, err = %v", cfg, err)
	}
}
