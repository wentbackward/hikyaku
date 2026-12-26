package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/router"
)

// newDecideServer runs routes over a backend "be" of the given type, and one
// of a group "g", both at upstream. It returns the usage events and metrics.
func newDecideServer(t *testing.T, upstream, backendType, serverExtra, routes string) (*Server, *[]UsageEvent, *containProxy) {
	t.Helper()
	m, reader := newLoopMetrics(t)
	events := &[]UsageEvent{}
	s := New("test", "test", parseLoginConfig(t, fmt.Sprintf(`
server: {allow_plaintext: true%s}
backends:
  - {id: be, type: %[2]s, base_url: "%[3]s"}
  - {id: member, type: %[2]s, base_url: "%[3]s", group: g}
groups:
  g: {strategy: least_loaded, health_check: {enabled: "false"}}
routes:%[4]s`, serverExtra, backendType, upstream, routes)), m, nil,
		WithUsageObserver(func(ev UsageEvent) { *events = append(*events, ev) }))
	t.Cleanup(func() { stopBalancer(s) })
	return s, events, &containProxy{metrics: reader}
}

// What Decide says about a request is what the proxy then does with it: the
// model and the stream the backend is asked for, how the answer is read, and
// which requests are refused. Every place a route can set "stream" takes part.
func TestDecide_AgreesWithWhatIsServed(t *testing.T) {
	const routes = `
  - {virtual_model: plain, alias: [also-plain], backend: be, real_model: real}
  - {virtual_model: default-on, backend: be, defaults: {stream: true}}
  - {virtual_model: clamp-off, backend: be, clamp: {stream: false}}
  - {virtual_model: clamp-on, backend: be, clamp: {stream: true}}
  - {virtual_model: inject-on, backend: be, clamp: {stream: false}, inject: {stream: true, model: injected}}
  - {virtual_model: grouped, backend_group: g}
  - {virtual_model: "fam-*", backend: be, defaults: {temperature: 0.5}}
  - {virtual_model: auto, auto_route: {text: plain, vision: fam-vision}}
  - {virtual_model: broken, auto_route: {text: "fam-*", vision: nothing}}`
	models := []string{"plain", "also-plain", "default-on", "clamp-off", "clamp-on", "inject-on", "grouped",
		"fam-1", "fam-*", "fam-", "auto", "broken", "unknown", ""}
	lanes := map[string]string{
		"/v1/chat/completions": "openai", "/v1/completions": "openai", "/v1/embeddings": "openai", "/v1/messages": "anthropic",
		"/api/chat": "ollama", "/api/generate": "ollama", "/api/embed": "ollama", "/api/embeddings": "ollama",
	}
	if len(lanes) != len(endpoints) {
		t.Errorf("%d endpoints, %d tested", len(endpoints), len(lanes))
	}
	for path, backendType := range lanes {
		for _, passthrough := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s passthrough=%v", path, passthrough), func(t *testing.T) {
				var up *loginUpstream
				up = newLoginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
					// The answer has the form that was asked for.
					up.mu.Lock()
					defer up.mu.Unlock()
					var asked struct{ Stream *bool }
					_ = json.Unmarshal(up.bodies[len(up.bodies)-1], &asked)
					byDefault := r.URL.Path == "/api/chat" || r.URL.Path == "/api/generate"
					switch {
					case endpoints[r.URL.Path].neverStreams, asked.Stream == nil && !byDefault, asked.Stream != nil && !*asked.Stream:
						w.Header().Set("Content-Type", "application/json")
					case backendType == "ollama":
						w.Header().Set("Content-Type", "application/x-ndjson")
					default:
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = w.Write([]byte("data: {}\n\n"))
						return
					}
					_, _ = w.Write([]byte("{}"))
				})
				s, events, _ := newDecideServer(t, up.URL, backendType, fmt.Sprintf(", passthrough_unrouted: %v", passthrough), routes)
				for _, model := range models {
					for _, rest := range []string{``, `,"stream":true`, `,"stream":false`, `,"stream":null`, `,"stream":"true"`, `,"stream":true,"stream_options":{"include_usage":true}`, `,"options":{"stream":true,"top_k":3}`,
						`,"images":["iVBORw0KGgo="]`,
						`,"messages":[{"role":"user","content":[{"type":"image"}]}]`} {
						body := fmt.Sprintf(`{"model":%q%s}`, model, rest)
						r := httptest.NewRequest(http.MethodPost, path, http.NoBody)
						given := []byte(body)
						d, err := s.Generation().Decide(r, given)
						if string(given) != body {
							t.Fatalf("Decide changed the body to %s", given)
						}
						sent := len(up.all())
						rec := serveLogin(s, path, body, nil)

						if err != nil {
							want := http.StatusNotFound
							if errors.Is(err, ErrInvalidBody) {
								want = http.StatusBadRequest
							} else if !errors.Is(err, ErrUnknownModel) {
								t.Errorf("%s: Decide says %v", body, err)
							}
							if rec.Code != want || len(up.all()) != sent {
								t.Errorf("%s: Decide says %v, the proxy answered %d", body, err, rec.Code)
							}
							continue
						}
						if rec.Code != http.StatusOK || len(up.all()) != sent+1 {
							t.Errorf("%s: Decide routes it, the proxy answered %d: %s", body, rec.Code, rec.Body)
							continue
						}
						up.mu.Lock()
						raw := up.bodies[len(up.bodies)-1]
						up.mu.Unlock()
						var got struct {
							Model  string
							Stream *bool
						}
						if err := json.Unmarshal(raw, &got); err != nil && !endpoints[path].neverStreams {
							t.Fatal(err)
						}
						asked := path == "/api/chat" || path == "/api/generate"
						if got.Stream != nil {
							asked = *got.Stream
						}
						if endpoints[path].neverStreams {
							asked = false // whatever the body says
						}
						ev := (*events)[len(*events)-1]
						if model == "fam-*" {
							t.Errorf("%s: the family's own name is served as a model", body)
						}
						if backendType == "openai" && strings.Contains(string(raw), "stream_options") != asked {
							t.Errorf("%s: stream %v, but the backend got %s", body, asked, raw)
						}
						if d.RealModel != got.Model || d.Stream != asked || d.Protocol != backendType {
							t.Errorf("%s: decided %+v, the backend got %s", body, d, raw)
						}
						if ev.RealModel != d.RealModel || ev.Streamed != d.Stream || d.Group == "" && ev.Backend != d.Backend ||
							d.Group != "" && (ev.Backend != "member" || d.Backend != "") {
							t.Errorf("%s: decided %+v, usage event %+v", body, d, ev)
						}
					}
				}
			})
		}
	}
}

func TestDecide_NamesTheRouteAndTheTarget(t *testing.T) {
	const routes = `
  - {virtual_model: plain, alias: [also-plain], backend: be, real_model: real}
  - {virtual_model: "claude-*", backend_group: g}
  - {virtual_model: auto, auto_route: {text: also-plain, vision: claude-eyes}}`
	s, _, _ := newDecideServer(t, "http://127.0.0.1:1", "anthropic", ", passthrough_unrouted: true", routes)
	for body, want := range map[string]Decision{
		`{"model":"also-plain"}`:               {Model: "also-plain", Route: "plain", Target: "plain", RealModel: "real", Backend: "be"},
		`{"model":"claude-new","stream":true}`: {Model: "claude-new", Route: "claude-*", Target: "claude-*", Family: true, RealModel: "claude-new", Group: "g", Stream: true},
		`{"model":"auto"}`:                     {Model: "auto", Route: "auto", Target: "plain", RealModel: "real", Backend: "be"},
		`{"model":"auto","messages":[{"role":"user","content":[{"type":"image"}]}]}`: {Model: "auto", Route: "auto", Target: "claude-*", Family: true, RealModel: "claude-eyes", Group: "g"},
		`{"model":"other"}`: {Model: "other", RealModel: "other", Backend: "be"},
	} {
		want.Protocol = "anthropic"
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", http.NoBody)
		if got, err := s.Generation().Decide(r, []byte(body)); err != nil || got != want {
			t.Errorf("%s:\n got %+v, %v\nwant %+v", body, got, err, want)
		}
	}
	for _, tc := range []struct {
		path, body string
		want       error
	}{
		{"/v1/models", `{"model":"plain"}`, ErrNotRouted},
		{"/v1/messages", `{"model":`, ErrInvalidBody},
		{"/v1/messages", `null`, ErrInvalidBody},
	} {
		_, err := s.Generation().Decide(httptest.NewRequest(http.MethodPost, tc.path, http.NoBody), []byte(tc.body))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s %s: %v, want %v", tc.path, tc.body, err, tc.want)
		}
	}
	if rec := serveLogin(s, "/v1/messages", `null`, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("a null body: status %d", rec.Code)
	}
	if d, err := decide(&config.Config{Server: config.ServerConfig{PassthroughUnrouted: true}}, router.New(&config.Config{}), proxyOpts{},
		httptest.NewRequest(http.MethodPost, "/v1/messages", http.NoBody), map[string]interface{}{"model": "x"}); !errors.Is(err, ErrNoBackend) {
		t.Errorf("no backend: %+v, %v", d, err)
	}
}

// With passthrough_unrouted the model name is the caller's text: one caller
// could make a time series for every request.
func TestUnroutedModel_IsNoMetricLabel(t *testing.T) {
	const name = "secret-words"
	for _, stream := range []bool{false, true} {
		up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"usage":{"input_tokens":3,"output_tokens":5}}`)
		})
		s, events, metrics := newDecideServer(t, up.URL, "anthropic", ", passthrough_unrouted: true", `
  - {virtual_model: plain, backend: be}`)
		serveLogin(s, "/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%v,"messages":[]}`, name, stream), nil)
		if len(*events) != 1 || (*events)[0].RealModel != name {
			t.Errorf("stream=%v: usage events: %+v", stream, *events)
		}
		for _, counter := range []string{"llm_requests_total", "llm_completion_tokens_total"} {
			if metrics.counter(t, counter, map[string]string{"model": "(unrouted)"}) == 0 {
				t.Errorf("stream=%v: %s has no model (unrouted)", stream, counter)
			}
		}
		if all, _ := json.Marshal(metrics.metrics.collect(t)); bytes.Contains(all, []byte(name)) {
			t.Errorf("stream=%v: the caller's model name is in the metrics", stream)
		}
	}
}

// A family passes the caller's model name on, with all the route does, and the
// name reaches usage events but no log line and no metric label.
func TestFamily_ServesTheCallersModel(t *testing.T) {
	const name = "claude-secret-words"
	for _, target := range []string{"backend: be", "backend_group: g"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s stream=%v", target, stream), func(t *testing.T) {
				t.Setenv("LOG_LEVEL", "2")
				up := newLoginUpstream(t, nil)
				s, events, metrics := newDecideServer(t, up.URL, "anthropic", ", log_level: 2", `
  - virtual_model: "claude-*"
    `+target+`
    defaults: {temperature: 0.5}
    clamp: {max_tokens: 7}
    inject: {extra: 1}
    headers: {add: {X-Family: "yes"}}
    examples: [claude-shown]`)
				logged := captureLog(t)
				rec := serveLogin(s, "/v1/messages", fmt.Sprintf(`{"model":%q,"max_tokens":9,"stream":%v,"messages":[]}`, name, stream), nil)
				if rec.Code != http.StatusOK || len(up.seen()) != 1 {
					t.Fatalf("status %d: %s", rec.Code, rec.Body)
				}
				var got map[string]any
				_ = json.Unmarshal(up.bodies[len(up.bodies)-1], &got)
				if got["model"] != name || got["temperature"] != 0.5 || got["max_tokens"] != 7.0 || got["extra"] != 1.0 ||
					up.seen()[0].Header.Get("X-Family") != "yes" {
					t.Errorf("the backend got %v", got)
				}
				if len(*events) != 1 || (*events)[0].VirtualModel != "claude-*" || (*events)[0].RealModel != name {
					t.Errorf("usage: %+v", *events)
				}
				if metrics.counter(t, "llm_requests_total", map[string]string{"model": "claude-*"}) != 1 {
					t.Error("no request counted under the family")
				}
				if all, _ := json.Marshal(metrics.metrics.collect(t)); strings.Contains(string(all), name) {
					t.Error("a metric has the caller's model name")
				}
				if strings.Contains(logged.String(), name) {
					t.Errorf("the log has the caller's model name:\n%s", logged)
				}
			})
		}
	}
}

func TestFamily_ModelsListAndLogNameOnlyExamples(t *testing.T) {
	up := newLoginUpstream(t, nil)
	s, _, _ := newDecideServer(t, up.URL, "anthropic", "", `
  - {virtual_model: "claude-*", backend: be, context_length: 9, examples: [claude-shown, claude-shown, claude-own, claude-long-1]}
  - {virtual_model: "claude-long-*", backend: be, context_length: 7}
  - {virtual_model: claude-own, backend: be}`)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", http.NoBody))
	var list struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(list.Data); got != "[{claude-shown 9} {claude-own 0} {claude-long-1 7}]" {
		t.Errorf("models: %s", got)
	}
	cfg := s.Config()
	if got := fmt.Sprint(cfg.VirtualModels()); got != "[claude-shown claude-own claude-long-1]" {
		t.Errorf("available models: %s", got)
	}
	if v, r := logModels(cfg, "claude-*", "claude-shown"); v != "claude-*" || r != "claude-shown" {
		t.Errorf("an example is logged as %s→%s", v, r)
	}
	if v, r := logModels(cfg, "claude-*", "claude-other"); v != "claude-*" || r != "<model len=12>" {
		t.Errorf("another name is logged as %s→%s", v, r)
	}
	if v, _ := logModels(cfg, "claude-other", "claude-other"); v != "<unknown model len=12>" {
		t.Errorf("a name that only a family covers is logged as %s", v)
	}
}

// A name that has a family's beginning but cannot belong to it gets an error
// that says why, in the format of the caller's API, without the name.
func TestFamily_RefusalIsClearInEachProtocol(t *testing.T) {
	const reason = "no route for the model: a model name of the family \"fam-*\" has at most 256 bytes, something in the place of the *, and no * itself"
	for _, lane := range []struct{ path, typ, shape string }{
		{"/v1/messages", "anthropic", `{"error":{"message":%s,"type":"not_found_error"},"type":"error"}`},
		{"/v1/chat/completions", "openai", `{"error":{"message":%s,"type":"proxy_error"}}`},
		{"/api/chat", "ollama", `{"error":%s}`},
	} {
		t.Run(lane.typ, func(t *testing.T) {
			s, _, _ := newDecideServer(t, "http://127.0.0.1:1", lane.typ, "", `
  - {virtual_model: "fam-*", backend: be, examples: [fam-1]}`)
			for model, want := range map[string]string{
				"fam-" + strings.Repeat("x", 253): reason,
				"fam-*":                           reason,
				"fam-a*b":                         reason,
				"fam-":                            reason,
				"other":                           `unknown model "other" — available models: [fam-1]`,
			} {
				body := fmt.Sprintf(`{"model":%q,"messages":[]}`, model)
				rec := serveLogin(s, lane.path, body, nil)
				text, _ := json.Marshal(want)
				if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusNotFound || got != fmt.Sprintf(lane.shape, text) {
					t.Errorf("%.20s: status %d, %s", model, rec.Code, got)
				}
				_, err := s.Generation().Decide(httptest.NewRequest(http.MethodPost, lane.path, http.NoBody), []byte(body))
				if !errors.Is(err, ErrUnknownModel) || want == reason && err.Error() != reason {
					t.Errorf("%.20s: Decide says %v", model, err)
				}
			}
		})
	}
}

// When a route sets "stream", the answer is read as what the backend was asked
// for, not as what the caller asked for, so its tokens are counted.
func TestRouteSetsStream_TokensAreCounted(t *testing.T) {
	for _, lane := range []struct{ path, typ, stream, object string }{
		{"/v1/chat/completions", "openai",
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n",
			`{"choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":5}}`},
		{"/v1/messages", "anthropic",
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":5}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			`{"content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":3,"output_tokens":5}}`},
		{"/api/chat", "ollama",
			"{\"message\":{\"content\":\"hi\"},\"done\":false}\n{\"done\":true,\"prompt_eval_count\":3,\"eval_count\":5}\n",
			`{"message":{"content":"hi"},"done":true,"prompt_eval_count":3,"eval_count":5}`},
	} {
		for _, how := range []string{"defaults", "clamp", "inject"} {
			for _, stream := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s %s %v", lane.typ, how, stream), func(t *testing.T) {
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var asked struct{ Stream *bool }
						_ = json.NewDecoder(r.Body).Decode(&asked)
						if asked.Stream == nil && lane.typ == "ollama" || asked.Stream != nil && *asked.Stream {
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = w.Write([]byte(lane.stream))
							return
						}
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(lane.object))
					}))
					defer up.Close()
					s, events, _ := newDecideServer(t, up.URL, lane.typ, "", fmt.Sprintf(`
  - {virtual_model: m, backend: be, %s: {stream: %v}}`, how, stream))
					body := fmt.Sprintf(`{"model":"m","messages":[],"stream":%v}`, !stream)
					if how == "defaults" {
						body = `{"model":"m","messages":[]}`
					}
					rec := serveLogin(s, lane.path, body, nil)
					want := lane.object
					if stream {
						want = lane.stream
					}
					if rec.Body.String() != want {
						t.Errorf("the caller got %s", rec.Body)
					}
					if len(*events) != 1 || (*events)[0].Streamed != stream || (*events)[0].PromptTokens != 3 || (*events)[0].CompletionTokens != 5 {
						t.Errorf("usage: %+v", *events)
					}
				})
			}
		}
	}
}
