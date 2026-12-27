// Package config loads and validates the proxy YAML configuration and provides
// lookup helpers for backends and routes.
package config

import (
	"crypto/tls"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var envVarRe = regexp.MustCompile(`\$\{([^}]+)\}`)

// ErrEmptyDocument is returned by Load for a config file with no YAML content
// (empty, whitespace, or comments only). An empty config is never intentional
// — it is what a SIGHUP reload sees when it races a non-atomic rewrite of the
// file — so it is reported explicitly rather than loaded as "no backends".
var ErrEmptyDocument = errorf("empty document (no YAML content)")

// ErrMultipleDocuments is returned in strict mode for a config with something in
// a YAML document after the first one, which the loader does not read.
var ErrMultipleDocuments = errorf("more than one YAML document: only the first is read")

// ErrNilLookup is returned by ParseWithLookup when it is given no resolver.
var ErrNilLookup = errorf("config: nil ${NAME} lookup function")

// ── Schema ────────────────────────────────────────────────────────────────────

type TLSConfig struct {
	Cert string `yaml:"cert"` // path to certificate file
	Key  string `yaml:"key"`  // path to private key file
}

type TransportConfig struct {
	MaxIdleConns        int `yaml:"max_idle_conns"`          // total idle connections across all backends (default: 100)
	MaxIdleConnsPerHost int `yaml:"max_idle_conns_per_host"` // idle connections per backend (default: 20)
	IdleConnTimeout     int `yaml:"idle_conn_timeout"`       // seconds before idle connections are closed (default: 120)
}

type ServerConfig struct {
	Host                string          `yaml:"host"`
	Port                int             `yaml:"port"`                 // default 4000; an explicit 0 binds an ephemeral port
	APIKey              string          `yaml:"api_key"`              // required bearer token for inbound requests
	PassthroughUnrouted bool            `yaml:"passthrough_unrouted"` // false = reject unknown models; true = forward to first backend
	LogLevel            *int            `yaml:"log_level"`            // 0-4 (see internal/logger); LOG_LEVEL env wins when set
	MaxRequestBodyMB    int             `yaml:"max_request_body_mb"`  // hard cap per request body; default 50, 0 means use default
	MaxResponseBodyMB   int             `yaml:"max_response_body_mb"` // cap on one upstream response, in decoded bytes; default 256, 0 means use default
	MaxResponseLineMB   int             `yaml:"max_response_line_mb"` // cap on one line of a streamed response; default 16 (at most the body cap), 0 means use default
	AllowPlaintext      bool            `yaml:"allow_plaintext"`      // required to start without TLS; appropriate only on Tailscale/private networks
	TLS                 TLSConfig       `yaml:"tls"`
	MinTLSVersion       string          `yaml:"min_tls_version"` // "1.2" | "1.3"; default: defaultMinTLS; floor for inbound + outbound TLS
	Transport           TransportConfig `yaml:"transport"`
	DropEmptyContent    *bool           `yaml:"drop_empty_content"` // globally strip nil/empty-content messages; default false
}

type PrometheusConfig struct {
	Enabled        bool      `yaml:"enabled"`
	Host           string    `yaml:"host"` // bind address; default 127.0.0.1 (localhost-only, no auth on metrics)
	Port           int       `yaml:"port"` // default 9091; an explicit 0 binds an ephemeral port
	Path           string    `yaml:"path"`
	AllowPlaintext bool      `yaml:"allow_plaintext"` // required to bind non-loopback without TLS
	TLS            TLSConfig `yaml:"tls"`             // independent of server.tls; leave empty to serve plaintext (loopback only, or with allow_plaintext)
}

type TelemetryConfig struct {
	Prometheus PrometheusConfig `yaml:"prometheus"`
}

// PortRange holds one or more port numbers, parsed from YAML as:
//   - single int:    ports: 3040
//   - list of ints:  ports: [3040, 3042, 3044]
//   - range string:  ports: "3040-3045"  (inclusive)
type PortRange []int

func (p *PortRange) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		// Try as int first
		if n, err := strconv.Atoi(value.Value); err == nil {
			*p = PortRange{n}
			return nil
		}
		// Try as range "lo-hi"
		parts := strings.SplitN(value.Value, "-", 2)
		if len(parts) != 2 {
			return errorf("ports: invalid range %q (expected \"lo-hi\")", value.Value)
		}
		lo, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		hi, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || lo > hi {
			return errorf("ports: invalid range %q", value.Value)
		}
		for i := lo; i <= hi; i++ {
			*p = append(*p, i)
		}
		return nil
	case yaml.SequenceNode:
		for _, child := range value.Content {
			n, err := strconv.Atoi(child.Value)
			if err != nil {
				return errorf("ports: non-integer value %q", child.Value)
			}
			*p = append(*p, n)
		}
		return nil
	default:
		return errorf("ports: expected number, list, or range string")
	}
}

type Backend struct {
	ID       string `yaml:"id"`
	Type     string `yaml:"type"` // openai | anthropic | ollama
	BaseURL  string `yaml:"base_url"`
	URLJoin  string `yaml:"url_join"` // openai (default) | rfc3986 — how the lane path is joined onto base_url
	APIKey   string `yaml:"api_key"`
	AuthType string `yaml:"auth_type"` // bearer | x-api-key | "" (auto: bearer for openai, x-api-key for anthropic)
	// ForwardCallerAuthorization sends the caller's own Authorization header to
	// this backend (anthropic only), for a client that signs in to the provider
	// itself. See validateCallerAuthorization for what it cannot be combined with.
	ForwardCallerAuthorization bool `yaml:"forward_caller_authorization"`

	Group          string `yaml:"group"` // optional; LB group name
	TimeoutSeconds int    `yaml:"timeout_seconds"`
	MaxConcurrency int    `yaml:"max_concurrency"` // 0 = unlimited; limits in-flight requests to this backend

	// How long an answer is read on after its caller left (FinishAbandoned);
	// 0 = not at all.
	FinishAbandonedSeconds       *int `yaml:"finish_abandoned_seconds"`
	FinishAbandonedStreamSeconds *int `yaml:"finish_abandoned_stream_seconds"`

	SkipProbe        bool                 `yaml:"skip_probe"`         // skip /v1/models health check at startup/SIGHUP
	Default          bool                 `yaml:"default"`            // target for passthrough_unrouted and /v1/models; at most one backend may set this
	Ports            PortRange            `yaml:"ports"`              // expand this backend into one per port; use {port} in id and base_url
	Headers          HeadersOp            `yaml:"headers"`            // outbound header manipulation applied to every request to this backend
	DropEmptyContent *bool                `yaml:"drop_empty_content"` // override global; nil = inherit
	Defenders        *RouteDefenderConfig `yaml:"defenders"`
}

type AutoRoute struct {
	Text   string `yaml:"text"`
	Vision string `yaml:"vision"`
}

// SystemPromptOp mutates the system prompt before the request leaves the proxy.
// Exactly zero or one of Prepend / Append / Replace may be set.
type SystemPromptOp struct {
	Prepend string `yaml:"prepend"`
	Append  string `yaml:"append"`
	Replace string `yaml:"replace"`
}

// IsZero reports whether no system-prompt mutation is requested.
func (s SystemPromptOp) IsZero() bool {
	return s.Prepend == "" && s.Append == "" && s.Replace == ""
}

// HeadersOp manipulates outbound HTTP headers before forwarding to the
// backend. Operations apply in the order: rename → remove → add, after the
// proxy has stripped the caller's credential headers and set the backend's
// own credential.
//
// Header names are case-insensitive (Go's http.Header normalizes them).
// Add overwrites any existing value at that name (an operator's static
// credential included). Remove drops the header entirely. Rename copies the
// existing values to the new name and deletes the original; if the
// destination already exists, it is replaced. A rename out of or into a
// credential header (CredentialHeaders) has no effect, so a caller value
// never reaches a backend as, or from, a credential.
type HeadersOp struct {
	Add    map[string]string `yaml:"add"`    // name → value
	Remove []string          `yaml:"remove"` // names to drop
	Rename map[string]string `yaml:"rename"` // old → new
}

// IsZero reports whether no header manipulation is requested.
func (h HeadersOp) IsZero() bool {
	return len(h.Add) == 0 && len(h.Remove) == 0 && len(h.Rename) == 0
}

// AliasList holds alternative virtual-model names for a route. It accepts
// either a YAML list (alias: [a, b]) or a single scalar (alias: a). A scalar
// containing whitespace is rejected with a hint, since it almost certainly
// means someone wrote space-separated names expecting a list.
type AliasList []string

func (a *AliasList) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.SequenceNode:
		var out []string
		if err := node.Decode(&out); err != nil {
			return err
		}
		*a = out
		return nil
	case yaml.ScalarNode:
		var v string
		if err := node.Decode(&v); err != nil {
			return err
		}
		if v == "" {
			*a = nil
			return nil
		}
		if strings.ContainsAny(v, " \t") {
			return errorf("alias %q looks like multiple names — use a YAML list: alias: [a, b]", logSafe(v))
		}
		*a = AliasList{v}
		return nil
	}
	return errorf("alias: expected a string or a list of strings")
}

type Route struct {
	VirtualModel     string                 `yaml:"virtual_model"`
	Alias            AliasList              `yaml:"alias"` // additional names that resolve to this route
	Backend          string                 `yaml:"backend"`
	BackendGroup     string                 `yaml:"backend_group"` // LB group reference; mutually exclusive with backend:
	Examples         []string               `yaml:"examples"`      // of a family: names shown in /v1/models
	RealModel        string                 `yaml:"real_model"`
	ContextLength    int                    `yaml:"context_length"` // shown in /v1/models; 0 = not shown
	Defaults         map[string]interface{} `yaml:"defaults"`
	Clamp            map[string]interface{} `yaml:"clamp"`
	ThinkingForm     string                 `yaml:"thinking_form"` // how enable_thinking is sent to an anthropic backend: budget (default) | adaptive
	AutoRoute        *AutoRoute             `yaml:"auto_route"`
	SystemPrompt     SystemPromptOp         `yaml:"system_prompt"`      // optional pre-send mutation of the system prompt
	Inject           map[string]interface{} `yaml:"inject"`             // deep-merged into the body before send; route wins per leaf key
	Headers          HeadersOp              `yaml:"headers"`            // outbound header manipulation applied after backend.Headers (route wins on conflict)
	DropEmptyContent *bool                  `yaml:"drop_empty_content"` // override backend/global; nil = inherit
	Defenders        *RouteDefenderConfig   `yaml:"defenders"`
}

// CloneValue returns a copy of a value from Defaults, Clamp or Inject that
// shares no map or list with v. These values belong to the configuration, which
// all requests read at the same time: one that goes into a request body must be
// copied, because later steps write into the body.
func CloneValue(v interface{}) interface{} {
	switch v := v.(type) {
	case map[string]interface{}:
		out := maps.Clone(v)
		for k, e := range out {
			out[k] = CloneValue(e)
		}
		return out
	case map[interface{}]interface{}: // YAML with a key that is no string
		out := maps.Clone(v)
		for k, e := range out {
			out[k] = CloneValue(e)
		}
		return out
	case []interface{}:
		out := slices.Clone(v)
		for i, e := range out {
			out[i] = CloneValue(e)
		}
		return out
	default:
		return v // a scalar
	}
}

type JournalConfig struct {
	Enabled      bool   `yaml:"enabled"`
	OTLPEndpoint string `yaml:"otlp_endpoint"` // optional — e.g. "otel-collector:4318"
}

// SigMessageCaptureConfig configures the SIGUSR1-armed full-body capture mode.
// Disabled unless Enabled is true AND OutputFolder is set. There is no default
// folder — bodies only land where explicitly configured.
type SigMessageCaptureConfig struct {
	Enabled      bool   `yaml:"enabled"`
	OutputFolder string `yaml:"output_folder"` // required when Enabled; unset = disabled
	MaxMessages  int    `yaml:"max_messages"`  // default 5 (see capture.DefaultMaxMessages)
}

type Config struct {
	Server            ServerConfig            `yaml:"server"`
	Telemetry         TelemetryConfig         `yaml:"telemetry"`
	Journal           JournalConfig           `yaml:"journal"`
	SigMessageCapture SigMessageCaptureConfig `yaml:"sig_message_capture"`
	Defenders         DefenderConfig          `yaml:"defenders"`
	LoadBalancing     LoadBalancingConfig     `yaml:"load_balancing"`
	Backends          []Backend               `yaml:"backends"`
	Routes            []Route                 `yaml:"routes"`
	Groups            map[string]*GroupConfig `yaml:"groups"`

	backendByID  map[string]*Backend
	routes       routeIndex
	deprecations []string // notices for deprecated keys found at load
	warnings     []string // notices for settings that load but have no effect
	unknown      []UnknownSetting
}

// ── Loader ────────────────────────────────────────────────────────────────────

// Load reads path and parses it with Parse; errors name the file.
func Load(path string, opts ...ParseOption) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errorf("read %s: %w", logSafe(path), err)
	}
	return parse(raw, path, os.Getenv, opts)
}

// Parse runs Load's whole pipeline on YAML bytes that did not come from a
// file: ${ENV_VAR} expansion, map→list normalization of backends/routes, port
// expansion, defaults, validation and indexing. It is the seam for embedders
// that receive a config over an API (the pro layer's config editor) and must
// validate it exactly as a SIGHUP reload of the same bytes would. An empty
// document is ErrEmptyDocument, as with Load. A setting that the proxy does not
// know is ignored with a warning (Config.Warnings), or refused with Strict.
func Parse(raw []byte, opts ...ParseOption) (*Config, error) {
	return parse(raw, "config", os.Getenv, opts)
}

// ParseWithLookup is Parse with ${NAME} resolved by lookup instead of the
// process environment, which it never reads: each ${NAME} in raw is replaced,
// in a single pass, by lookup(NAME) — "" for a name lookup does not know, as
// Parse does for an unset variable — and the rest of the pipeline is Parse's.
// It lets an embedder validate YAML against the variables its process will
// actually see (a staged environment, say) rather than its own. A nil lookup
// is ErrNilLookup.
func ParseWithLookup(raw []byte, lookup func(name string) string, opts ...ParseOption) (*Config, error) {
	if lookup == nil {
		return nil, ErrNilLookup
	}
	return parse(raw, "config", lookup, opts)
}

// parse is Load, Parse and ParseWithLookup: source names the input in parse
// errors (the file path for Load, "config" for bytes); lookup resolves
// ${NAME} (os.Getenv for Load and Parse).
func parse(raw []byte, source string, lookup func(string) string, opts []ParseOption) (*Config, error) {
	var o parseOptions
	for _, opt := range opts {
		opt(&o)
	}

	// Expand ${NAME} before parsing
	expanded := expandVars(string(raw), lookup)

	// On the document as written: what follows moves lines.
	unknown := findUnknownSettings(expanded)
	if unknown != nil && o.strict {
		return nil, unknown
	}
	multiple := hasMoreDocuments(expanded)
	if multiple && o.strict {
		return nil, ErrMultipleDocuments
	}

	// Normalize map-formatted backends/routes to list format.
	// Allows: backends: {foo: {type: openai, ...}}  →  backends: [{id: foo, type: openai, ...}]
	expanded, err := normalizeMapToList(expanded, "backends", "id")
	if err != nil {
		return nil, errorf("parse %s: %w", logSafe(source), err)
	}
	expanded, err = normalizeMapToList(expanded, "routes", "virtual_model")
	if err != nil {
		return nil, err
	}

	var cfg Config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, errorf("parse config: %w", yamlError{err})
	}

	cfg.Backends, err = expandPorts(cfg.Backends)
	if err != nil {
		return nil, err
	}

	// A second decode of the same document tells an explicit port (0
	// included) from an absent or null one, which only the decoder can see.
	var set explicitPorts
	if err := yaml.Unmarshal([]byte(expanded), &set); err != nil {
		return nil, errorf("parse config: %w", yamlError{err})
	}

	warnWithoutEffect(&cfg) // before the defaults: about what the file sets
	applyDefaults(&cfg, set)

	if err := validate(&cfg); err != nil {
		return nil, err
	}
	broken := cfg.brokenReferences()
	if len(broken) > 0 && o.strict {
		return nil, errorf("%s", logSafe(strings.Join(broken, "; ")))
	}
	warnLongWindows(&cfg)
	for _, line := range broken {
		cfg.warnings = append(cfg.warnings, line+". A later version will refuse this.")
	}
	if unknown != nil {
		cfg.unknown = unknown.Settings
		cfg.warnings = append(cfg.warnings, "settings that do not exist are ignored: "+unknown.log)
	}
	if multiple {
		cfg.warnings = append(cfg.warnings, "what follows the first YAML document is ignored")
	}
	deprecateLoopDetection(&cfg)
	warnIgnoredAcceptEncoding(&cfg)
	warnIgnoredCredentialRename(&cfg)
	warnIgnoredHopByHop(&cfg)

	cfg.backendByID = make(map[string]*Backend, len(cfg.Backends))
	for i := range cfg.Backends {
		cfg.backendByID[cfg.Backends[i].ID] = &cfg.Backends[i]
	}

	for i := range cfg.Routes {
		r := &cfg.Routes[i]
		if r.Defaults == nil {
			r.Defaults = make(map[string]interface{})
		}
		if r.Clamp == nil {
			r.Clamp = make(map[string]interface{})
		}
	}
	cfg.routes = indexRoutes(cfg.Routes)

	return &cfg, nil
}

// warnWithoutEffect adds a warning for each place that sets something the proxy
// does not use, and that has no better notice.
func warnWithoutEffect(cfg *Config) {
	for i := range cfg.Backends {
		if d := cfg.Backends[i].Defenders; d != nil && d.ZeroContentDetection != nil {
			cfg.warnings = append(cfg.warnings, fmt.Sprintf("backend %q: defenders has no effect on a backend; set it on a route, or for all routes", cfg.Backends[i].ID))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Groups)) {
		if g := cfg.Groups[name]; g != nil && g.Overload.StaleMetricsAction != "" {
			cfg.warnings = append(cfg.warnings, fmt.Sprintf("group %q: overload.stale_metrics_action has no effect; metrics older than stale_threshold_seconds are never used", name))
		}
	}
}

// defaultTimeoutSeconds is the timeout_seconds of a backend that sets none.
const defaultTimeoutSeconds = 300

// The defaults of finish_abandoned_seconds and finish_abandoned_stream_seconds.
const (
	defaultFinishAbandonedSeconds       = 300
	defaultFinishAbandonedStreamSeconds = 2
)

// FinishAbandoned is how long an answer of b, a stream or one in one piece, is
// read on after its caller left, for the usage at its end.
func (b *Backend) FinishAbandoned(stream bool) time.Duration {
	n, unset := b.FinishAbandonedSeconds, defaultFinishAbandonedSeconds
	if stream {
		n, unset = b.FinishAbandonedStreamSeconds, defaultFinishAbandonedStreamSeconds
	}
	if n == nil {
		return Seconds(unset)
	}
	return Seconds(*n)
}

// maxFlowWindow is the longest flow_tracking window, in seconds: a year.
const maxFlowWindow = 365 * 24 * 3600

// warnLongWindows adds a warning for each group whose window is cut.
func warnLongWindows(cfg *Config) {
	for _, name := range slices.Sorted(maps.Keys(cfg.Groups)) {
		if slices.ContainsFunc(cfg.GroupBackends(name), func(b *Backend) bool {
			return cfg.flowWindow(cfg.Groups[name], b.TimeoutSeconds) > maxFlowWindow
		}) {
			cfg.warnings = append(cfg.warnings, fmt.Sprintf("group %q: the flow_tracking window is longer than a year; a year is used", name))
		}
	}
}

// normalizeMapToList converts map-formatted YAML blocks to list format.
// E.g. "backends: {foo: {type: openai}}" → "backends: [{id: foo, type: openai}]"
// Only transforms if the value is a mapping (not a sequence). Preserves
// list format unchanged. The keyField is inserted into each entry if absent.
// Returns an error if the block mixes map and list syntax.
func normalizeMapToList(yamlText, blockName, keyField string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(yamlText), &doc); err != nil {
		return yamlText, errorf("normalizeMapToList: parse yaml: %w", yamlError{err})
	}

	// The root node is a Document node containing a Mapping node. An empty
	// document (empty/whitespace/comment-only file) has no content at all —
	// never index into it.
	if len(doc.Content) == 0 {
		return yamlText, ErrEmptyDocument
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return yamlText, nil
	}

	// Find the target block and convert mapping to sequence
	for i := 0; i+1 < len(root.Content); i += 2 {
		keyNode := root.Content[i]
		valNode := root.Content[i+1]
		if keyNode.Value != blockName {
			continue
		}

		// List format — nothing to do
		if valNode.Kind == yaml.SequenceNode {
			continue
		}

		// Map format — convert to sequence
		if valNode.Kind == yaml.MappingNode {
			seq := &yaml.Node{Kind: yaml.SequenceNode}
			for j := 0; j < len(valNode.Content); j += 2 {
				mapKey := valNode.Content[j].Value
				mapVal := valNode.Content[j+1]
				entry := &yaml.Node{Kind: yaml.MappingNode}

				// Check if key field (id/virtual_model) already exists in the mapping
				hasKeyField := false
				if mapVal.Kind == yaml.MappingNode {
					for k := 0; k < len(mapVal.Content); k += 2 {
						if mapVal.Content[k].Value == keyField {
							hasKeyField = true
							break
						}
					}
				}

				// Insert key field only if not already present
				if !hasKeyField {
					keyFieldNode := &yaml.Node{Kind: yaml.ScalarNode, Value: keyField}
					keyFieldValue := &yaml.Node{Kind: yaml.ScalarNode, Value: mapKey}
					entry.Content = append(entry.Content, keyFieldNode, keyFieldValue)
				}

				// Copy remaining fields
				if mapVal.Kind == yaml.MappingNode {
					entry.Content = append(entry.Content, mapVal.Content...)
				}
				seq.Content = append(seq.Content, entry)
			}
			valNode.Kind = seq.Kind
			valNode.Tag = seq.Tag
			valNode.Content = seq.Content
			continue
		}

		// Neither pure map nor pure sequence — mixed format
		return "", errorf("%s: mixed map and list syntax detected. Use either all map keys (e.g. 'foo:') or all list items (e.g. '- id: foo'), not both", logSafe(blockName))
	}

	result, err := yaml.Marshal(&doc)
	if err != nil {
		return yamlText, errorf("normalizeMapToList: marshal yaml: %w", err)
	}
	return strings.TrimSpace(string(result)), nil
}

// expandVars replaces each ${NAME} in s with lookup(NAME), in one pass: a
// replacement is never expanded again.
func expandVars(s string, lookup func(string) string) string {
	return envVarRe.ReplaceAllStringFunc(s, func(m string) string {
		return lookup(m[2 : len(m)-1])
	})
}

// expandPorts replaces any backend that has a ports field with one concrete
// backend per port, substituting {port} in id and base_url.
func expandPorts(backends []Backend) ([]Backend, error) {
	var out []Backend
	for i := range backends {
		b := &backends[i]
		if len(b.Ports) == 0 {
			out = append(out, *b)
			continue
		}
		if !strings.Contains(b.ID, "{port}") {
			return nil, errorf("backend %q: id must contain {port} when ports is set", logSafe(b.ID))
		}
		if !strings.Contains(b.BaseURL, "{port}") {
			return nil, errorf("backend %q: base_url must contain {port} when ports is set", logSafe(b.ID))
		}
		for _, port := range b.Ports {
			ps := strconv.Itoa(port)
			expanded := *b // copy
			expanded.ID = strings.ReplaceAll(b.ID, "{port}", ps)
			expanded.BaseURL = strings.ReplaceAll(b.BaseURL, "{port}", ps)
			expanded.Ports = nil
			out = append(out, expanded)
		}
	}
	return out, nil
}

// explicitPorts records which listener ports the YAML gives a value. A port
// key that is absent or null (`port:`, `port: ~`, or an unquoted ${NAME} that
// expands to nothing) is unset and takes its default; a quoted "${NAME}" that
// expands to nothing is the empty string, which fails to decode as a port. An
// explicit value, 0 included, is kept, and 0 binds a port the kernel picks.
// Presence is decided by the YAML decoder itself, so anchors and merge keys
// count as they do for the value.
type explicitPorts struct {
	Server struct {
		Port *int `yaml:"port"`
	} `yaml:"server"`
	Telemetry struct {
		Prometheus struct {
			Port *int `yaml:"port"`
		} `yaml:"prometheus"`
	} `yaml:"telemetry"`
}

func applyDefaults(cfg *Config, set explicitPorts) {
	if cfg.Server.Host == "" {
		cfg.Server.Host = "0.0.0.0"
	}
	if set.Server.Port == nil {
		cfg.Server.Port = 4000
	}
	if cfg.Server.Transport.MaxIdleConns == 0 {
		cfg.Server.Transport.MaxIdleConns = 100
	}
	if cfg.Server.Transport.MaxIdleConnsPerHost == 0 {
		cfg.Server.Transport.MaxIdleConnsPerHost = 20
	}
	if cfg.Server.Transport.IdleConnTimeout == 0 {
		cfg.Server.Transport.IdleConnTimeout = 120
	}
	if cfg.Server.MaxRequestBodyMB == 0 {
		cfg.Server.MaxRequestBodyMB = 50
	}
	if cfg.Server.MaxResponseBodyMB == 0 {
		cfg.Server.MaxResponseBodyMB = DefaultMaxResponseBodyMB
	}
	if cfg.Server.MaxResponseLineMB == 0 {
		cfg.Server.MaxResponseLineMB = defaultResponseLineMB(cfg.Server.MaxResponseBodyMB)
	}
	if set.Telemetry.Prometheus.Port == nil {
		cfg.Telemetry.Prometheus.Port = 9091
	}
	if cfg.Telemetry.Prometheus.Path == "" {
		cfg.Telemetry.Prometheus.Path = "/metrics"
	}
	if cfg.Telemetry.Prometheus.Host == "" {
		// Default to localhost. Metrics have no auth; explicit opt-in required
		// for network exposure.
		cfg.Telemetry.Prometheus.Host = "127.0.0.1"
	}
	for i := range cfg.Backends {
		if cfg.Backends[i].TimeoutSeconds == 0 {
			cfg.Backends[i].TimeoutSeconds = defaultTimeoutSeconds
		}
		if cfg.Backends[i].FinishAbandonedSeconds == nil {
			n := defaultFinishAbandonedSeconds
			cfg.Backends[i].FinishAbandonedSeconds = &n
		}
		if cfg.Backends[i].FinishAbandonedStreamSeconds == nil {
			n := defaultFinishAbandonedStreamSeconds
			cfg.Backends[i].FinishAbandonedStreamSeconds = &n
		}
		if u, err := url.Parse(cfg.Backends[i].BaseURL); err == nil {
			cfg.Backends[i].BaseURL = u.String()
		}
	}
	for i := range cfg.Routes {
		if cfg.Routes[i].ThinkingForm == "" {
			cfg.Routes[i].ThinkingForm = "budget"
		}
	}
	for name, g := range cfg.Groups {
		if g == nil {
			cfg.Groups[name] = &GroupConfig{}
			g = cfg.Groups[name]
		}
		if g.Strategy == "" {
			g.Strategy = "sticky_least_loaded"
		}
		if g.Affinity.Key == "" {
			g.Affinity.Key = "session"
		}
		if g.Affinity.TTLSeconds == 0 {
			g.Affinity.TTLSeconds = 3600
		}
		if g.Affinity.MaxEntries == 0 {
			g.Affinity.MaxEntries = 10000
		}
		if g.Overload.StaleMetricsAction == "" {
			g.Overload.StaleMetricsAction = "pin"
		}
		if g.HealthCheck.Path == "" {
			g.HealthCheck.Path = "models"
		}
		if g.HealthCheck.IntervalSeconds == 0 {
			g.HealthCheck.IntervalSeconds = 10
		}
		if g.HealthCheck.TimeoutSeconds == 0 {
			g.HealthCheck.TimeoutSeconds = 5
		}
		if g.HealthCheck.UnhealthyAfter == 0 {
			g.HealthCheck.UnhealthyAfter = 3
		}
	}
}

func validate(cfg *Config) error {
	// "" means the default at the use site (MinTLS).
	if v := cfg.Server.MinTLSVersion; v != "" && !slices.Contains(minTLSVersions, v) {
		return errorf("server.min_tls_version must be \"1.2\" or \"1.3\", got %q", cfg.Server.MinTLSVersion)
	}
	if err := validateResponseLimits(&cfg.Server); err != nil {
		return err
	}
	ids, err := validateBackends(cfg.Backends)
	if err != nil {
		return err
	}
	if err := validateRoutes(cfg.Routes, ids); err != nil {
		return err
	}
	if err := validateCallerAuthorization(cfg); err != nil {
		return err
	}
	if err := validateProbePaths(cfg); err != nil {
		return err
	}
	return validateStreamLoop(cfg)
}

// defaultMinTLS is server.min_tls_version when it is not set: 1.3 in the
// hardened build, and in the default build 1.2, which is Go's own minimum.
func defaultMinTLS(hardened bool) string {
	if hardened {
		return "1.3"
	}
	return "1.2"
}

// MinTLS returns the minimum TLS version as a crypto/tls constant: what
// server.min_tls_version says, or the default of this build. It is never below
// 1.2.
func (c *Config) MinTLS() uint16 {
	v := c.Server.MinTLSVersion
	if v == "" {
		v = defaultMinTLS(hardenedBuild)
	}
	if v == "1.2" {
		return tls.VersionTLS12
	}
	return tls.VersionTLS13
}

func validateBackends(backends []Backend) (map[string]bool, error) {
	ids := make(map[string]bool, len(backends))
	var defaultID string
	for i := range backends {
		b := &backends[i]
		if b.ID == "" {
			return nil, errorf("backend missing id")
		}
		if b.BaseURL == "" {
			return nil, errorf("backend %q: base_url required", logSafe(b.ID))
		}
		if !slices.Contains(backendTypes, b.Type) {
			return nil, errorf("backend %q: type must be openai, anthropic, or ollama, got %q", logSafe(b.ID), b.Type)
		}
		// "" means the default (openai) at the use site.
		if b.URLJoin != "" && !slices.Contains(urlJoins, b.URLJoin) {
			return nil, errorf("backend %q: url_join must be openai or rfc3986, got %q", logSafe(b.ID), b.URLJoin)
		}
		for key, n := range map[string]*int{
			"finish_abandoned_seconds": b.FinishAbandonedSeconds, "finish_abandoned_stream_seconds": b.FinishAbandonedStreamSeconds,
		} {
			if n != nil && *n < 0 {
				return nil, errorf("backend %q: %s must be >= 0, got %d", logSafe(b.ID), key, *n)
			}
		}
		if b.Default {
			if defaultID != "" {
				return nil, errorf("multiple backends marked default: %q and %q", logSafe(defaultID), logSafe(b.ID))
			}
			defaultID = b.ID
		}
		ids[b.ID] = true
	}
	return ids, nil
}

func validateRoutes(routes []Route, backendIDs map[string]bool) error {
	seen := make(map[string]bool, len(routes))
	for i := range routes {
		r := &routes[i]
		if r.VirtualModel == "" {
			return errorf("route missing virtual_model")
		}
		if seen[r.VirtualModel] {
			return errorf("duplicate virtual_model %q", logSafe(r.VirtualModel))
		}
		seen[r.VirtualModel] = true
		if err := validateFamily(r); err != nil {
			return err
		}
		if !slices.Contains(thinkingForms, r.ThinkingForm) {
			return errorf("route %q: thinking_form must be budget or adaptive, got %q", logSafe(r.VirtualModel), logSafe(r.ThinkingForm))
		}

		// backend: and backend_group: are mutually exclusive
		if r.Backend != "" && r.BackendGroup != "" {
			return errorf("route %q: must specify exactly one of backend or backend_group", logSafe(r.VirtualModel))
		}
		if r.Backend == "" && r.BackendGroup == "" && r.AutoRoute == nil {
			return errorf("route %q: must have backend, backend_group, or auto_route", logSafe(r.VirtualModel))
		}
		if r.Backend != "" && !backendIDs[r.Backend] {
			return errorf("route %q: unknown backend %q", logSafe(r.VirtualModel), logSafe(r.Backend))
		}
		if r.AutoRoute != nil && (r.AutoRoute.Text == "" || r.AutoRoute.Vision == "") {
			return errorf("route %q: auto_route requires text and vision", logSafe(r.VirtualModel))
		}
		// system_prompt: at most one of prepend / append / replace
		set := 0
		if r.SystemPrompt.Prepend != "" {
			set++
		}
		if r.SystemPrompt.Append != "" {
			set++
		}
		if r.SystemPrompt.Replace != "" {
			set++
		}
		if set > 1 {
			return errorf("route %q: system_prompt may set at most one of prepend/append/replace", logSafe(r.VirtualModel))
		}
	}

	// Aliases are checked after all virtual_models are registered so a
	// collision is caught regardless of route order in the file.
	for i := range routes {
		r := &routes[i]
		for _, a := range r.Alias {
			if a == "" {
				return errorf("route %q: empty alias", logSafe(r.VirtualModel))
			}
			if seen[a] {
				return errorf("route %q: alias %q collides with an existing virtual_model or alias", logSafe(r.VirtualModel), logSafe(a))
			}
			seen[a] = true
		}
	}
	return nil
}

// ── Lookups ───────────────────────────────────────────────────────────────────

func (c *Config) Backend(id string) (*Backend, bool) {
	b, ok := c.backendByID[id]
	return b, ok
}

// Route returns the route that serves requests for model: the one with that
// virtual_model or alias, else the family (Route.Family) with the longest
// matching beginning.
func (c *Config) Route(model string) (*Route, bool) {
	r := c.routes.find(model)
	return r, r != nil
}

// RouteNamed returns the route whose virtual_model or alias is name, a
// family's pattern included. Unlike Route it never matches a name that is not
// in the configuration.
func (c *Config) RouteNamed(name string) (*Route, bool) {
	r, ok := c.routes.names[name]
	return r, ok
}

// DefaultBackend returns the backend marked default: true, falling back to
// the first configured backend when no default is set. Returns nil if no
// backends are configured.
//
// Used as the target for passthrough_unrouted requests and /v1/models.
// The implicit "first backend" fallback keeps older configs working; new
// configs should set default: true on exactly one backend to be explicit.
func (c *Config) DefaultBackend() *Backend {
	for i := range c.Backends {
		if c.Backends[i].Default {
			return &c.Backends[i]
		}
	}
	if len(c.Backends) > 0 {
		return &c.Backends[0]
	}
	return nil
}

// HasExplicitDefault reports whether any backend has default: true set.
// Used at startup to decide whether to log the implicit-fallback warning.
func (c *Config) HasExplicitDefault() bool {
	for i := range c.Backends {
		if c.Backends[i].Default {
			return true
		}
	}
	return false
}

// ValidateListenPolicy enforces "secure by default" on the listening ports:
// the proxy refuses to bind plaintext unless the operator explicitly
// acknowledges the risk via allow_plaintext. Loopback binds on metrics
// are always allowed since the traffic never leaves the host.
//
// Call from main after Load so startup fails fast with a clear message
// rather than silently serving plaintext.
func (c *Config) ValidateListenPolicy(opts ...ListenPolicyOption) error {
	var pol listenPolicy
	for _, opt := range opts {
		opt(&pol)
	}

	// Hardened builds refuse plaintext outright, ignoring allow_plaintext.
	if err := hardenedListenPolicy(c, pol); err != nil {
		return err
	}

	// Gateway — always network-facing, always requires TLS or explicit opt-in.
	// An embedder supplying a runtime certificate (e.g. attested RA-TLS via
	// GetCertificate) satisfies the TLS requirement without cert/key files.
	gatewayTLS := pol.externalGatewayTLS || (c.Server.TLS.Cert != "" && c.Server.TLS.Key != "")
	if !gatewayTLS && !c.Server.AllowPlaintext {
		return errorf("server: refusing to start without TLS. " +
			"Set server.tls.cert + server.tls.key for HTTPS, or " +
			"set server.allow_plaintext: true to acknowledge plaintext " +
			"operation (appropriate on Tailscale or a trusted private network)")
	}

	// Metrics — loopback bind is always safe; other binds need TLS or opt-in.
	p := &c.Telemetry.Prometheus
	if !p.Enabled {
		return nil
	}
	metricsTLS := p.TLS.Cert != "" && p.TLS.Key != ""
	if metricsTLS || isLoopbackHost(p.Host) || p.AllowPlaintext {
		return nil
	}
	return errorf("telemetry.prometheus: refusing to bind %s:%d plaintext. "+
		"Keep host=127.0.0.1 (default), set telemetry.prometheus.tls.cert + key, "+
		"or set telemetry.prometheus.allow_plaintext: true", p.Host, p.Port)
}

// isLoopbackHost reports whether a bind host refers to the local machine only.
func isLoopbackHost(h string) bool {
	switch h {
	case "127.0.0.1", "localhost", "::1", "[::1]":
		return true
	}
	return strings.HasPrefix(h, "127.")
}

// ModelNames returns the configured names that a request can use for the
// route: its virtual_model and aliases, or for a family its examples.
func (r *Route) ModelNames() []string {
	if r.Family() {
		return slices.Clone(r.Examples)
	}
	return append([]string{r.VirtualModel}, r.Alias...)
}

// VirtualModels returns the configured model names of all routes
// (Route.ModelNames), each once. A family serves more names than these.
func (c *Config) VirtualModels() []string {
	names := make([]string, 0, len(c.Routes))
	for i := range c.Routes {
		for _, name := range c.Routes[i].ModelNames() {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// GroupBackends returns all backends belonging to the named group.
func (c *Config) GroupBackends(group string) []*Backend {
	var out []*Backend
	for i := range c.Backends {
		if c.Backends[i].Group == group {
			out = append(out, &c.Backends[i])
		}
	}
	return out
}

// ShouldDropEmptyContent resolves the cascading toggle for stripping empty
// messages. Priority: route > backend > global. A nil pointer means "inherit";
// an explicit boolean overrides the parent level. Default: disabled.
func (c *Config) ShouldDropEmptyContent(route *Route, backend *Backend) bool {
	// Route wins
	if route != nil && route.DropEmptyContent != nil {
		return *route.DropEmptyContent
	}
	// Backend wins
	if backend != nil && backend.DropEmptyContent != nil {
		return *backend.DropEmptyContent
	}
	// Global — nil means use default (false)
	if c.Server.DropEmptyContent != nil {
		return *c.Server.DropEmptyContent
	}
	return false
}

// --- Request Defenders ---

// DefenderConfig holds global defaults for request defenders.
// Routes can override per-key.
type DefenderConfig struct {
	// LoopDetection is the removed request-repeat defender. The key is still
	// accepted (any shape) so existing configs load; it is ignored and
	// reported once through Config.Deprecations.
	LoopDetection        *ignoredValue               `yaml:"loop_detection"`
	ZeroContentDetection *ZeroContentDetectionConfig `yaml:"zero_content_detection"`
	StreamLoopDetection  *StreamLoopDetectionConfig  `yaml:"stream_loop_detection"`
}

// ignoredValue is a setting that is accepted whatever its value, and not used.
// Decoding into a yaml.Node would do for a block only.
type ignoredValue struct{}

func (*ignoredValue) UnmarshalYAML(*yaml.Node) error { return nil }

// ZeroContentDetectionConfig configures the zero-content detector.
type ZeroContentDetectionConfig struct {
	Enabled             bool   `yaml:"enabled"`
	MinUserContentChars int    `yaml:"min_user_content_chars"`
	MinTotalInputTokens int    `yaml:"min_total_input_tokens"`
	Action              string `yaml:"action"`
}

// RouteDefenderConfig allows per-route override of defender settings.
type RouteDefenderConfig struct {
	LoopDetection        *ignoredValue               `yaml:"loop_detection"` // removed; accepted and ignored (see DefenderConfig)
	ZeroContentDetection *ZeroContentDetectionConfig `yaml:"zero_content_detection"`
	StreamLoopDetection  *StreamLoopDetectionConfig  `yaml:"stream_loop_detection"`
}

// GetZeroContentDetection resolves zero-content detection config for a route,
// applying the cascading resolution: per-route > global > defaults.
func (c *Config) GetZeroContentDetection(route *Route) ZeroContentDetectionConfig {
	cfg := ZeroContentDetectionConfig{
		Enabled:             true,
		MinUserContentChars: 1,
		MinTotalInputTokens: 2000,
		Action:              "refuse_400",
	}

	// Global defaults
	if c.Defenders.ZeroContentDetection != nil {
		glbl := c.Defenders.ZeroContentDetection
		cfg.Enabled = glbl.Enabled
		if glbl.MinUserContentChars > 0 {
			cfg.MinUserContentChars = glbl.MinUserContentChars
		}
		if glbl.MinTotalInputTokens > 0 {
			cfg.MinTotalInputTokens = glbl.MinTotalInputTokens
		}
		if glbl.Action != "" {
			cfg.Action = glbl.Action
		}
	}

	// Per-route override
	if route != nil && route.Defenders != nil && route.Defenders.ZeroContentDetection != nil {
		rt := route.Defenders.ZeroContentDetection
		cfg.Enabled = rt.Enabled
		if rt.MinUserContentChars > 0 {
			cfg.MinUserContentChars = rt.MinUserContentChars
		}
		if rt.MinTotalInputTokens > 0 {
			cfg.MinTotalInputTokens = rt.MinTotalInputTokens
		}
		if rt.Action != "" {
			cfg.Action = rt.Action
		}
	}
	return cfg
}

// --- Load Balancing Monitoring ---

// LoadBalancingConfig holds global defaults for load balancing monitoring.
type LoadBalancingConfig struct {
	Metrics      MetricsConfig      `yaml:"metrics"`
	FlowTracking FlowTrackingConfig `yaml:"flow_tracking"`
	Recovery     RecoveryConfig     `yaml:"recovery"`
}

// AliveConfig configures the alive check probes.
type AliveConfig struct {
	Enabled         string       `yaml:"enabled"`          // true | false (default: true)
	IntervalSeconds int          `yaml:"interval_seconds"` // default: 60
	UnhealthyAfter  int          `yaml:"unhealthy_after"`  // default: health_check.unhealthy_after
	Probes          []AliveProbe `yaml:"probes"`
}

// AliveProbe defines a single alive check probe.
type AliveProbe struct {
	Type           string `yaml:"type"`            // lightweight_chat | http_get
	Path           string `yaml:"path"`            // default: /v1/chat/completions or /health
	TimeoutSeconds int    `yaml:"timeout_seconds"` // default: 5 or 2
}

// MetricsConfig configures metrics scraping behavior.
type MetricsConfig struct {
	StartupRetries       int `yaml:"startup_retries"`         // default: 3
	StartupBackoffSec    int `yaml:"startup_backoff_seconds"` // default: 5
	RetryIntervalSec     int `yaml:"retry_interval_seconds"`  // default: 120
	ScrapeTimeoutSeconds int `yaml:"scrape_timeout_seconds"`  // default: 3
}

// FlowTrackingConfig configures the rolling window for message flow statistics.
type FlowTrackingConfig struct {
	WindowMode       string  `yaml:"window_mode"`          // multiplier | fixed (default: multiplier)
	WindowMultiplier float64 `yaml:"window_multiplier"`    // window = timeout * multiplier (default: 2.0)
	WindowFixedSec   int     `yaml:"window_fixed_seconds"` // used when mode=fixed (default: 300)
}

// RecoveryConfig configures the graduated recovery behavior.
type RecoveryConfig struct {
	RetryDelaySec int `yaml:"retry_delay_seconds"` // default: 30
	RampUpSec     int `yaml:"ramp_up_seconds"`     // default: 60
}

// GetAliveConfig resolves alive check config for a group.
// Alive probes are per-group — each group specifies its own probes.
// Disabled by default (empty probes list). Operators must configure explicitly.
func (c *Config) GetAliveConfig(group *GroupConfig) AliveConfig {
	cfg := AliveConfig{
		IntervalSeconds: 60,
		UnhealthyAfter:  3,
	}
	if group.HealthCheck.UnhealthyAfter > 0 {
		cfg.UnhealthyAfter = group.HealthCheck.UnhealthyAfter
	}

	// Per-group override
	if group.Monitoring != nil && group.Monitoring.Alive != nil {
		alive := group.Monitoring.Alive
		if alive.Enabled != "" {
			cfg.Enabled = alive.Enabled
		}
		if alive.IntervalSeconds > 0 {
			cfg.IntervalSeconds = alive.IntervalSeconds
		}
		if alive.UnhealthyAfter > 0 {
			cfg.UnhealthyAfter = alive.UnhealthyAfter
		}
		if len(alive.Probes) > 0 {
			cfg.Probes = make([]AliveProbe, len(alive.Probes))
			for i, p := range alive.Probes {
				cfg.Probes[i] = p
				if p.Path == "" {
					switch p.Type {
					case "lightweight_chat":
						cfg.Probes[i].Path = "chat/completions"
					case "http_get":
						cfg.Probes[i].Path = "health"
					}
				}
				if p.TimeoutSeconds == 0 {
					cfg.Probes[i].TimeoutSeconds = 5
				}
			}
		}
	}

	return cfg
}

// GetMetricsConfig resolves metrics scraping config for a group,
// applying the cascading resolution: per-group > global > defaults.
func (c *Config) GetMetricsConfig(group *GroupConfig) MetricsConfig {
	cfg := MetricsConfig{
		StartupRetries:       3,
		StartupBackoffSec:    5,
		RetryIntervalSec:     120,
		ScrapeTimeoutSeconds: 3,
	}

	// Global defaults
	glbl := c.LoadBalancing.Metrics
	if glbl.StartupRetries > 0 {
		cfg.StartupRetries = glbl.StartupRetries
	}
	if glbl.StartupBackoffSec > 0 {
		cfg.StartupBackoffSec = glbl.StartupBackoffSec
	}
	if glbl.RetryIntervalSec > 0 {
		cfg.RetryIntervalSec = glbl.RetryIntervalSec
	}
	if glbl.ScrapeTimeoutSeconds > 0 {
		cfg.ScrapeTimeoutSeconds = glbl.ScrapeTimeoutSeconds
	}

	// Per-group override
	if group != nil && group.Monitoring != nil && group.Monitoring.Metrics != nil {
		rt := group.Monitoring.Metrics
		if rt.StartupRetries > 0 {
			cfg.StartupRetries = rt.StartupRetries
		}
		if rt.StartupBackoffSec > 0 {
			cfg.StartupBackoffSec = rt.StartupBackoffSec
		}
		if rt.RetryIntervalSec > 0 {
			cfg.RetryIntervalSec = rt.RetryIntervalSec
		}
		if rt.ScrapeTimeoutSeconds > 0 {
			cfg.ScrapeTimeoutSeconds = rt.ScrapeTimeoutSeconds
		}
	}
	return cfg
}

// GetFlowTracking resolves flow tracking config for a group,
// applying the cascading resolution: per-group > global > defaults.
func (c *Config) GetFlowTracking(group *GroupConfig) FlowTrackingConfig {
	cfg := FlowTrackingConfig{
		WindowMode:       "multiplier",
		WindowMultiplier: 2.0,
		WindowFixedSec:   300,
	}

	// Global defaults
	glbl := c.LoadBalancing.FlowTracking
	if glbl.WindowMode != "" {
		cfg.WindowMode = glbl.WindowMode
	}
	if glbl.WindowMultiplier > 0 {
		cfg.WindowMultiplier = glbl.WindowMultiplier
	}
	if glbl.WindowFixedSec > 0 {
		cfg.WindowFixedSec = glbl.WindowFixedSec
	}

	// Per-group override
	if group != nil && group.Monitoring != nil && group.Monitoring.FlowTracking != nil {
		rt := group.Monitoring.FlowTracking
		if rt.WindowMode != "" {
			cfg.WindowMode = rt.WindowMode
		}
		if rt.WindowMultiplier > 0 {
			cfg.WindowMultiplier = rt.WindowMultiplier
		}
		if rt.WindowFixedSec > 0 {
			cfg.WindowFixedSec = rt.WindowFixedSec
		}
	}
	return cfg
}

// GetRecovery resolves recovery config for a group,
// applying the cascading resolution: per-group > global > defaults.
func (c *Config) GetRecovery(group *GroupConfig) RecoveryConfig {
	cfg := RecoveryConfig{
		RetryDelaySec: 30,
		RampUpSec:     60,
	}

	// Global defaults
	glbl := c.LoadBalancing.Recovery
	if glbl.RetryDelaySec > 0 {
		cfg.RetryDelaySec = glbl.RetryDelaySec
	}
	if glbl.RampUpSec > 0 {
		cfg.RampUpSec = glbl.RampUpSec
	}

	// Per-group override
	if group != nil && group.Monitoring != nil && group.Monitoring.Recovery != nil {
		rt := group.Monitoring.Recovery
		if rt.RetryDelaySec > 0 {
			cfg.RetryDelaySec = rt.RetryDelaySec
		}
		if rt.RampUpSec > 0 {
			cfg.RampUpSec = rt.RampUpSec
		}
	}
	return cfg
}

// GetFlowWindowDuration returns the flow tracking window, in seconds, of a
// backend with the given timeout: at most a year.
func (c *Config) GetFlowWindowDuration(group *GroupConfig, timeoutSeconds int) int {
	return int(min(c.flowWindow(group, timeoutSeconds), maxFlowWindow))
}

// flowWindow is the window as configured. It may be too long for an int.
func (c *Config) flowWindow(group *GroupConfig, timeoutSeconds int) float64 {
	ft := c.GetFlowTracking(group)
	if ft.WindowMode == "fixed" {
		return float64(ft.WindowFixedSec)
	}
	if timeoutSeconds <= 0 { // no timeout
		timeoutSeconds = defaultTimeoutSeconds
	}
	return ft.WindowMultiplier * float64(timeoutSeconds)
}
