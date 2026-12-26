package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// The parts and messages below have the shapes agent clients send.
const (
	emptyText    = `{"type":"text","text":" \n"}`
	reminderPart = `{"type":"text","text":"<system-reminder>\nToday is a working day.\n</system-reminder>","cache_control":{"type":"ephemeral"}}`
	toolResult   = `{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"ok"}]}`
	imagePart    = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}`
)

func userMessage(content string) string { return `{"role":"user","content":` + content + `}` }

// largeHistory is a conversation of about n bytes per message: a question as a
// string, one as a list, an answer with a tool call and the tool's result.
func largeHistory(n int) string {
	filler := strings.Repeat("a", n)
	return strings.Join([]string{
		userMessage(`"` + filler + `"`),
		`{"role":"assistant","content":[{"type":"text","text":"I will look."},{"type":"tool_use","id":"toolu_0","name":"Read","input":{"file_path":"/f"}}]}`,
		userMessage(`[{"type":"tool_result","tool_use_id":"toolu_0","content":"` + filler + `"},` + reminderPart + `]`),
		`{"role":"assistant","content":"` + filler + `"}`,
	}, ",")
}

func conversation(messages ...string) string {
	return `{"model":"m","max_tokens":8,"messages":[` + strings.Join(messages, ",") + `]}`
}

func newDefenderServer(t *testing.T, upstream, backendType, defenders string) (*Server, loopMetricsReader) {
	t.Helper()
	m, reader := newLoopMetrics(t)
	s := New("test", "test", parseLoginConfig(t, fmt.Sprintf(`
server: {allow_plaintext: true}
backends:
  - {id: be, type: %s, base_url: "%s"}
routes:
  - {virtual_model: m, alias: [other-name], backend: be, real_model: real-m}
%s`, backendType, upstream, defenders)), m, nil)
	return s, reader
}

// A conversation goes on whatever its last user message is made of: text in a
// list, tool results alone, an image, or one short word. Only a message with
// nothing in it is refused.
func TestZeroContent_RefusesOnlyAMessageWithNothingInIt(t *testing.T) {
	const set10 = "defenders: {zero_content_detection: {enabled: true, min_user_content_chars: 10}}"
	for _, tc := range []struct {
		name, defenders, last string
		refused               bool
	}{
		{"text and reminders in a list", "", userMessage(`[` + reminderPart + `,{"type":"text","text":"Which test fails?"}]`), false},
		{"only tool results", "", userMessage(`[` + toolResult + `,` + toolResult + `]`), false},
		{"a tool result without output", "", userMessage(`[{"type":"tool_result","tool_use_id":"toolu_1"}]`), false},
		{"only an image", "", userMessage(`[` + imagePart + `]`), false},
		{"a part of an unknown type", "", userMessage(`[{"type":"next_year"}]`), false},
		{"images beside the content", "", `{"role":"user","content":"","images":["iVBORw0KGgo="]}`, false},
		{"one letter", "", userMessage(`"y"`), false},
		{"one letter in a list", "", userMessage(`[{"type":"text","text":"y"}]`), false},

		{"empty string", "", userMessage(`" \n"`), true},
		{"empty list", "", userMessage(`[]`), true},
		{"empty text parts", "", userMessage(`[` + emptyText + `,` + emptyText + `]`), true},
		{"null", "", userMessage(`null`), true},
		{"no content", "", `{"role":"user"}`, true},

		{"set minimum, short string", set10, userMessage(`"go on"`), true},
		{"set minimum, short list", set10, userMessage(`[{"type":"text","text":"go on"}]`), true},
		{"set minimum, reached by all parts together", set10, userMessage(`[{"type":"text","text":"go on"},{"type":"text","text":"please"}]`), false},
		{"set minimum, tool result", set10, userMessage(`[` + toolResult + `]`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newLoginUpstream(t, nil)
			s, _ := newDefenderServer(t, up.URL, "anthropic", tc.defenders)
			rec := serveLogin(s, "/v1/messages", conversation(largeHistory(4000), tc.last), nil)
			want := http.StatusOK
			if tc.refused {
				want = http.StatusBadRequest
			}
			if rec.Code != want || (len(up.seen()) == 0) != tc.refused {
				t.Errorf("status %d (want %d), %d requests sent on: %s", rec.Code, want, len(up.seen()), rec.Body)
			}
		})
	}
}

// The size limit sees all text of the conversation, also what is in lists and
// tool results, but not the bytes of an image.
func TestZeroContent_SizeEstimate(t *testing.T) {
	filler := strings.Repeat("a", 9000)
	for name, tc := range map[string]struct {
		earlier string
		refused bool
	}{
		"small":               {userMessage(`"hello"`), false},
		"string":              {userMessage(`"` + filler + `"`), true},
		"text part":           {userMessage(`[{"type":"text","text":"` + filler + `"}]`), true},
		"tool result":         {userMessage(`[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"` + filler + `"}]}]`), true},
		"tool use":            {`{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"Write","input":{"content":"` + filler + `"}}]}`, true},
		"OpenAI tool call":    {`{"role":"assistant","content":null,"tool_calls":[{"id":"t","type":"function","function":{"name":"f","arguments":"` + filler + `"}}]}`, true},
		"text document":       {userMessage(`[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"` + filler + `"}}]`), true},
		"image":               {userMessage(`[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + filler + `"}}]`), false},
		"OpenAI image":        {userMessage(`[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + filler + `"}}]`), false},
		"Ollama image":        {`{"role":"user","content":"look","images":["` + filler + `"]}`, false},
		"thinking signature":  {`{"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"` + filler + `"}]}`, false},
		"web search result":   {`{"role":"assistant","content":[{"type":"web_search_tool_result","tool_use_id":"t","content":[{"type":"web_search_result","title":"a","encrypted_content":"` + filler + `"}]}]}`, false},
		"encrypted reasoning": {`{"role":"assistant","content":[{"type":"redacted_thinking","data":"` + filler + `"}]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			up := newLoginUpstream(t, nil)
			s, _ := newDefenderServer(t, up.URL, "anthropic", "")
			rec := serveLogin(s, "/v1/messages", conversation(tc.earlier, userMessage(`""`)), nil)
			if refused := rec.Code == http.StatusBadRequest; refused != tc.refused {
				t.Errorf("status %d, want refused=%v: %s", rec.Code, tc.refused, rec.Body)
			}
		})
	}
}

// A refusal is an error the caller's client can read, one line in the log at
// every log level, without the caller's text, and one count for the route.
func TestZeroContent_RefusalIsReadableLoggedAndCounted(t *testing.T) {
	for _, tc := range []struct{ path, backendType, shape string }{
		{"/v1/messages", "anthropic", `{"type":"error","error":{"type":"invalid_request_error","message":MSG}}`},
		{"/v1/chat/completions", "openai", `{"error":{"type":"defender","message":MSG}}`},
		{"/api/chat", "ollama", `{"error":MSG}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			up := newLoginUpstream(t, nil)
			s, reader := newDefenderServer(t, up.URL, tc.backendType, "")
			logged := captureLog(t)
			body := strings.Replace(conversation(largeHistory(4000), userMessage(`""`)), `"model":"m"`, `"model":"other-name"`, 1)
			rec := serveLogin(s, tc.path, body, nil)

			if rec.Code != http.StatusBadRequest || rec.Header().Get("X-hikyaku-defender") != "zero_content_blocked" {
				t.Fatalf("status %d, headers %v: %s", rec.Code, rec.Header(), rec.Body)
			}
			message, _ := json.Marshal(zeroContentMessage)
			var got, want any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			_ = json.Unmarshal([]byte(strings.Replace(tc.shape, "MSG", string(message), 1)), &want)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("answer %v, want %v", got, want)
			}

			line := logged.String()
			if strings.Count(line, "\n") != 1 || !strings.Contains(line, "zero_content_detection") ||
				!strings.Contains(line, "model=other-name→real-m") || !strings.Contains(line, "user_content=0 ") {
				t.Errorf("log: %q", line)
			}
			if strings.Contains(line, "aaaa") || strings.Contains(line, "I will look") {
				t.Errorf("the log holds the caller's text: %q", line)
			}
			p := &containProxy{metrics: reader}
			if n := p.counter(t, "hikyaku_zero_content_blocked_total", map[string]string{"route": "m"}); n != 1 {
				t.Errorf("counted %d refusals, want 1", n)
			}
		})
	}
}

// The empty answer is one that the caller's client can read: in the form of its
// API, for the model it asked for, and as a stream if it asked for one.
func TestZeroContent_InjectMinimalResponse(t *testing.T) {
	const (
		usage     = `"usage":{"input_tokens":0,"output_tokens":0}`
		message   = `"id":"ID","type":"message","role":"assistant","model":"other-name","content":[]`
		chatChunk = `data: {"id":"ID","object":"chat.completion.chunk","created":0,"model":"other-name","choices":[{"index":0,`
		ollama    = `{"model":"other-name","created_at":"TIME","message":{"role":"assistant","content":""},"done":true,"done_reason":"length","total_duration":0,"load_duration":0,"prompt_eval_count":0,"prompt_eval_duration":0,"eval_count":0,"eval_duration":0}`
	)
	for _, tc := range []struct{ path, backendType, stream, contentType, want string }{
		{"/v1/chat/completions", "openai", "false", "application/json",
			`{"id":"ID","object":"chat.completion","created":0,"model":"other-name","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"length"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`},
		{"/v1/chat/completions", "openai", "true", "text/event-stream",
			chatChunk + `"delta":{"role":"assistant","content":""},"finish_reason":null}]}` + "\n\n" +
				chatChunk + `"delta":{},"finish_reason":"length"}]}` + "\n\ndata: [DONE]\n\n"},
		{"/v1/messages", "anthropic", "false", "application/json",
			`{` + message + `,"stop_reason":"max_tokens","stop_sequence":null,` + usage + `}`},
		{"/v1/messages", "anthropic", "true", "text/event-stream",
			"event: message_start\n" + `data: {"type":"message_start","message":{` + message + `,"stop_reason":null,"stop_sequence":null,` + usage + "}}\n\n" +
				"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"output_tokens":0}}` + "\n\n" +
				"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"},
		{"/api/chat", "ollama", "false", "application/json", ollama},
		{"/api/chat", "ollama", "true", "application/x-ndjson", ollama + "\n"},
	} {
		t.Run(tc.path+" stream "+tc.stream, func(t *testing.T) {
			s, _ := newDefenderServer(t, "http://127.0.0.1:1", tc.backendType,
				"defenders: {zero_content_detection: {enabled: true, action: inject_minimal_response}}")
			body := strings.Replace(conversation(largeHistory(4000), userMessage(`""`)), `"model":"m"`, `"model":"other-name","stream":`+tc.stream, 1)
			rec := serveLogin(s, tc.path, body, nil)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != tc.contentType {
				t.Errorf("status %d, headers %v", rec.Code, rec.Header())
			}
			got := rec.Body.String()
			for pattern, fixed := range map[string]string{
				`"created":[1-9]\d+`: `"created":0`, `"id":"[a-z]+[-_][^"]+"`: `"id":"ID"`, `"created_at":"\d{4}-[^"]+Z"`: `"created_at":"TIME"`,
			} {
				got = regexp.MustCompile(pattern).ReplaceAllString(got, fixed)
			}
			if got != tc.want {
				t.Errorf("answer\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// drop_empty_content refuses the same emptiness in any message, and nothing
// that has content in a list.
func TestDropEmptyContent_ReadsLists(t *testing.T) {
	for name, tc := range map[string]struct {
		message string
		refused bool
	}{
		"text part":       {userMessage(`[{"type":"text","text":"hello"}]`), false},
		"tool result":     {userMessage(`[` + toolResult + `]`), false},
		"image":           {userMessage(`[` + imagePart + `]`), false},
		"tool use":        {`{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"Read","input":{}}]}`, false},
		"empty text part": {userMessage(`[` + emptyText + `]`), true},
		"empty list":      {userMessage(`[]`), true},
		"white space":     {userMessage(`" \n\t"`), true},
	} {
		t.Run(name, func(t *testing.T) {
			up := newLoginUpstream(t, nil)
			s := newCredServer(t, up.URL, "anthropic", "\n  drop_empty_content: true", "", "")
			rec := serveLogin(s, "/v1/messages", conversation(tc.message, userMessage(`"go on"`)), nil)
			if refused := rec.Code == http.StatusBadRequest; refused != tc.refused {
				t.Fatalf("status %d, want refused=%v: %s", rec.Code, tc.refused, rec.Body)
			}
			if tc.refused && !strings.Contains(rec.Body.String(), `"type":"invalid_request_error"`) {
				t.Errorf("not an Anthropic error: %s", rec.Body)
			}
		})
	}
}

// drop_empty_content lets ordinary tool use pass on every protocol: a call
// without text, and a tool that printed nothing. What is empty stays refused.
func TestDropEmptyContent_LetsToolUsePass(t *testing.T) {
	const (
		call       = `"tool_calls":[{"id":"t","type":"function","function":{"name":"f","arguments":"{}"}}]`
		ollamaCall = `"tool_calls":[{"function":{"name":"f","arguments":{}}}]`
	)
	for _, tc := range []struct {
		name, path, typ, message string
		refused                  bool
	}{
		{"call, null", "/v1/chat/completions", "openai", `{"role":"assistant","content":null,` + call + `}`, false},
		{"call, empty text", "/v1/chat/completions", "openai", `{"role":"assistant","content":"",` + call + `}`, false},
		{"call, no content", "/v1/chat/completions", "openai", `{"role":"assistant",` + call + `}`, false},
		{"result, empty text", "/v1/chat/completions", "openai", `{"role":"tool","tool_call_id":"t","content":""}`, false},
		{"result, empty list", "/v1/chat/completions", "openai", `{"role":"tool","tool_call_id":"t","content":[]}`, false},
		{"call", "/v1/messages", "anthropic", `{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"f","input":{}}]}`, false},
		{"result", "/v1/messages", "anthropic", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"t"}]}`, false},
		{"result, empty text", "/v1/messages", "anthropic", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":""}]}`, false},
		{"call", "/api/chat", "ollama", `{"role":"assistant","content":"",` + ollamaCall + `}`, false},
		{"result", "/api/chat", "ollama", `{"role":"tool","tool_name":"f","content":""}`, false},

		{"empty list of calls", "/v1/chat/completions", "openai", `{"role":"assistant","content":null,"tool_calls":[]}`, true},
		{"null calls", "/v1/chat/completions", "openai", `{"role":"assistant","content":"","tool_calls":null}`, true},
		{"empty list of calls", "/api/chat", "ollama", `{"role":"assistant","content":"","tool_calls":[]}`, true},
		{"empty assistant", "/v1/chat/completions", "openai", `{"role":"assistant","content":""}`, true},
		{"empty user", "/api/chat", "ollama", `{"role":"user","content":""}`, true},
		{"empty assistant", "/v1/messages", "anthropic", `{"role":"assistant","content":[]}`, true},
	} {
		t.Run(tc.typ+" "+tc.name, func(t *testing.T) {
			up := newLoginUpstream(t, nil)
			s := newCredServer(t, up.URL, tc.typ, "\n  drop_empty_content: true", "", "")
			rec := serveLogin(s, tc.path, conversation(userMessage(`"hi"`), tc.message, userMessage(`"go on"`)), nil)
			want := http.StatusOK
			if tc.refused {
				want = http.StatusBadRequest
			}
			if rec.Code != want {
				t.Errorf("status %d, want %d: %s", rec.Code, want, rec.Body)
			}
		})
	}
}
