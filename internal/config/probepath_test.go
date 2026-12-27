package config

import (
	"fmt"
	"strings"
	"testing"
)

// The path of a probe is a path. What is none, or names a host of its own, is
// refused with its place, and the log-safe text does not repeat it.
func TestProbePath_IsAPath(t *testing.T) {
	for name, at := range map[string]string{
		"health_check.path":               "health_check: {path: %q}",
		"metrics_scrape.path":             "metrics_scrape: {path: %q}",
		"monitoring.alive.probes[1].path": "monitoring: {alive: {probes: [{type: http_get}, {type: http_get, path: %q}]}}",
	} {
		parse := func(path string) error {
			_, err := Parse([]byte("backends:\n  - {id: a, type: openai, base_url: \"http://127.0.0.1:9\", group: g}\n" +
				"groups:\n  g: {" + fmt.Sprintf(at, path) + "}\n"))
			return err
		}
		for _, path := range []string{"@other:9100/x", ".other:80/x", "%zz", "//other/x", "http://other/x", "a:b", "//user@/x"} {
			err := parse(path)
			if err == nil {
				t.Errorf("%s: %q loads", name, path)
				continue
			}
			if text := err.Error(); !strings.Contains(text, `group "g": `+name) || !strings.Contains(text, path) {
				t.Errorf("%s: %q is refused without its place: %s", name, path, text)
			}
			if safe := err.(*Error).SafeError(); strings.Contains(safe, path) || !strings.Contains(safe, name) { //nolint:errorlint // what Parse returns
				t.Errorf("%s: the log-safe text is %s", name, safe)
			}
		}
		for _, path := range []string{"", "models", "/health", "/h?k=v&u=http://x/", "/a%20b/c", "/a b", "../up", "/@me", "?q=1", "/a:b", "a/b:c"} {
			if err := parse(path); err != nil {
				t.Errorf("%s: %q is refused: %v", name, path, err)
			}
		}
	}
}
