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
		"clamp thinking, caller without": {"anthropic", "/v1/messages", "clamp: {enable_thinking: true}",
			`"max_tokens":9,"thinking":{"type":"disabled"}`,
			map[string]any{"max_tokens": 9.0, "temperature": 1.0, "thinking": map[string]any{"type": "enabled", "budget_tokens": 9.0}}},
		"the route's budget": {"anthropic", "/v1/messages", "defaults: {enable_thinking: true, thinking_budget: 4000}",
			`"max_tokens":9000`,
			map[string]any{"max_tokens": 9000.0, "temperature": 1.0, "thinking": map[string]any{"type": "enabled", "budget_tokens": 4000.0}}},
		"clamp thinking, caller thinks in its own way": {"anthropic", "/v1/messages", "clamp: {enable_thinking: true}, defaults: {thinking_budget: 8000}",
			`"max_tokens":9000,"thinking":{"type":"enabled","budget_tokens":2000}`,
			map[string]any{"max_tokens": 9000.0, "thinking": map[string]any{"type": "enabled", "budget_tokens": 2000.0}}},
		"clamp thinking, caller thinks, another temperature": {"anthropic", "/v1/messages", "clamp: {enable_thinking: true, temperature: 0.2}",
			`"thinking":{"type":"adaptive","display":"summarized"}`,
			map[string]any{"temperature": 1.0, "thinking": map[string]any{"type": "adaptive", "display": "summarized"}}},
		"clamp thinking and its budget, caller with another": {"anthropic", "/v1/messages", "clamp: {enable_thinking: true, thinking_budget: 1024}",
			`"max_tokens":9000,"thinking":{"type":"enabled","budget_tokens":8000}`,
			map[string]any{"max_tokens": 9000.0, "temperature": 1.0, "thinking": map[string]any{"type": "enabled", "budget_tokens": 1024.0}}},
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
