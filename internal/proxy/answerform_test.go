package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// twoFormLanes has the same answer, 3 tokens in and 5 out, in both forms of
// each API.
var twoFormLanes = []struct{ path, typ, streamType, stream, object string }{
	{"/v1/chat/completions", "openai", "text/event-stream",
		"data: {\"model\":\"named\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n",
		`{"model":"named","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":5}}`},
	{"/v1/messages", "anthropic", "text/event-stream",
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"named\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":5}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		`{"model":"named","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":3,"output_tokens":5}}`},
	{"/api/chat", "ollama", "application/x-ndjson",
		"{\"model\":\"named\",\"message\":{\"content\":\"hi\"},\"done\":false}\n{\"done\":true,\"prompt_eval_count\":3,\"eval_count\":5}\n",
		`{"model":"named","message":{"content":"hi"},"done":true,"prompt_eval_count":3,"eval_count":5}`},
}

// Usage is read from what the provider sends, whatever the request asked for
// and whatever the Content-Type says: no answer is served without its tokens
// being counted, and each reaches the caller unchanged.
func TestAnswerForm_IsMeteredWhateverWasAsked(t *testing.T) {
	for _, lane := range twoFormLanes {
		var pretty strings.Builder
		var obj any
		_ = json.Unmarshal([]byte(lane.object), &obj)
		enc := json.NewEncoder(&pretty)
		enc.SetIndent("", "  ")
		_ = enc.Encode(obj)

		for _, answer := range []struct {
			name, contentType, body string
			streamed                bool
		}{
			{"stream", lane.streamType, lane.stream, true},
			{"stream with parameters", strings.ToUpper(lane.streamType) + "; charset=utf-8", lane.stream, true},
			{"stream labeled as JSON", "application/json", lane.stream, true},
			{"stream without a label", "", lane.stream, true},
			{"stream after white space", "text/plain", "\r\n\n" + lane.stream, true},
			{"object", "application/json", lane.object, false},
			{"object without a label", "", lane.object, false},
			{"indented object", "application/json", pretty.String(), false},
			{"object after white space", "application/json", "\n\n \n" + pretty.String(), false},
		} {
			for _, asked := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s %s asked=%v", lane.typ, answer.name, asked), func(t *testing.T) {
					up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
						w.Header()["Content-Type"] = nil // no guess by net/http
						if answer.contentType != "" {
							w.Header().Set("Content-Type", answer.contentType)
						}
						// In small pieces: the form shows only after some reads.
						for _, b := range []byte(answer.body[:min(8, len(answer.body))]) {
							_, _ = w.Write([]byte{b})
							w.(http.Flusher).Flush()
						}
						_, _ = io.WriteString(w, answer.body[min(8, len(answer.body)):])
					})
					s, events, metrics := newDecideServer(t, up.URL, lane.typ, "", `
  - {virtual_model: m, backend: be}`)
					rec := serveLogin(s, lane.path, fmt.Sprintf(`{"model":"m","messages":[],"stream":%v}`, asked), nil)
					if rec.Code != http.StatusOK || rec.Body.String() != answer.body {
						t.Fatalf("the caller got %d %q", rec.Code, rec.Body)
					}
					if len(*events) != 1 {
						t.Fatalf("%d usage events", len(*events))
					}
					ev := (*events)[0]
					if ev.PromptTokens != 3 || ev.CompletionTokens != 5 || ev.AnsweredModel != "named" || ev.EndReason != EndComplete {
						t.Errorf("usage: %+v", ev)
					}
					// One JSON object per line is both: Ollama's lines are told
					// from one object only by the label or by what was asked.
					ambiguous := lane.typ == "ollama" && answer.contentType != lane.streamType
					if ev.Streamed != answer.streamed && !ambiguous {
						t.Errorf("Streamed = %v", ev.Streamed)
					}
					if n := metrics.counter(t, "llm_completion_tokens_total", map[string]string{"backend": "be"}); n != 5 {
						t.Errorf("%d completion tokens in the metrics", n)
					}
				})
			}
		}
	}
}

// A stream nobody asked for is passed on as it comes, and stream loop
// detection watches it.
func TestAnswerForm_UnaskedStreamIsNotHeldBack(t *testing.T) {
	release := make(chan struct{})
	up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[]}\n\n")
		w.(http.Flusher).Flush()
		<-release
	})
	s, _, _ := newDecideServer(t, up.URL, "openai", "", `
  - {virtual_model: m, backend: be}`)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	front := httptest.NewServer(mux)
	defer front.Close()
	defer close(release)

	first := make(chan string, 1)
	go func() {
		resp, err := http.Post(front.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"m","messages":[]}`))
		if err != nil {
			first <- err.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		buf := make([]byte, 5)
		_, _ = io.ReadFull(resp.Body, buf)
		first <- string(buf)
	}()
	select {
	case got := <-first:
		if got != "data:" {
			t.Errorf("the caller got %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Error("the first event did not reach the caller while the stream was open")
	}
}

func TestAnswerForm_UnaskedStreamIsWatchedForLoops(t *testing.T) {
	up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 400 {
			_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"`+strings.Repeat("again ", 20)+"\"}}]}\n\n")
		}
	})
	s, events, _ := newDecideServer(t, up.URL, "openai", "", `
  - {virtual_model: m, backend: be, defenders: {stream_loop_detection: {enabled: true, channels: {content: {mode: abort}}}}}`)
	serveLogin(s, "/v1/chat/completions", `{"model":"m","messages":[],"stream":false}`, nil)
	if len(*events) != 1 || (*events)[0].EndReason != EndStreamLoopAbort {
		t.Errorf("usage: %+v", *events)
	}
}

// An answer that breaks before its form shows is an upstream error, not a wait.
func TestAnswerForm_BrokenBeforeItsFormShows(t *testing.T) {
	up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "\n")
	})
	s, events, _ := newDecideServer(t, up.URL, "openai", "", `
  - {virtual_model: m, backend: be}`)
	rec := serveLogin(s, "/v1/chat/completions", `{"model":"m","messages":[]}`, nil)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status %d: %s", rec.Code, rec.Body)
	}
	func() {
		// With a stream the 200 is out already: the connection is aborted.
		defer func() { _ = recover() }()
		serveLogin(s, "/v1/chat/completions", `{"model":"m","messages":[],"stream":true}`, nil)
	}()
	if n := len(*events); n != 1 || (*events)[0].EndReason != EndUpstreamError {
		t.Errorf("usage: %+v", *events)
	}
}

// The provider gets one "stream", a boolean, and no other spelling of the
// members that decide whether usage is reported.
func TestStreamValue_IsNormalised(t *testing.T) {
	for _, lane := range twoFormLanes {
		up := newLoginUpstream(t, nil)
		s, _, _ := newDecideServer(t, up.URL, lane.typ, "", `
  - {virtual_model: m, backend: be}
  - {virtual_model: default-on, backend: be, defaults: {stream: true}}`)
		for _, value := range []string{`"true"`, `1`, `0`, `"secret words"`, `[]`, `{}`} {
			body := `{"model":"m","messages":[],"stream":` + value + `}`
			rec := serveLogin(s, lane.path, body, nil)
			if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "secret") || !strings.Contains(rec.Body.String(), "stream") {
				t.Errorf("%s stream %s: status %d: %s", lane.typ, value, rec.Code, rec.Body)
			}
			if _, err := s.Generation().Decide(httptest.NewRequest(http.MethodPost, lane.path, http.NoBody), []byte(body)); !errors.Is(err, ErrInvalidBody) {
				t.Errorf("%s stream %s: Decide says %v", lane.typ, value, err)
			}
		}
		if n := len(up.all()); n != 0 {
			t.Errorf("%s: %d refused requests reached the backend", lane.typ, n)
		}

		serveLogin(s, lane.path, `{"model":"default-on","messages":[],"stream":null,"Stream":false,"\u017ftream":false,`+
			`"STREAM_OPTIONS":{"include_usage":false},"stream_options":{"Include_Usage":false,"other":1},"options":{"Stream":false}}`, nil)
		var got map[string]any
		_ = json.Unmarshal(up.bodies[len(up.bodies)-1], &got)
		delete(got, "model")
		delete(got, "messages")
		want := `{"stream":true,"stream_options":{"other":1}}`
		switch lane.typ {
		case "openai":
			want = `{"options":{"Stream":false},"stream":true,"stream_options":{"include_usage":true,"other":1}}`
		case "anthropic":
			want = `{"options":{"Stream":false},"stream":true,"stream_options":{"other":1}}`
		}
		if sent, _ := json.Marshal(got); string(sent) != want {
			t.Errorf("%s: the backend got %s", lane.typ, sent)
		}
	}
	// An endpoint that never streams ignores the member, as before.
	up := newLoginUpstream(t, nil)
	s, _, _ := newDecideServer(t, up.URL, "openai", "", `
  - {virtual_model: m, backend: be}`)
	if rec := serveLogin(s, "/v1/embeddings", `{"model":"m","input":"x","stream":"no"}`, nil); rec.Code != http.StatusOK {
		t.Errorf("embeddings: status %d", rec.Code)
	}
}
