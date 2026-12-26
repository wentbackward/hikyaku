package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wentbackward/hikyaku/internal/config"
)

// CONFIG_STRICT makes the proxy refuse a file it would otherwise load with a
// warning.
func TestLoadOptions_ConfigStrict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("server: {allow_plaintext: true, prot: 1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for value, loads := range map[string]bool{"": true, "false": true, "0": true, "true": false, "1": false} {
		opts, err := loadOptions(value)
		if err != nil {
			t.Errorf("%q: %v", value, err)
		}
		if _, err := config.Load(path, opts...); (err == nil) != loads {
			t.Errorf("CONFIG_STRICT=%q: %v", value, err)
		}
	}
	if _, err := loadOptions("ture"); err == nil {
		t.Error("a misspelled value is accepted")
	}
}
