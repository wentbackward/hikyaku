package config

import (
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/logger"
)

// Files with a reference that leads nowhere still load, with a warning for each, and
// are refused in strict mode.
func TestReferences_WarnAndRefuseInStrictMode(t *testing.T) {
	const base = `
server: {allow_plaintext: true}
groups: {g: {}}
backends:
  - {id: a, type: openai, base_url: "https://h", group: g}
  - {id: "p{port}", type: openai, base_url: "https://h:{port}", ports: [1, 2]}
routes:
  - {virtual_model: m, alias: [other], backend_group: g}
  - {virtual_model: auto, auto_route: {text: m, vision: other}}
`
	if cfg, err := Parse([]byte(base), Strict()); err != nil || len(cfg.Warnings()) != 0 {
		t.Fatalf("the base document: %v", err)
	}
	for name, tc := range map[string]struct{ old, repl, want string }{
		"backend id":       {"backends:\n", "backends:\n  - {id: a, type: openai, base_url: \"https://i\"}\n", `backend id "a" is used more than once`},
		"id from ports":    {"backends:\n", "backends:\n  - {id: p2, type: openai, base_url: \"https://i\"}\n", `backend id "p2" is used more than once`},
		"group":            {"group: g}\n", "group: gg}\n", `backend "a": there is no group "gg"`},
		"backend_group":    {"backend_group: g", "backend_group: gg", `route "m": there is no group "gg"`},
		"auto_route text":  {"text: m", "text: mm", `route "auto": auto_route.text names no route: "mm"`},
		"auto_route image": {"vision: other", "vision: mm", `route "auto": auto_route.vision names no route: "mm"`},
		"auto_route twice": {"routes:\n", "routes:\n  - {virtual_model: first, auto_route: {text: m, vision: auto}}\n",
			`route "first": auto_route.vision names a route with an auto_route of its own: "auto"`},
	} {
		t.Run(name, func(t *testing.T) {
			raw := []byte(strings.Replace(base, tc.old, tc.repl, 1))
			cfg, err := Parse(raw)
			if err != nil {
				t.Fatalf("does not load any more: %v", err)
			}
			if w := cfg.Warnings(); len(w) != 1 || !strings.Contains(w[0], tc.want) {
				t.Errorf("warnings %q, want %s", w, tc.want)
			}
			if _, err := Parse(raw, Strict()); err == nil || !strings.Contains(logger.SafeErr(err), tc.want) {
				t.Errorf("strict mode: %v", err)
			}
		})
	}
}

// A window of any length loads. Over a year it is cut, with a warning, before
// it can overflow; a backend without a timeout counts as one with the default.
func TestFlowWindow_Limits(t *testing.T) {
	const year = 365 * 24 * 3600
	for _, tc := range []struct {
		flow, backend string
		want          int
		warned        bool
	}{
		{"window_mode: fixed, window_fixed_seconds: 9999999999", "", year, true},
		{"window_mode: fixed, window_fixed_seconds: 9223372036854775807", "", year, true},
		{"window_multiplier: 100000000", "", year, true},
		{"window_multiplier: 1e300", "", year, true},
		{"window_multiplier: .inf", "", year, true},
		{"window_mode: fixed, window_fixed_seconds: 31536000", "", year, false},
		{"window_multiplier: 2", ", timeout_seconds: -1", 600, false},
	} {
		cfg, err := Parse([]byte(`
backends: [{id: a, type: openai, base_url: "https://h", group: g`+tc.backend+`}]
groups: {g: {monitoring: {flow_tracking: {`+tc.flow+`}}}}
`), Strict())
		if err != nil {
			t.Errorf("%s: %v", tc.flow, err)
			continue
		}
		if got := cfg.GetFlowWindowDuration(cfg.Groups["g"], cfg.Backends[0].TimeoutSeconds); got != tc.want {
			t.Errorf("%s%s: %d s, want %d", tc.flow, tc.backend, got, tc.want)
		}
		if warned := len(cfg.Warnings()) == 1; warned != tc.warned {
			t.Errorf("%s: warnings %q", tc.flow, cfg.Warnings())
		}
	}
}
