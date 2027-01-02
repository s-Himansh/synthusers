package main

import (
	"os"
	"path/filepath"
	"slices"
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

func TestLoadConfigAutoFlow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.yaml")
	data := `targets:
  - {id: shop, start_url: "https://shop.test/"}
autoflow:
  enabled: true
  ignore_paths: [/internal, /admin]
  credentials:
    login: {username: demo, password: sample}
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path, []string{"https://cli.test/"})
	if err != nil {
		t.Fatal(err)
	}
	opts := cfg.AutoFlow
	if !opts.CredentialSites["https://shop.test/"] || opts.CredentialSites["https://cli.test/"] {
		t.Fatal("credentials should only apply to YAML sites")
	}
	if !opts.Enabled || opts.AllowPOST || len(opts.IgnorePaths) != 2 || opts.IgnorePaths[1] != "/admin" || opts.Credentials["login"]["username"] != "demo" || opts.Credentials["login"]["password"] != "sample" {
		t.Fatal("expected AutoFlow paths, test credentials, and discovery-only default")
	}
}

func TestLoadConfigHosts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	for hosts, ok := range map[string]bool{
		"[dash.example.com, dash]":   true,
		"[https://dash.example.com]": false,
		"[dash.example.com:8443]":    false,
		"[\"*.example.com\"]":        false,
		"[\"\"]":                     false,
	} {
		if err := os.WriteFile(path, []byte("server: {hosts: "+hosts+"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(path, nil)
		if (err == nil) != ok {
			t.Errorf("hosts %s: err = %v, want ok = %v", hosts, err, ok)
		}
		if ok && err == nil && len(cfg.Server.Hosts) != 2 {
			t.Errorf("hosts = %v", cfg.Server.Hosts)
		}
	}
}

func TestLoadConfigUnknownSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	for yaml, want := range map[string][]string{
		"js:\n  enabled: true\n  sample_defualt: 3\nalertz: {slack_url: hush}\n":                                                            {"line 3: sample_defualt", "line 4: alertz"},
		"targets:\n  - id: a\n    start_url: https://a.test/\n    journeys:\n      - name: j\n        steps:\n          - clik_text: Buy\n": {"line 7: clik_text"},
		"js: {enabled: true}\n": nil,
		"":                      nil,
	} {
		if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(path, nil)
		if err != nil {
			t.Fatalf("%q must still load: %v", yaml, err)
		}
		if !slices.Equal(cfg.unknown, want) {
			t.Errorf("%q: unknown = %q, want %q", yaml, cfg.unknown, want)
		}
	}
}
