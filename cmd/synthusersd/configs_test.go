package main

import (
	"bytes"
	"os"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/s-Himansh/synthusers"
)

// The daemon ignores unknown keys, so a typo in a shipped config would
// otherwise go unnoticed.
func TestShippedConfigs(t *testing.T) {
	for _, name := range []string{"example", "docker", "demo"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile("../../configs/" + name + ".yaml")
			if err != nil {
				t.Fatal(err)
			}
			var cfg Config
			dec := yaml.NewDecoder(bytes.NewReader(data))
			dec.KnownFields(true)
			if err := dec.Decode(&cfg); err != nil {
				t.Fatal(err)
			}
			if len(cfg.Targets) == 0 {
				t.Fatal("no targets")
			}
			eng := synthusers.New(synthusers.Config{}, synthusers.NewMemoryStore())
			for _, target := range cfg.Targets {
				if err := eng.AddTarget(target); err != nil {
					t.Errorf("target %q: %v", target.ID, err)
				}
			}
		})
	}
}
