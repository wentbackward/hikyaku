package config

import (
	"fmt"
	"testing"
	"time"
)

// An explicit 0 turns reading on off; it is not the default.
func TestFinishAbandoned(t *testing.T) {
	const doc = "server: {allow_plaintext: true}\nbackends: [{id: b, type: ollama, base_url: 'http://x'%s}]\n"
	for _, tc := range []struct {
		settings      string
		whole, stream time.Duration
	}{
		{"", 300 * time.Second, 2 * time.Second},
		{", finish_abandoned_seconds: 0", 0, 2 * time.Second},
		{", finish_abandoned_stream_seconds: 0", 300 * time.Second, 0},
		{", finish_abandoned_seconds: 7, finish_abandoned_stream_seconds: 9", 7 * time.Second, 9 * time.Second},
	} {
		cfg, err := Parse(fmt.Appendf(nil, doc, tc.settings))
		if err != nil {
			t.Fatal(err)
		}
		b := &cfg.Backends[0]
		if w, s := b.FinishAbandoned(false), b.FinishAbandoned(true); w != tc.whole || s != tc.stream {
			t.Errorf("%q: %s and %s, want %s and %s", tc.settings, w, s, tc.whole, tc.stream)
		}
	}
	for _, key := range []string{"finish_abandoned_seconds", "finish_abandoned_stream_seconds"} {
		if _, err := Parse(fmt.Appendf(nil, doc, ", "+key+": -1")); err == nil {
			t.Errorf("%s: -1 was accepted", key)
		}
	}
}
