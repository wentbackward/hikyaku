package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A client finds the message of an error only in the form of its own API, so
// every refusal of the proxy has the caller's.
func TestErrors_HaveTheFormOfTheCallersAPI(t *testing.T) {
	const valid = `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	refuse := func(status int) Option {
		return WithGenerationAdmission(func(context.Context, Generation) error { return &AdmissionError{Status: status} })
	}
	for name, tc := range map[string]struct {
		body, server string
		opts         []Option
		status       int
		anthropic    string // the error's type there
	}{
		"no proxy key":      {valid, "api_key: secret-key", nil, 401, "authentication_error"},
		"not JSON":          {`{"model":`, "", nil, 400, "invalid_request_error"},
		"too large":         {`{"x":"` + strings.Repeat("x", 1<<20) + `"}`, "max_request_body_mb: 1", nil, 413, "request_too_large"},
		"unreachable":       {valid, "", nil, 502, "api_error"},
		"admission 403":     {valid, "", []Option{refuse(403)}, 403, "permission_error"},
		"admission 429":     {valid, "", []Option{refuse(429)}, 429, "rate_limit_error"},
		"admission 504":     {valid, "", []Option{refuse(504)}, 504, "timeout_error"},
		"admission default": {valid, "", []Option{refuse(0)}, 503, "api_error"},
	} {
		for _, lane := range []struct{ path, backendType string }{
			{"/v1/chat/completions", "openai"}, {"/v1/completions", "openai"}, {"/v1/embeddings", "openai"},
			{"/v1/messages", "anthropic"}, {"/api/chat", "ollama"}, {"/api/embed", "ollama"},
		} {
			t.Run(name+" "+lane.path, func(t *testing.T) {
				s := newLoginServer(t, fmt.Sprintf(`
server: {allow_plaintext: true, %s}
backends: [{id: be, type: %s, base_url: "http://127.0.0.1:1"}]
routes: [{virtual_model: m, backend: be}]
`, tc.server, lane.backendType), tc.opts...)
				rec := serveLogin(s, lane.path, tc.body, nil)
				if rec.Code != tc.status {
					t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
				}
				requireErrorForm(t, rec, lane.backendType, tc.anthropic)
			})
		}
	}
}

// Requests without a body say by their path or header whose they are.
func TestErrors_OfAModelListHaveTheFormOfTheCallersAPI(t *testing.T) {
	s := newLoginServer(t, `
server: {allow_plaintext: true, api_key: secret-key}
backends: [{id: be, type: openai, base_url: "http://127.0.0.1:1"}]
routes: [{virtual_model: m, backend: be}]
`)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	for _, tc := range []struct{ path, version, form string }{
		{"/v1/models", "", "openai"}, {"/v1/models", "2023-06-01", "anthropic"}, {"/api/tags", "", "ollama"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, http.NoBody)
		if tc.version != "" {
			req.Header.Set("anthropic-version", tc.version)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status %d", tc.path, rec.Code)
		}
		requireErrorForm(t, rec, tc.form, "authentication_error")
	}
}

// A base_url can hold a login, and a caller has no use for the address.
func TestErrors_DoNotQuoteABaseURL(t *testing.T) {
	const body = `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	s := newLoginServer(t, `
server: {allow_plaintext: true}
backends: [{id: be, type: ollama, base_url: "http://user:SECRET%zz@127.0.0.1:1"}]
routes: [{virtual_model: m, backend: be}]
`)
	tags := httptest.NewRecorder()
	s.handleOllamaTags(tags, httptest.NewRequest(http.MethodGet, "/api/tags", http.NoBody))
	for name, rec := range map[string]*httptest.ResponseRecorder{"chat": serveLogin(s, "/api/chat", body, nil), "tags": tags} {
		if got := rec.Body.String(); rec.Code != http.StatusInternalServerError || strings.Contains(got, "SECRET") || !strings.Contains(got, "base_url") {
			t.Errorf("%s: %d %s", name, rec.Code, got)
		}
	}
}

func requireErrorForm(t *testing.T, rec *httptest.ResponseRecorder, form, anthropicType string) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	detail, _ := got["error"].(map[string]any)
	message, _ := detail["message"].(string)
	ok := message != ""
	switch form {
	case "anthropic":
		ok = ok && got["type"] == "error" && detail["type"] == anthropicType
	case "ollama":
		message, ok = got["error"].(string)
		ok = ok && message != ""
	default:
		ok = ok && got["type"] == nil && detail["type"] == "proxy_error"
	}
	if !ok || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("not an error in the form of %s (%s): %s", form, anthropicType, rec.Body)
	}
}
