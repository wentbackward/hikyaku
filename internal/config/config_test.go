package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "config-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return f.Name()
}

func TestLoad_Minimal(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: local
    type: openai
    base_url: "http://localhost:8000/v1"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.Port != 4000 {
		t.Errorf("default port: got %d, want 4000", cfg.Server.Port)
	}
	if cfg.Telemetry.Prometheus.Path != "/metrics" {
		t.Errorf("default metrics path: got %q", cfg.Telemetry.Prometheus.Path)
	}
}

func TestLoad_EnvExpansion(t *testing.T) {
	t.Setenv("TEST_API_KEY", "secret-key-123")
	path := writeTemp(t, `
backends:
  - id: remote
    type: openai
    base_url: "https://api.example.com/v1"
    api_key: "${TEST_API_KEY}"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	b, ok := cfg.Backend("remote")
	if !ok {
		t.Fatal("backend not found")
	}
	if b.APIKey != "secret-key-123" {
		t.Errorf("api key: got %q, want %q", b.APIKey, "secret-key-123")
	}
}

func TestLoad_UnsetEnvVar(t *testing.T) {
	os.Unsetenv("MISSING_KEY")
	path := writeTemp(t, `
backends:
  - id: x
    type: openai
    base_url: "http://localhost"
    api_key: "${MISSING_KEY}"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("should not error on missing env var: %v", err)
	}
	b, _ := cfg.Backend("x")
	if b.APIKey != "" {
		t.Errorf("expected empty api_key for unset env var, got %q", b.APIKey)
	}
}

func TestLoad_InvalidBackendType(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: bad
    type: grpc
    base_url: "http://localhost"
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for invalid backend type")
	}
}

func TestLoad_MissingBackendID(t *testing.T) {
	path := writeTemp(t, `
backends:
  - type: openai
    base_url: "http://localhost"
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for missing backend id")
	}
}

func TestLoad_RouteUnknownBackend(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: real
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: my-model
    backend: nonexistent
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for unknown backend in route")
	}
}

func TestLoad_RouteNeitherBackendNorAutoRoute(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: real
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: orphan
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for route with no backend and no auto_route")
	}
}

func TestLoad_DuplicateVirtualModel(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: b1
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: dup
    backend: b1
  - virtual_model: dup
    backend: b1
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for duplicate virtual_model")
	}
}

func TestLoad_AutoRouteRequiresBothFields(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: b1
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: auto
    auto_route:
      text: fast
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for incomplete auto_route")
	}
}

func TestLoad_FullConfig(t *testing.T) {
	path := filepath.Join("..", "..", "config.example.yaml")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Skip("config.example.yaml not found")
	}
	// Should parse without error (env vars may be empty, that's fine)
	_, err := Load(path)
	if err != nil {
		t.Fatalf("example config failed: %v", err)
	}
}

func TestBackendLookup(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
  - id: b
    type: anthropic
    base_url: "https://api.anthropic.com"
`)
	cfg, _ := Load(path)

	if _, ok := cfg.Backend("a"); !ok {
		t.Error("backend a not found")
	}
	if _, ok := cfg.Backend("b"); !ok {
		t.Error("backend b not found")
	}
	if _, ok := cfg.Backend("c"); ok {
		t.Error("backend c should not exist")
	}
}

func TestDefault_MaxRequestBodyMB(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
`)
	cfg, _ := Load(path)
	if cfg.Server.MaxRequestBodyMB != 50 {
		t.Errorf("default max_request_body_mb: got %d, want 50", cfg.Server.MaxRequestBodyMB)
	}
}

func TestDefault_PrometheusHostLocalhost(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
`)
	cfg, _ := Load(path)
	if cfg.Telemetry.Prometheus.Host != "127.0.0.1" {
		t.Errorf("prometheus.host default: got %q, want 127.0.0.1 (metrics have no auth; localhost-only by default)", cfg.Telemetry.Prometheus.Host)
	}
}

func TestExplicit_PrometheusHostOverride(t *testing.T) {
	path := writeTemp(t, `
telemetry:
  prometheus:
    host: "0.0.0.0"
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
`)
	cfg, _ := Load(path)
	if cfg.Telemetry.Prometheus.Host != "0.0.0.0" {
		t.Errorf("explicit host should override default, got %q", cfg.Telemetry.Prometheus.Host)
	}
}

func TestDefaultTimeout(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
`)
	cfg, _ := Load(path)
	b, _ := cfg.Backend("a")
	if b.TimeoutSeconds != 300 {
		t.Errorf("default timeout: got %d, want 300", b.TimeoutSeconds)
	}
}

func TestDefaultBackend_ExplicitDefault(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: first
    type: openai
    base_url: "http://a"
  - id: chosen
    type: openai
    base_url: "http://b"
    default: true
  - id: third
    type: openai
    base_url: "http://c"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HasExplicitDefault() {
		t.Error("HasExplicitDefault should be true")
	}
	def := cfg.DefaultBackend()
	if def == nil || def.ID != "chosen" {
		t.Errorf("DefaultBackend: got %v, want chosen", def)
	}
}

func TestDefaultBackend_FallbackToFirst(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: first
    type: openai
    base_url: "http://a"
  - id: second
    type: openai
    base_url: "http://b"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HasExplicitDefault() {
		t.Error("HasExplicitDefault should be false")
	}
	def := cfg.DefaultBackend()
	if def == nil || def.ID != "first" {
		t.Errorf("DefaultBackend fallback: got %v, want first", def)
	}
}

func TestDefaultBackend_NoBackends(t *testing.T) {
	cfg := &Config{}
	if def := cfg.DefaultBackend(); def != nil {
		t.Errorf("DefaultBackend with no backends: got %v, want nil", def)
	}
}

func TestDefaultBackend_MultipleDefaultsRejected(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://a"
    default: true
  - id: b
    type: openai
    base_url: "http://b"
    default: true
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for two default backends")
	}
	if !strings.Contains(err.Error(), "default") {
		t.Errorf("error should mention default, got: %v", err)
	}
}

func TestSystemPrompt_MutuallyExclusive(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: m
    backend: a
    real_model: rm
    system_prompt:
      prepend: "x"
      append: "y"
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error: prepend + append simultaneously")
	}
	if !strings.Contains(err.Error(), "system_prompt") {
		t.Errorf("error should mention system_prompt, got: %v", err)
	}
}

func TestSystemPrompt_OneOpAccepted(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: m
    backend: a
    real_model: rm
    system_prompt:
      prepend: "<|think|>"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("single op should load, got: %v", err)
	}
	r, _ := cfg.Route("m")
	if r.SystemPrompt.Prepend != "<|think|>" {
		t.Errorf("prepend round-trip: got %q", r.SystemPrompt.Prepend)
	}
}

func TestInject_LoadsAsMap(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: m
    backend: a
    real_model: rm
    inject:
      reasoning_effort: high
      chat_template_kwargs:
        preserve_thinking: true
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := cfg.Route("m")
	if v, _ := r.Inject["reasoning_effort"].(string); v != "high" {
		t.Errorf("inject.reasoning_effort: got %v", r.Inject["reasoning_effort"])
	}
	kw, _ := r.Inject["chat_template_kwargs"].(map[string]interface{})
	if v, _ := kw["preserve_thinking"].(bool); !v {
		t.Errorf("nested inject preserve_thinking: got %v", kw["preserve_thinking"])
	}
}

func TestLogLevel_Unset(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: local
    type: openai
    base_url: "http://localhost:8000"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.LogLevel != nil {
		t.Errorf("log_level should be nil when omitted, got %v", *cfg.Server.LogLevel)
	}
}

func TestLogLevel_ExplicitZero(t *testing.T) {
	path := writeTemp(t, `
server:
  log_level: 0
backends:
  - id: local
    type: openai
    base_url: "http://localhost:8000"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.LogLevel == nil {
		t.Fatal("log_level: 0 should round-trip as non-nil pointer (distinguishes from unset)")
	}
	if *cfg.Server.LogLevel != 0 {
		t.Errorf("log_level: got %d, want 0", *cfg.Server.LogLevel)
	}
}

func TestLogLevel_ParsesNonZero(t *testing.T) {
	path := writeTemp(t, `
server:
  log_level: 3
backends:
  - id: local
    type: openai
    base_url: "http://localhost:8000"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.LogLevel == nil || *cfg.Server.LogLevel != 3 {
		t.Errorf("log_level: got %v, want 3", cfg.Server.LogLevel)
	}
}

func TestPorts_Single(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: vllm-{port}
    type: openai
    base_url: "http://127.0.0.1:{port}"
    ports: 3040
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Backends) != 1 {
		t.Fatalf("expected 1 backend, got %d", len(cfg.Backends))
	}
	b := cfg.Backends[0]
	if b.ID != "vllm-3040" {
		t.Errorf("id: got %q, want %q", b.ID, "vllm-3040")
	}
	if b.BaseURL != "http://127.0.0.1:3040" {
		t.Errorf("base_url: got %q, want %q", b.BaseURL, "http://127.0.0.1:3040")
	}
}

func TestPorts_List(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: vllm-{port}
    type: openai
    base_url: "http://127.0.0.1:{port}"
    ports: [3040, 3042, 3044]
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Backends) != 3 {
		t.Fatalf("expected 3 backends, got %d", len(cfg.Backends))
	}
	want := []struct{ id, url string }{
		{"vllm-3040", "http://127.0.0.1:3040"},
		{"vllm-3042", "http://127.0.0.1:3042"},
		{"vllm-3044", "http://127.0.0.1:3044"},
	}
	for i, w := range want {
		if cfg.Backends[i].ID != w.id {
			t.Errorf("[%d] id: got %q, want %q", i, cfg.Backends[i].ID, w.id)
		}
		if cfg.Backends[i].BaseURL != w.url {
			t.Errorf("[%d] base_url: got %q, want %q", i, cfg.Backends[i].BaseURL, w.url)
		}
	}
}

func TestPorts_Range(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: vllm-{port}
    type: openai
    base_url: "http://127.0.0.1:{port}"
    ports: "3040-3043"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Backends) != 4 {
		t.Fatalf("expected 4 backends, got %d", len(cfg.Backends))
	}
	for i, port := range []int{3040, 3041, 3042, 3043} {
		wantID := fmt.Sprintf("vllm-%d", port)
		if cfg.Backends[i].ID != wantID {
			t.Errorf("[%d] id: got %q, want %q", i, cfg.Backends[i].ID, wantID)
		}
	}
}

func TestPorts_MissingPlaceholder(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: vllm-static
    type: openai
    base_url: "http://127.0.0.1:{port}"
    ports: 3040
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error when id lacks {port} placeholder")
	}
}

func TestPorts_PropertiesPreserved(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: vllm-{port}
    type: openai
    base_url: "http://127.0.0.1:{port}"
    api_key: "secret"
    timeout_seconds: 120
    skip_probe: true
    ports: [3040, 3041]
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, b := range cfg.Backends {
		if b.APIKey != "secret" {
			t.Errorf("%s: api_key not preserved", b.ID)
		}
		if b.TimeoutSeconds != 120 {
			t.Errorf("%s: timeout_seconds not preserved", b.ID)
		}
		if !b.SkipProbe {
			t.Errorf("%s: skip_probe not preserved", b.ID)
		}
		if len(b.Ports) != 0 {
			t.Errorf("%s: ports should be cleared after expansion", b.ID)
		}
	}
}

func TestPorts_RoutesReferenceExpanded(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: vllm-{port}
    type: openai
    base_url: "http://127.0.0.1:{port}"
    ports: [3040, 3041]
routes:
  - virtual_model: model-a
    backend: vllm-3040
  - virtual_model: model-b
    backend: vllm-3041
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := cfg.Backend("vllm-3040"); !ok {
		t.Error("expanded backend vllm-3040 not found")
	}
	if _, ok := cfg.Backend("vllm-3041"); !ok {
		t.Error("expanded backend vllm-3041 not found")
	}
}

// ── Group Validation ─────────────────────────────────────────────────────────

func TestGroup_MutuallyExclusiveBackendAndGroup(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
    group: g1
groups:
  g1:
routes:
  - virtual_model: m
    backend: a
    backend_group: g1
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error: backend and backend_group are mutually exclusive")
	}
}

func TestGroup_GroupBackends(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
    group: g1
  - id: b
    type: openai
    base_url: "http://otherhost"
    group: g1
  - id: c
    type: openai
    base_url: "http://third"
groups:
  g1:
routes:
  - virtual_model: m
    backend_group: g1
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	bs := cfg.GroupBackends("g1")
	if len(bs) != 2 {
		t.Errorf("expected 2 backends in g1, got %d", len(bs))
	}
}

func TestGroup_DefaultsApplied(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: a
    type: openai
    base_url: "http://localhost"
    group: g1
groups:
  g1:
routes:
  - virtual_model: m
    backend_group: g1
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.Groups["g1"]
	if g.Strategy != "sticky_least_loaded" {
		t.Errorf("strategy default: got %q", g.Strategy)
	}
	if g.Affinity.Key != "session" || g.Affinity.MaxContentBytes != 0 {
		t.Errorf("affinity default: got %+v", g.Affinity)
	}
	if g.HealthCheck.IntervalSeconds != 10 {
		t.Errorf("health_check.interval_seconds default: got %d", g.HealthCheck.IntervalSeconds)
	}
}

func TestGroup_PortExpansionPreservesGroup(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: vllm-{port}
    type: openai
    base_url: "http://127.0.0.1:{port}"
    group: coder-cluster
    ports: [3040, 3041]
groups:
  coder-cluster:
routes:
  - virtual_model: m
    backend_group: coder-cluster
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	bs := cfg.GroupBackends("coder-cluster")
	if len(bs) != 2 {
		t.Errorf("expected 2 expanded backends in group, got %d", len(bs))
	}
	for _, b := range bs {
		if b.Group != "coder-cluster" {
			t.Errorf("expanded backend %s lost group assignment", b.ID)
		}
	}
}

func ptrBool(v bool) *bool {
	return &v
}

func TestShouldDropEmptyContent_DefaultFalse(t *testing.T) {
	cfg := &Config{Server: ServerConfig{}}
	if cfg.ShouldDropEmptyContent(nil, nil) {
		t.Error("expected false when global is nil (default)")
	}
}

func TestShouldDropEmptyContent_GlobalTrue(t *testing.T) {
	cfg := &Config{Server: ServerConfig{DropEmptyContent: ptrBool(true)}}
	if !cfg.ShouldDropEmptyContent(nil, nil) {
		t.Error("expected true when global is true")
	}
}

func TestShouldDropEmptyContent_GlobalFalse(t *testing.T) {
	cfg := &Config{Server: ServerConfig{DropEmptyContent: ptrBool(false)}}
	if cfg.ShouldDropEmptyContent(nil, nil) {
		t.Error("expected false when global is false")
	}
}

func TestShouldDropEmptyContent_BackendOverridesGlobal(t *testing.T) {
	cfg := &Config{Server: ServerConfig{DropEmptyContent: ptrBool(true)}}
	backend := &Backend{DropEmptyContent: ptrBool(false)}
	if cfg.ShouldDropEmptyContent(nil, backend) {
		t.Error("expected false: backend should override global")
	}
}

func TestShouldDropEmptyContent_RouteOverridesBackend(t *testing.T) {
	cfg := &Config{Server: ServerConfig{DropEmptyContent: ptrBool(true)}}
	backend := &Backend{DropEmptyContent: ptrBool(true)}
	route := &Route{DropEmptyContent: ptrBool(false)}
	if cfg.ShouldDropEmptyContent(route, backend) {
		t.Error("expected false: route should override backend")
	}
}

func TestShouldDropEmptyContent_RouteOverridesGlobalDirectly(t *testing.T) {
	cfg := &Config{Server: ServerConfig{DropEmptyContent: ptrBool(false)}}
	route := &Route{DropEmptyContent: ptrBool(true)}
	if !cfg.ShouldDropEmptyContent(route, nil) {
		t.Error("expected true: route should override global even without backend")
	}
}

func TestShouldDropEmptyContent_NilPointerInherits(t *testing.T) {
	cfg := &Config{Server: ServerConfig{DropEmptyContent: ptrBool(true)}}
	backend := &Backend{DropEmptyContent: nil} // inherits
	if !cfg.ShouldDropEmptyContent(nil, backend) {
		t.Error("expected true: nil backend pointer should fall through to global")
	}

	route := &Route{DropEmptyContent: nil} // inherits
	if !cfg.ShouldDropEmptyContent(route, backend) {
		t.Error("expected true: nil route pointer should fall through to backend/global")
	}
}

func TestNormalizeMapToList_Backends(t *testing.T) {
	input := `
backends:
  foo:
    type: openai
    base_url: "http://localhost:8080/v1/"
  bar:
    type: anthropic
    base_url: "https://api.anthropic.com/v1/"
`
	result, err := normalizeMapToList(input, "backends", "id")
	if err != nil {
		t.Fatalf("normalizeMapToList failed: %v", err)
	}

	// Verify it can be parsed as a list
	var cfg struct {
		Backends []Backend `yaml:"backends"`
	}
	if err := yaml.Unmarshal([]byte(result), &cfg); err != nil {
		t.Fatalf("failed to parse normalized YAML: %v\nresult:\n%s", err, result)
	}

	if len(cfg.Backends) != 2 {
		t.Fatalf("expected 2 backends, got %d", len(cfg.Backends))
	}

	if cfg.Backends[0].ID != "foo" {
		t.Errorf("expected first backend id to be 'foo', got %q", cfg.Backends[0].ID)
	}
	if cfg.Backends[1].ID != "bar" {
		t.Errorf("expected second backend id to be 'bar', got %q", cfg.Backends[1].ID)
	}
}

func TestNormalizeMapToList_Routes(t *testing.T) {
	input := `
routes:
  my-route:
    backend: foo
    real_model: "some-model"
  another-route:
    backend: bar
    real_model: "another-model"
`
	result, err := normalizeMapToList(input, "routes", "virtual_model")
	if err != nil {
		t.Fatalf("normalizeMapToList failed: %v", err)
	}

	// Verify it can be parsed as a list
	var cfg struct {
		Routes []Route `yaml:"routes"`
	}
	if err := yaml.Unmarshal([]byte(result), &cfg); err != nil {
		t.Fatalf("failed to parse normalized YAML: %v\nresult:\n%s", err, result)
	}

	if len(cfg.Routes) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(cfg.Routes))
	}

	if cfg.Routes[0].VirtualModel != "my-route" {
		t.Errorf("expected first route virtual_model to be 'my-route', got %q", cfg.Routes[0].VirtualModel)
	}
	if cfg.Routes[1].VirtualModel != "another-route" {
		t.Errorf("expected second route virtual_model to be 'another-route', got %q", cfg.Routes[1].VirtualModel)
	}
}

func TestNormalizeMapToList_ListFormatPreserved(t *testing.T) {
	input := `
backends:
  - id: foo
    type: openai
    base_url: "http://localhost:8080/v1/"
`
	result, err := normalizeMapToList(input, "backends", "id")
	if err != nil {
		t.Fatalf("normalizeMapToList failed: %v", err)
	}

	// Verify it can be parsed as a list
	var cfg struct {
		Backends []Backend `yaml:"backends"`
	}
	if err := yaml.Unmarshal([]byte(result), &cfg); err != nil {
		t.Fatalf("failed to parse normalized YAML: %v\nresult:\n%s", err, result)
	}

	if len(cfg.Backends) != 1 {
		t.Fatalf("expected 1 backend, got %d", len(cfg.Backends))
	}
	if cfg.Backends[0].ID != "foo" {
		t.Errorf("expected backend id to be 'foo', got %q", cfg.Backends[0].ID)
	}
}

func TestLoad_MapBackends(t *testing.T) {
	tmp := writeTemp(t, `
server:
  host: "0.0.0.0"
  port: 4000
  allow_plaintext: true
backends:
  foo:
    type: openai
    base_url: "http://localhost:8080/v1/"
  bar:
    type: openai
    base_url: "http://localhost:8081/v1/"
    skip_probe: true
routes:
  - virtual_model: test
    backend: foo
`)
	cfg, err := Load(tmp)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(cfg.Backends) != 2 {
		t.Fatalf("expected 2 backends, got %d", len(cfg.Backends))
	}
	_, ok := cfg.backendByID["foo"]
	if !ok {
		t.Error("missing backend 'foo'")
	}
	_, ok = cfg.backendByID["bar"]
	if !ok {
		t.Error("missing backend 'bar'")
	}
}

func TestLoad_MapRoutes(t *testing.T) {
	tmp := writeTemp(t, `
server:
  host: "0.0.0.0"
  port: 4000
  allow_plaintext: true
backends:
  - id: local
    type: openai
    base_url: "http://localhost:8080/v1/"
routes:
  my-route:
    backend: local
    real_model: "some-model"
  another-route:
    backend: local
    real_model: "other-model"
`)
	cfg, err := Load(tmp)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(cfg.Routes) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(cfg.Routes))
	}
	_, ok := cfg.RouteNamed("my-route")
	if !ok {
		t.Error("missing route 'my-route'")
	}
	_, ok = cfg.RouteNamed("another-route")
	if !ok {
		t.Error("missing route 'another-route'")
	}
}

func TestLoad_MapBackendWithExplicitId(t *testing.T) {
	tmp := writeTemp(t, `
server:
  host: "0.0.0.0"
  port: 4000
  allow_plaintext: true
backends:
  map-key:
    id: explicit-id
    type: openai
    base_url: "http://localhost:8080/v1/"
`)
	cfg, err := Load(tmp)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(cfg.Backends) != 1 {
		t.Fatalf("expected 1 backend, got %d", len(cfg.Backends))
	}
	// Explicit id in the map value takes precedence over the map key
	if cfg.Backends[0].ID != "explicit-id" {
		t.Errorf("expected backend id 'explicit-id', got %q", cfg.Backends[0].ID)
	}
}

func TestNormalizeMapToList_MixedFormatError(t *testing.T) {
	input := `
backends:
  map-backend:
    type: openai
    base_url: "http://localhost:8080/v1/"
  - id: list-backend
    type: openai
    base_url: "http://localhost:8081/v1/"
`
	_, err := normalizeMapToList(input, "backends", "id")
	if err == nil {
		t.Fatal("expected error for mixed map/list format, got nil")
	}
	// The YAML parser catches mixed format before the normalizer;
	// the error propagates as "parse yaml" which is sufficient.
	if !strings.Contains(err.Error(), "yaml") {
		t.Errorf("expected yaml-related error, got: %v", err)
	}
}

func TestLoad_Alias_ListForm(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: b1
    type: openai
    base_url: "http://localhost"
routes:
  my-model:
    backend: b1
    real_model: "Qwen/Qwen3-27B"
    alias: [my-model-1, my-model-2, "lovely/my-lovely-model"]
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, name := range []string{"my-model", "my-model-1", "my-model-2", "lovely/my-lovely-model"} {
		r, ok := cfg.Route(name)
		if !ok {
			t.Fatalf("route lookup by %q failed", name)
		}
		if r.VirtualModel != "my-model" {
			t.Errorf("lookup %q resolved to %q, want my-model", name, r.VirtualModel)
		}
	}
	models := cfg.VirtualModels()
	if len(models) != 4 {
		t.Errorf("VirtualModels = %v, want 4 names", models)
	}
}

func TestLoad_Alias_ScalarForm(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: b1
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: m
    backend: b1
    alias: m-alt
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r, ok := cfg.Route("m-alt"); !ok || r.VirtualModel != "m" {
		t.Fatalf("scalar alias lookup failed: ok=%v", ok)
	}
}

func TestLoad_Alias_ScalarWithSpacesRejected(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: b1
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: m
    backend: b1
    alias: m-1 m-2
`)
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "YAML list") {
		t.Fatalf("space-separated scalar alias must be rejected with a list hint, got: %v", err)
	}
}

func TestLoad_Alias_CollidesWithVirtualModel(t *testing.T) {
	// The colliding route appears BEFORE the aliased one — the check must
	// still catch it (aliases validated after all virtual_models are seen).
	path := writeTemp(t, `
backends:
  - id: b1
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: taken
    backend: b1
  - virtual_model: m
    backend: b1
    alias: [taken]
`)
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("alias colliding with virtual_model must be rejected, got: %v", err)
	}
}

func TestLoad_Alias_DuplicateAcrossRoutes(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: b1
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: a
    backend: b1
    alias: [shared]
  - virtual_model: b
    backend: b1
    alias: [shared]
`)
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("duplicate alias across routes must be rejected, got: %v", err)
	}
}

func TestLoad_Alias_EmptyRejected(t *testing.T) {
	path := writeTemp(t, `
backends:
  - id: b1
    type: openai
    base_url: "http://localhost"
routes:
  - virtual_model: m
    backend: b1
    alias: [""]
`)
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "empty alias") {
		t.Fatalf("empty alias must be rejected, got: %v", err)
	}
}

// TestLoad_EmptyDocumentIsAnError pins that a config with no YAML content is
// refused with ErrEmptyDocument — and, above all, does not panic (v0.5.5
// indexed the document's first node unguarded, which killed embedders that
// reloaded on SIGHUP while the file was being rewritten).
func TestLoad_EmptyDocumentIsAnError(t *testing.T) {
	for name, content := range map[string]string{
		"empty":         "",
		"whitespace":    "  \n\n   \n",
		"comments only": "# nothing here\n# still nothing\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeTemp(t, content))
			if !errors.Is(err, ErrEmptyDocument) {
				t.Fatalf("Load(%q): err = %v, want ErrEmptyDocument", content, err)
			}
			if !strings.Contains(err.Error(), "parse ") {
				t.Fatalf("error should name the file: %v", err)
			}
		})
	}
}

// TestLoad_NonMappingRootIsAnError: a document whose root is a scalar or a
// sequence is not a config either; it must fail cleanly, not panic.
func TestLoad_NonMappingRootIsAnError(t *testing.T) {
	for name, content := range map[string]string{
		"scalar":   "just a string\n",
		"sequence": "- a\n- b\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeTemp(t, content)); err == nil {
				t.Fatalf("Load(%q) must fail", content)
			}
		})
	}
}

// ── Parse (the in-memory half of Load, for embedders that receive YAML bytes
// rather than a path — e.g. a config-editing API) ──────────────────────────

func TestParse_MatchesLoadForTheSameBytes(t *testing.T) {
	t.Setenv("HIKYAKU_TEST_PARSE_KEY", "from-env")
	raw := `
server:
  api_key: "${HIKYAKU_TEST_PARSE_KEY}"
  allow_plaintext: true
backends:
  openai-local:
    type: openai
    base_url: "http://localhost:8000/v1"
routes:
  m:
    backend: openai-local
    real_model: real-m
    alias: [m-alias]
`
	fromFile, err := Load(writeTemp(t, raw))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	fromBytes, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if fromBytes.Server.APIKey != "from-env" {
		t.Fatalf("Parse must expand ${ENV} like Load: api_key = %q", fromBytes.Server.APIKey)
	}
	if _, ok := fromBytes.Backend("openai-local"); !ok {
		t.Fatal("Parse must normalize map-format backends and index them")
	}
	if r, ok := fromBytes.Route("m-alias"); !ok || r.VirtualModel != "m" {
		t.Fatal("Parse must normalize map-format routes and index aliases")
	}
	if !reflect.DeepEqual(fromFile, fromBytes) {
		t.Fatalf("Parse and Load disagree for the same bytes:\n load=%+v\nparse=%+v", fromFile, fromBytes)
	}
}

func TestParse_EmptyDocumentIsAnError(t *testing.T) {
	for name, content := range map[string]string{
		"empty":         "",
		"whitespace":    "  \n\n   \n",
		"comments only": "# nothing here\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(content)); !errors.Is(err, ErrEmptyDocument) {
				t.Fatalf("Parse(%q): err = %v, want ErrEmptyDocument", content, err)
			}
		})
	}
}

func TestParse_RejectsWhatLoadRejects(t *testing.T) {
	cases := map[string]struct{ raw, want string }{
		"non-mapping root":         {"- a\n- b\n", ""},
		"unparsable":               {"server: [not: a: mapping", "parse config"},
		"route to unknown backend": {"backends:\n  - id: b\n    type: openai\n    base_url: \"http://localhost\"\nroutes:\n  - virtual_model: m\n    backend: nope\n", "nope"},
		"backend without type":     {"backends:\n  - id: b\n    base_url: \"http://localhost\"\n", "type"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, err := Parse([]byte(tc.raw))
			if err == nil {
				t.Fatalf("Parse accepted %q: %+v", tc.raw, cfg)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
			if _, lerr := Load(writeTemp(t, tc.raw)); lerr == nil {
				t.Fatalf("Load accepted what Parse rejected (%v)", err)
			}
		})
	}
}

// ── ParseWithLookup (Parse with a caller-supplied ${NAME} resolver instead of
// the process environment) ──────────────────────────────────────────────────

// richLookupConfig exercises every stage of the pipeline: ${NAME} expansion in
// several fields, map-format backends and routes, port expansion, aliases,
// groups, defaults and indexing.
const richLookupConfig = `
server:
  api_key: "${HIKYAKU_TEST_LOOKUP_KEY}"
  allow_plaintext: true
  log_level: 2
backends:
  local:
    type: openai
    base_url: "http://${HIKYAKU_TEST_LOOKUP_HOST}:8000/v1"
    api_key: "${HIKYAKU_TEST_LOOKUP_BACKEND_KEY}"
  pool-{port}:
    type: openai
    base_url: "http://localhost:{port}/v1"
    ports: [9001, 9002]
  claude:
    type: anthropic
    base_url: "https://api.anthropic.example"
    api_key: "${HIKYAKU_TEST_LOOKUP_UNSET}"
routes:
  m:
    backend: local
    real_model: "${HIKYAKU_TEST_LOOKUP_MODEL}"
    alias: [m-alias]
  c:
    backend: claude
    real_model: claude-real
`

func TestParseWithLookup_OsGetenvMatchesParse(t *testing.T) {
	t.Setenv("HIKYAKU_TEST_LOOKUP_KEY", "k-env")
	t.Setenv("HIKYAKU_TEST_LOOKUP_HOST", "host-env")
	t.Setenv("HIKYAKU_TEST_LOOKUP_BACKEND_KEY", "bk-env")
	t.Setenv("HIKYAKU_TEST_LOOKUP_MODEL", "model-env")
	viaParse, err := Parse([]byte(richLookupConfig))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	viaLookup, err := ParseWithLookup([]byte(richLookupConfig), os.Getenv)
	if err != nil {
		t.Fatalf("ParseWithLookup: %v", err)
	}
	if viaLookup.Server.APIKey != "k-env" {
		t.Fatalf("api_key = %q, want the env value", viaLookup.Server.APIKey)
	}
	if !reflect.DeepEqual(viaParse, viaLookup) {
		t.Fatalf("ParseWithLookup(os.Getenv) and Parse disagree:\n parse=%+v\nlookup=%+v", viaParse, viaLookup)
	}
}

func TestParseWithLookup_ExpandsFromMap(t *testing.T) {
	vars := map[string]string{
		"HIKYAKU_TEST_LOOKUP_KEY":         "k-map",
		"HIKYAKU_TEST_LOOKUP_HOST":        "host-map",
		"HIKYAKU_TEST_LOOKUP_BACKEND_KEY": "bk-map",
		"HIKYAKU_TEST_LOOKUP_MODEL":       "model-map",
	}
	var asked []string
	lookup := func(name string) string {
		asked = append(asked, name)
		return vars[name]
	}
	cfg, err := ParseWithLookup([]byte(richLookupConfig), lookup)
	if err != nil {
		t.Fatalf("ParseWithLookup: %v", err)
	}
	if cfg.Server.APIKey != "k-map" {
		t.Fatalf("server.api_key = %q", cfg.Server.APIKey)
	}
	local, ok := cfg.Backend("local")
	if !ok || local.BaseURL != "http://host-map:8000/v1" || local.APIKey != "bk-map" {
		t.Fatalf("backend local = %+v (found %v)", local, ok)
	}
	if r, ok := cfg.Route("m-alias"); !ok || r.RealModel != "model-map" {
		t.Fatalf("route via alias = %+v (found %v)", r, ok)
	}
	if _, ok := cfg.Backend("pool-9002"); !ok {
		t.Fatal("port expansion must still run")
	}
	if c, _ := cfg.Backend("claude"); c.APIKey != "" {
		t.Fatalf("a name the lookup does not know must expand to \"\", got %q", c.APIKey)
	}
	if len(asked) != 5 {
		t.Fatalf("lookup called %d times (%v), want once per ${NAME} occurrence", len(asked), asked)
	}
}

func TestParseWithLookup_NeverConsultsTheProcessEnvironment(t *testing.T) {
	t.Setenv("HIKYAKU_TEST_LOOKUP_KEY", "k-env")
	t.Setenv("HIKYAKU_TEST_LOOKUP_HOST", "host-env")
	t.Setenv("HIKYAKU_TEST_LOOKUP_BACKEND_KEY", "bk-env")
	t.Setenv("HIKYAKU_TEST_LOOKUP_MODEL", "model-env")
	t.Setenv("HIKYAKU_TEST_LOOKUP_UNSET", "unset-env")
	vars := map[string]string{
		"HIKYAKU_TEST_LOOKUP_KEY":  "k-map",
		"HIKYAKU_TEST_LOOKUP_HOST": "host-map",
	}
	cfg, err := ParseWithLookup([]byte(richLookupConfig), func(name string) string { return vars[name] })
	if err != nil {
		t.Fatalf("ParseWithLookup: %v", err)
	}
	if cfg.Server.APIKey != "k-map" {
		t.Fatalf("map value must win over the environment: api_key = %q", cfg.Server.APIKey)
	}
	local, _ := cfg.Backend("local")
	if local.BaseURL != "http://host-map:8000/v1" {
		t.Fatalf("base_url = %q", local.BaseURL)
	}
	if local.APIKey != "" {
		t.Fatalf("a name absent from the map must expand to \"\" even when the environment has it: %q", local.APIKey)
	}
	if c, _ := cfg.Backend("claude"); c.APIKey != "" {
		t.Fatalf("claude api_key = %q, want \"\"", c.APIKey)
	}
	if r, _ := cfg.Route("m"); r.RealModel != "" {
		t.Fatalf("real_model = %q, want \"\"", r.RealModel)
	}
}

func TestParseWithLookup_ExpandsInOnePass(t *testing.T) {
	// A looked-up value that itself looks like ${NAME} is not expanded again.
	vars := map[string]string{"HIKYAKU_TEST_LOOKUP_KEY": "${HIKYAKU_TEST_LOOKUP_INNER}", "HIKYAKU_TEST_LOOKUP_INNER": "inner"}
	cfg, err := ParseWithLookup([]byte("server:\n  api_key: \"${HIKYAKU_TEST_LOOKUP_KEY}\"\n"), func(n string) string { return vars[n] })
	if err != nil {
		t.Fatalf("ParseWithLookup: %v", err)
	}
	if cfg.Server.APIKey != "${HIKYAKU_TEST_LOOKUP_INNER}" {
		t.Fatalf("api_key = %q, want the literal looked-up value", cfg.Server.APIKey)
	}
}

func TestParseWithLookup_RunsTheSameValidation(t *testing.T) {
	if _, err := ParseWithLookup([]byte("# nothing\n"), os.Getenv); !errors.Is(err, ErrEmptyDocument) {
		t.Fatalf("empty document: err = %v, want ErrEmptyDocument", err)
	}
	raw := "backends:\n  - id: b\n    type: openai\n    base_url: \"http://localhost\"\nroutes:\n  - virtual_model: m\n    backend: \"${HIKYAKU_TEST_LOOKUP_BACKEND}\"\n"
	if _, err := ParseWithLookup([]byte(raw), func(string) string { return "nope" }); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("route to an unknown backend: err = %v", err)
	}
}

func TestParseWithLookup_NilLookupIsRefused(t *testing.T) {
	cfg, err := ParseWithLookup([]byte("server:\n  allow_plaintext: true\n"), nil)
	if err == nil {
		t.Fatalf("nil lookup accepted: %+v", cfg)
	}
	if !errors.Is(err, ErrNilLookup) {
		t.Fatalf("err = %v, want ErrNilLookup", err)
	}
}

func TestThinkingForm(t *testing.T) {
	doc := func(line string) string {
		return "server: {allow_plaintext: true}\nbackends: [{id: b, type: anthropic, base_url: \"https://127.0.0.1:1\"}]\nroutes: [{virtual_model: m, backend: b" + line + "}]\n"
	}
	for line, want := range map[string]string{"": "budget", ", thinking_form: budget": "budget", ", thinking_form: adaptive": "adaptive", ", thinking_form: Adaptive": ""} {
		cfg, err := Load(writeTemp(t, doc(line)))
		if (err == nil) != (want != "") {
			t.Errorf("%q: error %v", line, err)
		} else if err == nil && cfg.Routes[0].ThinkingForm != want {
			t.Errorf("%q: form %q, want %q", line, cfg.Routes[0].ThinkingForm, want)
		}
	}
}
