package config

// GroupConfig defines load-balancing behavior for a named group of backends.
type GroupConfig struct {
	Strategy              string                 `yaml:"strategy"` // sticky_least_loaded | least_loaded | round_robin | single
	Affinity              AffinityConfig         `yaml:"affinity"`
	Overload              OverloadConfig         `yaml:"overload"`
	HealthCheck           HealthCheckConfig      `yaml:"health_check"`
	MetricsScrape         MetricsScrapeConfig    `yaml:"metrics_scrape"`
	Monitoring            *GroupMonitoringConfig `yaml:"monitoring"`
	FailoverOnStatusCodes []int                  `yaml:"failover_on_status_codes"` // HTTP codes that trigger pin invalidation + cooldown
}

// AffinityConfig controls prefix-cache affinity within a group.
type AffinityConfig struct {
	Key             string `yaml:"key"`               // session (default) | first_user_message | header:NAME | none
	MaxContentBytes int    `yaml:"max_content_bytes"` // default: 0, the whole message
	TTLSeconds      int    `yaml:"ttl_seconds"`       // default: 3600
	MaxEntries      int    `yaml:"max_entries"`       // default: 10000
}

// OverloadConfig defines thresholds for backing off from a busy backend.
type OverloadConfig struct {
	MaxConcurrency     int     `yaml:"max_concurrency"`
	KVCachePct         float64 `yaml:"kv_cache_pct"`
	StaleMetricsAction string  `yaml:"stale_metrics_action"` // pin | bail
}

// HealthCheckConfig defines periodic probing of backends within a group.
type HealthCheckConfig struct {
	Enabled         string `yaml:"enabled"` // true | false (default: true)
	Path            string `yaml:"path"`
	IntervalSeconds int    `yaml:"interval_seconds"`
	TimeoutSeconds  int    `yaml:"timeout_seconds"`
	UnhealthyAfter  int    `yaml:"unhealthy_after"`
}

// MetricsScrapeConfig controls background scraping of backend /metrics endpoints.
type MetricsScrapeConfig struct {
	Enabled               string `yaml:"enabled"`                 // true | false | auto (default: false)
	IntervalSeconds       int    `yaml:"interval_seconds"`        // default: 5
	Path                  string `yaml:"path"`                    // default: /metrics
	StaleThresholdSeconds int    `yaml:"stale_threshold_seconds"` // default: 30
}

// GroupMonitoringConfig allows per-group override of monitoring settings.
type GroupMonitoringConfig struct {
	Alive        *AliveConfig        `yaml:"alive"`
	Metrics      *MetricsConfig      `yaml:"metrics"`
	FlowTracking *FlowTrackingConfig `yaml:"flow_tracking"`
	Recovery     *RecoveryConfig     `yaml:"recovery"`
}

// GetStaleThreshold returns the stale threshold in seconds for a group.
// Default: 30s.
func (g *GroupConfig) GetStaleThreshold() int {
	if g.MetricsScrape.StaleThresholdSeconds > 0 {
		return g.MetricsScrape.StaleThresholdSeconds
	}
	return 30
}

// GetScrapeInterval returns the scrape interval in seconds for a group.
// Default: 5s.
func (g *GroupConfig) GetScrapeInterval() int {
	if g.MetricsScrape.IntervalSeconds > 0 {
		return g.MetricsScrape.IntervalSeconds
	}
	return 5
}

// ScrapeEnabled returns whether metrics scraping should be attempted.
// "auto" means probe at startup and use if available.
// "true" means force-enable (will fail silently if not available).
// "false" or empty means disable.
func (g *GroupConfig) ScrapeEnabled() bool {
	switch g.MetricsScrape.Enabled {
	case "true", "auto":
		return true
	default:
		return false
	}
}

// ScrapeAuto returns true if scraping should be probed at startup.
func (g *GroupConfig) ScrapeAuto() bool {
	return g.MetricsScrape.Enabled == "auto"
}

// GetScrapePath returns the metrics path. Default: /metrics.
func (g *GroupConfig) GetScrapePath() string {
	if g.MetricsScrape.Path != "" {
		return g.MetricsScrape.Path
	}
	return "/metrics"
}

// ShouldFailoverOnCode returns true if the given HTTP status code should
// trigger pin invalidation and cooldown. 5xx always triggers failover.
// Additional codes are configured via failover_on_status_codes.
func (g *GroupConfig) ShouldFailoverOnCode(code int) bool {
	// 5xx always triggers failover (server error = backend broken)
	if code >= 500 && code < 600 {
		return true
	}
	// Check configured codes
	for _, c := range g.FailoverOnStatusCodes {
		if c == code {
			return true
		}
	}
	return false
}
