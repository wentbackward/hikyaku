package proxy

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/logger"
)

// answerLanes answer with %MODEL% where the lane's protocol names the model.
var answerLanes = []struct{ name, backendType, path, contentType, payload string }{
	{"openai", "openai", "/v1/chat/completions", "application/json",
		`{"model":%MODEL%,"choices":[{"index":0,"message":{"content":"ok"}}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`},
	{"openai stream", "openai", "/v1/chat/completions", "text/event-stream",
		// Some providers send a first chunk with an empty name.
		`data: {"model":"","choices":[]}` + "\n\n" +
			`data: {"model":%MODEL%,"choices":[{"index":0,"delta":{"content":"ok"}}]}` + "\n\n" +
			`data: {"model":%MODEL%,"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7}}` + "\n\ndata: [DONE]\n\n"},
	{"embeddings", "openai", "/v1/embeddings", "application/json",
		`{"model":%MODEL%,"data":[],"usage":{"prompt_tokens":11,"completion_tokens":7}}`},
	{"anthropic", "anthropic", "/v1/messages", "application/json",
		`{"type":"message","model":%MODEL%,"content":[],"usage":{"input_tokens":11,"output_tokens":7}}`},
	{"anthropic stream", "anthropic", "/v1/messages", "text/event-stream",
		`data: {"type":"message_start","message":{"model":%MODEL%,"usage":{"input_tokens":11,"output_tokens":1}}}` + "\n\n" +
			`data: {"type":"message_delta","usage":{"output_tokens":7}}` + "\n\n" + `data: {"type":"message_stop"}` + "\n\n"},
	{"ollama", "ollama", "/api/chat", "application/json",
		`{"model":%MODEL%,"message":{"content":"ok"},"done":true,"prompt_eval_count":11,"eval_count":7}`},
	{"ollama stream", "ollama", "/api/chat", "application/x-ndjson",
		`{"model":%MODEL%,"message":{"content":"ok"},"done":false}` + "\n" +
			`{"model":%MODEL%,"done":true,"prompt_eval_count":11,"eval_count":7}` + "\n"},
}

// The usage event carries the model text of the provider's answer on every
// lane, bounded, and an answer without a usable one is metered all the same.
func TestUsageEvent_AnsweredModel(t *testing.T) {
	cases := []struct{ name, json, want string }{
		{"named", `"vendor/real-m-2026-01-01"`, "vendor/real-m-2026-01-01"},
		{"absent", `null`, ""},
		{"not a text", `{"id":5}`, ""},
		{"at the limit", `"` + strings.Repeat("a", MaxAnsweredModelBytes) + `"`, strings.Repeat("a", MaxAnsweredModelBytes)},
		// The cut never splits a character.
		{"over the limit", `"a` + strings.Repeat("é", MaxAnsweredModelBytes) + `"`, "a" + strings.Repeat("é", MaxAnsweredModelBytes/2-1)},
	}
	for _, lane := range answerLanes {
		for _, tc := range cases {
			t.Run(lane.name+"/"+tc.name, func(t *testing.T) {
				events := make(chan UsageEvent, 2)
				answer := strings.ReplaceAll(lane.payload, "%MODEL%", tc.json)
				s, up := streamingUsageServer(t, lane.backendType, lane.contentType, answer, func(ev UsageEvent) { events <- ev })
				defer up.Close()
				rec := laneRequest(t, s, lane.path, map[string]interface{}{"model": "m", "stream": strings.HasSuffix(lane.name, "stream")})
				if rec.Body.String() != answer {
					t.Errorf("the answer changed: %s", rec.Body)
				}
				ev := <-events
				if ev.AnsweredModel != tc.want || !utf8.ValidString(ev.AnsweredModel) {
					t.Errorf("AnsweredModel = %q, want %q", ev.AnsweredModel, tc.want)
				}
				if ev.RealModel != "real-m" || ev.PromptTokens != 11 || ev.CompletionTokens != 7 {
					t.Errorf("event %+v, want real-m with 11/7 tokens", ev)
				}
			})
		}
	}
}

// The text is the provider's to choose: the proxy itself writes it to no log
// line and no metric label.
func TestUsageEvent_AnsweredModelReachesNoLogOrMetric(t *testing.T) {
	const marker = "answered-model-marker-5d1c"
	t.Setenv("LOG_LEVEL", "2")
	logger.Reload()
	t.Cleanup(func() { t.Setenv("LOG_LEVEL", ""); logger.Reload() })
	logged := captureLog(t)
	m, reader := newLoopMetrics(t)
	for _, lane := range answerLanes {
		s, up := streamingUsageServer(t, lane.backendType, lane.contentType, strings.ReplaceAll(lane.payload, "%MODEL%", `"`+marker+`"`), func(UsageEvent) {})
		s.metrics = m
		laneRequest(t, s, lane.path, map[string]interface{}{"model": "m", "stream": strings.HasSuffix(lane.name, "stream")})
		up.Close()
	}
	metrics, err := json.Marshal(reader.collect(t))
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"metrics": string(metrics), "log": logged.String()} {
		if !strings.Contains(out, "real-m") {
			t.Errorf("the requests left nothing in the %s: the check below says nothing", name)
		}
		if strings.Contains(out, marker) {
			t.Errorf("the answered model reached the %s", name)
		}
	}
}

// The url_join default the schema states is what an unset url_join does.
func TestSchema_URLJoinDefault(t *testing.T) {
	for _, s := range config.CurrentSchema().Settings {
		if s.Path != "backends[].url_join" {
			continue
		}
		join, _ := s.Default.(string)
		if got, want := joinUpstreamPath("/x/v1", "/v1/chat/completions", "openai", join), joinUpstreamPath("/x/v1", "/v1/chat/completions", "openai", ""); got != want {
			t.Errorf("default %q gives %s, unset %s", join, got, want)
		}
		return
	}
	t.Fatal("the schema has no url_join")
}
