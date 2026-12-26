package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// A route's defaults never replace what the caller sent, under any name, and a
// clamp always does.
func TestRouteParams_CallerAgainstDefaultsAndClamp(t *testing.T) {
	for name, tc := range map[string]struct {
		backendType, path, route, caller string
		want                             map[string]any // nil: the member is not sent
	}{
		"any parameter": {"openai", "/v1/chat/completions", "defaults: {min_p: 0.1, logit_bias: {a: 1}, user: r, temperature: 0.2}",
			`"min_p":0.9,"logit_bias":{},"temperature":0.7`,
			map[string]any{"min_p": 0.9, "logit_bias": map[string]any{}, "user": "r", "temperature": 0.7}},
		"null": {"openai", "/v1/chat/completions", "defaults: {stop: [x], min_p: 0.1}",
			`"stop":null,"min_p":null`, map[string]any{"stop": nil, "min_p": nil}},
		"default max_tokens, caller max_completion_tokens": {"openai", "/v1/chat/completions", "defaults: {max_tokens: 4096}",
			`"max_completion_tokens":5`, map[string]any{"max_completion_tokens": 5.0}},
		"default max_completion_tokens, caller max_tokens": {"openai", "/v1/chat/completions", "defaults: {max_completion_tokens: 4096}",
			`"max_tokens":5`, map[string]any{"max_tokens": 5.0}},
		"clamp max_completion_tokens, caller max_tokens": {"openai", "/v1/chat/completions", "clamp: {max_completion_tokens: 5}",
			`"max_tokens":4096`, map[string]any{"max_completion_tokens": 5.0}},
		"clamp max_tokens, caller max_completion_tokens": {"openai", "/v1/chat/completions", "clamp: {max_tokens: 5}",
			`"max_completion_tokens":4096`, map[string]any{"max_tokens": 5.0}},
		"default enable_thinking, caller template argument": {"openai", "/v1/chat/completions", "defaults: {enable_thinking: true}",
			`"chat_template_kwargs":{"enable_thinking":false}`,
			map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}}},
		"clamp enable_thinking, caller template argument": {"openai", "/v1/chat/completions", "clamp: {enable_thinking: true}",
			`"chat_template_kwargs":{"enable_thinking":false}`,
			map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": true}}},
		"default enable_thinking, other template argument": {"openai", "/v1/chat/completions", "defaults: {enable_thinking: true}",
			`"chat_template_kwargs":{"x":1}`,
			map[string]any{"chat_template_kwargs": map[string]any{"x": 1.0, "enable_thinking": true}}},
		"default enable_thinking, caller thinking": {"anthropic", "/v1/messages", "defaults: {enable_thinking: true}",
			`"max_tokens":9,"temperature":0.3,"thinking":{"type":"disabled"}`,
			map[string]any{"max_tokens": 9.0, "temperature": 0.3, "thinking": map[string]any{"type": "disabled"}}},
		"clamp no thinking, caller thinking": {"anthropic", "/v1/messages", "clamp: {enable_thinking: false}",
			`"max_tokens":9,"thinking":{"type":"adaptive"},"chat_template_kwargs":{"enable_thinking":true,"x":1}`,
			map[string]any{"max_tokens": 9.0, "chat_template_kwargs": map[string]any{"x": 1.0}}},
		"clamp no thinking, caller agrees": {"anthropic", "/v1/messages", "clamp: {enable_thinking: false}",
			`"thinking":{"type":"disabled"}`, map[string]any{"thinking": map[string]any{"type": "disabled"}}},
		"clamp no thinking and the provider's own parameter": {"anthropic", "/v1/messages", "clamp: {enable_thinking: false, thinking: {type: disabled}}",
			`"thinking":{"type":"enabled","budget_tokens":5}`, map[string]any{"thinking": map[string]any{"type": "disabled"}}},
		"the route's budget": {"anthropic", "/v1/messages", "defaults: {enable_thinking: true, thinking_budget: 4000}",
			`"max_tokens":9000`,
			map[string]any{"max_tokens": 9000.0, "temperature": 1.0, "thinking": map[string]any{"type": "enabled", "budget_tokens": 4000.0}}},
		"adaptive": {"anthropic", "/v1/messages", "thinking_form: adaptive, defaults: {enable_thinking: true, thinking_budget: 8000, temperature: 0.2, top_p: 0.9, top_k: 5}, inject: {output_config: {effort: high}}",
			`"max_tokens":9`,
			map[string]any{"max_tokens": 9.0, "thinking": map[string]any{"type": "adaptive"}, "output_config": map[string]any{"effort": "high"}}},
		"adaptive, no thinking": {"anthropic", "/v1/messages", "thinking_form: adaptive, defaults: {enable_thinking: false, temperature: 0.2}",
			`"max_tokens":9`, map[string]any{"max_tokens": 9.0, "temperature": 0.2}},
		"adaptive, caller decides": {"anthropic", "/v1/messages", "thinking_form: adaptive, defaults: {enable_thinking: true}",
			`"max_tokens":9,"temperature":1,"thinking":{"type":"disabled"}`,
			map[string]any{"max_tokens": 9.0, "temperature": 1.0, "thinking": map[string]any{"type": "disabled"}}},
		"adaptive clamp, caller adaptive": {"anthropic", "/v1/messages", "thinking_form: adaptive, clamp: {enable_thinking: true}",
			`"thinking":{"type":"adaptive","display":"summarized"}`,
			map[string]any{"thinking": map[string]any{"type": "adaptive", "display": "summarized"}}},
		"adaptive clamp, caller with a budget": {"anthropic", "/v1/messages", "thinking_form: adaptive, clamp: {enable_thinking: true, thinking_budget: 1024}",
			`"thinking":{"type":"enabled","budget_tokens":2000,"display":"summarized"}`,
			map[string]any{"thinking": map[string]any{"type": "adaptive", "display": "summarized"}}},
		"adaptive clamp, caller without": {"anthropic", "/v1/messages", "thinking_form: adaptive, clamp: {enable_thinking: true}",
			`"thinking":{"type":"disabled"}`, map[string]any{"thinking": map[string]any{"type": "adaptive"}}},
		"adaptive, openai": {"openai", "/v1/chat/completions", "thinking_form: adaptive, defaults: {enable_thinking: true, temperature: 0.2}",
			`"max_tokens":9`, map[string]any{"max_tokens": 9.0, "temperature": 0.2, "chat_template_kwargs": map[string]any{"enable_thinking": true}}},
		"clamp no thinking, caller thinking, openai": {"openai", "/v1/chat/completions", "clamp: {enable_thinking: false}",
			`"thinking":{"type":"enabled"}`, map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}}},
		"clamp thinking, caller without, openai": {"openai", "/v1/chat/completions", "clamp: {enable_thinking: true}",
			`"thinking":{"type":"disabled"}`, map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": true}}},
		"clamp no thinking, ollama": {"ollama", "/api/chat", "clamp: {enable_thinking: false}",
			`"stream":false,"think":"high","options":{"think":true,"seed":1}`,
			map[string]any{"stream": false, "think": false, "options": map[string]any{"seed": 1.0}}},
		"clamp thinking, caller without, ollama": {"ollama", "/api/chat", "clamp: {enable_thinking: true}",
			`"stream":false,"think":false`, map[string]any{"stream": false}},
		"clamp thinking, caller with a level, ollama": {"ollama", "/api/chat", "clamp: {enable_thinking: true}",
			`"stream":false,"think":"low"`, map[string]any{"stream": false, "think": "low"}},
	} {
		t.Run(name, func(t *testing.T) {
			var sent map[string]any
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &sent)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer backend.Close()
			s := newLoginServer(t, `
server: {allow_plaintext: true}
backends: [{id: be, type: `+tc.backendType+`, base_url: "`+backend.URL+`"}]
routes: [{virtual_model: m, backend: be, `+tc.route+`}]
`)
			mux := http.NewServeMux()
			s.RegisterRoutes(mux)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path,
				strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}],`+tc.caller+`}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			delete(sent, "model")
			delete(sent, "messages")
			if !reflect.DeepEqual(sent, tc.want) {
				t.Errorf("sent %v, want %v", sent, tc.want)
			}
		})
	}
}

// The budget that goes with enable_thinking: the smallest that Anthropic takes
// is 1024, and max_tokens has to be larger.
func TestThinkingBudget(t *testing.T) {
	budget := func(n float64) map[string]any { return map[string]any{"type": "enabled", "budget_tokens": n} }
	adaptive := map[string]any{"type": "adaptive"}
	const refused = -1.0
	for name, tc := range map[string]struct {
		route, caller string
		want          any // the "thinking" that is sent; refused for a 400
	}{
		"large max_tokens":             {"defaults: {enable_thinking: true}", `"max_tokens":32000`, budget(8000)},
		"just enough for 8000":         {"defaults: {enable_thinking: true}", `"max_tokens":9024`, budget(8000)},
		"1024 are left for the answer": {"defaults: {enable_thinking: true}", `"max_tokens":4096`, budget(3072)},
		"smallest":                     {"defaults: {enable_thinking: true}", `"max_tokens":2048`, budget(1024)},
		"max_tokens of the route":      {"defaults: {enable_thinking: true, max_tokens: 4096}", `"x":1`, budget(3072)},
		"no max_tokens":                {"defaults: {enable_thinking: true}", `"x":1`, budget(8000)},
		"a budget that is set":         {"defaults: {enable_thinking: true, thinking_budget: 1500}", `"max_tokens":1600`, budget(1500)},

		// Too small to think: the default gives way, what somebody insists on
		// is not dropped in silence.
		"too small, default":                {"defaults: {enable_thinking: true}", `"max_tokens":2047`, nil},
		"cache warming, default":            {"defaults: {enable_thinking: true}", `"max_tokens":0`, nil},
		"too small, clamp":                  {"clamp: {enable_thinking: true}", `"max_tokens":2047`, refused},
		"too small, inject":                 {"inject: {enable_thinking: true}", `"max_tokens":100`, refused},
		"too small, inject over the caller": {"inject: {enable_thinking: true}", `"max_tokens":100,"enable_thinking":false`, refused},
		"too small, caller asks":            {"defaults: {enable_thinking: true}", `"max_tokens":2047,"enable_thinking":true`, refused},
		"too small, adaptive form":          {"thinking_form: adaptive, clamp: {enable_thinking: true}", `"max_tokens":1`, adaptive},

		// A clamp against a caller who thinks.
		"default, caller's budget":             {"defaults: {enable_thinking: true, thinking_budget: 2000}", `"max_tokens":32000,"thinking":{"type":"enabled","budget_tokens":20000}`, budget(20000)},
		"clamp, caller's larger budget":        {"clamp: {enable_thinking: true}", `"max_tokens":32000,"thinking":{"type":"enabled","budget_tokens":20000}`, budget(8000)},
		"clamp, caller's smaller budget":       {"clamp: {enable_thinking: true}", `"max_tokens":32000,"thinking":{"type":"enabled","budget_tokens":2000}`, budget(8000)},
		"clamp, caller adaptive":               {"clamp: {enable_thinking: true}", `"max_tokens":32000,"thinking":{"type":"adaptive"}`, budget(8000)},
		"clamp, caller without":                {"clamp: {enable_thinking: true}", `"max_tokens":32000,"thinking":{"type":"disabled"}`, budget(8000)},
		"clamp and default budget":             {"clamp: {enable_thinking: true}, defaults: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"type":"enabled","budget_tokens":20000}`, budget(3000)},
		"clamp of both":                        {"clamp: {enable_thinking: true, thinking_budget: 3000}", `"max_tokens":32000,"thinking_budget":9000,"thinking":{"type":"enabled","budget_tokens":20000}`, budget(3000)},
		"clamp of the budget, caller's larger": {"clamp: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"type":"enabled","budget_tokens":20000}`, budget(3000)},
		"clamp of the budget, a huge one":      {"clamp: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"type":"enabled","budget_tokens":1e300}`, budget(3000)},
		"clamp of the budget, no number":       {"clamp: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"type":"enabled","budget_tokens":"20000"}`, budget(3000)},
		"clamp of the budget, no type":         {"clamp: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"budget_tokens":20000}`, map[string]any{"budget_tokens": 3000.0}},
		"clamp of the budget, unknown type":    {"clamp: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"type":"new","budget_tokens":20000}`, map[string]any{"type": "new", "budget_tokens": 3000.0}},
		"clamp of the budget, caller disabled": {"clamp: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"type":"disabled"}`, map[string]any{"type": "disabled"}},
		"clamp of the budget, caller's lower":  {"clamp: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"type":"enabled","budget_tokens":2000}`, budget(2000)},
		"clamp of the budget, caller adaptive": {"clamp: {thinking_budget: 3000}", `"max_tokens":32000,"thinking":{"type":"adaptive"}`, adaptive},
		"clamp of the budget, caller without":  {"clamp: {thinking_budget: 3000}", `"max_tokens":32000`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			sent, rec := sendThinking(t, tc.route, tc.caller)
			if tc.want == refused {
				if rec.Code != http.StatusBadRequest || sent != nil || !strings.Contains(rec.Body.String(), "max_tokens of at least 2048") ||
					!strings.Contains(rec.Body.String(), "invalid_request_error") {
					t.Fatalf("status %d, sent %v: %s", rec.Code, sent, rec.Body)
				}
				return
			}
			if rec.Code != http.StatusOK || !reflect.DeepEqual(sent["thinking"], tc.want) {
				t.Errorf("status %d, sent %v, want thinking %v", rec.Code, sent, tc.want)
			}
			if _, ok := sent["thinking_budget"]; ok {
				t.Error("thinking_budget is no parameter of the API")
			}
		})
	}
}

// clamp: {enable_thinking: false} takes a caller's thinking away, whatever it
// looks like and whichever form the route has.
func TestClampNoThinking_HoldsAgainstEveryForm(t *testing.T) {
	for _, form := range []string{"budget", "adaptive"} {
		for _, caller := range []string{
			`"thinking":{"type":"enabled","budget_tokens":2000}`,
			`"thinking":{"type":"adaptive"}`,
			`"thinking":{"type":"adaptive","display":"summarized"}`,
			`"thinking":{"type":"some_new_form"}`,
			`"thinking":{"budget_tokens":2000}`,
			`"thinking":true`,
			`"thinking":null`,
			`"enable_thinking":true`,
			`"enable_thinking":true,"thinking_budget":2000,"thinking":{"type":"enabled","budget_tokens":2000}`,
			`"chat_template_kwargs":{"enable_thinking":true}`,
		} {
			t.Run(form+" "+caller, func(t *testing.T) {
				sent, rec := sendThinking(t, "thinking_form: "+form+", clamp: {enable_thinking: false}", `"max_tokens":32000,`+caller)
				if rec.Code != http.StatusOK {
					t.Fatalf("status %d: %s", rec.Code, rec.Body)
				}
				for _, k := range []string{"thinking", "enable_thinking", "thinking_budget"} {
					if v, ok := sent[k]; ok {
						t.Errorf("%s: %v is sent", k, v)
					}
				}
				if kwargs, _ := sent["chat_template_kwargs"].(map[string]any); len(kwargs) != 0 {
					t.Errorf("chat_template_kwargs: %v is sent", kwargs)
				}
			})
		}
	}
}

// sendThinking sends a request over a route to an Anthropic backend and returns
// the body that arrived there, nil if none did.
func sendThinking(t *testing.T, route, caller string) (map[string]any, *httptest.ResponseRecorder) {
	t.Helper()
	up := newLoginUpstream(t, nil)
	s := newLoginServer(t, `
server: {allow_plaintext: true}
backends: [{id: be, type: anthropic, base_url: "`+up.URL+`"}]
routes: [{virtual_model: m, backend: be, `+route+`}]
`)
	rec := serveLogin(s, "/v1/messages", `{"model":"m","messages":[{"role":"user","content":"hi"}],`+caller+`}`, nil)
	up.mu.Lock()
	defer up.mu.Unlock()
	var sent map[string]any
	if len(up.bodies) > 0 {
		_ = json.Unmarshal(up.bodies[len(up.bodies)-1], &sent)
	}
	return sent, rec
}
