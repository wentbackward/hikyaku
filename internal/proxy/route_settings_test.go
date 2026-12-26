package proxy

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// routeSettingCases are routes whose defaults, clamp or inject hold maps and
// lists that the handling of a request adds to, with two different requests.
var routeSettingCases = []struct {
	name, backendType, path string
	routeBlock              string
	probe, other            string // members beside model and messages
}{
	{
		"defaults enable_thinking", "openai", "/v1/chat/completions", `
    defaults:
      chat_template_kwargs: {mode: deep}`,
		`"x":1`, `"enable_thinking":true`,
	},
	{
		"clamp enable_thinking", "openai", "/v1/chat/completions", `
    clamp:
      chat_template_kwargs: {mode: deep}`,
		`"x":1`, `"enable_thinking":true`,
	},
	{
		"inject enable_thinking", "openai", "/v1/chat/completions", `
    inject:
      chat_template_kwargs: {mode: deep}`,
		`"x":1`, `"enable_thinking":true`,
	},
	{
		// Any JSON value goes through, so a caller's text could reach others.
		"inject enable_thinking object", "openai", "/v1/chat/completions", `
    inject:
      chat_template_kwargs: {mode: deep}`,
		`"x":1`, `"enable_thinking":{"note":"text of one caller","list":["more"]}`,
	},
	{
		// Every request writes here, whatever the caller sends.
		"inject with enable_thinking in defaults", "openai", "/v1/chat/completions", `
    defaults: {enable_thinking: true}
    inject:
      chat_template_kwargs: {mode: deep}`,
		`"x":1`, `"enable_thinking":{"note":"text of one caller"}`,
	},
	{
		"defaults stream_options", "openai", "/v1/chat/completions", `
    defaults:
      stream_options: {vendor: 1}`,
		`"stream":false`, `"stream":true`,
	},
	{
		"clamp stream_options", "openai", "/v1/chat/completions", `
    clamp:
      stream_options: {vendor: 1}`,
		`"stream":false`, `"stream":true`,
	},
	{
		"inject stream_options", "openai", "/v1/chat/completions", `
    inject:
      stream_options: {vendor: 1}`,
		`"stream":false`, `"stream":true`,
	},
	{
		"defaults messages with a system prompt", "openai", "/v1/chat/completions", `
    system_prompt: {append: " Be terse."}
    defaults:
      messages: [{role: system, content: Hello.}, {role: user, content: hi}]`,
		`"x":1`, `"x":2`,
	},
	{
		"clamp messages with a system prompt", "ollama", "/api/chat", `
    system_prompt: {append: " Be terse."}
    clamp:
      messages: [{role: system, content: Hello.}, {role: user, content: hi}]`,
		`"stream":false`, `"stream":false,"options":{"seed":1}`,
	},
	{
		"clamp system blocks with a system prompt", "anthropic", "/v1/messages", `
    system_prompt: {append: Be terse.}
    clamp:
      system: [{type: text, text: Hello.}]`,
		`"x":1`, `"x":2`,
	},
	{
		"inject merged into defaults", "openai", "/v1/chat/completions", `
    defaults:
      meta: {a: 1}
    inject:
      meta: {b: 2}`,
		`"x":1`, `"x":2`,
	},
	{
		"inject merged into clamp", "anthropic", "/v1/messages", `
    clamp:
      meta: {a: 1}
    inject:
      meta: {b: 2}`,
		`"x":1`, `"x":2`,
	},
	{
		"inject merged into nested defaults", "ollama", "/api/chat", `
    defaults:
      vendor: {a: {b: 1}}
    inject:
      vendor: {a: {c: 2}, d: [{e: 3}]}`,
		`"stream":false`, `"stream":false,"options":{"vendor":{"a":{"f":4}}}`,
	},
}

func routeSettingRequest(s *Server, path, members string) *httptest.ResponseRecorder {
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}],` + members + `}`
	rec := httptest.NewRecorder()
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return rec
}

// A request must not change what the route's settings add to later requests:
// the maps and lists in defaults, clamp and inject belong to the configuration.
func TestRouteSettings_OneRequestDoesNotChangeTheNext(t *testing.T) {
	for _, tc := range routeSettingCases {
		t.Run(tc.name, func(t *testing.T) {
			var captured capturedRequest
			s, backend := newRouteServer(t, &captured, tc.backendType, tc.routeBlock)
			defer backend.Close()

			send := func(members string) map[string]interface{} {
				captured.Body = nil
				if rec := routeSettingRequest(s, tc.path, members); rec.Code != http.StatusOK || captured.Body == nil {
					t.Fatalf("status %d: %s", rec.Code, rec.Body)
				}
				return captured.Body
			}
			first := send(tc.probe)
			send(tc.other)
			if again := send(tc.probe); !reflect.DeepEqual(again, first) {
				t.Errorf("the same request reached the backend as\n%v\nand after another request as\n%v", first, again)
			}

			// The configuration is still what a second load of it gives.
			fresh, freshBackend := newRouteServer(t, nil, tc.backendType, tc.routeBlock)
			defer freshBackend.Close()
			if got, want := s.Config().Routes, fresh.Config().Routes; !reflect.DeepEqual(got, want) {
				t.Errorf("after the requests the configured routes are\n%+v\nwant\n%+v", got, want)
			}
		})
	}
}

// Concurrent requests to such a route must not write to a shared map: the
// runtime ends the process for that, race detector or not.
func TestRouteSettings_ConcurrentRequests(t *testing.T) {
	for _, tc := range routeSettingCases {
		t.Run(tc.name, func(t *testing.T) {
			s, backend := newRouteServer(t, nil, tc.backendType, tc.routeBlock)
			defer backend.Close()

			var wg sync.WaitGroup
			for i := range 8 {
				members := tc.probe
				if i%2 == 0 {
					members = tc.other
				}
				wg.Go(func() {
					for range 10 {
						if rec := routeSettingRequest(s, tc.path, members); rec.Code != http.StatusOK {
							t.Errorf("status %d: %s", rec.Code, rec.Body)
						}
					}
				})
			}
			wg.Wait()
		})
	}
}

// A timeout_seconds too large for a time.Duration means no timeout: it came out
// negative and ended the answer at the first pause.
func TestHugeTimeoutSeconds(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer backend.Close()
	s := newLoginServer(t, `
server: {allow_plaintext: true, transport: {idle_conn_timeout: 9223372036854775807}}
backends: [{id: be, type: openai, base_url: "`+backend.URL+`", timeout_seconds: 9999999999}]
routes: [{virtual_model: m, backend: be}]
`)
	rec := serveLogin(s, "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("status %d: %s", rec.Code, rec.Body)
	}
}
