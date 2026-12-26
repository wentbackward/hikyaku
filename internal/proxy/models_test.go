package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// /v1/models shows a route's context_length, under each of its names, and
// nothing for a route without one.
func TestModels_ContextLength(t *testing.T) {
	s := newLoginServer(t, `
server: {allow_plaintext: true}
backends: [{id: be, type: openai, base_url: "http://127.0.0.1:1"}]
routes:
  - {virtual_model: m, alias: [other], backend: be, context_length: 4096}
  - {virtual_model: plain, backend: be}
`)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", http.NoBody))
	var list struct{ Data []map[string]any }
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	got := map[any]any{}
	for _, m := range list.Data {
		if n, ok := m["context_length"]; ok {
			got[m["id"]] = n
		} else {
			got[m["id"]] = "none"
		}
	}
	if len(got) != 3 || got["m"] != 4096.0 || got["other"] != 4096.0 || got["plain"] != "none" {
		t.Errorf("context_length by model: %v", got)
	}
}
