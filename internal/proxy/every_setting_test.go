package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wentbackward/hikyaku/internal/config"
)

// These tests send requests through a configuration that uses every setting a
// route has, on all three API formats. The configuration is read by all
// requests at the same time, so a request that writes to any part of it can
// end the process (the runtime does not let a program recover from two
// writers of one map). It can only be prevented, and this is the test for it.

// everySettingBackend answers every lane, streamed or not, with the lane's
// payload (encodingLanes), and serves /metrics for the balancer's scrape. It
// speaks TLS, which the hardened listen policy asks for on a reload.
func everySettingBackend(t *testing.T) *httptest.Server {
	t.Helper()
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			_, _ = io.WriteString(w, "vllm:num_requests_running 1\nvllm:num_requests_waiting 0\nvllm:gpu_cache_usage_perc 0.5\n")
			return
		}
		var body struct {
			Stream *bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		backendType := "openai"
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			backendType = "anthropic"
		case strings.HasPrefix(r.URL.Path, "/api/"):
			backendType = "ollama"
		}
		streaming := body.Stream != nil && *body.Stream || body.Stream == nil && backendType == "ollama"
		for _, l := range encodingLanes {
			if l.backendType == backendType && l.streaming == streaming {
				w.Header().Set("Content-Type", l.contentType)
				_, _ = io.WriteString(w, l.payload)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(up.Close)
	return up
}

// everySettingYAML is a config with, per API format, a route with every
// setting on a single backend, the same on a backend group, and an auto_route
// over the two.
func everySettingYAML(backendURL, captureFolder string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `
server:
  allow_plaintext: true
  drop_empty_content: true
sig_message_capture: {enabled: true, output_folder: %q, max_messages: 4}
defenders:
  zero_content_detection: {enabled: true, min_user_content_chars: 1}
  stream_loop_detection: {enabled: true}
backends:`, captureFolder)
	formats := []struct{ typ, prompt, groupPrompt string }{
		{"openai", `{append: " Be terse."}`, `{prepend: "Be kind. "}`},
		{"anthropic", `{prepend: "Be kind. "}`, `{replace: "Be exact."}`},
		{"ollama", `{replace: "Be exact."}`, `{append: " Be terse."}`},
	}
	for _, f := range formats {
		for _, id := range []string{"one", "g1", "g2"} {
			group := ""
			if id != "one" {
				group = "\n    group: " + f.typ + "-group"
			}
			fmt.Fprintf(&b, `
  - id: %s-%s
    type: %s
    base_url: %q
    timeout_seconds: 30
    max_concurrency: 64
    drop_empty_content: true
    headers: {add: {X-Backend: b}, remove: [X-Gone], rename: {X-Old: X-New}}%s`, f.typ, id, f.typ, backendURL, group)
		}
	}
	b.WriteString("\ngroups:")
	for i, f := range formats {
		strategy := []string{"sticky_least_loaded", "least_loaded", "round_robin"}[i]
		fmt.Fprintf(&b, `
  %s-group:
    strategy: %s
    metrics_scrape: {enabled: "true"}
    failover_on_status_codes: [429]`, f.typ, strategy)
	}
	b.WriteString("\nroutes:")
	for _, f := range formats {
		for _, target := range []string{"one", "group"} {
			ref, prompt := "backend: "+f.typ+"-one", f.prompt
			if target == "group" {
				ref, prompt = "backend_group: "+f.typ+"-group", f.groupPrompt
			}
			fmt.Fprintf(&b, `
  - virtual_model: %[1]s-%[2]s
    alias: [%[1]s-%[2]s-alias]
    %[3]s
    real_model: real-m
    context_length: 4096
    drop_empty_content: true
    system_prompt: %[4]s
    defaults:
      temperature: 0.5
      stop: [END]
      enable_thinking: true
      chat_template_kwargs: {mode: deep, nested: {a: 1}}
      stream_options: {vendor: 1}
      vendor: {a: {b: 1}, list: [{c: 1}]}
    clamp:
      max_tokens: 512
      metadata: {tier: gold, nested: {a: [1, 2]}}
    inject:
      chat_template_kwargs: {preserve_thinking: true, nested: {b: 2}}
      vendor: {a: {d: 2}}
      metadata: {nested: {b: {c: 1}}}
      extra: {list: [{e: 1}], map: {f: 1}}
    headers: {add: {X-Route: r}, remove: [X-Gone-Too], rename: {X-Old-Too: X-New-Too}}
    defenders:
      loop_detection: {enabled: true}
      zero_content_detection: {enabled: true, min_user_content_chars: 1, min_total_input_tokens: 5000, action: refuse_400}
      stream_loop_detection:
        enabled: true
        channels:
          reasoning: &ch {mode: shadow, window_chars: 1, warmup_windows: 1, threshold: 0.4, consecutive_windows: 1, hard_threshold: 0.3}
          content: *ch`, f.typ, target, ref, prompt)
		}
		fmt.Fprintf(&b, `
  - virtual_model: %[1]s-auto
    auto_route: {text: %[1]s-one, vision: %[1]s-group}
  - virtual_model: "%[1]s-family-*"
    backend: %[1]s-one
    examples: [%[1]s-family-a]`, f.typ)
	}
	return b.String() + "\n"
}

func parseConfigText(t *testing.T, text string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return cfg
}

// unsetSettings lists the settings (yaml paths) that no value of vals, all of
// one type, sets.
func unsetSettings(vals []reflect.Value, path string) []string {
	var set []reflect.Value
	for _, v := range vals {
		if v.IsZero() {
			continue
		}
		if v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		set = append(set, v)
	}
	if len(set) == 0 {
		return []string{path}
	}
	typ := set[0].Type()
	if typ.Kind() != reflect.Struct || !strings.HasSuffix(typ.PkgPath(), "internal/config") {
		return nil
	}
	var out []string
	for i := range typ.NumField() {
		var fields []reflect.Value
		for _, v := range set {
			fields = append(fields, v.Field(i))
		}
		out = append(out, unsetSettings(fields, path+"."+typ.Field(i).Tag.Get("yaml"))...)
	}
	return out
}

// everySettingRequests are the requests of the tests below: every route, by
// its name and its alias, with bodies that make the proxy write to each part
// of the body it can write to.
func everySettingRequests() []*everySettingRequest {
	out := make([]*everySettingRequest, 0, 128)
	for typ, path := range map[string]string{"openai": "/v1/chat/completions", "anthropic": "/v1/messages", "ollama": "/api/chat"} {
		for _, model := range []string{"-one", "-one-alias", "-group", "-group-alias", "-auto", "-family-b"} {
			for _, members := range []string{
				`"stream":false`,
				`"stream":true`,
				`"stream":true,"enable_thinking":{"note":"text of one caller"},"thinking_budget":100`,
				`"stream":false,"stream_options":{"own":1},"chat_template_kwargs":{"own":{"x":1}},"vendor":{"a":{"own":1}}`,
				`"stream":false,"options":{"seed":1,"vendor":{"a":{"own":1}}},"system":[{"type":"text","text":"Hello."}]`,
			} {
				for _, content := range []string{`"hello there"`, `[{"type":"text","text":"hi","content":"hi"},{"type":"image_url"}]`} {
					out = append(out, &everySettingRequest{path: path, body: `{"model":"` + typ + model + `","messages":[{"role":"system","content":"Hello."},{"role":"user","content":` + content + `}],` + members + `}`})
				}
			}
		}
	}
	return out
}

type everySettingRequest struct{ path, body string }

func (r *everySettingRequest) send(t *testing.T, mux http.Handler) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, r.path, strings.NewReader(r.body))
	req.Header.Set("X-Old", "1")
	req.Header.Set("X-Gone", "1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("%s %s: status %d: %s", r.path, r.body, rec.Code, rec.Body)
	}
}

func newEverySettingServer(t *testing.T) (srv *Server, mux *http.ServeMux, text string) {
	t.Helper()
	up := everySettingBackend(t)
	text = everySettingYAML(up.URL, t.TempDir())
	m, _ := newLoopMetrics(t)
	srv = New("test", "test", parseConfigText(t, text), m, nil, WithTransportFactory(staticFactory{up.Client().Transport}))
	t.Cleanup(func() { srv.Balancer().Stop() })
	mux = http.NewServeMux()
	srv.RegisterRoutes(mux)
	return srv, mux, text
}

// A new route setting must join the two tests below.
func TestEverySetting_ConfigSetsEverySettingOfARoute(t *testing.T) {
	cfg := parseConfigText(t, everySettingYAML("http://127.0.0.1:1", "unused"))
	routes := make([]reflect.Value, 0, len(cfg.Routes))
	for i := range cfg.Routes {
		routes = append(routes, reflect.ValueOf(cfg.Routes[i]))
	}
	got := unsetSettings(routes, "route")
	// Only valid in the global block.
	got = slices.DeleteFunc(got, func(s string) bool { return s == "route.defenders.stream_loop_detection.samples" })
	if len(got) != 0 {
		t.Fatalf("settings no route of the test config uses: %v", got)
	}
}

// The configuration in use is the same after the requests as before.
func TestEverySetting_RequestsLeaveTheConfigurationAsLoaded(t *testing.T) {
	srv, mux, text := newEverySettingServer(t)
	for _, r := range everySettingRequests() {
		r.send(t, mux)
	}
	if got, want := srv.Config(), parseConfigText(t, text); !reflect.DeepEqual(got, want) {
		t.Errorf("after the requests the routes are\n%+v\nas loaded they are\n%+v", got.Routes, want.Routes)
	}
}

// Concurrent requests, with reloads between two configurations and a capture
// window open: no data race, no failed request, nothing left in flight, and
// both configurations as they were loaded.
func TestEverySetting_ConcurrentRequestsAndReloads(t *testing.T) {
	srv, mux, text := newEverySettingServer(t)
	configs := []*config.Config{srv.Config(), parseConfigText(t, text)}

	stop, reloaded := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(reloaded)
		for i := 1; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := apply(srv, configs[i%2]); err != nil {
				t.Errorf("reload: %v", err)
				return
			}
			srv.Capture().Arm()
		}
	}()
	requests := everySettingRequests()
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range requests {
				requests[(i+w)%len(requests)].send(t, mux)
			}
		})
	}
	wg.Wait()
	close(stop)
	<-reloaded

	if n := srv.Balancer().TotalInFlight(); n != 0 {
		t.Errorf("in flight after the last request: %d", n)
	}
	for i, cfg := range configs {
		if want := parseConfigText(t, text); !reflect.DeepEqual(cfg, want) {
			t.Errorf("configuration %d changed: the routes are\n%+v\nas loaded they are\n%+v", i, cfg.Routes, want.Routes)
		}
	}
}
