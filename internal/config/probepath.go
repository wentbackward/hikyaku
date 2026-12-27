package config

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
)

// validateProbePaths checks the paths that the proxy asks the backends of a
// group for by itself. They are resolved against base_url, which can hold a
// login, so none may lead to another host.
func validateProbePaths(cfg *Config) error {
	for _, name := range slices.Sorted(maps.Keys(cfg.Groups)) {
		g := cfg.Groups[name]
		if g == nil {
			continue
		}
		check := func(setting, path string) error {
			if IsProbePath(path) {
				return nil
			}
			return errorf("group %q: %s %q is not a path: write one such as /health, or one relative to base_url such as models",
				logSafe(name), logSafe(setting), path)
		}
		if err := check("health_check.path", g.HealthCheck.Path); err != nil {
			return err
		}
		if err := check("metrics_scrape.path", g.MetricsScrape.Path); err != nil {
			return err
		}
		if g.Monitoring == nil || g.Monitoring.Alive == nil {
			continue
		}
		for i, p := range g.Monitoring.Alive.Probes {
			if err := check(fmt.Sprintf("monitoring.alive.probes[%d].path", i), p.Path); err != nil {
				return err
			}
		}
	}
	return nil
}

// IsProbePath reports whether path, resolved against a base_url, stays at its
// host: it parses, and has no scheme and no host of its own.
func IsProbePath(path string) bool {
	u, err := url.Parse(path)
	return err == nil && u.Scheme == "" && u.Host == "" && u.User == nil
}
