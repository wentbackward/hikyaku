package config

import (
	"reflect"

	"github.com/wentbackward/hikyaku/internal/capture"
	"github.com/wentbackward/hikyaku/internal/logger"
)

// info is what the schema says about a setting beyond what the code already
// states (its type, default and whether a reload applies it). The fields are
// those of Setting.
type info struct {
	text        string
	alsoAccepts string
	required    bool
	defaultNote string
	values      []string
	min, max    *float64
	exclusive   bool
	enforced    bool
	ref         string
	secret      bool

	mayHoldLogin bool

	noEffect bool

	hardened        string   // how the hardened build differs
	hardenedIgnores bool     // no effect in the hardened build
	hardenedMax     *float64 // the limit there, when it is another
}

func limit(n float64) *float64 { return &n }

// Allowed values that the loader enforces (validate) and the schema states.
var (
	backendTypes   = []string{"openai", "anthropic", "ollama"}
	urlJoins       = []string{"openai", "rfc3986"}
	minTLSVersions = []string{"1.2", "1.3"}
	thinkingForms  = []string{"budget", "adaptive"}
	loopModes      = []string{StreamLoopAbort, StreamLoopShadow, StreamLoopOff}
)

// refusedSettings are the places where validate refuses a setting that its
// type has: the schema leaves them out.
var refusedSettings = []string{
	"routes[].defenders.stream_loop_detection.samples",
	"backends[].defenders.stream_loop_detection",
}

// ignoredSettings are the places where a setting has no effect although it has
// one elsewhere.
var ignoredSettings = []string{
	"backends[].defenders",
}

const (
	onOff       = `Written as true or false. `
	captureOnly = `Has no effect: message capture is not in this build.`
)

// settingInfo describes every setting, by config struct and YAML key. A field
// added to one of these structs needs an entry (TestSchema_DescribesEverySetting).
var settingInfo = map[reflect.Type]map[string]info{
	reflect.TypeOf(Config{}): {
		"server":              {text: "The gateway: where the proxy listens, who may call it, and its limits."},
		"telemetry":           {text: "Metrics."},
		"journal":             {text: "The journal: one structured record per request with its shape (sizes, counts, sampling parameters), written to the log and optionally to a collector."},
		"sig_message_capture": {text: "Records full requests and responses to files, for a limited number of requests after SIGUSR1.", hardened: captureOnly, hardenedIgnores: true},
		"defenders":           {text: "Checks that stop pathological requests and responses. These are the defaults for every route."},
		"load_balancing":      {text: "Defaults for the monitoring of groups. A group overrides them under monitoring."},
		"backends":            {text: "The upstream providers and servers.", alsoAccepts: "a map from id to backend"},
		"routes":              {text: "The model names callers use, each with the backend and settings behind it.", alsoAccepts: "a map from virtual_model to route"},
		"groups":              {text: "Groups of backends that share the load, by name. A backend joins one with group."},
	},
	reflect.TypeOf(ServerConfig{}): {
		"host": {text: "Address the gateway listens on."},
		"port": {text: "TCP port of the gateway. 0 lets the system pick a free port, which the log shows.", min: limit(0), max: limit(65535)},
		"api_key": {text: "Key that callers must send as Authorization: Bearer. Without it the proxy does not authenticate callers.",
			secret: true},
		"passthrough_unrouted": {text: "Send a request for an unknown model to the default backend, unchanged. When off, it is refused with 404."},
		"log_level": {text: "Log detail: 0 errors, 1 requests, 2 headers, 3 the start of request bodies, 4 full message text. The environment variable LOG_LEVEL overrides it. A value outside the range counts as 0.",
			min: limit(logger.LevelError), max: limit(logger.LevelContent),
			hardened: "At most 2: levels 3 and 4 are not in this build and count as 2.", hardenedMax: limit(logger.LevelHeaders)},
		"max_request_body_mb":  {text: "Largest request body, in MiB.", min: limit(0)},
		"max_response_body_mb": {text: "Largest upstream response, in MiB after decompression. A larger one is a 502, or a stream that is cut off.", min: limit(1), max: limit(MaxResponseBodyMBLimit), enforced: true},
		"max_response_line_mb": {text: "Longest line of a streamed response, in MiB. A longer one cuts the stream off. The default is max_response_body_mb when that is smaller.", min: limit(1), max: limit(MaxResponseBodyMBLimit), enforced: true},
		"allow_plaintext": {text: "Allow the gateway to start without TLS. Only for a trusted network.",
			hardened: "Has no effect: the gateway always needs TLS.", hardenedIgnores: true},
		"tls": {text: "Certificate of the gateway. TLS is on when both files are set."},
		"min_tls_version": {text: "Lowest TLS version, for callers and for backends.", values: minTLSVersions, enforced: true,
			hardened: "The default is 1.3."},
		"transport":          {text: "The pool of connections to all backends."},
		"drop_empty_content": {text: "Refuse a request with an empty message with 400. A tool call without text and a tool result without output are not empty. A backend and a route can override it."},
	},
	reflect.TypeOf(TLSConfig{}): {
		"cert": {text: "PEM file with the certificate.", ref: RefFile},
		"key":  {text: "PEM file with the private key.", ref: RefFile},
	},
	reflect.TypeOf(TransportConfig{}): {
		"max_idle_conns":          {text: "Idle connections kept open in total.", min: limit(0)},
		"max_idle_conns_per_host": {text: "Idle connections kept open per backend host.", min: limit(0)},
		"idle_conn_timeout":       {text: "Seconds until an idle connection is closed.", min: limit(0)},
	},
	reflect.TypeOf(TelemetryConfig{}): {
		"prometheus": {text: "The listener for Prometheus metrics. It has no authentication."},
	},
	reflect.TypeOf(PrometheusConfig{}): {
		"enabled": {text: "Serve metrics."},
		"host":    {text: "Address the metrics listener binds to. The default is reachable from this machine only."},
		"port":    {text: "TCP port of the metrics listener. 0 lets the system pick a free port, which the log shows.", min: limit(0), max: limit(65535)},
		"path":    {text: "URL path of the metrics."},
		"allow_plaintext": {text: "Allow metrics without TLS on an address that other machines can reach. Only for a trusted network.",
			hardened: "Has no effect: such an address always needs TLS.", hardenedIgnores: true},
		"tls": {text: "Certificate of the metrics listener, independent of server.tls. TLS is on when both files are set."},
	},
	reflect.TypeOf(JournalConfig{}): {
		"enabled": {text: "Write the journal. In the default build a record includes the start of the system and user text.",
			hardened: "The records hold no prompt text."},
		"otlp_endpoint": {text: "OTLP/HTTP log collector that also gets the records, as host:port without a scheme. The connection has no TLS. Empty: the log only. With another form the proxy does not start while the journal is enabled."},
	},
	reflect.TypeOf(SigMessageCaptureConfig{}): {
		"enabled":       {text: "Allow capture. It also needs output_folder, and records nothing until SIGUSR1."},
		"output_folder": {text: "Folder for the files, which hold prompts and answers. Without it nothing is captured.", ref: RefFolder},
		"max_messages":  {text: "Requests recorded per SIGUSR1. A value above the maximum turns capture off.", min: limit(0), max: limit(capture.MaxAllowedMessages)},
	},
	reflect.TypeOf(DefenderConfig{}): {
		"loop_detection":         {text: "Removed, and ignored. Use stream_loop_detection.", noEffect: true},
		"zero_content_detection": {text: "Refuses a large request whose last user message is empty. Without this block the check is on with its defaults."},
		"stream_loop_detection":  {text: "Ends a streamed answer that repeats itself."},
	},
	reflect.TypeOf(RouteDefenderConfig{}): {
		"loop_detection":         {text: "Removed, and ignored. Use stream_loop_detection.", noEffect: true},
		"zero_content_detection": {text: "Refuses a large request whose last user message is empty."},
		"stream_loop_detection":  {text: "Ends a streamed answer that repeats itself. Each setting left out keeps its global value."},
	},
	reflect.TypeOf(ZeroContentDetectionConfig{}): {
		"enabled":                {text: "Turn the check on. A zero_content_detection block without it turns the check off, on a route too."},
		"min_user_content_chars": {text: "A last user message with fewer bytes of text counts as empty. One with an image, a tool result or any other part never does.", min: limit(0)},
		"min_total_input_tokens": {text: "Estimated size of all messages, in tokens, from which the request is refused. Tool calls and tool results count; images do not.", min: limit(0)},
		"action": {text: "What the caller gets: an error, or an empty answer in the format of the caller's API. Any other value turns the check off.",
			values: []string{"refuse_400", "inject_minimal_response"}},
	},
	reflect.TypeOf(StreamLoopDetectionConfig{}): {
		"enabled":  {text: "Turn stream loop detection on."},
		"channels": {text: "Settings per kind of text. Tool calls are never measured."},
		"samples": {text: "Saves the text that triggered the detector, to tune it.",
			hardened: "Has no effect: samples are not in this build.", hardenedIgnores: true},
	},
	reflect.TypeOf(StreamLoopChannelsConfig{}): {
		"reasoning": {text: "The model's reasoning (thinking) text."},
		"content":   {text: "The text of the answer."},
	},
	reflect.TypeOf(StreamLoopChannelConfig{}): {
		"mode":                {text: "abort ends the stream and frees the backend, shadow only measures and logs, off does not measure.", values: loopModes, enforced: true},
		"window_chars":        {text: "Characters per measured window.", min: limit(1), max: limit(MaxStreamLoopWindowChars), enforced: true},
		"warmup_windows":      {text: "Windows at the start of a stream that are not measured.", min: limit(0), enforced: true},
		"threshold":           {text: "Compression ratio below which a window counts as repetitive.", min: limit(0), max: limit(1), exclusive: true, enforced: true},
		"consecutive_windows": {text: "Repetitive windows in a row that trigger the detector.", min: limit(1), enforced: true},
		"hard_threshold":      {text: "Compression ratio below which one window triggers the detector.", min: limit(0), max: limit(1), exclusive: true, enforced: true},
	},
	reflect.TypeOf(StreamLoopSamplesConfig{}): {
		"folder":      {text: "Folder for the samples, which hold answer text. Without it nothing is saved.", ref: RefFolder},
		"max_samples": {text: "Most sample files kept in the folder.", min: limit(0), max: limit(MaxStreamLoopMaxSamples), enforced: true},
	},
	reflect.TypeOf(LoadBalancingConfig{}): {
		"metrics":       {text: "Reading the backends' own metrics."},
		"flow_tracking": {text: "The time window in which failed requests and timeouts count against a backend when the least loaded one is chosen."},
		"recovery":      {text: "How a failed backend comes back."},
	},
	reflect.TypeOf(GroupMonitoringConfig{}): {
		"alive":         {text: "Extra checks that a backend works. It is alive when any of the probes succeeds."},
		"metrics":       {text: "Reading the backends' own metrics."},
		"flow_tracking": {text: "The time window in which failed requests and timeouts count against a backend when the least loaded one is chosen."},
		"recovery":      {text: "How a failed backend comes back."},
	},
	reflect.TypeOf(MetricsConfig{}): {
		"startup_retries":         {text: "Attempts to read a backend's metrics, after a first one at startup that failed, before retry_interval_seconds counts.", min: limit(0)},
		"startup_backoff_seconds": {text: "Seconds between those attempts.", min: limit(0)},
		"retry_interval_seconds":  {text: "Seconds between the attempts after those, for as long as the metrics cannot be read. There are attempts only while health_check is on.", min: limit(0)},
		"scrape_timeout_seconds":  {text: "Timeout in seconds of those attempts and of the reads after one succeeds.", min: limit(0)},
	},
	reflect.TypeOf(FlowTrackingConfig{}): {
		"window_mode":          {text: "Length of the window: multiplier for a multiple of the backend's timeout_seconds, fixed for window_fixed_seconds. Any other value counts as multiplier.", values: []string{"multiplier", "fixed"}},
		"window_multiplier":    {text: "The window as a multiple of timeout_seconds, at most a year.", min: limit(0)},
		"window_fixed_seconds": {text: "The window in seconds, in the mode fixed. At most a year.", min: limit(0)},
	},
	reflect.TypeOf(RecoveryConfig{}): {
		"retry_delay_seconds": {text: "Seconds before an unhealthy backend is tried again.", min: limit(0)},
		"ramp_up_seconds":     {text: "Seconds after its recovery in which a backend gets no new sessions while another one can take them. Used by sticky_least_loaded.", min: limit(0)},
	},
	reflect.TypeOf(AliveConfig{}): {
		"enabled":          {text: onOff + "false keeps the probes but does not run them.", values: []string{"true", "false"}},
		"interval_seconds": {text: "Seconds between checks.", min: limit(0)},
		"unhealthy_after":  {text: "Failed checks in a row after which a backend is unhealthy.", min: limit(0)},
		"probes":           {text: "The checks to run. Without any, there are no alive checks."},
	},
	reflect.TypeOf(AliveProbe{}): {
		"type": {text: "lightweight_chat asks for a one-token answer, http_get requests a page. A probe of another type never succeeds.",
			values: []string{"lightweight_chat", "http_get"}},
		"path":            {text: "Path of the probe, resolved against base_url.", defaultNote: "chat/completions for lightweight_chat, health for http_get"},
		"timeout_seconds": {text: "Timeout in seconds, at most 10.", min: limit(0), max: limit(10)},
	},
	reflect.TypeOf(Backend{}): {
		"id": {text: "Name of the backend, used by routes and shown in logs and metrics. It needs {port} when ports is set.", required: true},
		"type": {text: "Protocol the backend speaks. Callers of the same protocol reach it; the proxy does not translate.",
			required: true, values: backendTypes, enforced: true},
		"base_url": {text: "Address of the backend, with any version or path segments. It needs {port} when ports is set.", required: true, mayHoldLogin: true,
			hardened: "An openai backend needs https://."},
		"url_join": {text: "How a request's path is added to base_url: openai appends it, without repeating the prefix; rfc3986 replaces the path of base_url.",
			values: urlJoins, enforced: true},
		"api_key": {text: "Key or token sent to the backend. Without it the backend gets no credential.", secret: true},
		"auth_type": {text: "Header that carries api_key: Authorization: Bearer, or x-api-key. Any other value counts as bearer.",
			values: []string{"bearer", "x-api-key"}, defaultNote: "x-api-key for an anthropic backend, bearer for the others"},
		"forward_caller_authorization":    {text: "Send the caller's own Authorization header to this backend, for clients that sign in to the provider themselves."},
		"group":                           {text: "Group the backend belongs to.", ref: RefGroup},
		"timeout_seconds":                 {text: "Seconds without a byte of the answer, once it has begun, after which the request is ended.", min: limit(0)},
		"max_concurrency":                 {text: "Most requests at the same time; further ones wait. 0 is no limit.", min: limit(0)},
		"finish_abandoned_seconds":        {text: "Seconds an answer that is no stream is read on after its caller left, so that its tokens are counted. 0 closes the request at once and estimates them.", min: limit(0), enforced: true},
		"finish_abandoned_stream_seconds": {text: "The same for a stream.", min: limit(0), enforced: true},
		"skip_probe":                      {text: "Skip the request to /models at startup and on reload, for providers that do not offer it."},
		"default":                         {text: "The backend for unknown models when server.passthrough_unrouted is on. Without one it is the first backend."},
		"ports": {text: "Turns this entry into one backend per port, with {port} in id and base_url replaced.",
			alsoAccepts: `one port, or a range "4000-4002"`, min: limit(1), max: limit(65535)},
		"headers":            {text: "Changes to the headers of every request to this backend: rename, then remove, then add."},
		"drop_empty_content": {text: "Refuse a request with an empty message with 400. A tool call without text and a tool result without output are not empty."},
		"defenders":          {text: "Has no effect: set defenders for all routes or on a route."},
	},
	reflect.TypeOf(HeadersOp{}): {
		"add": {text: "Headers to set, by name. They replace a header of the same name, the one with api_key included. Accept-Encoding and headers that belong to one connection (Connection, Transfer-Encoding and so on) are ignored.",
			secret: true},
		"remove": {text: "Names of headers to drop."},
		"rename": {text: "New names of headers, by their old one. A credential header is neither renamed nor the new name; Accept-Encoding and headers that belong to one connection cannot be the new name."},
	},
	reflect.TypeOf(Route{}): {
		"virtual_model":  {text: "The model name callers use. A * at its end makes the route serve a family of models: every name with that beginning that no other route has.", required: true},
		"examples":       {text: "For a family: model names of it that /v1/models shows."},
		"alias":          {text: "Further names for the same route.", alsoAccepts: "one name"},
		"backend":        {text: "Backend that serves the route.", ref: RefBackend, enforced: true},
		"backend_group":  {text: "Group that serves the route, instead of one backend.", ref: RefGroup},
		"real_model":     {text: "Model name sent to the backend. A family has none: the name the caller sends is used.", defaultNote: "virtual_model"},
		"context_length": {text: "Context length in tokens that /v1/models shows for the route. 0 shows none.", min: limit(0)},
		"defaults":       {text: "Request parameters used when the caller does not send them."},
		"clamp":          {text: "Request parameters that replace what the caller sends."},
		"thinking_form": {text: "How enable_thinking: true is sent to an anthropic backend: as a number of tokens (thinking_budget), or adaptive for models that decide themselves how much they think and refuse a budget.",
			values: thinkingForms, enforced: true},
		"auto_route":         {text: "Picks one of two other routes by the content of the request. This route's other settings are then not used."},
		"system_prompt":      {text: "Changes the system prompt."},
		"inject":             {text: "Merged into the request body, replacing what is there; for parameters that defaults and clamp do not cover."},
		"headers":            {text: "Changes to the request headers, made after those of the backend."},
		"drop_empty_content": {text: "Refuse a request with an empty message with 400. A tool call without text and a tool result without output are not empty."},
		"defenders":          {text: "Overrides of the global defenders."},
	},
	reflect.TypeOf(AutoRoute{}): {
		"text":   {text: "Route for requests with text only.", required: true, ref: RefRoute},
		"vision": {text: "Route for requests with an image, a video or a document.", required: true, ref: RefRoute},
	},
	reflect.TypeOf(SystemPromptOp{}): {
		"prepend": {text: "Text put before the system prompt."},
		"append":  {text: "Text put after the system prompt."},
		"replace": {text: "Text that replaces the system prompt."},
	},
	reflect.TypeOf(GroupConfig{}): {
		"strategy": {text: "How a backend is picked: sticky_least_loaded keeps a session on one backend, least_loaded picks the least busy, round_robin takes turns, single uses one. Any other value counts as round_robin.",
			values: []string{"sticky_least_loaded", "least_loaded", "round_robin", "single"}},
		"affinity":                 {text: "What makes requests one session. Used by sticky_least_loaded."},
		"overload":                 {text: "When a session leaves a busy backend. Used by sticky_least_loaded."},
		"health_check":             {text: "Regular requests that check whether a backend answers."},
		"metrics_scrape":           {text: "Reads the backends' own metrics (vLLM, SGLang) to judge their load."},
		"monitoring":               {text: "Overrides of load_balancing for this group, and alive checks."},
		"failover_on_status_codes": {text: "Status codes, besides 5xx, after which sessions move to another backend. A caller's own error on their own login (forward_caller_authorization) moves none.", min: limit(100), max: limit(599)},
	},
	reflect.TypeOf(AffinityConfig{}): {
		"key": {text: "What identifies a session. session: the session and agent id that Claude Code sends, otherwise the first user message. first_user_message: always that. header:<NAME>: the value of a header. none: nothing.",
			values: []string{"session", "first_user_message", "header:<NAME>", "none"}},
		"max_content_bytes": {text: "Bytes of the first user message that are used. 0 is the whole message.", min: limit(0)},
		"ttl_seconds":       {text: "Seconds after its last request that a session is remembered.", min: limit(0)},
		"max_entries":       {text: "Most sessions remembered.", min: limit(0)},
	},
	reflect.TypeOf(OverloadConfig{}): {
		"max_concurrency":      {text: "Requests at the same time from which a backend counts as busy. 0 is no limit.", min: limit(0)},
		"kv_cache_pct":         {text: "Share of its KV cache in use, from 0 to 1, from which a backend counts as busy. 0 turns it off. Needs metrics_scrape.", min: limit(0), max: limit(1)},
		"stale_metrics_action": {text: "Has no effect: metrics older than stale_threshold_seconds are never used.", values: []string{"pin", "bail"}, noEffect: true},
	},
	reflect.TypeOf(HealthCheckConfig{}): {
		"enabled":          {text: onOff + "false turns the checks off.", values: []string{"true", "false"}},
		"path":             {text: "Path to request, resolved against base_url."},
		"interval_seconds": {text: "Seconds between checks.", min: limit(0)},
		"timeout_seconds":  {text: "Timeout of a check in seconds.", min: limit(0)},
		"unhealthy_after":  {text: "Failed checks in a row after which a backend is unhealthy.", min: limit(0)},
	},
	reflect.TypeOf(MetricsScrapeConfig{}): {
		"enabled":                 {text: onOff + "auto is the same as true: when the metrics cannot be read, health checks are used and the metrics tried again. Any other value counts as false.", values: []string{"true", "false", "auto"}},
		"interval_seconds":        {text: "Seconds between reads.", min: limit(0)},
		"path":                    {text: "Path of the metrics on the backend."},
		"stale_threshold_seconds": {text: "Seconds after which metrics that were read are no longer used.", min: limit(0)},
	},
}

// schemaRules are the conditions between settings that validate and
// ValidateListenPolicy enforce (TestSchema_RulesAreEnforced).
func schemaRules(hardened bool) []Rule {
	rules := []Rule{
		{ID: "one_default_backend", Settings: []string{"backends[].default"}, Text: "At most one backend is the default."},
		{ID: "unique_model_names", Settings: []string{"routes[].virtual_model", "routes[].alias"}, Text: "A name is used once, as a virtual_model or as an alias."},
		{ID: "model_family", Settings: []string{"routes[].virtual_model", "routes[].examples", "routes[].alias", "routes[].real_model", "routes[].auto_route"},
			Text: "A virtual_model has at most one *, at its end and after at least one character. Such a route has no alias, real_model or auto_route, " +
				"and its examples belong to the family. Other routes have no examples, and an alias has no *."},
		{ID: "one_route_target", Settings: []string{"routes[].backend", "routes[].backend_group", "routes[].auto_route"},
			Text: "A route has backend or backend_group, not both. It may have neither only with auto_route."},
		{ID: "one_system_prompt_change", Settings: []string{"routes[].system_prompt.prepend", "routes[].system_prompt.append", "routes[].system_prompt.replace"},
			Text: "At most one of prepend, append and replace is set."},
		{ID: "port_placeholder", Settings: []string{"backends[].ports", "backends[].id", "backends[].base_url"},
			Text: "With ports, id and base_url both contain {port}."},
		{ID: "line_within_body", Settings: []string{"server.max_response_line_mb", "server.max_response_body_mb"},
			Text: "max_response_line_mb is at most max_response_body_mb."},
		{ID: "hard_threshold_below_threshold", Settings: thresholdPaths(),
			Text: "hard_threshold is at most threshold, in the values a route ends up with."},
		{ID: "caller_authorization", Settings: []string{"backends[].forward_caller_authorization", "backends[].type", "backends[].api_key", "backends[].base_url",
			"backends[].headers", "routes[].headers", "groups.*.affinity.key", "server.api_key"},
			Text: "A backend with forward_caller_authorization is of type anthropic, has no api_key, and has an https:// base_url (http:// only for this machine). " +
				"server.api_key is not set. No headers rule of the backend, or of a route that reaches it, touches a credential header, " +
				"and affinity.key of its group is not one."},
		{ID: "probe_path", Settings: []string{"groups.*.health_check.path", "groups.*.metrics_scrape.path", "groups.*.monitoring.alive.probes[].path"},
			Text: "The path of a probe is a path, such as /health or models, and names no scheme and no host."},
	}
	rules = append(rules,
		Rule{ID: "unique_backend_ids", Settings: []string{"backends[].id"}, StrictOnly: true,
			Text: "A backend id is used once. Routes and groups reach only the last backend with an id."},
		Rule{ID: "known_names", Settings: []string{"backends[].group", "routes[].backend_group", "routes[].auto_route.text", "routes[].auto_route.vision"},
			StrictOnly: true, Text: "The group of a backend, the backend_group of a route and the routes of auto_route exist, and those have no auto_route of their own."})
	gateway, metrics := "The gateway needs server.tls.cert and server.tls.key, or allow_plaintext.",
		"Metrics on an address that other machines can reach need tls.cert and tls.key, or allow_plaintext."
	if hardened {
		gateway, metrics = "The gateway needs server.tls.cert and server.tls.key.",
			"Metrics on an address that other machines can reach need tls.cert and tls.key."
	}
	rules = append(rules,
		Rule{ID: "gateway_tls", Settings: []string{"server.tls.cert", "server.tls.key", "server.allow_plaintext"},
			Text: gateway + " A program that embeds the proxy can supply the certificate itself."},
		Rule{ID: "metrics_tls", Settings: []string{"telemetry.prometheus.enabled", "telemetry.prometheus.host", "telemetry.prometheus.tls.cert",
			"telemetry.prometheus.tls.key", "telemetry.prometheus.allow_plaintext"}, Text: metrics})
	if hardened {
		rules = append(rules, Rule{ID: "hardened_openai_tls", Settings: []string{"backends[].base_url", "backends[].type"},
			Text: "An openai backend has an https:// base_url."})
	}
	return rules
}

func thresholdPaths() []string {
	out := make([]string, 0, 8)
	for _, block := range []string{"defenders", "routes[].defenders"} {
		for _, channel := range []string{"reasoning", "content"} {
			p := block + ".stream_loop_detection.channels." + channel
			out = append(out, p+".threshold", p+".hard_threshold")
		}
	}
	return out
}
