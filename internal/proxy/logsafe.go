package proxy

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/wentbackward/hikyaku/internal/config"
)

// Helpers that keep content out of the request and header logs (levels 1-2,
// which the hardened build allows). Request and response content (messages,
// tool definitions and arguments, completions, stream chunks, upstream error
// text, caller-supplied strings) may be logged only through the body and
// content paths (logger.Body, logger.Content), which the hardened build
// compiles out. docs/logging.md states what each level may contain.

// maxErrorBodyLog caps the upstream error body logged on the body path.
const maxErrorBodyLog = 1024

// redactedString stands for a string value in a level-2 log line: it prints
// the length, never the text.
type redactedString int

func (n redactedString) String() string { return fmt.Sprintf("<string len=%d>", int(n)) }

// logParams returns a copy of the merged sampling parameters fit for the
// level-2 transformation summary: numbers and booleans as they are, every
// string (a caller's stop sequences, for one) as its length, an object, whose
// names can be a caller's text too, as its number of members, and any other value
// as its type. Lists are walked.
func logParams(params map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(params))
	for k, v := range params {
		out[k] = logParamValue(v)
	}
	return out
}

func logParamValue(v interface{}) interface{} {
	switch x := v.(type) {
	case nil, bool:
		return x
	case string:
		return redactedString(len(x))
	case []interface{}:
		out := make([]interface{}, len(x))
		for i, e := range x {
			out[i] = logParamValue(e)
		}
		return out
	case map[string]interface{}:
		return fmt.Sprintf("<object len=%d>", len(x))
	}
	switch reflect.ValueOf(v).Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return v
	}
	return fmt.Sprintf("<%T>", v)
}

// logRoles are the message roles the protocols define. A role is
// caller-supplied text, so any other value is logged as <non-standard>.
var logRoles = map[string]bool{
	"system": true, "developer": true, "user": true, "assistant": true, "tool": true, "function": true,
}

// logRole renders a message's role for a log line without echoing
// caller-supplied text.
func logRole(role interface{}) string {
	switch r := role.(type) {
	case nil:
		return "<none>"
	case string:
		if logRoles[r] {
			return r
		}
	}
	return "<non-standard>"
}

// logHeaderValues are the protocol headers of which the level-2 header dump
// prints the values that are in the list, in lower case. A value is caller text,
// so the others are only counted. A provider's new beta is counted until it is
// added here or to a headers rule of the configuration.
var logHeaderValues = map[string][]string{
	"Content-Type":      {"application/json", "text/plain", "application/octet-stream", "application/x-www-form-urlencoded", "multipart/form-data"},
	"Accept":            {"*/*", "application/json", "application/x-ndjson", "text/event-stream", "text/plain", "text/html", "application/*", "text/*"},
	"Accept-Encoding":   {"gzip", "deflate", "br", "zstd", "identity", "*"},
	"Anthropic-Version": {"2023-01-01", "2023-06-01", "2026-10-21"},
	"Anthropic-Beta": {
		"advisor-tool-2026-03-01", "claude-code-20250219", "code-execution-2025-05-22", "compact-2026-01-12",
		"compact-2026-09-04", "computer-use-2024-10-22", "computer-use-2025-01-24", "computer-use-2025-11-24",
		"context-1m-2025-08-07", "context-management-2025-06-27", "dev-full-thinking-2025-05-14",
		"effort-2025-11-24", "extended-cache-ttl-2025-04-11", "fallback-credit-2026-06-01",
		"fallback-credit-2026-07-01", "fast-mode-2026-02-01", "files-api-2025-04-14",
		"fine-grained-tool-streaming-2025-05-14", "inline-tools-2026-09-15", "interleaved-thinking-2025-05-14",
		"mcp-client-2025-04-04", "mcp-client-2025-11-20", "mcp-client-2026-09-15", "mcp-client-2026-11-21",
		"message-batches-2024-09-24", "message-threads-2026-08-12", "mid-conversation-output-config-2026-07-01",
		"mid-conversation-system-clear-at-2026-08-21", "mid-conversation-tool-changes-2026-07-01",
		"model-context-window-exceeded-2025-08-26", "oauth-2025-04-20", "output-128k-2025-02-19",
		"output-300k-2026-03-24", "pdfs-2024-09-25", "prompt-caching-2024-07-31",
		"server-side-fallback-2026-06-01", "server-side-fallback-2026-07-01", "skills-2025-10-02",
		"structured-outputs-2025-11-13", "task-budgets-2026-03-13", "thinking-binding-controls-2026-08-01",
		"thinking-display-titles-2026-12-01", "thinking-display-updates-2026-08-18",
		"thinking-token-count-2026-05-13", "token-counting-2024-11-01", "token-efficient-tools-2025-02-19",
		"user-profiles-2026-03-24", "user-profiles-2026-08-18", "user-profiles-2026-09-04",
	},
	"Openai-Beta": {"assistants=v1", "assistants=v2", "realtime=v1", "responses=experimental"},
}

// logHeaderNames are further headers that the dump names, with the length of
// their value.
var logHeaderNames = []string{
	"Accept-Language", "Anthropic-Dangerous-Direct-Browser-Access", "Api-Key", "Authorization", "Cache-Control",
	"Connection", "Cookie", "Forwarded", "Helicone-Auth", "Http-Referer", "Idempotency-Key", "Openai-Organization",
	"Openai-Project", "Origin", "Pragma", "Proxy-Authorization", "Referer", "Sec-Fetch-Dest", "Sec-Fetch-Mode",
	"Sec-Fetch-Site", "Traceparent", "Tracestate", "Via", "X-Api-Key", "X-App", "X-Claude-Code-Agent-Id",
	"X-Claude-Code-Parent-Agent-Id", "X-Claude-Code-Session-Id", "X-Forwarded-For", "X-Forwarded-Host",
	"X-Forwarded-Port", "X-Forwarded-Proto", "X-Goog-Api-Key", "X-Real-Ip", "X-Request-Id", "X-Stainless-Arch",
	"X-Stainless-Async", "X-Stainless-Helper-Method", "X-Stainless-Lang", "X-Stainless-Os",
	"X-Stainless-Package-Version", "X-Stainless-Retry-Count", "X-Stainless-Runtime", "X-Stainless-Runtime-Version",
	"X-Stainless-Timeout", "X-Title",
}

// logHeaders renders the request headers for the level-2 dump: the known values
// of the protocol headers, a known User-Agent, and the other headers that core
// or cfg names, credentials included, as <len=N>. A name that neither knows is
// caller text: others is how many there are.
func logHeaders(cfg *config.Config, h http.Header) (out map[string]string, others int) {
	named, values := configuredHeaders(cfg)
	for _, name := range logHeaderNames {
		named[name] = true
	}
	out = make(map[string]string, len(h))
	for k, vs := range h {
		name := http.CanonicalHeaderKey(k)
		v := strings.Join(vs, ", ")
		known, isProtocol := logHeaderValues[name]
		switch {
		case name == "User-Agent":
			out[name] = logUserAgent(v)
		case name == "Content-Length" && digitsAndDots(v):
			out[name] = v
		case isProtocol:
			out[name] = logKnownValues(v, slices.Concat(known, values[name]))
		case named[name]:
			out[name] = lenOnly(v)
		default:
			others++
		}
	}
	return out, others
}

// configuredHeaders returns the header names in cfg, and the values that its
// rules set in the protocol headers. The other values can be credentials.
func configuredHeaders(cfg *config.Config) (named map[string]bool, values map[string][]string) {
	named, values = map[string]bool{"Content-Length": true}, map[string][]string{}
	add := func(op config.HeadersOp) {
		for _, name := range op.Remove {
			named[http.CanonicalHeaderKey(name)] = true
		}
		for from, to := range op.Rename {
			named[http.CanonicalHeaderKey(from)], named[http.CanonicalHeaderKey(to)] = true, true
		}
		for k, v := range op.Add {
			name := http.CanonicalHeaderKey(k)
			named[name] = true
			if _, ok := logHeaderValues[name]; ok {
				for _, one := range strings.Split(v, ",") {
					values[name] = append(values[name], strings.ToLower(strings.TrimSpace(one)))
				}
			}
		}
	}
	for i := range cfg.Backends {
		add(cfg.Backends[i].Headers)
	}
	for i := range cfg.Routes {
		add(cfg.Routes[i].Headers)
	}
	for _, g := range cfg.Groups {
		if name, ok := strings.CutPrefix(g.Affinity.Key, "header:"); ok {
			named[http.CanonicalHeaderKey(name)] = true
		}
	}
	return named, values
}

// logKnownValues prints the values of the comma-separated list v that are in
// known, each once, and how many others there are.
func logKnownValues(v string, known []string) string {
	var out []string
	others := 0
	for _, one := range strings.Split(v, ",") {
		value, param, _ := strings.Cut(strings.ToLower(strings.TrimSpace(one)), ";")
		value, param = strings.TrimSpace(value), strings.TrimSpace(param)
		q, isQ := strings.CutPrefix(param, "q=")
		switch {
		case !slices.Contains(known, value), param != "" && param != "charset=utf-8" && (!isQ || len(q) > 5 || !digitsAndDots(q)):
			others++
			continue
		case param != "":
			value += ";" + param
		}
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	if others > 0 {
		out = append(out, fmt.Sprintf("<others=%d>", others))
	}
	return strings.Join(out, ", ")
}

// logClients are the clients that logUserAgent names: the product, or the SDK
// with its language.
var logClients = []string{
	"Anthropic/Go", "Anthropic/JS", "Anthropic/Java", "Anthropic/Python", "Anthropic/Ruby",
	"AsyncAnthropic/Python", "AsyncOpenAI/Python", "Bun", "Go-http-client", "Mozilla", "Ollama", "OpenAI/Go", "OpenAI/JS",
	"OpenAI/Java", "OpenAI/Python", "OpenAI/Ruby", "PostmanRuntime", "Python-urllib", "Wget", "aiohttp", "axios",
	"claude-cli", "claude-code", "curl", "litellm", "node", "node-fetch", "ollama", "okhttp", "python-httpx",
	"python-requests", "undici",
}

// maxLogVersion caps a client's version that is printed.
const maxLogVersion = 16

// logUserAgent returns the User-Agent's first token when it is a known client,
// alone or with a version of digits and dots, and the header's length otherwise.
// Comments and further tokens are dropped.
func logUserAgent(ua string) string {
	tok, _, _ := strings.Cut(ua, " ")
	if !slices.Contains(logClients, tok) {
		product, version, _ := strings.Cut(tok, "/")
		if !slices.Contains(logClients, product) || len(version) > maxLogVersion || !digitsAndDots(version) {
			return lenOnly(ua)
		}
	}
	if len(tok) < len(ua) {
		return tok + " " + lenOnly(ua[len(tok):])
	}
	return tok
}

func digitsAndDots(s string) bool { return s != "" && strings.Trim(s, "0123456789.") == "" }

func lenOnly(s string) string { return fmt.Sprintf("<len=%d>", len(s)) }

// logModels renders a request's model pair for levels 0-2. A model name is
// caller text unless it names a configured route or alias: then the
// virtual name and the real model it resolved to (both from config) are
// printed. Any other name, and the passthrough real model that copies it,
// is printed as <unknown model len=N>. For a family of models virtual is its
// pattern and resolved the caller's text, which is printed only when it is one
// of the family's examples.
func logModels(cfg *config.Config, virtual, resolved string) (logVirtual, logResolved string) {
	if cfg != nil {
		if route, ok := cfg.RouteNamed(virtual); ok {
			if route.Family() && !slices.Contains(route.Examples, resolved) {
				return virtual, fmt.Sprintf("<model len=%d>", len(resolved))
			}
			return virtual, resolved
		}
	}
	// Nothing in config vouches for either name: print their lengths.
	return logUnknownModel(virtual), logUnknownModel(resolved)
}

func logUnknownModel(name string) string { return fmt.Sprintf("<unknown model len=%d>", len(name)) }
